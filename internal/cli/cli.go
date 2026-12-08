package cli

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"tg-agent-cli/internal/backend"
	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/format"
	"tg-agent-cli/internal/hook"
	"tg-agent-cli/internal/store"
	"tg-agent-cli/internal/tgclient"
	"tg-agent-cli/internal/timeparse"
	"tg-agent-cli/internal/types"
)

const Version = "0.2.0"

// Options configures CLI execution for production and tests.
type Options struct {
	BackendFactory func(timeout time.Duration) (backend.Backend, error)
	Stdin          io.Reader
	Stdout         io.Writer
	Stderr         io.Writer
	Clock          func() time.Time
}

type globalFlags struct {
	JSON     bool
	NDJSON   bool
	TZ       string
	Timeout  time.Duration
	StateDir string
}

// Execute parses args, runs the selected command, renders output/errors per ICD §1 & §4,
// and returns the deterministic exit code 0..9.
func Execute(args []string, opts Options) int {
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.BackendFactory == nil {
		opts.BackendFactory = defaultBackendFactory
	}

	root, gf := NewRootCmd(opts)
	root.SetArgs(normalizeNegativePeerArgs(root, args))
	root.SetIn(opts.Stdin)
	root.SetOut(opts.Stdout)
	root.SetErr(opts.Stderr)

	err := root.Execute()
	if err == nil {
		return tgerr.ExitOK
	}

	// Detect --json even if flag parsing failed midway (e.g. unknown flag alongside --json).
	wantJSON := gf.JSON
	if !wantJSON {
		for _, a := range args {
			if a == "--json" {
				wantJSON = true
				break
			}
		}
	}

	// Normalize pure Cobra syntax/flag/arg errors into ExitUsage (2).
	var appErr *tgerr.AppError
	if !stderrors.As(err, &appErr) {
		appErr = tgerr.Usage(err.Error()).WithCause(err)
	}

	if wantJSON {
		_ = format.WriteErrorJSON(opts.Stdout, appErr)
	} else {
		_, _ = fmt.Fprintln(opts.Stderr, appErr.Error())
		if appErr.Hint != "" {
			_, _ = fmt.Fprintf(opts.Stderr, "hint: %s\n", appErr.Hint)
		}
	}
	return appErr.ExitCode
}

func defaultBackendFactory(timeout time.Duration) (backend.Backend, error) {
	stateDir := strings.TrimSpace(os.Getenv("TG_AGENT_STATE_DIR"))
	return backend.NewLocalBackend(stateDir, timeout)
}

// NewRootCmd constructs the complete frozen ICD v1 Cobra command tree.
func NewRootCmd(opts Options) (*cobra.Command, *globalFlags) {
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.BackendFactory == nil {
		opts.BackendFactory = defaultBackendFactory
	}

	gf := &globalFlags{
		TZ:      "local",
		Timeout: 30 * time.Second,
	}

	root := &cobra.Command{
		Use:           "tg",
		Short:         "Minimalist, zero-media-bloat Telegram user-account CLI (MTProto 2.0)",
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if gf.JSON && gf.NDJSON {
				return tgerr.Usage("--json and --ndjson are mutually exclusive")
			}
			if gf.Timeout <= 0 {
				return tgerr.Usage("--timeout must be positive")
			}
			return nil
		},
	}

	root.PersistentFlags().BoolVar(&gf.JSON, "json", false, "Emit structured JSON envelope to stdout")
	root.PersistentFlags().BoolVar(&gf.NDJSON, "ndjson", false, "Emit newline-delimited JSON records (folders, chats, topics, msgs, audit tail)")
	root.PersistentFlags().StringVar(&gf.TZ, "tz", "local", "Timezone for naive timestamps and output (IANA, ±HH:MM, local, UTC)")
	root.PersistentFlags().DurationVar(&gf.Timeout, "timeout", 30*time.Second, "Operation deadline (default 30s; 5m for media download)")
	root.PersistentFlags().StringVar(&gf.StateDir, "state-dir", "", "Internal override for state directory across over-the-shoulder UAC elevation")
	_ = root.PersistentFlags().MarkHidden("state-dir")

	// Wrap default backend factory so hidden --state-dir works cleanly in elevated UAC children.
	origFactory := opts.BackendFactory
	opts.BackendFactory = func(timeout time.Duration) (backend.Backend, error) {
		if strings.TrimSpace(gf.StateDir) != "" {
			return backend.NewLocalBackend(strings.TrimSpace(gf.StateDir), timeout)
		}
		return origFactory(timeout)
	}

	// FlagErrorFunc ensures unknown flags map deterministically to ExitUsage (exit code 2).
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return tgerr.Usage(err.Error()).WithCause(err)
	})

	getCtx := func(cmd *cobra.Command, defaultTimeout time.Duration) (context.Context, context.CancelFunc, time.Duration) {
		dur := gf.Timeout
		if !cmd.Flags().Changed("timeout") && !root.PersistentFlags().Changed("timeout") && defaultTimeout > 0 {
			dur = defaultTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), dur)
		return ctx, cancel, dur
	}

	root.AddCommand(
		newVersionCmd(opts, gf),
		newAuthCmd(opts, gf, getCtx),
		newFoldersCmd(opts, gf, getCtx),
		newChatsCmd(opts, gf, getCtx),
		newTopicsCmd(opts, gf, getCtx),
		newInfoCmd(opts, gf, getCtx),
		newMsgsCmd(opts, gf, getCtx),
		newMediaCmd(opts, gf, getCtx),
		newWriteCmd(opts, gf, getCtx),
		newDraftCmd(opts, gf, getCtx),
		newConfirmCmd(opts, gf, getCtx),
		newSendCmd(opts, gf, getCtx),
		newPolicyCmd(opts, gf, getCtx),
		newAuditCmd(opts, gf, getCtx),
		newHookCmd(opts),
	)

	return root, gf
}

type ctxFactory func(cmd *cobra.Command, defaultTimeout time.Duration) (context.Context, context.CancelFunc, time.Duration)

func newVersionCmd(opts Options, gf *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print tg-agent-cli version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, map[string]string{
					"version": Version,
					"goos":    runtime.GOOS,
					"goarch":  runtime.GOARCH,
				})
			}
			_, err := fmt.Fprintf(opts.Stdout, "tg-agent-cli %s (%s/%s)\n", Version, runtime.GOOS, runtime.GOARCH)
			return err
		},
	}
}

func newAuthCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	authCmd := &cobra.Command{
		Use:   "auth",
		Short: "Manage Telegram user-account MTProto authentication",
	}

	var (
		useQR         bool
		phone         string
		apiID         int
		apiHashStdin  bool
		saveCredsOnly bool
	)
	loginCmd := &cobra.Command{
		Use:   "login",
		Short: "Authenticate interactively via QR code or phone + 2FA SRP (human console required)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if useQR && phone != "" {
				return tgerr.Usage("--qr and --phone are mutually exclusive")
			}
			if !useQR && phone == "" {
				useQR = true
			}
			ctx, cancel, dur := getCtx(cmd, 3*time.Minute)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			res, err := be.AuthLogin(ctx, tgclient.AuthLoginOptions{
				UseQR:         useQR,
				Phone:         phone,
				APIID:         apiID,
				APIHashStdin:  apiHashStdin,
				SaveCredsOnly: saveCredsOnly,
				Stdin:         opts.Stdin,
				Stderr:        opts.Stderr,
			})
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, res)
			}
			if saveCredsOnly {
				_, err = fmt.Fprintf(opts.Stdout, "credentials_saved=true authenticated=%v\n", res.Authenticated)
				return err
			}
			_, err = fmt.Fprintf(opts.Stdout, "authenticated=true user_id=%d username=%s policy_tier=%s\n", res.UserID, res.Username, res.PolicyTier)
			return err
		},
	}
	loginCmd.Flags().BoolVar(&useQR, "qr", false, "Authenticate via QR code (default)")
	loginCmd.Flags().StringVar(&phone, "phone", "", "Authenticate via phone number in E.164 format")
	loginCmd.Flags().IntVar(&apiID, "api-id", 0, "Telegram Core api_id from my.telegram.org")
	loginCmd.Flags().BoolVar(&apiHashStdin, "api-hash-stdin", false, "Read Telegram Core api_hash from stdin (interactive CONIN$ still required)")
	loginCmd.Flags().BoolVar(&saveCredsOnly, "save-creds-only", false, "Encrypt and save api_id/api_hash into OS secret store without starting interactive login")

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Check current Telegram session authentication status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			res, err := be.AuthStatus(ctx)
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, res)
			}
			_, err = fmt.Fprintf(opts.Stdout, "authenticated=%v user_id=%d username=%s policy_tier=%s\n", res.Authenticated, res.UserID, res.Username, res.PolicyTier)
			return err
		},
	}

	logoutCmd := &cobra.Command{
		Use:   "logout",
		Short: "Log out and delete local encrypted session (human console required)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			if err := be.AuthLogout(ctx); err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, map[string]any{"logged_out": true})
			}
			_, err = fmt.Fprintln(opts.Stdout, "logged_out=true")
			return err
		},
	}

	authCmd.AddCommand(loginCmd, statusCmd, logoutCmd)
	return authCmd
}

func newFoldersCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	var (
		counts  bool
		refresh bool
	)
	cmd := &cobra.Command{
		Use:   "folders",
		Short: "List Telegram folders (1 fast RPC by default; --counts opt-in)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			folders, err := be.Folders(ctx, counts, refresh)
			if err != nil {
				return err
			}
			if gf.NDJSON {
				return format.WriteNDJSON(opts.Stdout, folders)
			}
			if gf.JSON {
				cnt := len(folders)
				return format.WriteSuccessJSON(opts.Stdout, &types.ResponseMeta{
					UntrustedExternalContent: true,
					Scope:                    "folders",
					Count:                    &cnt,
				}, folders)
			}
			return format.FormatFoldersCompact(opts.Stdout, folders)
		},
	}
	cmd.Flags().BoolVar(&counts, "counts", false, "Compute peer and unread counts per folder")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Bypass dialogs cache TTL and fetch fresh dialogs")
	return cmd
}

func newChatsCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	var (
		folder     string
		typeFilter string
		query      string
		unreadOnly bool
		limit      int
		refresh    bool
	)
	cmd := &cobra.Command{
		Use:   "chats",
		Short: "List chats and channels by folder, type, substring, or unread status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			loc, err := timeparse.ParseTimezone(gf.TZ)
			if err != nil {
				return err
			}
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			chats, err := be.Chats(ctx, tgclient.ListChatsOptions{
				Folder:     folder,
				TypeFilter: typeFilter,
				Query:      query,
				UnreadOnly: unreadOnly,
				Limit:      limit,
				Refresh:    refresh,
				Location:   loc,
			})
			if err != nil {
				return err
			}
			if gf.NDJSON {
				return format.WriteNDJSON(opts.Stdout, chats)
			}
			if gf.JSON {
				cnt := len(chats)
				return format.WriteSuccessJSON(opts.Stdout, &types.ResponseMeta{
					UntrustedExternalContent: true,
					Scope:                    "chats",
					Count:                    &cnt,
				}, chats)
			}
			return format.FormatChatsCompact(opts.Stdout, chats)
		},
	}
	cmd.Flags().StringVar(&folder, "folder", "", "Folder selector: numeric ID, title, 'main', or 'archive'")
	cmd.Flags().StringVar(&typeFilter, "type", "", "Filter by chat type: dm|bot|group|supergroup|forum|channel")
	cmd.Flags().StringVar(&query, "query", "", "Case-insensitive substring match on title or handle")
	cmd.Flags().BoolVar(&unreadOnly, "unread-only", false, "Only include unread chats")
	cmd.Flags().IntVar(&limit, "limit", 50, "Maximum chats to return (1..250)")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Force fresh dialogs fetch")
	return cmd
}

func newTopicsCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	var (
		query string
		limit int
	)
	cmd := &cobra.Command{
		Use:   "topics <chat>",
		Short: "List forum topics in a supergroup forum",
		Args:  exactArgsUsage(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			loc, err := timeparse.ParseTimezone(gf.TZ)
			if err != nil {
				return err
			}
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			topics, err := be.Topics(ctx, args[0], query, limit, loc)
			if err != nil {
				return err
			}
			if gf.NDJSON {
				return format.WriteNDJSON(opts.Stdout, topics)
			}
			if gf.JSON {
				cnt := len(topics)
				return format.WriteSuccessJSON(opts.Stdout, &types.ResponseMeta{
					UntrustedExternalContent: true,
					Scope:                    "topics",
					Count:                    &cnt,
				}, topics)
			}
			var chatID int64
			if t, pErr := types.ParseChatTarget(args[0]); pErr == nil && t.Kind == types.TargetMarkedID {
				chatID = t.MarkedID
			}
			return format.FormatTopicsCompact(opts.Stdout, chatID, topics)
		},
	}
	cmd.Flags().StringVar(&query, "query", "", "Filter topics by substring")
	cmd.Flags().IntVar(&limit, "limit", 50, "Maximum topics to return (1..200)")
	return cmd
}

func newInfoCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "info <chat>",
		Short: "Show canonical marked_id, metadata, and migration status of a chat",
		Args:  exactArgsUsage(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			ch, err := be.Info(ctx, args[0])
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, &types.ResponseMeta{
					UntrustedExternalContent: true,
					Scope:                    "info",
					ChatID:                   ch.ChatID,
					Handle:                   ch.Handle,
				}, ch)
			}
			return format.FormatChatsCompact(opts.Stdout, []types.Chat{*ch})
		},
	}
}

func newMsgsCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	var (
		limit    int
		fromStr  string
		toStr    string
		around   string
		topicID  int
		afterID  int
		beforeID int
		order    string
	)
	cmd := &cobra.Command{
		Use:   "msgs <chat>",
		Short: "Read messages with zero media downloads and zero read-state side effects",
		Args:  exactArgsUsage(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			loc, err := timeparse.ParseTimezone(gf.TZ)
			if err != nil {
				return err
			}
			fromT, toT, aroundT, err := timeparse.ParseWindow(fromStr, toStr, around, loc, opts.Clock())
			if err != nil {
				return err
			}
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			msgs, meta, err := be.Messages(ctx, tgclient.FetchMessagesOptions{
				Chat:     args[0],
				Limit:    limit,
				From:     fromT,
				To:       toT,
				Around:   aroundT,
				TopicID:  topicID,
				AfterID:  afterID,
				BeforeID: beforeID,
				Order:    order,
				Location: loc,
			})
			if err != nil {
				// Preserve already-collected partial results (e.g. General topic max_topic_scan_pages -> exit 7).
				if meta.Partial {
					if gf.JSON {
						ae := tgerr.AsAppError(err)
						ae.Partial = true
						ae.WithDetail("meta", meta)
						ae.WithDetail("messages", msgs)
						return ae
					}
					if gf.NDJSON {
						_ = format.WriteNDJSON(opts.Stdout, msgs)
					} else {
						_ = format.FormatMessagesCompact(opts.Stdout, msgs, meta)
					}
				}
				return err
			}
			if gf.NDJSON {
				return format.WriteNDJSON(opts.Stdout, msgs)
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, &meta, msgs)
			}
			return format.FormatMessagesCompact(opts.Stdout, msgs, meta)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "Maximum messages to return (1..250)")
	cmd.Flags().StringVar(&fromStr, "from", "", "Lower inclusive time bound (YYYY-MM-DD, YYYY-MM-DD HH:MM[:SS], RFC3339, -15m/-2h/-3d)")
	cmd.Flags().StringVar(&toStr, "to", "", "Upper inclusive time bound (minute snaps to :59)")
	cmd.Flags().StringVar(&around, "around", "", "Center timestamp (returns floor(N/2) before and ceil(N/2) at/after)")
	cmd.Flags().IntVar(&topicID, "topic", 0, "Forum topic ID (1 for General, >1 for thematic topic)")
	cmd.Flags().IntVar(&afterID, "after-id", 0, "Return messages strictly newer than this msg_id")
	cmd.Flags().IntVar(&beforeID, "before-id", 0, "Return messages strictly older than this msg_id")
	cmd.Flags().StringVar(&order, "order", "asc", "Output ordering: asc (oldest first) or desc (newest first)")
	return cmd
}

func newMediaCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	mediaCmd := &cobra.Command{
		Use:   "media",
		Short: "Explicit on-demand media download commands",
	}
	var (
		outPath string
		maxSize string
	)
	dlCmd := &cobra.Command{
		Use:   "download <chat> <msg_id>",
		Short: "Download a single attachment into isolated media cache (or confined --out) with MOTW",
		Args:  exactArgsUsage(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			msgID, err := strconv.Atoi(args[1])
			if err != nil || msgID <= 0 {
				return tgerr.Usage(fmt.Sprintf("invalid msg_id %q: must be a positive integer", args[1]))
			}
			maxBytes, err := timeparse.ParseByteSize(maxSize)
			if err != nil {
				return err
			}
			if maxBytes > tgclient.HardMaxMediaBytes {
				return tgerr.Usage("--max-size cannot exceed 2GB")
			}
			cwd, _ := os.Getwd()
			ctx, cancel, dur := getCtx(cmd, 5*time.Minute)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			res, err := be.MediaDownload(ctx, tgclient.DownloadMediaOptions{
				Chat:         args[0],
				MsgID:        msgID,
				Out:          outPath,
				MaxSizeBytes: maxBytes,
				CWD:          cwd,
			})
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, res)
			}
			_, err = fmt.Fprintf(opts.Stdout, "path=%s kind=%s size_bytes=%d sha256=%s motw=%v\n",
				res.Path, res.Kind, res.SizeBytes, res.SHA256, res.MOTWSet)
			return err
		},
	}
	dlCmd.Flags().StringVar(&outPath, "out", "", "Output path strictly confined to workspace or media cache (create-only O_EXCL)")
	dlCmd.Flags().StringVar(&maxSize, "max-size", "50MB", "Maximum allowed file size (default 50MB, max 2GB)")

	mediaCmd.AddCommand(dlCmd)
	return mediaCmd
}

func newWriteCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	writeCmd := &cobra.Command{
		Use:   "write",
		Short: "Manage explicit time-bounded write mode sessions",
	}

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Show active write sessions (ReadOnly)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 15*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			res, err := be.WriteStatus(ctx)
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, res)
			}
			if !res.WriteEnabled {
				_, err = fmt.Fprintln(opts.Stdout, "write_enabled=false")
				return err
			}
			for _, a := range res.ActiveChats {
				_, _ = fmt.Fprintf(opts.Stdout, "chat_id=%d write_enabled=true expires_at_utc=%s ttl_sec=%d\n",
					a.ChatID, a.ExpiresAtUTC, a.TTLSec)
			}
			return nil
		},
	}

	var (
		enableChat   string
		enableReason string
		enableTTL    time.Duration
	)
	enableCmd := &cobra.Command{
		Use:   "enable",
		Short: "Enable temporary write mode for an allowlisted chat",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			res, err := be.WriteEnable(ctx, enableChat, enableReason, enableTTL)
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, res)
			}
			_, err = fmt.Fprintf(opts.Stdout, "chat_id=%d write_enabled=%v expires_at_utc=%s ttl_sec=%d\n",
				res.ChatID, res.WriteEnabled, res.ExpiresAtUTC, res.TTLSec)
			return err
		},
	}
	enableCmd.Flags().StringVar(&enableChat, "chat", "", "Target chat (marked_id, @username, or 'me')")
	enableCmd.Flags().StringVar(&enableReason, "reason", "", "Concise justification for opening write mode")
	enableCmd.Flags().DurationVar(&enableTTL, "ttl", store.DefaultWriteSessionTTL, "Write session TTL (60s..1800s, default 600s)")

	var (
		disableChat string
		disableAll  bool
	)
	disableCmd := &cobra.Command{
		Use:   "disable",
		Short: "Disable write mode immediately",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 15*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			if err := be.WriteDisable(ctx, disableChat, disableAll); err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, map[string]any{"write_enabled": false})
			}
			_, err = fmt.Fprintln(opts.Stdout, "write_enabled=false")
			return err
		},
	}
	disableCmd.Flags().StringVar(&disableChat, "chat", "", "Disable write mode for a specific chat")
	disableCmd.Flags().BoolVar(&disableAll, "all", false, "Disable write mode for all chats")

	writeCmd.AddCommand(statusCmd, enableCmd, disableCmd)
	return writeCmd
}

func newDraftCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	draftCmd := &cobra.Command{
		Use:   "draft",
		Short: "Stage, inspect, list, and discard immutable UTF-8 message drafts",
	}

	var (
		chat        string
		textFile    string
		reason      string
		replyTo     int
		topicID     int
		linkPreview bool
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Stage an immutable UTF-8 draft from --text-file with SHA-256 & UTF-16 verification",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			var replyPtr, topicPtr *int
			if cmd.Flags().Changed("reply-to") {
				if replyTo <= 0 {
					return tgerr.Usage("--reply-to must be a positive msg_id")
				}
				v := replyTo
				replyPtr = &v
			}
			if cmd.Flags().Changed("topic") {
				if topicID <= 0 {
					return tgerr.Usage("--topic must be a positive topic_msg_id")
				}
				v := topicID
				topicPtr = &v
			}
			view, err := be.DraftCreate(ctx, backend.DraftCreateOptions{
				Chat:         chat,
				TextFile:     textFile,
				Reason:       reason,
				ReplyToMsgID: replyPtr,
				TopicID:      topicPtr,
				LinkPreview:  linkPreview,
			})
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, view)
			}
			_, err = fmt.Fprintf(opts.Stdout, "draft_id=%s status=%s chat_id=%d utf16_len=%d draft_sha256=%s confirm_required=%s expires_at_utc=%s\n",
				view.DraftID, view.Status, view.ChatID, view.UTF16Len, view.DraftSHA256, view.ConfirmRequired, view.ExpiresAtUTC)
			return err
		},
	}
	createCmd.Flags().StringVar(&chat, "chat", "", "Target chat (marked_id, @username, or 'me')")
	createCmd.Flags().StringVar(&textFile, "text-file", "", "Path to UTF-8 text file containing exact message body")
	createCmd.Flags().StringVar(&reason, "reason", "", "Concise justification for the message")
	createCmd.Flags().IntVar(&replyTo, "reply-to", 0, "Message ID to reply to (required when replies_only=true)")
	createCmd.Flags().IntVar(&topicID, "topic", 0, "Forum topic ID to post into")
	createCmd.Flags().BoolVar(&linkPreview, "link-preview", false, "Enable Telegram link preview cards (default disabled: no_webpage=true)")

	showCmd := &cobra.Command{
		Use:   "show <draft_id>",
		Short: "Inspect a staged draft read-only (safe inside read-only reviewer sandboxes)",
		Args:  exactArgsUsage(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 15*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			view, err := be.DraftShow(ctx, args[0])
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, view)
			}
			_, err = fmt.Fprintf(opts.Stdout, "draft_id=%s status=%s chat_id=%d utf16_len=%d draft_sha256=%s confirm_required=%s expires_at_utc=%s\ntext=%s\n",
				view.DraftID, view.Status, view.ChatID, view.UTF16Len, view.DraftSHA256, view.ConfirmRequired, view.ExpiresAtUTC, format.EscapeCompact(view.Text))
			return err
		},
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List stored drafts (ReadOnly)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 15*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			list, err := be.DraftList(ctx)
			if err != nil {
				return err
			}
			if gf.JSON {
				cnt := len(list)
				return format.WriteSuccessJSON(opts.Stdout, &types.ResponseMeta{Scope: "drafts", Count: &cnt}, list)
			}
			for _, d := range list {
				_, _ = fmt.Fprintf(opts.Stdout, "%s\t%s\tchat=%d\tutf16=%d\texpires=%s\n",
					d.DraftID, d.Status, d.ChatID, d.UTF16Len, d.ExpiresAtUTC)
			}
			return nil
		},
	}

	discardCmd := &cobra.Command{
		Use:   "discard <draft_id>",
		Short: "Discard a STAGED draft",
		Args:  exactArgsUsage(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 15*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			view, err := be.DraftDiscard(ctx, args[0])
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, view)
			}
			_, err = fmt.Fprintf(opts.Stdout, "draft_id=%s status=%s\n", view.DraftID, view.Status)
			return err
		},
	}

	draftCmd.AddCommand(createCmd, showCmd, listCmd, discardCmd)
	return draftCmd
}

func newConfirmCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	var draftFlag string
	cmd := &cobra.Command{
		Use:   "confirm [<draft_id>]",
		Short: "Issue a single-use human confirmation token for confirm=\"human\" chats (human console required)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(draftFlag)
			if len(args) == 1 {
				id = strings.TrimSpace(args[0])
			}
			if id == "" {
				return tgerr.Usage("draft_id is required (usage: tg confirm <draft_id>)")
			}
			ctx, cancel, dur := getCtx(cmd, 2*time.Minute)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			tok, err := be.ConfirmDraft(ctx, id)
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, tok)
			}
			_, err = fmt.Fprintf(opts.Stdout, "confirmed=true draft_id=%s chat_id=%d expires_at_utc=%s\n",
				tok.DraftID, tok.ChatID, tok.ExpiresAtUTC)
			return err
		},
	}
	cmd.Flags().StringVar(&draftFlag, "draft", "", "Draft ID to confirm (alternative to positional <draft_id>)")
	return cmd
}

func newSendCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	var (
		draftID     string
		verdictFile string
		dryRun      bool
		resume      bool
	)
	// CRITICAL (ICD §2.4 & §4.2): NEVER call MarkFlagRequired here so bare `tg send`
	// deterministically returns exit code 6 (E_WRITE_GATE), never exit code 2!
	cmd := &cobra.Command{
		Use:   "send",
		Short: "Send a staged and reviewer-approved draft with automatic pre-RPC write-mode relock",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			res, err := be.Send(ctx, backend.SendOptions{
				DraftID:     draftID,
				VerdictFile: verdictFile,
				DryRun:      dryRun,
				Resume:      resume,
			})
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, res)
			}
			msgIDStr := "null"
			if res.SentMsgID != nil {
				msgIDStr = strconv.Itoa(*res.SentMsgID)
			}
			_, err = fmt.Fprintf(opts.Stdout, "draft_id=%s chat_id=%d sent_msg_id=%s write_mode_relocked=%v deduplicated_resume=%v\n",
				res.DraftID, res.ChatID, msgIDStr, res.WriteModeRelocked, res.DeduplicatedResume)
			return err
		},
	}
	cmd.Flags().StringVar(&draftID, "draft", "", "Staged draft ID (drf_...)")
	cmd.Flags().StringVar(&verdictFile, "verdict-file", "", "Path to independent reviewer verdict JSON")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Validate policy, write session, and verdict without sending")
	cmd.Flags().BoolVar(&resume, "resume", false, "Resume an IN_FLIGHT/FAILED_UNKNOWN draft using its persisted random_id")
	return cmd
}

func newPolicyCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	polCmd := &cobra.Command{
		Use:   "policy",
		Short: "Inspect or manage write-policy.json (mutations require human console / UAC)",
	}

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Show active write-policy tier, path, and validation status (ReadOnly)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 15*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			st, err := be.PolicyStatus(ctx)
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, st)
			}
			_, err = fmt.Fprintf(opts.Stdout, "tier=%s default_action=%s valid=%v allowlist=%d denylist=%d path=%s\n",
				st.Tier, st.DefaultAction, st.Valid, st.AllowlistCount, st.DenylistCount, st.Path)
			return err
		},
	}

	checkCmd := &cobra.Command{
		Use:   "check <chat>",
		Short: "Evaluate write-policy rules and remaining hourly quotas for <chat>",
		Args:  exactArgsUsage(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 30*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			res, err := be.PolicyCheck(ctx, args[0])
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, res)
			}
			_, err = fmt.Fprintf(opts.Stdout, "chat_id=%d allowed=%v rule=%s tier=%s max_utf16=%d chat_rem_1h=%d global_rem_1h=%d replies_only=%v confirm=%s\n",
				res.ChatID, res.Allowed, res.MatchedRule, res.PolicyTier,
				res.EffectiveMaxUTF16Chars, res.EffectiveChatSendsRemaining1h, res.EffectiveGlobalSendsRemaining,
				res.RepliesOnly, res.Confirm)
			return err
		},
	}

	var (
		initHardened       bool
		initDevUnprotected bool
		initDefaultAction  string
	)
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize write-policy.json (--hardened default on Windows; --default-action deny|allow)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if initHardened && initDevUnprotected {
				return tgerr.Usage("--hardened and --dev-unprotected are mutually exclusive")
			}
			hardened := initHardened
			if !initHardened && !initDevUnprotected {
				hardened = runtime.GOOS == "windows"
			}
			ctx, cancel, dur := getCtx(cmd, 2*time.Minute)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			st, err := be.PolicyInit(ctx, hardened, initDefaultAction)
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, st)
			}
			_, err = fmt.Fprintf(opts.Stdout, "initialized=true tier=%s default_action=%s path=%s\n", st.Tier, st.DefaultAction, st.Path)
			return err
		},
	}
	initCmd.Flags().BoolVar(&initHardened, "hardened", false, "Initialize Admin-owned D:P policy in %ProgramData% + HKLM (default on Windows)")
	initCmd.Flags().BoolVar(&initDevUnprotected, "dev-unprotected", false, "Initialize local user-owned dev policy in state directory")
	initCmd.Flags().StringVar(&initDefaultAction, "default-action", "deny", "Default action for unlisted chats: deny (allowlist-only) or allow (allow all except denylist)")

	modeCmd := &cobra.Command{
		Use:   "mode <deny|allow>",
		Short: "Switch default_action between deny (allowlist-only) and allow (all except denylist)",
		Args:  exactArgsUsage(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 2*time.Minute)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			st, err := be.PolicyMode(ctx, args[0])
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, st)
			}
			_, err = fmt.Fprintf(opts.Stdout, "updated=true tier=%s default_action=%s allowlist=%d denylist=%d\n", st.Tier, st.DefaultAction, st.AllowlistCount, st.DenylistCount)
			return err
		},
	}

	var (
		allowMaxLen      int
		allowMaxPerHour  int
		allowRepliesOnly bool
		allowConfirm     string
		allowNote        string
		allowResID       int64
		allowResHandle   string
		allowResTitle    string
	)
	allowCmd := &cobra.Command{
		Use:   "allow <chat>",
		Short: "Allowlist a chat by numeric marked_id (refuses chats in denylist; human console / UAC required)",
		Args:  exactArgsUsage(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 2*time.Minute)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			st, err := be.PolicyAllow(ctx, backend.PolicyAllowOptions{
				Chat:           args[0],
				MaxLen:         allowMaxLen,
				MaxPerHour:     allowMaxPerHour,
				RepliesOnly:    allowRepliesOnly,
				Confirm:        types.ConfirmMode(strings.ToLower(strings.TrimSpace(allowConfirm))),
				Note:           allowNote,
				ResolvedID:     allowResID,
				ResolvedHandle: allowResHandle,
				ResolvedTitle:  allowResTitle,
			})
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, st)
			}
			_, err = fmt.Fprintf(opts.Stdout, "updated=true tier=%s allowlist=%d denylist=%d\n", st.Tier, st.AllowlistCount, st.DenylistCount)
			return err
		},
	}
	allowCmd.Flags().IntVar(&allowMaxLen, "max-len", 4096, "Per-chat UTF-16 character cap (1..4096)")
	allowCmd.Flags().IntVar(&allowMaxPerHour, "max-per-hour", 20, "Per-chat hourly send cap (1..60)")
	allowCmd.Flags().BoolVar(&allowRepliesOnly, "replies-only", false, "Require --reply-to on every draft sent to this chat")
	allowCmd.Flags().StringVar(&allowConfirm, "confirm", "none", "Out-of-band confirmation mode: none or human")
	allowCmd.Flags().StringVar(&allowNote, "note", "", "Human annotation (max 240 chars)")
	allowCmd.Flags().Int64Var(&allowResID, "resolved-id", 0, "")
	allowCmd.Flags().StringVar(&allowResHandle, "resolved-handle", "", "")
	allowCmd.Flags().StringVar(&allowResTitle, "resolved-title", "", "")
	_ = allowCmd.Flags().MarkHidden("resolved-id")
	_ = allowCmd.Flags().MarkHidden("resolved-handle")
	_ = allowCmd.Flags().MarkHidden("resolved-title")

	var (
		denyNote      string
		denyResID     int64
		denyResHandle string
		denyResTitle  string
	)
	denyCmd := &cobra.Command{
		Use:   "deny <chat>",
		Short: "Permanently block a chat in denylist (overrides allowlist; human console / UAC required)",
		Args:  exactArgsUsage(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 2*time.Minute)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			st, err := be.PolicyDeny(ctx, backend.PolicyDenyOptions{
				Chat:           args[0],
				Note:           denyNote,
				ResolvedID:     denyResID,
				ResolvedHandle: denyResHandle,
				ResolvedTitle:  denyResTitle,
			})
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, st)
			}
			_, err = fmt.Fprintf(opts.Stdout, "updated=true tier=%s allowlist=%d denylist=%d\n", st.Tier, st.AllowlistCount, st.DenylistCount)
			return err
		},
	}
	denyCmd.Flags().StringVar(&denyNote, "note", "", "Human annotation (max 240 chars)")
	denyCmd.Flags().Int64Var(&denyResID, "resolved-id", 0, "")
	denyCmd.Flags().StringVar(&denyResHandle, "resolved-handle", "", "")
	denyCmd.Flags().StringVar(&denyResTitle, "resolved-title", "", "")
	_ = denyCmd.Flags().MarkHidden("resolved-id")
	_ = denyCmd.Flags().MarkHidden("resolved-handle")
	_ = denyCmd.Flags().MarkHidden("resolved-title")

	var (
		remFromAllow bool
		remFromDeny  bool
		remResID     int64
		remResHandle string
		remResTitle  string
	)
	removeCmd := &cobra.Command{
		Use:   "remove <chat>",
		Short: "Remove a chat from allowlist or denylist (human console / UAC required)",
		Args:  exactArgsUsage(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel, dur := getCtx(cmd, 2*time.Minute)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			st, err := be.PolicyRemove(ctx, backend.PolicyRemoveOptions{
				Chat:           args[0],
				FromAllow:      remFromAllow,
				FromDeny:       remFromDeny,
				ResolvedID:     remResID,
				ResolvedHandle: remResHandle,
				ResolvedTitle:  remResTitle,
			})
			if err != nil {
				return err
			}
			if gf.JSON {
				return format.WriteSuccessJSON(opts.Stdout, nil, st)
			}
			_, err = fmt.Fprintf(opts.Stdout, "updated=true tier=%s allowlist=%d denylist=%d\n", st.Tier, st.AllowlistCount, st.DenylistCount)
			return err
		},
	}
	removeCmd.Flags().BoolVar(&remFromAllow, "from-allow", false, "Remove chat from allowlist")
	removeCmd.Flags().BoolVar(&remFromDeny, "from-deny", false, "Remove chat from denylist")
	removeCmd.Flags().Int64Var(&remResID, "resolved-id", 0, "")
	removeCmd.Flags().StringVar(&remResHandle, "resolved-handle", "", "")
	removeCmd.Flags().StringVar(&remResTitle, "resolved-title", "", "")
	_ = removeCmd.Flags().MarkHidden("resolved-id")
	_ = removeCmd.Flags().MarkHidden("resolved-handle")
	_ = removeCmd.Flags().MarkHidden("resolved-title")

	polCmd.AddCommand(statusCmd, checkCmd, initCmd, modeCmd, allowCmd, denyCmd, removeCmd)
	return polCmd
}

func newAuditCmd(opts Options, gf *globalFlags, getCtx ctxFactory) *cobra.Command {
	auditCmd := &cobra.Command{
		Use:   "audit",
		Short: "Inspect local append-only audit.jsonl events",
	}
	var limit int
	tailCmd := &cobra.Command{
		Use:   "tail",
		Short: "Show recent audit events (ReadOnly)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 1 || limit > 250 {
				return tgerr.Usage("--limit must be between 1 and 250")
			}
			ctx, cancel, dur := getCtx(cmd, 15*time.Second)
			defer cancel()
			be, err := opts.BackendFactory(dur)
			if err != nil {
				return err
			}
			events, err := be.AuditTail(ctx, limit)
			if err != nil {
				return err
			}
			if gf.NDJSON {
				return format.WriteNDJSON(opts.Stdout, events)
			}
			if gf.JSON {
				cnt := len(events)
				return format.WriteSuccessJSON(opts.Stdout, &types.ResponseMeta{Scope: "audit", Count: &cnt}, events)
			}
			for _, ev := range events {
				_, _ = fmt.Fprintf(opts.Stdout, "%s\t%s\tchat=%d\tdraft=%s\t%s\n",
					ev.TSUTC, ev.Event, ev.ChatID, ev.DraftID, format.EscapeCompact(ev.Detail))
			}
			return nil
		},
	}
	tailCmd.Flags().IntVar(&limit, "limit", 20, "Maximum recent audit events to print (1..250)")
	auditCmd.AddCommand(tailCmd)
	return auditCmd
}

func newHookCmd(opts Options) *cobra.Command {
	hookCmd := &cobra.Command{
		Use:   "hook",
		Short: "Fast advisory PreToolUse UX guardrail handlers for Antigravity, Claude Code, and Codex",
	}
	var formatStr string
	preCmd := &cobra.Command{
		Use:   "pre-tool-use",
		Short: "Evaluate a PreToolUse JSON event from stdin and print runtime-specific allow/deny JSON",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			fmtKind, err := hook.ParseFormat(formatStr)
			if err != nil {
				return err
			}
			raw, err := io.ReadAll(io.LimitReader(opts.Stdin, 2*1024*1024))
			if err != nil {
				return tgerr.Internal("failed to read hook stdin", err)
			}
			dec := hook.EvaluatePreToolUse(raw, fmtKind)
			out, err := hook.FormatResponse(dec)
			if err != nil {
				return tgerr.Internal("failed to serialize hook response", err)
			}
			_, err = opts.Stdout.Write(append(out, '\n'))
			return err
		},
	}
	preCmd.Flags().StringVar(&formatStr, "format", "auto", "Output hook schema: auto|agy|claude|codex")
	hookCmd.AddCommand(preCmd)
	return hookCmd
}

func exactArgsUsage(n int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) != n {
			return tgerr.Usage(fmt.Sprintf("%s expects exactly %d argument(s), got %d", cmd.CommandPath(), n, len(args)))
		}
		return nil
	}
}

// normalizeNegativePeerArgs allows canonical negative TDLib marked_ids (e.g. -1001849201123, -555)
// to be passed directly as positional arguments without pflag misinterpreting them as shorthand flags
// (such as `-1 -0 -0 ...`), while preserving all unknown-flag errors (exit 2) and flag-value bindings.
func normalizeNegativePeerArgs(root *cobra.Command, args []string) []string {
	hasNegPositional := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if isNegativeIntToken(a) {
			hasNegPositional = true
			break
		}
	}
	if !hasNegPositional {
		return args
	}

	cur := root
	var cmdTokens, flagTokens, posArgs, tailAfterDash []string

	lookupFlag := func(name string) (exists bool, isBool bool) {
		if f := cur.Flags().Lookup(name); f != nil {
			return true, f.Value.Type() == "bool"
		}
		if f := cur.InheritedFlags().Lookup(name); f != nil {
			return true, f.Value.Type() == "bool"
		}
		if f := root.PersistentFlags().Lookup(name); f != nil {
			return true, f.Value.Type() == "bool"
		}
		return false, false
	}

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			tailAfterDash = append(tailAfterDash, args[i+1:]...)
			break
		}
		if isNegativeIntToken(tok) {
			posArgs = append(posArgs, tok)
			continue
		}
		if strings.HasPrefix(tok, "--") {
			flagTokens = append(flagTokens, tok)
			if !strings.Contains(tok, "=") {
				name := strings.TrimPrefix(tok, "--")
				if exists, isBool := lookupFlag(name); exists && !isBool && i+1 < len(args) {
					i++
					flagTokens = append(flagTokens, args[i])
				}
			}
			continue
		}
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			// Single-dash flags (e.g. -h or unknown shorthand -x): keep in flagTokens for Cobra.
			flagTokens = append(flagTokens, tok)
			continue
		}
		// Before collecting positional args, walk matching subcommand names so cur.Flags() is accurate.
		if len(posArgs) == 0 {
			matchedSub := false
			for _, sub := range cur.Commands() {
				if sub.Name() == tok {
					cur = sub
					cmdTokens = append(cmdTokens, tok)
					matchedSub = true
					break
				}
			}
			if matchedSub {
				continue
			}
		}
		posArgs = append(posArgs, tok)
	}

	out := make([]string, 0, len(args)+1)
	out = append(out, cmdTokens...)
	out = append(out, flagTokens...)
	if len(posArgs) > 0 || len(tailAfterDash) > 0 {
		out = append(out, "--")
		out = append(out, posArgs...)
		out = append(out, tailAfterDash...)
	}
	return out
}

func isNegativeIntToken(s string) bool {
	if len(s) < 2 || s[0] != '-' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
