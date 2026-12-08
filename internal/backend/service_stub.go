package backend

import (
	"context"
	"time"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/tgclient"
	"tg-agent-cli/internal/types"
)

// ServicePipeBackend is the documented v2 architectural extension seam for isolating
// session.dpapi and policy enforcement inside a dedicated Windows service (NT SERVICE\tg-agent)
// over a Named Pipe without changing any CLI command or ICD schema.
type ServicePipeBackend struct {
	PipeName string
}

var errServiceV2NotImplemented = tgerr.Internal(
	"ServicePipeBackend (v2 NT SERVICE\\tg-agent) is reserved for v2; use LocalBackend (v1)",
	nil,
)

func (s *ServicePipeBackend) AuthLogin(context.Context, tgclient.AuthLoginOptions) (*types.AuthStatusResult, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) AuthStatus(context.Context) (*types.AuthStatusResult, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) AuthLogout(context.Context) error { return errServiceV2NotImplemented }
func (s *ServicePipeBackend) Folders(context.Context, bool, bool) ([]types.Folder, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) Chats(context.Context, tgclient.ListChatsOptions) ([]types.Chat, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) Topics(context.Context, string, string, int, *time.Location) ([]types.Topic, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) Info(context.Context, string) (*types.Chat, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) Messages(context.Context, tgclient.FetchMessagesOptions) ([]types.Message, types.ResponseMeta, error) {
	return nil, types.ResponseMeta{}, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) MediaDownload(context.Context, tgclient.DownloadMediaOptions) (*types.MediaDownloadResult, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) PolicyStatus(context.Context) (*types.PolicyStatus, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) PolicyCheck(context.Context, string) (*types.PolicyCheckResult, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) PolicyInit(context.Context, bool, string) (*types.PolicyStatus, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) PolicyMode(context.Context, string) (*types.PolicyStatus, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) PolicyAllow(context.Context, PolicyAllowOptions) (*types.PolicyStatus, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) PolicyDeny(context.Context, PolicyDenyOptions) (*types.PolicyStatus, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) PolicyRemove(context.Context, PolicyRemoveOptions) (*types.PolicyStatus, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) WriteStatus(context.Context) (*types.WriteStatusResult, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) WriteEnable(context.Context, string, string, time.Duration) (*types.WriteEnableResult, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) WriteDisable(context.Context, string, bool) error {
	return errServiceV2NotImplemented
}
func (s *ServicePipeBackend) DraftCreate(context.Context, DraftCreateOptions) (*types.DraftView, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) DraftShow(context.Context, string) (*types.DraftView, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) DraftList(context.Context) ([]types.DraftView, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) DraftDiscard(context.Context, string) (*types.DraftView, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) ConfirmDraft(context.Context, string) (*types.ConfirmToken, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) Send(context.Context, SendOptions) (*types.SendResult, error) {
	return nil, errServiceV2NotImplemented
}
func (s *ServicePipeBackend) AuditTail(context.Context, int) ([]types.AuditEvent, error) {
	return nil, errServiceV2NotImplemented
}

var _ Backend = (*LocalBackend)(nil)
var _ Backend = (*ServicePipeBackend)(nil)
