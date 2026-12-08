package backend

import (
	"context"
	"time"

	"tg-agent-cli/internal/tgclient"
	"tg-agent-cli/internal/types"
)

// PolicyAllowOptions configures `tg policy allow <chat>`.
type PolicyAllowOptions struct {
	Chat            string
	MaxLen          int
	MaxPerHour      int
	RepliesOnly     bool
	Confirm         types.ConfirmMode
	Note            string
	ResolvedID      int64  // Set when re-invoked in High-IL UAC child after parent resolved @handle/me
	ResolvedHandle  string
	ResolvedTitle   string
}

// PolicyDenyOptions configures `tg policy deny <chat>`.
type PolicyDenyOptions struct {
	Chat           string
	Note           string
	ResolvedID     int64
	ResolvedHandle string
	ResolvedTitle  string
}

// PolicyRemoveOptions configures `tg policy remove <chat>`.
type PolicyRemoveOptions struct {
	Chat           string
	FromAllow      bool
	FromDeny       bool
	ResolvedID     int64
	ResolvedHandle string
	ResolvedTitle  string
}

// DraftCreateOptions configures `tg draft create`.
type DraftCreateOptions struct {
	Chat         string
	TextFile     string
	Reason       string
	ReplyToMsgID *int
	TopicID      *int
	LinkPreview  bool
}

// SendOptions configures `tg send`.
type SendOptions struct {
	DraftID     string
	VerdictFile string
	DryRun      bool
	Resume      bool
}

// Backend is the clean architectural seam between the CLI (`cmd/tg`) and execution backends:
//   - v1 (default): LocalBackend (one-shot process with short-phase LockFileEx + bbolt + DPAPI)
//   - v2 (future):  ServicePipeBackend (Windows NT SERVICE\tg-agent over Named Pipe)
type Backend interface {
	AuthLogin(ctx context.Context, opts tgclient.AuthLoginOptions) (*types.AuthStatusResult, error)
	AuthStatus(ctx context.Context) (*types.AuthStatusResult, error)
	AuthLogout(ctx context.Context) error

	Folders(ctx context.Context, withCounts bool, refresh bool) ([]types.Folder, error)
	Chats(ctx context.Context, opts tgclient.ListChatsOptions) ([]types.Chat, error)
	Topics(ctx context.Context, chat, query string, limit int, loc *time.Location) ([]types.Topic, error)
	Info(ctx context.Context, chat string) (*types.Chat, error)
	Messages(ctx context.Context, opts tgclient.FetchMessagesOptions) ([]types.Message, types.ResponseMeta, error)
	MediaDownload(ctx context.Context, opts tgclient.DownloadMediaOptions) (*types.MediaDownloadResult, error)

	PolicyStatus(ctx context.Context) (*types.PolicyStatus, error)
	PolicyCheck(ctx context.Context, chat string) (*types.PolicyCheckResult, error)
	PolicyInit(ctx context.Context, hardened bool, defaultAction string) (*types.PolicyStatus, error)
	PolicyMode(ctx context.Context, defaultAction string) (*types.PolicyStatus, error)
	PolicyAllow(ctx context.Context, opts PolicyAllowOptions) (*types.PolicyStatus, error)
	PolicyDeny(ctx context.Context, opts PolicyDenyOptions) (*types.PolicyStatus, error)
	PolicyRemove(ctx context.Context, opts PolicyRemoveOptions) (*types.PolicyStatus, error)

	WriteStatus(ctx context.Context) (*types.WriteStatusResult, error)
	WriteEnable(ctx context.Context, chat, reason string, ttl time.Duration) (*types.WriteEnableResult, error)
	WriteDisable(ctx context.Context, chat string, all bool) error

	DraftCreate(ctx context.Context, opts DraftCreateOptions) (*types.DraftView, error)
	DraftShow(ctx context.Context, draftID string) (*types.DraftView, error)
	DraftList(ctx context.Context) ([]types.DraftView, error)
	DraftDiscard(ctx context.Context, draftID string) (*types.DraftView, error)

	ConfirmDraft(ctx context.Context, draftID string) (*types.ConfirmToken, error)
	Send(ctx context.Context, opts SendOptions) (*types.SendResult, error)

	AuditTail(ctx context.Context, limit int) ([]types.AuditEvent, error)
}
