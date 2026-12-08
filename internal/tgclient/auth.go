package tgclient

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/format"
	"tg-agent-cli/internal/invoker"
	"tg-agent-cli/internal/store"
	"tg-agent-cli/internal/types"
	"tg-agent-cli/internal/winsec"
)

// AuthLoginOptions configures `tg auth login`.
type AuthLoginOptions struct {
	UseQR         bool
	Phone         string
	APIID         int
	APIHashStdin  bool
	SaveCredsOnly bool
	Stdin         io.Reader
	Stderr        io.Writer
}

// AuthLogin runs interactive Telegram MTProto login (QR with MigrateTo & 2FA SRP, or Phone + 2FA SRP).
// Enforces CONIN$ / /dev/tty console check BEFORE touching the network (exit code 9 if headless).
func AuthLogin(ctx context.Context, st *store.Store, secrets *SecretStore, opts AuthLoginOptions) (*types.AuthStatusResult, error) {
	if !opts.SaveCredsOnly {
		if err := winsec.RequireInteractiveConsole(); err != nil {
			return nil, err
		}
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	stdin := opts.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}

	apiID, apiHash, err := resolveLoginCredentials(ctx, secrets, opts, stdin, stderr)
	if err != nil {
		return nil, err
	}

	// Persist encrypted api_id / api_hash immediately (preserving any existing SessionData)
	// so follow-up interactive `tg auth login --qr` needs zero secrets on the command line.
	var existingSession []byte
	if cur, lErr := secrets.Load(ctx); lErr == nil && cur != nil {
		existingSession = cur.SessionData
	}
	if err := secrets.Save(ctx, &SecretEnvelope{
		APIID:       apiID,
		APIHash:     apiHash,
		SessionData: existingSession,
	}); err != nil {
		return nil, err
	}
	if opts.SaveCredsOnly {
		return &types.AuthStatusResult{Authenticated: len(existingSession) > 0}, nil
	}

	sessStorage := NewSessionStorage(secrets, apiID, apiHash)
	dispatcher := tg.NewUpdateDispatcher()
	loggedIn := qrlogin.OnLoginToken(dispatcher)

	client := telegram.NewClient(apiID, apiHash, telegram.Options{
		SessionStorage: sessStorage,
		UpdateHandler:  dispatcher,
	})

	passwordPrompt := func(pctx context.Context) (string, error) {
		return winsec.ReadHiddenConsoleLine("Enter Telegram 2FA password: ")
	}

	var result *types.AuthStatusResult
	err = client.Run(ctx, func(runCtx context.Context) error {
		authAPI := tg.NewClient(invoker.New(client, invoker.ModeAuth, nil))

		// Check if already authorized.
		if status, sErr := client.Auth().Status(runCtx); sErr == nil && status.Authorized {
			result = userToAuthStatus(status.User)
			return persistSelfMeta(runCtx, st, status.User)
		}

		if opts.Phone != "" && !opts.UseQR {
			flow := auth.NewFlow(
				&consolePhoneAuth{
					phone:    strings.TrimSpace(opts.Phone),
					stderr:   stderr,
					password: passwordPrompt,
				},
				auth.SendCodeOptions{},
			)
			if err := client.Auth().IfNecessary(runCtx, flow); err != nil {
				return err
			}
			stAfter, err := client.Auth().Status(runCtx)
			if err != nil {
				return err
			}
			result = userToAuthStatus(stAfter.User)
			return persistSelfMeta(runCtx, st, stAfter.User)
		}

		// QR Login flow with cross-DC migration and 2FA SRP password support.
		qr := qrlogin.NewQR(authAPI, apiID, apiHash, qrlogin.Options{
			Migrate:  client.MigrateTo,
			Password: passwordPrompt,
		})
		authorization, err := qr.Auth(runCtx, loggedIn, func(cbCtx context.Context, token qrlogin.Token) error {
			rendered, rErr := format.RenderQRCompact(token.URL())
			if rErr != nil {
				return rErr
			}
			_, _ = fmt.Fprintf(stderr, "\nScan this QR code in Telegram (Settings -> Devices -> Link Desktop Device):\n%s\nURL: %s\n", rendered, token.URL())
			return nil
		})
		if err != nil {
			return err
		}
		if u, ok := authorization.User.AsNotEmpty(); ok {
			result = userToAuthStatus(u)
			return persistSelfMeta(runCtx, st, u)
		}
		result = &types.AuthStatusResult{Authenticated: true}
		return nil
	})
	if err != nil {
		return nil, MapMTProtoError(ctx, st, "auth", false, err, time.Now())
	}
	return result, nil
}

// AuthStatus verifies the local DPAPI session against Telegram (users.getUsers([InputUserSelf]) in ModeRead).
func AuthStatus(ctx context.Context, st *store.Store, secrets *SecretStore, cfg Config) (*types.AuthStatusResult, error) {
	var out *types.AuthStatusResult
	err := RunWithLiveEngine(ctx, st, secrets, cfg, "read", func(runCtx context.Context, eng *Engine) error {
		users, err := eng.readAPI().UsersGetUsers(runCtx, []tg.InputUserClass{&tg.InputUserSelf{}})
		if err != nil {
			return MapMTProtoError(runCtx, st, "read", false, err, time.Now())
		}
		_ = eng.IngestEntities(runCtx, users, nil)
		for _, uc := range users {
			if u, ok := uc.(*tg.User); ok && u.ID > 0 {
				out = userToAuthStatus(u)
				_ = persistSelfMeta(runCtx, st, u)
				return nil
			}
		}
		return tgerr.AuthRequired("authenticated user not returned by Telegram")
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// AuthLogout revokes the current Telegram session (ModeAuth) and removes session.dpapi.
// Requires an interactive console (CONIN$ / /dev/tty -> exit code 9 if absent).
func AuthLogout(ctx context.Context, st *store.Store, secrets *SecretStore) error {
	if err := winsec.RequireInteractiveConsole(); err != nil {
		return err
	}
	env, err := secrets.Load(ctx)
	if err != nil {
		// Even if already missing, clean up cleanly.
		return secrets.Delete(ctx)
	}

	sessStorage := NewSessionStorage(secrets, env.APIID, env.APIHash)
	client := telegram.NewClient(env.APIID, env.APIHash, telegram.Options{
		SessionStorage: sessStorage,
		NoUpdates:      true,
	})
	_ = client.Run(ctx, func(runCtx context.Context) error {
		authAPI := tg.NewClient(invoker.New(client, invoker.ModeAuth, nil))
		_, err := authAPI.AuthLogOut(runCtx)
		return err
	})

	return secrets.Delete(ctx)
}

func resolveLoginCredentials(ctx context.Context, secrets *SecretStore, opts AuthLoginOptions, stdin io.Reader, stderr io.Writer) (int, string, error) {
	apiID := opts.APIID
	var apiHash string

	// Reuse existing stored api_id / api_hash if not explicitly overridden.
	if existing, err := secrets.Load(ctx); err == nil && existing != nil {
		if apiID == 0 {
			apiID = existing.APIID
		}
		if !opts.APIHashStdin {
			apiHash = existing.APIHash
		}
	}

	if opts.APIHashStdin {
		raw, err := io.ReadAll(io.LimitReader(stdin, 4096))
		if err != nil {
			return 0, "", tgerr.Usage("failed to read api_hash from stdin").WithCause(err)
		}
		apiHash = strings.TrimSpace(string(raw))
		if apiHash == "" {
			return 0, "", tgerr.Usage("--api-hash-stdin received empty input")
		}
	}

	if apiID <= 0 {
		line, err := winsec.ReadHiddenConsoleLine("Enter Telegram api_id (from my.telegram.org): ")
		if err != nil {
			return 0, "", err
		}
		id, pErr := strconv.Atoi(strings.TrimSpace(line))
		if pErr != nil || id <= 0 {
			return 0, "", tgerr.Usage("invalid api_id: must be a positive integer")
		}
		apiID = id
	}

	if apiHash == "" {
		line, err := winsec.ReadHiddenConsoleLine("Enter Telegram api_hash (hidden): ")
		if err != nil {
			return 0, "", err
		}
		apiHash = strings.TrimSpace(line)
		if len(apiHash) < 16 {
			return 0, "", tgerr.Usage("invalid api_hash")
		}
	}

	_, _ = fmt.Fprintf(stderr, "Using api_id=%d (credentials encrypted via OS secret store)\n", apiID)
	return apiID, apiHash, nil
}

func userToAuthStatus(u *tg.User) *types.AuthStatusResult {
	res := &types.AuthStatusResult{Authenticated: true}
	if u == nil {
		return res
	}
	res.UserID = u.ID
	if u.Username != "" {
		res.Username = "@" + u.Username
	}
	if len(u.Phone) >= 4 {
		res.PhoneMasked = strings.Repeat("*", len(u.Phone)-4) + u.Phone[len(u.Phone)-4:]
	}
	return res
}

func persistSelfMeta(ctx context.Context, st *store.Store, u *tg.User) error {
	if st == nil || u == nil || u.ID <= 0 {
		return nil
	}
	return st.WithWrite(ctx, func(tx *bolt.Tx) error {
		return store.SetMeta(tx, "self_user_id", strconv.FormatInt(u.ID, 10))
	})
}

type consolePhoneAuth struct {
	phone    string
	stderr   io.Writer
	password func(context.Context) (string, error)
}

func (c *consolePhoneAuth) Phone(ctx context.Context) (string, error) {
	return c.phone, nil
}

func (c *consolePhoneAuth) Password(ctx context.Context) (string, error) {
	return c.password(ctx)
}

func (c *consolePhoneAuth) Code(ctx context.Context, sentCode *tg.AuthSentCode) (string, error) {
	_, _ = fmt.Fprint(c.stderr, "Enter Telegram login code: ")
	f, err := openConsoleForRead()
	if err != nil {
		return "", err
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil && len(line) == 0 {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func (c *consolePhoneAuth) AcceptTermsOfService(ctx context.Context, tos tg.HelpTermsOfService) error {
	return nil
}

func (c *consolePhoneAuth) SignUp(ctx context.Context) (auth.UserInfo, error) {
	return auth.UserInfo{}, tgerr.AuthRequired("new account signup is not supported via CLI")
}

func openConsoleForRead() (*os.File, error) {
	if f, err := os.Open("CONIN$"); err == nil {
		return f, nil
	}
	return os.Open("/dev/tty")
}
