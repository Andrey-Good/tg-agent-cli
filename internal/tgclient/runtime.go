package tgclient

import (
	"context"
	"io"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/invoker"
	"tg-agent-cli/internal/store"
)

// Transport abstracts live gotd/td telegram.Client vs deterministic mock tg.Invoker for tests.
type Transport interface {
	RawInvoker() tg.Invoker
	DCInvoker(ctx context.Context, dcID int) (tg.Invoker, io.Closer, error)
	CDNProvider() downloader.CDNProvider
	HomeDC() int
}

// Engine executes MTProto operations through AllowlistInvoker and short-phase Store transactions.
type Engine struct {
	Store     *store.Store
	Config    Config
	Transport Transport
	Clock     func() time.Time
}

// NewEngine creates an Engine with sensible defaults.
func NewEngine(st *store.Store, cfg Config, tr Transport) *Engine {
	return &Engine{
		Store:     st,
		Config:    cfg,
		Transport: tr,
		Clock:     time.Now,
	}
}

func (e *Engine) now() time.Time {
	if e != nil && e.Clock != nil {
		return e.Clock()
	}
	return time.Now()
}

// readAPI returns a *tg.Client wrapped strictly in AllowlistInvoker(ModeRead).
func (e *Engine) readAPI() *tg.Client {
	return tg.NewClient(invoker.New(e.Transport.RawInvoker(), invoker.ModeRead, nil))
}

// mediaAPI returns a *tg.Client wrapped strictly in AllowlistInvoker(ModeMediaDownload).
func (e *Engine) mediaAPI(raw tg.Invoker) *tg.Client {
	return tg.NewClient(invoker.New(raw, invoker.ModeMediaDownload, nil))
}

// sendAPI returns a *tg.Client wrapped strictly in AllowlistInvoker(ModeSend, ticket).
func (e *Engine) sendAPI(ticket *invoker.AuthorizedSendTicket) *tg.Client {
	return tg.NewClient(invoker.New(e.Transport.RawInvoker(), invoker.ModeSend, ticket))
}

// liveTransport adapts a running *telegram.Client to Transport.
type liveTransport struct {
	client *telegram.Client
	homeDC int
}

func (l *liveTransport) RawInvoker() tg.Invoker {
	return l.client
}

func (l *liveTransport) HomeDC() int {
	return l.homeDC
}

func (l *liveTransport) DCInvoker(ctx context.Context, dcID int) (tg.Invoker, io.Closer, error) {
	if dcID <= 0 || (l.homeDC > 0 && dcID == l.homeDC) {
		return l.client, io.NopCloser(nil), nil
	}
	ci, err := l.client.DC(ctx, dcID, 1)
	if err != nil {
		return nil, nil, err
	}
	return ci, ci, nil
}

func (l *liveTransport) CDNProvider() downloader.CDNProvider {
	return &liveCDNProvider{client: l.client}
}

type liveCDNProvider struct {
	client *telegram.Client
}

func (p *liveCDNProvider) CDN(ctx context.Context, dc int, max int64) (downloader.CDN, io.Closer, error) {
	ci, err := p.client.CDN(ctx, dc, max)
	if err != nil {
		return nil, nil, err
	}
	// Wrap CDN invoker inside ModeMediaDownload so only upload.getCdnFile is permitted!
	return tg.NewClient(invoker.New(ci, invoker.ModeMediaDownload, nil)), ci, nil
}

// RunWithLiveEngine verifies the FloodWait circuit breaker BEFORE opening any network socket,
// loads DPAPI credentials, starts a one-shot gotd/td Client (NoUpdates: true), and runs fn.
func RunWithLiveEngine(
	ctx context.Context,
	st *store.Store,
	secrets *SecretStore,
	cfg Config,
	methodClass string,
	fn func(ctx context.Context, eng *Engine) error,
) error {
	now := time.Now()
	if err := CheckCircuitBreaker(ctx, st, methodClass, now); err != nil {
		return err
	}

	env, err := secrets.Load(ctx)
	if err != nil {
		return err
	}

	sessStorage := NewSessionStorage(secrets, env.APIID, env.APIHash)
	client := telegram.NewClient(env.APIID, env.APIHash, telegram.Options{
		SessionStorage: sessStorage,
		NoUpdates:      true,
	})

	var (
		runErr      error
		fnSucceeded bool
	)
	err = client.Run(ctx, func(runCtx context.Context) error {
		tr := &liveTransport{client: client}
		eng := NewEngine(st, cfg, tr)
		runErr = fn(runCtx, eng)
		if runErr == nil {
			fnSucceeded = true
		}
		return runErr
	})
	if runErr != nil {
		return runErr
	}
	// If fn succeeded (e.g. messages.sendMessage committed cleanly), ignore late client.Run
	// shutdown/teardown errors so a delivered send is never recorded as FAILED_UNKNOWN.
	if fnSucceeded {
		return nil
	}
	if err != nil {
		return MapMTProtoError(ctx, st, methodClass, false, err, time.Now())
	}
	return nil
}

// StaticTransport adapts a single tg.Invoker (e.g. a mock invoker in unit tests) to Transport.
type StaticTransport struct {
	Invoker    tg.Invoker
	DCInvokers map[int]tg.Invoker
	CDN        downloader.CDNProvider
	Home       int
}

func (s *StaticTransport) RawInvoker() tg.Invoker { return s.Invoker }
func (s *StaticTransport) HomeDC() int            { return s.Home }
func (s *StaticTransport) CDNProvider() downloader.CDNProvider {
	return s.CDN
}
func (s *StaticTransport) DCInvoker(ctx context.Context, dcID int) (tg.Invoker, io.Closer, error) {
	if s.DCInvokers != nil {
		if inv, ok := s.DCInvokers[dcID]; ok {
			return inv, io.NopCloser(nil), nil
		}
	}
	if s.Invoker == nil {
		return nil, nil, tgerr.Internal("no invoker configured", nil)
	}
	return s.Invoker, io.NopCloser(nil), nil
}
