package backend

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/policy"
	"tg-agent-cli/internal/store"
	"tg-agent-cli/internal/tgclient"
	"tg-agent-cli/internal/types"
	"tg-agent-cli/internal/winsec"
)

// EngineRunner abstracts live MTProto session setup so integration tests can inject a mock Engine.
type EngineRunner func(ctx context.Context, methodClass string, fn func(ctx context.Context, eng *tgclient.Engine) error) error

// LocalBackend implements Backend for the v1 one-shot CLI profile.
type LocalBackend struct {
	StateDir            string
	Store               *store.Store
	Secrets             *tgclient.SecretStore
	Config              tgclient.Config
	PolicyLoadOpts      policy.LoadOptions
	EngineRunner        EngineRunner
	Clock               func() time.Time
	RequireConsoleFn    func() error
	PromptConfirmCodeFn func(summary, expectedCode string) error
	ElevateSelfFn       func(args []string) error
	IsElevatedFn        func() bool
	HardenDirFn         func(dirPath string) error
	HardenFileFn        func(filePath string) error
	RemoveConfirmFn     func(path string) error
}

// NewLocalBackend initializes a v1 LocalBackend rooted at stateDir (defaulting to OS standard state dir).
func NewLocalBackend(stateDir string, lockTimeout time.Duration) (*LocalBackend, error) {
	if strings.TrimSpace(stateDir) == "" {
		var err error
		stateDir, err = winsec.DefaultStateDir()
		if err != nil {
			return nil, err
		}
	}
	if lockTimeout <= 0 {
		lockTimeout = store.DefaultLockTimeout
	}
	st := store.New(stateDir, lockTimeout)
	sec := tgclient.NewSecretStore(stateDir, lockTimeout)
	cfg := tgclient.LoadConfig(stateDir)

	lb := &LocalBackend{
		StateDir:         stateDir,
		Store:            st,
		Secrets:          sec,
		Config:           cfg,
		PolicyLoadOpts:   policy.LoadOptions{DevDir: stateDir},
		Clock:            time.Now,
		RequireConsoleFn: winsec.RequireInteractiveConsole,
		ElevateSelfFn:    winsec.RunElevatedSelf,
		IsElevatedFn:     winsec.IsProcessElevated,
		HardenDirFn:      winsec.TakeOwnershipAndHardenDir,
		HardenFileFn:     winsec.HardenFile,
	}
	lb.EngineRunner = func(ctx context.Context, methodClass string, fn func(ctx context.Context, eng *tgclient.Engine) error) error {
		return tgclient.RunWithLiveEngine(ctx, lb.Store, lb.Secrets, lb.Config, methodClass, fn)
	}
	lb.PromptConfirmCodeFn = defaultConsoleConfirmPrompt
	return lb, nil
}

func (b *LocalBackend) now() time.Time {
	if b.Clock != nil {
		return b.Clock()
	}
	return time.Now()
}

func (b *LocalBackend) requireConsole() error {
	if b.RequireConsoleFn != nil {
		return b.RequireConsoleFn()
	}
	return winsec.RequireInteractiveConsole()
}

func (b *LocalBackend) isElevated() bool {
	if b.IsElevatedFn != nil {
		return b.IsElevatedFn()
	}
	return winsec.IsProcessElevated()
}

func (b *LocalBackend) AuthLogin(ctx context.Context, opts tgclient.AuthLoginOptions) (*types.AuthStatusResult, error) {
	res, err := tgclient.AuthLogin(ctx, b.Store, b.Secrets, opts)
	if err != nil {
		return nil, err
	}
	res.PolicyTier = b.detectPolicyTier()
	return res, nil
}

func (b *LocalBackend) AuthStatus(ctx context.Context) (*types.AuthStatusResult, error) {
	res, err := tgclient.AuthStatus(ctx, b.Store, b.Secrets, b.Config)
	if err != nil {
		return nil, err
	}
	res.PolicyTier = b.detectPolicyTier()
	return res, nil
}

func (b *LocalBackend) AuthLogout(ctx context.Context) error {
	return tgclient.AuthLogout(ctx, b.Store, b.Secrets)
}

func (b *LocalBackend) detectPolicyTier() types.PolicyTier {
	isHardenedFn := b.PolicyLoadOpts.HardenedEnabledFn
	if isHardenedFn == nil {
		isHardenedFn = winsec.IsHardenedPolicyEnabled
	}
	if h, err := isHardenedFn(); err == nil && h {
		return types.PolicyTierHardened
	}
	return types.PolicyTierDevUnprotected
}

func (b *LocalBackend) Folders(ctx context.Context, withCounts bool, refresh bool) ([]types.Folder, error) {
	var out []types.Folder
	err := b.EngineRunner(ctx, "read", func(rctx context.Context, eng *tgclient.Engine) error {
		var err error
		out, err = eng.ListFolders(rctx, withCounts, refresh)
		return err
	})
	return out, err
}

func (b *LocalBackend) Chats(ctx context.Context, opts tgclient.ListChatsOptions) ([]types.Chat, error) {
	var out []types.Chat
	err := b.EngineRunner(ctx, "read", func(rctx context.Context, eng *tgclient.Engine) error {
		var err error
		out, err = eng.ListChats(rctx, opts)
		return err
	})
	return out, err
}

func (b *LocalBackend) Topics(ctx context.Context, chat, query string, limit int, loc *time.Location) ([]types.Topic, error) {
	var out []types.Topic
	err := b.EngineRunner(ctx, "read", func(rctx context.Context, eng *tgclient.Engine) error {
		var err error
		out, err = eng.ListTopics(rctx, chat, query, limit, loc)
		return err
	})
	return out, err
}

func (b *LocalBackend) Info(ctx context.Context, chat string) (*types.Chat, error) {
	var out *types.Chat
	err := b.EngineRunner(ctx, "read", func(rctx context.Context, eng *tgclient.Engine) error {
		var err error
		out, err = eng.GetChatInfo(rctx, chat)
		return err
	})
	return out, err
}

func (b *LocalBackend) Messages(ctx context.Context, opts tgclient.FetchMessagesOptions) ([]types.Message, types.ResponseMeta, error) {
	var (
		msgs []types.Message
		meta types.ResponseMeta
	)
	err := b.EngineRunner(ctx, "read", func(rctx context.Context, eng *tgclient.Engine) error {
		var err error
		msgs, meta, err = eng.FetchMessages(rctx, opts)
		return err
	})
	return msgs, meta, err
}

func (b *LocalBackend) MediaDownload(ctx context.Context, opts tgclient.DownloadMediaOptions) (*types.MediaDownloadResult, error) {
	var out *types.MediaDownloadResult
	err := b.EngineRunner(ctx, "media", func(rctx context.Context, eng *tgclient.Engine) error {
		var err error
		out, err = eng.DownloadMedia(rctx, opts)
		return err
	})
	return out, err
}

// PolicyStatus inspects the active policy read-only without mutating files.
func (b *LocalBackend) PolicyStatus(ctx context.Context) (*types.PolicyStatus, error) {
	lp, err := policy.Load(b.PolicyLoadOpts)
	if err != nil {
		tier := b.detectPolicyTier()
		dir := b.PolicyLoadOpts.DevDir
		if dir == "" {
			dir = b.StateDir
		}
		if tier == types.PolicyTierHardened {
			dir = b.PolicyLoadOpts.HardenedDir
			if dir == "" {
				dir = winsec.DefaultHardenedPolicyDir()
			}
		}
		return &types.PolicyStatus{
			Tier:  tier,
			Path:  filepath.Join(dir, policy.PolicyFilename),
			Valid: false,
			Error: err.Error(),
		}, nil
	}
	return &types.PolicyStatus{
		Tier:           lp.Tier,
		DefaultAction:  lp.Policy.DefaultAction,
		Path:           lp.Path,
		Valid:          true,
		DenylistCount:  len(lp.Policy.Denylist),
		AllowlistCount: len(lp.Policy.Allowlist),
		UpdatedAtUTC:   lp.Policy.UpdatedAtUTC,
		GlobalLimits:   lp.Policy.GlobalLimits,
	}, nil
}

// PolicyCheck evaluates whether chat is allowed by write-policy.json, returning exact ICD §5.2 JSON.
// Fails with ExitPolicyDenied (5) if write-policy.json itself is missing/corrupt/fails ACL;
// returns ExitOK (0) with allowed=true/false when policy itself is valid.
func (b *LocalBackend) PolicyCheck(ctx context.Context, chat string) (*types.PolicyCheckResult, error) {
	lp, err := policy.Load(b.PolicyLoadOpts)
	if err != nil {
		return nil, err
	}
	chatID, handle, title, err := b.resolveChatMetadata(ctx, chat)
	if err != nil {
		return nil, err
	}
	var chatSends, globalSends int
	_ = b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		chatSends, globalSends, _ = store.CountSendsLastHour(tx, chatID, b.now())
		return nil
	})
	res, evalErr := policy.Evaluate(lp, policy.CheckInput{
		ChatID:            chatID,
		Handle:            handle,
		Title:             title,
		ChatSendsLast1h:   chatSends,
		GlobalSendsLast1h: globalSends,
	})
	if res == nil {
		return nil, evalErr
	}
	return res, nil
}

func (b *LocalBackend) PolicyInit(ctx context.Context, hardened bool, defaultAction string) (*types.PolicyStatus, error) {
	if err := b.requireConsole(); err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(defaultAction))
	if action == "" {
		action = "deny"
	}
	if action != "deny" && action != "allow" {
		return nil, tgerr.Usage(fmt.Sprintf("invalid --default-action %q: expected 'deny' or 'allow'", defaultAction))
	}
	if hardened && runtime.GOOS == "windows" && !b.isElevated() {
		if err := b.ElevateSelfFn([]string{"--state-dir", b.StateDir, "policy", "init", "--hardened", "--default-action", action}); err != nil {
			return nil, err
		}
		return b.PolicyStatus(ctx)
	}

	var dir string
	if hardened {
		dir = b.PolicyLoadOpts.HardenedDir
		if dir == "" {
			dir = winsec.DefaultHardenedPolicyDir()
		}
		// Anti-squatting (INV-POLICY-01): take ownership, reset D:P DACL, clean foreign files.
		if err := winsec.TakeOwnershipAndHardenDir(dir); err != nil {
			return nil, err
		}
		cleanUnexpectedPolicyFiles(dir)
		confirmsDir := filepath.Join(dir, policy.ConfirmsDirName)
		if err := winsec.TakeOwnershipAndHardenDir(confirmsDir); err != nil {
			return nil, err
		}
	} else {
		dir = b.PolicyLoadOpts.DevDir
		if dir == "" {
			dir = b.StateDir
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, tgerr.PolicyDenied("failed to create policy directory").WithCause(err)
		}
	}

	pol := policy.NewPolicy(b.now(), action)
	targetPath := filepath.Join(dir, policy.PolicyFilename)
	if err := writePolicyFileAtomic(targetPath, pol); err != nil {
		return nil, err
	}
	if hardened {
		if err := winsec.HardenFile(targetPath); err != nil {
			return nil, err
		}
		if err := winsec.SetHardenedPolicyRegistry(true); err != nil {
			return nil, err
		}
	}

	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:  "POLICY_INITIALIZED",
		Detail: fmt.Sprintf("hardened=%v default_action=%s path=%s", hardened, action, targetPath),
	})

	return &types.PolicyStatus{
		Tier:           tierFromBool(hardened),
		DefaultAction:  pol.DefaultAction,
		Path:           targetPath,
		Valid:          true,
		DenylistCount:  0,
		AllowlistCount: 0,
		UpdatedAtUTC:   pol.UpdatedAtUTC,
		GlobalLimits:   pol.GlobalLimits,
	}, nil
}

func (b *LocalBackend) PolicyMode(ctx context.Context, defaultAction string) (*types.PolicyStatus, error) {
	if err := b.requireConsole(); err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(defaultAction))
	if action != "deny" && action != "allow" {
		return nil, tgerr.Usage(fmt.Sprintf("invalid mode %q: expected 'deny' or 'allow'", defaultAction))
	}
	hardened := b.detectPolicyTier() == types.PolicyTierHardened
	if hardened && runtime.GOOS == "windows" && !b.isElevated() {
		if err := b.ElevateSelfFn([]string{"--state-dir", b.StateDir, "policy", "mode", action}); err != nil {
			return nil, err
		}
		return b.PolicyStatus(ctx)
	}
	lp, err := policy.Load(b.PolicyLoadOpts)
	if err != nil {
		return nil, err
	}
	if err := policy.SetDefaultAction(lp.Policy, action, b.now()); err != nil {
		return nil, err
	}
	if err := writePolicyFileAtomic(lp.Path, lp.Policy); err != nil {
		return nil, err
	}
	if lp.Tier == types.PolicyTierHardened {
		if err := winsec.HardenFile(lp.Path); err != nil {
			return nil, err
		}
	}
	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:  "POLICY_MODE_UPDATED",
		Detail: fmt.Sprintf("default_action=%s tier=%s", action, lp.Tier),
	})
	return b.PolicyStatus(ctx)
}

func (b *LocalBackend) PolicyAllow(ctx context.Context, opts PolicyAllowOptions) (*types.PolicyStatus, error) {
	if err := b.requireConsole(); err != nil {
		return nil, err
	}
	chatID, handle, title, err := b.resolvePolicyMutationTarget(ctx, opts.Chat, opts.ResolvedID, opts.ResolvedHandle, opts.ResolvedTitle)
	if err != nil {
		return nil, err
	}

	hardened := b.detectPolicyTier() == types.PolicyTierHardened
	if hardened && runtime.GOOS == "windows" && !b.isElevated() {
		args := []string{
			"--state-dir", b.StateDir,
			"policy", "allow", strconv.FormatInt(chatID, 10),
			"--resolved-id", strconv.FormatInt(chatID, 10),
			"--resolved-handle", handle,
			"--resolved-title", title,
		}
		if opts.MaxLen > 0 {
			args = append(args, "--max-len", strconv.Itoa(opts.MaxLen))
		}
		if opts.MaxPerHour > 0 {
			args = append(args, "--max-per-hour", strconv.Itoa(opts.MaxPerHour))
		}
		if opts.RepliesOnly {
			args = append(args, "--replies-only")
		}
		if opts.Confirm != "" {
			args = append(args, "--confirm", string(opts.Confirm))
		}
		if opts.Note != "" {
			args = append(args, "--note", opts.Note)
		}
		if err := b.ElevateSelfFn(args); err != nil {
			return nil, err
		}
		return b.PolicyStatus(ctx)
	}

	lp, err := policy.Load(b.PolicyLoadOpts)
	if err != nil {
		return nil, err
	}

	summary := fmt.Sprintf("ALLOW write access to chat_id=%d unverified_title_snapshot=%q handle_snapshot=%q (max_len=%d, max_per_hour=%d, replies_only=%v, confirm=%s)",
		chatID, title, handle, opts.MaxLen, opts.MaxPerHour, opts.RepliesOnly, opts.Confirm)
	if err := b.promptHumanConfirmation(summary); err != nil {
		return nil, err
	}

	if err := policy.AllowChat(lp.Policy, types.AllowEntry{
		ChatID:          chatID,
		HandleSnapshot:  handle,
		TitleSnapshot:   title,
		MaxMessageChars: opts.MaxLen,
		MaxSendsPerHour: opts.MaxPerHour,
		RepliesOnly:     opts.RepliesOnly,
		Confirm:         opts.Confirm,
		Note:            opts.Note,
	}, b.now()); err != nil {
		return nil, err
	}

	if err := savePolicyWithTier(lp); err != nil {
		return nil, err
	}
	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:  "POLICY_ALLOW_UPDATED",
		ChatID: chatID,
		Detail: opts.Note,
	})
	return b.PolicyStatus(ctx)
}

func (b *LocalBackend) PolicyDeny(ctx context.Context, opts PolicyDenyOptions) (*types.PolicyStatus, error) {
	if err := b.requireConsole(); err != nil {
		return nil, err
	}
	chatID, handle, title, err := b.resolvePolicyMutationTarget(ctx, opts.Chat, opts.ResolvedID, opts.ResolvedHandle, opts.ResolvedTitle)
	if err != nil {
		return nil, err
	}

	hardened := b.detectPolicyTier() == types.PolicyTierHardened
	if hardened && runtime.GOOS == "windows" && !b.isElevated() {
		args := []string{
			"--state-dir", b.StateDir,
			"policy", "deny", strconv.FormatInt(chatID, 10),
			"--resolved-id", strconv.FormatInt(chatID, 10),
			"--resolved-handle", handle,
			"--resolved-title", title,
		}
		if opts.Note != "" {
			args = append(args, "--note", opts.Note)
		}
		if err := b.ElevateSelfFn(args); err != nil {
			return nil, err
		}
		return b.PolicyStatus(ctx)
	}

	lp, err := policy.Load(b.PolicyLoadOpts)
	if err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("DENY (block permanently) chat_id=%d unverified_title_snapshot=%q handle_snapshot=%q", chatID, title, handle)
	if err := b.promptHumanConfirmation(summary); err != nil {
		return nil, err
	}

	if err := policy.DenyChat(lp.Policy, types.DenyEntry{
		ChatID:         chatID,
		HandleSnapshot: handle,
		TitleSnapshot:  title,
		Note:           opts.Note,
	}, b.now()); err != nil {
		return nil, err
	}
	if err := savePolicyWithTier(lp); err != nil {
		return nil, err
	}
	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:  "POLICY_DENY_UPDATED",
		ChatID: chatID,
		Detail: opts.Note,
	})
	return b.PolicyStatus(ctx)
}

func (b *LocalBackend) PolicyRemove(ctx context.Context, opts PolicyRemoveOptions) (*types.PolicyStatus, error) {
	if err := b.requireConsole(); err != nil {
		return nil, err
	}
	if !opts.FromAllow && !opts.FromDeny {
		return nil, tgerr.Usage("specify --from-allow or --from-deny")
	}
	chatID, handle, title, err := b.resolvePolicyMutationTarget(ctx, opts.Chat, opts.ResolvedID, opts.ResolvedHandle, opts.ResolvedTitle)
	if err != nil {
		return nil, err
	}

	hardened := b.detectPolicyTier() == types.PolicyTierHardened
	if hardened && runtime.GOOS == "windows" && !b.isElevated() {
		args := []string{
			"--state-dir", b.StateDir,
			"policy", "remove", strconv.FormatInt(chatID, 10),
			"--resolved-id", strconv.FormatInt(chatID, 10),
			"--resolved-handle", handle,
			"--resolved-title", title,
		}
		if opts.FromAllow {
			args = append(args, "--from-allow")
		}
		if opts.FromDeny {
			args = append(args, "--from-deny")
		}
		if err := b.ElevateSelfFn(args); err != nil {
			return nil, err
		}
		return b.PolicyStatus(ctx)
	}

	lp, err := policy.Load(b.PolicyLoadOpts)
	if err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("REMOVE chat_id=%d unverified_title_snapshot=%q from_allow=%v from_deny=%v", chatID, title, opts.FromAllow, opts.FromDeny)
	if err := b.promptHumanConfirmation(summary); err != nil {
		return nil, err
	}

	removedAny := false
	if opts.FromAllow {
		if rm, err := policy.RemoveFromAllowlist(lp.Policy, chatID, b.now()); err != nil {
			return nil, err
		} else if rm {
			removedAny = true
		}
	}
	if opts.FromDeny {
		if rm, err := policy.RemoveFromDenylist(lp.Policy, chatID, b.now()); err != nil {
			return nil, err
		} else if rm {
			removedAny = true
		}
	}
	if !removedAny {
		return nil, tgerr.NotFound(fmt.Sprintf("chat_id %d not found in selected policy list", chatID))
	}
	if err := savePolicyWithTier(lp); err != nil {
		return nil, err
	}
	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:  "POLICY_REMOVED",
		ChatID: chatID,
	})
	return b.PolicyStatus(ctx)
}

// WriteStatus reads active write sessions strictly in ReadOnly mode.
func (b *LocalBackend) WriteStatus(ctx context.Context) (*types.WriteStatusResult, error) {
	now := b.now()
	var sessions []types.WriteSession
	if err := b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		var err error
		sessions, err = store.ListActiveWriteSessions(tx, now)
		return err
	}); err != nil {
		return nil, err
	}
	active := make([]types.WriteEnableResult, 0, len(sessions))
	for _, s := range sessions {
		ttlRem := int(s.ExpiresAtUnix - now.Unix())
		if ttlRem < 0 {
			ttlRem = 0
		}
		active = append(active, types.WriteEnableResult{
			ChatID:       s.ChatID,
			WriteEnabled: true,
			ExpiresAtUTC: time.Unix(s.ExpiresAtUnix, 0).UTC().Format(time.RFC3339),
			TTLSec:       ttlRem,
		})
	}
	return &types.WriteStatusResult{
		WriteEnabled: len(active) > 0,
		ActiveChats:  active,
	}, nil
}

// WriteEnable checks write-policy.json FIRST (exit 5 if denied!) and opens a TTL-bounded session.
func (b *LocalBackend) WriteEnable(ctx context.Context, chat, reason string, ttl time.Duration) (*types.WriteEnableResult, error) {
	if strings.TrimSpace(chat) == "" {
		return nil, tgerr.Usage("--chat is required")
	}
	if strings.TrimSpace(reason) == "" {
		return nil, tgerr.Usage("--reason is required")
	}
	if ttl == 0 {
		ttl = store.DefaultWriteSessionTTL
	}
	if ttl < store.MinWriteSessionTTL || ttl > store.MaxWriteSessionTTL {
		return nil, tgerr.Usage(fmt.Sprintf("--ttl must be between %s and %s", store.MinWriteSessionTTL, store.MaxWriteSessionTTL))
	}

	lp, err := policy.Load(b.PolicyLoadOpts)
	if err != nil {
		return nil, err
	}
	chatID, handle, title, err := b.resolveChatMetadata(ctx, chat)
	if err != nil {
		return nil, err
	}

	now := b.now()
	var chatSends, globalSends int
	_ = b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		chatSends, globalSends, _ = store.CountSendsLastHour(tx, chatID, now)
		return nil
	})
	if _, err := policy.Evaluate(lp, policy.CheckInput{
		ChatID:            chatID,
		Handle:            handle,
		Title:             title,
		ChatSendsLast1h:   chatSends,
		GlobalSendsLast1h: globalSends,
	}); err != nil {
		return nil, err
	}

	var sess *types.WriteSession
	if err := b.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
		var err error
		sess, err = store.SetWriteSession(tx, chatID, reason, ttl, now)
		return err
	}); err != nil {
		return nil, err
	}

	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:  "WRITE_ENABLED",
		ChatID: chatID,
		Reason: reason,
	}, b.Secrets.ForbiddenSecrets(ctx)...)

	return &types.WriteEnableResult{
		ChatID:       chatID,
		WriteEnabled: true,
		ExpiresAtUTC: time.Unix(sess.ExpiresAtUnix, 0).UTC().Format(time.RFC3339),
		TTLSec:       int(ttl.Seconds()),
	}, nil
}

func (b *LocalBackend) WriteDisable(ctx context.Context, chat string, all bool) error {
	if !all && strings.TrimSpace(chat) == "" {
		all = true
	}
	if all {
		if err := b.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
			return store.DeleteAllWriteSessions(tx)
		}); err != nil {
			return err
		}
		_ = b.Store.AppendAudit(ctx, types.AuditEvent{Event: "WRITE_DISABLED_ALL"})
		return nil
	}

	chatID, _, _, err := b.resolveChatMetadata(ctx, chat)
	if err != nil {
		return err
	}
	if err := b.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
		return store.DeleteWriteSession(tx, chatID)
	}); err != nil {
		return err
	}
	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:  "WRITE_DISABLED",
		ChatID: chatID,
	})
	return nil
}

// DraftCreate validates policy first (exit 5), reads UTF-8 text file, checks DLP & active write session (exit 6),
// computes SHA-256 & 64-bit random_id, and persists STAGED draft in state.bolt.
func (b *LocalBackend) DraftCreate(ctx context.Context, opts DraftCreateOptions) (*types.DraftView, error) {
	if strings.TrimSpace(opts.Chat) == "" {
		return nil, tgerr.Usage("--chat is required")
	}
	if strings.TrimSpace(opts.TextFile) == "" {
		return nil, tgerr.Usage("--text-file is required")
	}
	if strings.TrimSpace(opts.Reason) == "" {
		return nil, tgerr.Usage("--reason is required")
	}

	rawBytes, err := os.ReadFile(opts.TextFile)
	if err != nil {
		return nil, tgerr.Usage(fmt.Sprintf("failed to read --text-file %q: %v", opts.TextFile, err)).WithCause(err)
	}
	cleanText, err := types.NormalizeDraftText(rawBytes)
	if err != nil {
		return nil, err
	}
	utf16Len := types.UTF16Len(cleanText)

	// Precedence: verify policy & rules FIRST (exit 5)!
	lp, err := policy.Load(b.PolicyLoadOpts)
	if err != nil {
		return nil, err
	}
	chatID, handle, title, err := b.resolveChatMetadata(ctx, opts.Chat)
	if err != nil {
		return nil, err
	}

	now := b.now()
	var (
		chatSends   int
		globalSends int
		writeSess   *types.WriteSession
	)
	if err := b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		chatSends, globalSends, _ = store.CountSendsLastHour(tx, chatID, now)
		writeSess, _, _ = store.GetActiveWriteSession(tx, chatID, now)
		return nil
	}); err != nil {
		return nil, err
	}

	polRes, err := policy.Evaluate(lp, policy.CheckInput{
		ChatID:               chatID,
		Handle:               handle,
		Title:                title,
		ChatSendsLast1h:      chatSends,
		GlobalSendsLast1h:    globalSends,
		UTF16Len:             utf16Len,
		ReplyToMsgID:         opts.ReplyToMsgID,
		CheckSendConstraints: true,
	})
	if err != nil {
		return nil, err
	}

	// Outbound secret DLP check (INV-SECRET-01 -> exit 6).
	forbidden := b.Secrets.ForbiddenSecrets(ctx)
	if err := policy.CheckDraftDLP(cleanText, forbidden); err != nil {
		return nil, err
	}

	// Active write session check (exit 6); cap draft TTL strictly to remaining write-session lifetime
	// so a draft can NEVER outlive its authorizing write session.
	if writeSess == nil {
		return nil, tgerr.WriteGate(fmt.Sprintf(
			"write mode is not enabled for chat %d (run 'tg write enable --chat %d --reason ...' first)",
			chatID, chatID,
		))
	}
	draftTTL := time.Unix(writeSess.ExpiresAtUnix, 0).Sub(now)
	if draftTTL <= 0 {
		return nil, tgerr.WriteGate(fmt.Sprintf("write session for chat %d has expired", chatID))
	}

	var rec *types.DraftRecord
	if err := b.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
		var err error
		rec, err = store.CreateDraft(tx, store.CreateDraftInput{
			ChatID:          chatID,
			ChatHandle:      handle,
			ChatTitle:       title,
			Reason:          opts.Reason,
			RawText:         rawBytes,
			ReplyToMsgID:    opts.ReplyToMsgID,
			TopicID:         opts.TopicID,
			NoWebpage:       !opts.LinkPreview,
			ConfirmRequired: polRes.Confirm,
			TTL:             draftTTL,
		}, now)
		return err
	}); err != nil {
		return nil, err
	}

	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:       "DRAFT_CREATED",
		ChatID:      chatID,
		DraftID:     rec.DraftID,
		DraftSHA256: rec.DraftSHA256,
		UTF16Len:    rec.UTF16Len,
		Reason:      rec.Reason,
	}, forbidden...)

	view := rec.ToView()
	return &view, nil
}

// DraftShow reads a draft strictly in ReadOnly mode (safe in Codex sandbox_mode="read-only"!).
func (b *LocalBackend) DraftShow(ctx context.Context, draftID string) (*types.DraftView, error) {
	var view types.DraftView
	if err := b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		rec, err := store.GetDraft(tx, draftID, b.now())
		if err != nil {
			return err
		}
		view = rec.ToView()
		return nil
	}); err != nil {
		return nil, err
	}
	return &view, nil
}

// DraftList lists stored drafts strictly in ReadOnly mode.
func (b *LocalBackend) DraftList(ctx context.Context) ([]types.DraftView, error) {
	now := b.now()
	var list []types.DraftView
	if err := b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		if tx == nil {
			return nil
		}
		bk := tx.Bucket(store.BucketDrafts)
		if bk == nil {
			return nil
		}
		return bk.ForEach(func(_, v []byte) error {
			var rec types.DraftRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			if (rec.Status == types.DraftStatusStaged || rec.Status == types.DraftStatusInFlight || rec.Status == types.DraftStatusFailedUnknown) &&
				now.Unix() >= rec.ExpiresAtUnix {
				rec.Status = types.DraftStatusExpired
			}
			list = append(list, rec.ToView())
			return nil
		})
	}); err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].DraftID < list[j].DraftID })
	return list, nil
}

func (b *LocalBackend) DraftDiscard(ctx context.Context, draftID string) (*types.DraftView, error) {
	var rec *types.DraftRecord
	if err := b.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
		var err error
		rec, err = store.DiscardDraft(tx, draftID, b.now())
		return err
	}); err != nil {
		return nil, err
	}
	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:   "DRAFT_DISCARDED",
		ChatID:  rec.ChatID,
		DraftID: rec.DraftID,
	})
	view := rec.ToView()
	return &view, nil
}

// ConfirmDraft implements `tg confirm <draft_id>` for chats requiring confirm="human".
// Enforces interactive console (exit 9), UAC elevation in hardened mode, and writes single-use confirms/<draft_id>.json.
func (b *LocalBackend) ConfirmDraft(ctx context.Context, draftID string) (*types.ConfirmToken, error) {
	if err := b.requireConsole(); err != nil {
		return nil, err
	}
	if !types.ValidateDraftID(draftID) {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}

	var rec *types.DraftRecord
	if err := b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		var err error
		rec, err = store.GetDraft(tx, draftID, b.now())
		return err
	}); err != nil {
		return nil, err
	}
	if rec.Status != types.DraftStatusStaged {
		return nil, tgerr.WriteGate(fmt.Sprintf("draft %s is in status %s (expected STAGED)", draftID, rec.Status))
	}

	lp, err := policy.Load(b.PolicyLoadOpts)
	if err != nil {
		return nil, err
	}
	hardened := lp.Tier == types.PolicyTierHardened
	// Opus audit #8: CONIN$ opens inside an agent's ConPTY terminal, so confirm="human" MUST
	// run under hardened policy tier where UAC Secure Desktop + High-IL UIPI separate console
	// is the real human boundary (preventing ConPTY self-confirmation in dev_unprotected tier).
	if !hardened {
		return nil, tgerr.TTYRequired(
			"confirm=\"human\" requires hardened policy tier (UAC High-IL console); run 'tg policy init --hardened' first",
		)
	}
	if runtime.GOOS == "windows" && !b.isElevated() {
		if err := b.ElevateSelfFn([]string{"--state-dir", b.StateDir, "confirm", draftID}); err != nil {
			return nil, err
		}
		// Return token metadata after elevated child wrote it.
		return &types.ConfirmToken{
			SchemaVersion:  types.SchemaVersion,
			DraftID:        rec.DraftID,
			ChatID:         rec.ChatID,
			DraftSHA256:    rec.DraftSHA256,
			ExpiresAtUTC:   rec.ExpiresAtUTC,
			ConfirmedAtUTC: b.now().UTC().Format(time.RFC3339),
		}, nil
	}

	summary := fmt.Sprintf("CONFIRM SEND draft=%s chat_id=%d unverified_title_snapshot=%q\nText (%d UTF-16 units):\n%s",
		rec.DraftID, rec.ChatID, rec.ChatTitle, rec.UTF16Len, rec.Text)
	if err := b.promptHumanConfirmation(summary); err != nil {
		return nil, err
	}

	confirmsDir := filepath.Join(lp.Dir, policy.ConfirmsDirName)
	if hardened {
		hardenDir := b.HardenDirFn
		if hardenDir == nil {
			hardenDir = winsec.TakeOwnershipAndHardenDir
		}
		if err := hardenDir(confirmsDir); err != nil {
			return nil, err
		}
	}
	tok := types.ConfirmToken{
		SchemaVersion:  types.SchemaVersion,
		DraftID:        rec.DraftID,
		ChatID:         rec.ChatID,
		DraftSHA256:    rec.DraftSHA256,
		ExpiresAtUTC:   rec.ExpiresAtUTC,
		ConfirmedAtUTC: b.now().UTC().Format(time.RFC3339),
	}
	tokPath, err := policy.WriteConfirmToken(confirmsDir, tok)
	if err != nil {
		return nil, err
	}
	if hardened {
		hardenFile := b.HardenFileFn
		if hardenFile == nil {
			hardenFile = winsec.HardenFile
		}
		if err := hardenFile(tokPath); err != nil {
			return nil, err
		}
	}
	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:       "HUMAN_CONFIRMED",
		ChatID:      rec.ChatID,
		DraftID:     rec.DraftID,
		DraftSHA256: rec.DraftSHA256,
	})
	return &tok, nil
}

// Send enforces the EXACT frozen ICD §4.2 Precedence Order & INV-WRITE-01:
//  1. Gate flags (--draft, --verdict-file) & draft status/TTL -> ExitWriteGate (6)
//  2. write-policy.json integrity + chat rules (SkipRateLimits on --resume) -> ExitPolicyDenied (5)
//  3. Active write session (skipped on --resume), ReviewerVerdict, DLP, confirm="human" -> ExitWriteGate (6)
//  4. Atomic auto-relock + STAGED->IN_FLIGHT BEFORE RPC (skipped on --dry-run)
//  5. Single MTProto messages.sendMessage via AllowlistInvoker(ModeSend)
//  6. Commit SENT (or FAILED_UNKNOWN on network ambiguity) + append audit.jsonl
func (b *LocalBackend) Send(ctx context.Context, opts SendOptions) (*types.SendResult, error) {
	// Precedence 3 (ICD §4.2): missing --draft or --verdict-file MUST return exit code 6 (E_WRITE_GATE)!
	if strings.TrimSpace(opts.DraftID) == "" || strings.TrimSpace(opts.VerdictFile) == "" {
		return nil, tgerr.WriteGate("tg send requires --draft <draft_id> and --verdict-file <verdict.json> (read-only by default)")
	}
	if !types.ValidateDraftID(opts.DraftID) {
		return nil, tgerr.WriteGate(fmt.Sprintf("invalid draft_id %q", opts.DraftID))
	}

	now := b.now()
	var (
		draft       *types.DraftRecord
		chatSends   int
		globalSends int
		writeActive bool
	)
	if err := b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		var err error
		draft, err = store.GetDraft(tx, opts.DraftID, now)
		if err != nil {
			if tgerr.ExitCodeOf(err) == tgerr.ExitNotFound {
				return tgerr.WriteGate(fmt.Sprintf("staged draft %s not found", opts.DraftID))
			}
			return err
		}
		chatSends, globalSends, _ = store.CountSendsLastHour(tx, draft.ChatID, now)
		_, writeActive, _ = store.GetActiveWriteSession(tx, draft.ChatID, now)
		return nil
	}); err != nil {
		return nil, err
	}

	if draft.Status == types.DraftStatusExpired || now.Unix() >= draft.ExpiresAtUnix {
		return nil, tgerr.WriteGate(fmt.Sprintf("draft %s has expired", draft.DraftID))
	}
	if !opts.Resume && draft.Status != types.DraftStatusStaged {
		return nil, tgerr.WriteGate(fmt.Sprintf("draft %s is in status %s (expected STAGED)", draft.DraftID, draft.Status))
	}
	if opts.Resume && draft.Status != types.DraftStatusInFlight && draft.Status != types.DraftStatusFailedUnknown {
		return nil, tgerr.WriteGate(fmt.Sprintf("draft %s cannot be resumed from status %s", draft.DraftID, draft.Status))
	}

	// Precedence 4 (ICD §4.2): Re-verify write-policy.json integrity & chat rules -> ExitPolicyDenied (5).
	lp, err := policy.Load(b.PolicyLoadOpts)
	if err != nil {
		return nil, err
	}
	polRes, err := policy.Evaluate(lp, policy.CheckInput{
		ChatID:               draft.ChatID,
		Handle:               draft.ChatHandle,
		Title:                draft.ChatTitle,
		ChatSendsLast1h:      chatSends,
		GlobalSendsLast1h:    globalSends,
		UTF16Len:             draft.UTF16Len,
		ReplyToMsgID:         draft.ReplyToMsgID,
		CheckSendConstraints: true,
		SkipRateLimits:       opts.Resume,
	})
	if err != nil {
		return nil, err
	}

	// Precedence 5 (ICD §4.2): Write session (non-resume), ReviewerVerdict, DLP, confirm="human" -> ExitWriteGate (6).
	if !opts.Resume && !writeActive {
		return nil, tgerr.WriteGate(fmt.Sprintf("no active write session for chat %d (run 'tg write enable --chat %d --reason ...')", draft.ChatID, draft.ChatID))
	}

	verdictRaw, err := os.ReadFile(opts.VerdictFile)
	if err != nil {
		return nil, tgerr.WriteGate(fmt.Sprintf("cannot read --verdict-file %q", opts.VerdictFile)).WithCause(err)
	}
	verdict, err := types.ParseAndValidateVerdict(verdictRaw)
	if err != nil {
		return nil, err
	}
	if verdict.Verdict != "APPROVE" {
		return nil, tgerr.WriteGate(fmt.Sprintf("reviewer rejected draft %s: %s", draft.DraftID, verdict.Rationale))
	}
	if verdict.DraftID != draft.DraftID {
		return nil, tgerr.WriteGate(fmt.Sprintf("verdict draft_id %q does not match %q", verdict.DraftID, draft.DraftID))
	}
	if verdict.DraftSHA256 != draft.DraftSHA256 {
		return nil, tgerr.WriteGate("verdict draft_sha256 does not match staged draft text")
	}

	forbidden := b.Secrets.ForbiddenSecrets(ctx)
	if err := policy.CheckDraftDLP(draft.Text, forbidden); err != nil {
		return nil, err
	}

	if opts.DryRun {
		if polRes.Confirm == types.ConfirmHuman {
			tokPath, err := policy.ConfirmTokenPath(filepath.Join(lp.Dir, policy.ConfirmsDirName), draft.DraftID)
			if err != nil {
				return nil, err
			}
			if _, statErr := os.Stat(tokPath); os.IsNotExist(statErr) {
				return nil, tgerr.WriteGate(fmt.Sprintf("human confirmation missing for draft %s (run 'tg confirm %s')", draft.DraftID, draft.DraftID))
			}
		}
		return &types.SendResult{
			DraftID:            draft.DraftID,
			ChatID:             draft.ChatID,
			SentMsgID:          nil,
			DateISO:            now.UTC().Format(time.RFC3339),
			WriteModeRelocked:  false,
			DeduplicatedResume: false,
		}, nil
	}

	// Opus audit #6: Check persistent FloodWait circuit breaker BEFORE consuming the confirm token
	// or burning write_sessions / rate_limits via BeginSend so an unsent draft is never marked FAILED_UNKNOWN!
	if err := tgclient.CheckCircuitBreaker(ctx, b.Store, "send", now); err != nil {
		return nil, err
	}

	// Single-use human confirmation token verification when policy requires confirm="human" (v1 guardrail & v2 boundary).
	if polRes.Confirm == types.ConfirmHuman && !opts.Resume {
		_, err := policy.VerifyAndConsumeConfirmToken(policy.ConfirmVerifyOptions{
			ConfirmsDir:      filepath.Join(lp.Dir, policy.ConfirmsDirName),
			Hardened:         lp.Tier == types.PolicyTierHardened,
			VerifyHardenedFn: b.PolicyLoadOpts.VerifyHardenedFn,
			RemoveFn:         b.RemoveConfirmFn,
		}, draft, now)
		if err != nil {
			return nil, err
		}
	}

	// Atomic Pre-RPC Commit: auto-relock write_sessions[chat_id] + STAGED->IN_FLIGHT + charge rate limit (unless --resume).
	var committedDraft *types.DraftRecord
	if err := b.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
		var err error
		committedDraft, err = store.BeginSend(tx, draft.DraftID, opts.Resume, now)
		return err
	}); err != nil {
		return nil, err
	}

	// Execute MTProto messages.sendMessage through AllowlistInvoker(ModeSend) with single-use ticket.
	var sendRes *types.SendResult
	sendErr := b.EngineRunner(ctx, "send", func(rctx context.Context, eng *tgclient.Engine) error {
		var err error
		sendRes, err = eng.SendDraft(rctx, committedDraft)
		return err
	})
	if sendErr != nil {
		_ = b.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
			_, err := store.MarkDraftFailedUnknown(tx, committedDraft.DraftID)
			return err
		})
		_ = b.Store.AppendAudit(ctx, types.AuditEvent{
			Event:             "SEND_FAILED_UNKNOWN",
			ChatID:            committedDraft.ChatID,
			DraftID:           committedDraft.DraftID,
			DraftSHA256:       committedDraft.DraftSHA256,
			UTF16Len:          committedDraft.UTF16Len,
			ReviewerModel:     verdict.ReviewerModel,
			ReviewerRationale: verdict.Rationale,
			Detail:            sendErr.Error(),
		}, forbidden...)
		return nil, sendErr
	}

	// Commit SENT status in state.bolt and write audit.jsonl entry.
	_ = b.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
		_, err := store.MarkDraftSent(tx, committedDraft.DraftID, sendRes.SentMsgID)
		return err
	})
	_ = b.Store.AppendAudit(ctx, types.AuditEvent{
		Event:             "SEND_COMMITTED",
		ChatID:            committedDraft.ChatID,
		DraftID:           committedDraft.DraftID,
		DraftSHA256:       committedDraft.DraftSHA256,
		SentMsgID:         sendRes.SentMsgID,
		UTF16Len:          committedDraft.UTF16Len,
		ReviewerModel:     verdict.ReviewerModel,
		ReviewerRationale: verdict.Rationale,
	}, forbidden...)

	return sendRes, nil
}

func (b *LocalBackend) AuditTail(ctx context.Context, limit int) ([]types.AuditEvent, error) {
	return b.Store.TailAudit(ctx, limit)
}

// resolveChatMetadata resolves <chat> to (marked_id, handle, title), avoiding network I/O when local cache suffices.
func (b *LocalBackend) resolveChatMetadata(ctx context.Context, rawChat string) (chatID int64, handle, title string, err error) {
	target, err := types.ParseChatTarget(rawChat)
	if err != nil {
		return 0, "", "", err
	}

	switch target.Kind {
	case types.TargetMarkedID:
		chatID = target.MarkedID
		_ = b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
			if rec, ok, _ := store.GetPeer(tx, chatID); ok && rec != nil {
				if rec.Username != "" {
					handle = "@" + rec.Username
				}
				title = rec.Title
			}
			return nil
		})
		return chatID, handle, title, nil

	case types.TargetSelf:
		_ = b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
			if raw, ok := store.GetMeta(tx, "self_user_id"); ok {
				if id, pErr := strconv.ParseInt(raw, 10, 64); pErr == nil && id > 0 {
					chatID = id
					handle = "me"
					title = "Saved Messages"
				}
			}
			return nil
		})
		if chatID > 0 {
			return chatID, handle, title, nil
		}

	case types.TargetUsername:
		_ = b.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
			id, fresh, found, _ := store.LookupUsername(tx, target.Username, b.Config.UsernameTTL(), b.now())
			if found && fresh {
				if rec, ok, _ := store.GetPeer(tx, id); ok && rec != nil {
					chatID = id
					handle = "@" + target.Username
					title = rec.Title
				}
			}
			return nil
		})
		if chatID != 0 {
			return chatID, handle, title, nil
		}
	}

	// Fallback to live Engine resolution.
	var rp *tgclient.ResolvedPeer
	err = b.EngineRunner(ctx, "read", func(rctx context.Context, eng *tgclient.Engine) error {
		var err error
		rp, err = eng.ResolveTarget(rctx, rawChat)
		return err
	})
	if err != nil {
		return 0, "", "", err
	}
	return rp.MarkedID, rp.Handle, rp.Title, nil
}

func (b *LocalBackend) resolvePolicyMutationTarget(ctx context.Context, rawChat string, resolvedID int64, resolvedHandle, resolvedTitle string) (int64, string, string, error) {
	if resolvedID != 0 {
		if _, _, err := types.DecodePeerID(resolvedID); err != nil {
			return 0, "", "", err
		}
		// Opus audit #2: in an elevated child, verify hidden --resolved-id matches positional numeric <chat>.
		if t, err := types.ParseChatTarget(rawChat); err == nil && t.Kind == types.TargetMarkedID && t.MarkedID != resolvedID {
			return 0, "", "", tgerr.PolicyDenied(fmt.Sprintf(
				"elevated --resolved-id (%d) does not match positional chat ID (%d)", resolvedID, t.MarkedID,
			))
		}
		return resolvedID, resolvedHandle, resolvedTitle, nil
	}
	return b.resolveChatMetadata(ctx, rawChat)
}

func (b *LocalBackend) promptHumanConfirmation(summary string) error {
	var buf [3]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return tgerr.Internal("failed to generate confirmation code", err)
	}
	code := strings.ToUpper(hex.EncodeToString(buf[:])) // 6 hex chars
	if b.PromptConfirmCodeFn != nil {
		return b.PromptConfirmCodeFn(summary, code)
	}
	return defaultConsoleConfirmPrompt(summary, code)
}

func defaultConsoleConfirmPrompt(summary, expectedCode string) error {
	// Write confirmation challenge directly to CONOUT$ / /dev/tty rather than os.Stderr
	// so redirected stderr pipes cannot capture interactive challenge codes (Opus audit #8).
	promptText := fmt.Sprintf("\r\n=== HUMAN CONFIRMATION REQUIRED ===\r\n%s\r\nType confirmation code [%s] to proceed: ", summary, expectedCode)
	if err := winsec.WriteConsoleDirect(promptText); err != nil {
		return err
	}
	entered, err := winsec.ReadHiddenConsoleLine("")
	if err != nil {
		return err
	}
	_ = winsec.WriteConsoleDirect("\r\n")
	if !strings.EqualFold(strings.TrimSpace(entered), expectedCode) {
		return tgerr.PolicyDenied("confirmation code mismatch; operation cancelled")
	}
	return nil
}

func writePolicyFileAtomic(path string, pol *types.Policy) error {
	if err := policy.ValidatePolicy(pol); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(pol, "", "  ")
	if err != nil {
		return tgerr.Internal("failed to marshal write-policy.json", err)
	}
	raw = append(raw, '\n')

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".policy-*.tmp")
	if err != nil {
		return tgerr.PolicyDenied("failed to create temporary policy file").WithCause(err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return tgerr.PolicyDenied("failed to write temporary policy file").WithCause(err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return tgerr.PolicyDenied("failed to sync temporary policy file").WithCause(err)
	}
	if err := tmp.Close(); err != nil {
		return tgerr.PolicyDenied("failed to close temporary policy file").WithCause(err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		// On Windows os.Rename may fail if destination exists and is read-only; remove+rename fallback after backup.
		_ = os.Remove(path)
		if err2 := os.Rename(tmpName, path); err2 != nil {
			return tgerr.PolicyDenied("failed to atomically replace write-policy.json").WithCause(err2)
		}
	}
	cleanup = false
	return nil
}

func savePolicyWithTier(lp *policy.LoadedPolicy) error {
	if err := writePolicyFileAtomic(lp.Path, lp.Policy); err != nil {
		return err
	}
	if lp.Tier == types.PolicyTierHardened {
		return winsec.HardenFile(lp.Path)
	}
	return nil
}

func cleanUnexpectedPolicyFiles(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if strings.EqualFold(name, policy.PolicyFilename) || strings.EqualFold(name, policy.ConfirmsDirName) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(dir, name))
	}
}

func tierFromBool(hardened bool) types.PolicyTier {
	if hardened {
		return types.PolicyTierHardened
	}
	return types.PolicyTierDevUnprotected
}
