package invoker

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
)

// Mode restricts which Telegram TL RPC constructors may leave the process (INV-ALLOW-01).
type Mode string

const (
	ModeAuth          Mode = "ModeAuth"
	ModeRead          Mode = "ModeRead"
	ModeMediaDownload Mode = "ModeMediaDownload"
	ModeSend          Mode = "ModeSend"
)

// AuthorizedSendTicket is a single-use capability object proving writegate + policy authorization
// before AllowlistInvoker allows a single messages.sendMessage RPC in ModeSend.
type AuthorizedSendTicket struct {
	DraftID    string
	ChatID     int64
	RandomID   int64
	TextSHA256 string

	used atomic.Bool
}

// NewAuthorizedSendTicket constructs a validated single-use send ticket.
func NewAuthorizedSendTicket(draftID string, chatID, randomID int64, textSHA256 string) (*AuthorizedSendTicket, error) {
	if !types.ValidateDraftID(draftID) {
		return nil, tgerr.WriteGate("invalid draft_id for send ticket")
	}
	if chatID == 0 {
		return nil, tgerr.WriteGate("chat_id cannot be zero in send ticket")
	}
	if randomID == 0 {
		return nil, tgerr.WriteGate("random_id cannot be zero in send ticket")
	}
	if len(textSHA256) != 64 {
		return nil, tgerr.WriteGate("invalid text_sha256 in send ticket")
	}
	return &AuthorizedSendTicket{
		DraftID:    draftID,
		ChatID:     chatID,
		RandomID:   randomID,
		TextSHA256: textSHA256,
	}, nil
}

type tlIdentifiable interface {
	TypeID() uint32
}

type tlNamed interface {
	TypeName() string
}

// AllowlistInvoker wraps tg.Invoker and enforces INV-ALLOW-01 on every outgoing TL constructor.
// Disallowed RPCs NEVER panic and ALWAYS return a typed ErrDisallowedTLMethod error.
type AllowlistInvoker struct {
	inner  tg.Invoker
	mode   Mode
	ticket *AuthorizedSendTicket
}

// New wraps inner with strict TL constructor filtering for mode.
// For ModeSend, ticket MUST be non-nil and valid (otherwise Invoke returns ErrDisallowedTLMethod).
func New(inner tg.Invoker, mode Mode, ticket *AuthorizedSendTicket) *AllowlistInvoker {
	return &AllowlistInvoker{
		inner:  inner,
		mode:   mode,
		ticket: ticket,
	}
}

// Mode returns the invoker's configured allowlist profile.
func (a *AllowlistInvoker) Mode() Mode {
	if a == nil {
		return ""
	}
	return a.mode
}

var (
	authAllowlist = buildAllowlist(
		&tg.AuthExportLoginTokenRequest{},
		&tg.AuthImportLoginTokenRequest{},
		&tg.AuthSendCodeRequest{},
		&tg.AuthSignInRequest{},
		&tg.AuthResendCodeRequest{},
		&tg.AuthCancelCodeRequest{},
		&tg.AuthCheckPasswordRequest{},
		&tg.AuthLogOutRequest{},
		&tg.AuthExportAuthorizationRequest{},
		&tg.AuthImportAuthorizationRequest{},
		&tg.AccountGetPasswordRequest{},
		&tg.UsersGetUsersRequest{},
		&tg.HelpGetConfigRequest{},
		&tg.HelpGetNearestDCRequest{},
	)

	readAllowlist = buildAllowlist(
		&tg.UsersGetUsersRequest{},
		&tg.UsersGetFullUserRequest{},
		&tg.MessagesGetDialogFiltersRequest{},
		&tg.MessagesGetDialogsRequest{},
		&tg.MessagesGetPeerDialogsRequest{},
		&tg.MessagesGetPinnedDialogsRequest{},
		&tg.MessagesGetHistoryRequest{},
		&tg.MessagesGetRepliesRequest{},
		&tg.MessagesGetMessagesRequest{},
		&tg.MessagesSearchRequest{},
		&tg.MessagesGetChatsRequest{},
		&tg.MessagesGetFullChatRequest{},
		&tg.ChannelsGetChannelsRequest{},
		&tg.ChannelsGetFullChannelRequest{},
		&tg.ChannelsGetMessagesRequest{},
		&tg.MessagesGetForumTopicsRequest{},
		&tg.MessagesGetForumTopicsByIDRequest{},
		&tg.ContactsResolveUsernameRequest{},
		&tg.ContactsGetContactsRequest{},
		&tg.HelpGetConfigRequest{},
	)

	mediaDownloadAllowlist = mergeAllowlists(readAllowlist, buildAllowlist(
		&tg.UploadGetFileRequest{},
		&tg.UploadGetFileHashesRequest{},
		&tg.UploadGetCDNFileRequest{},
		&tg.UploadGetCDNFileHashesRequest{},
		&tg.UploadReuploadCDNFileRequest{},
		&tg.AuthExportAuthorizationRequest{},
		&tg.AuthImportAuthorizationRequest{},
		&tg.HelpGetCDNConfigRequest{},
	))

	sendMessageTypeID = (&tg.MessagesSendMessageRequest{}).TypeID()
)

func buildAllowlist(reqs ...tlIdentifiable) map[uint32]string {
	m := make(map[uint32]string, len(reqs))
	for _, r := range reqs {
		name := fmt.Sprintf("%T", r)
		if n, ok := r.(tlNamed); ok {
			name = n.TypeName()
		}
		m[r.TypeID()] = name
	}
	return m
}

func mergeAllowlists(a, b map[uint32]string) map[uint32]string {
	out := make(map[uint32]string, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// Invoke checks input against the mode's exact TL TypeID allowlist before delegating to inner.
func (a *AllowlistInvoker) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	if a == nil || a.inner == nil {
		return tgerr.DisallowedTLMethod("<nil>", 0, "<nil-invoker>")
	}
	if input == nil {
		return tgerr.DisallowedTLMethod(string(a.mode), 0, "<nil>")
	}

	ident, ok := input.(tlIdentifiable)
	if !ok {
		return tgerr.DisallowedTLMethod(string(a.mode), 0, fmt.Sprintf("%T", input))
	}
	typeID := ident.TypeID()
	methodName := fmt.Sprintf("%T", input)
	if named, ok := input.(tlNamed); ok {
		methodName = named.TypeName()
	}

	switch a.mode {
	case ModeAuth:
		if _, allowed := authAllowlist[typeID]; !allowed {
			return tgerr.DisallowedTLMethod(string(a.mode), typeID, methodName)
		}
	case ModeRead:
		if _, allowed := readAllowlist[typeID]; !allowed {
			return tgerr.DisallowedTLMethod(string(a.mode), typeID, methodName)
		}
	case ModeMediaDownload:
		if _, allowed := mediaDownloadAllowlist[typeID]; !allowed {
			return tgerr.DisallowedTLMethod(string(a.mode), typeID, methodName)
		}
	case ModeSend:
		if typeID != sendMessageTypeID {
			return tgerr.DisallowedTLMethod(string(a.mode), typeID, methodName)
		}
		req, ok := input.(*tg.MessagesSendMessageRequest)
		if !ok || a.ticket == nil {
			return tgerr.DisallowedTLMethod(string(a.mode), typeID, methodName)
		}
		if req.RandomID == 0 || req.RandomID != a.ticket.RandomID {
			return tgerr.DisallowedTLMethod(string(a.mode), typeID, methodName+" (random_id mismatch)")
		}
		if types.SHA256Hex(req.Message) != a.ticket.TextSHA256 {
			return tgerr.DisallowedTLMethod(string(a.mode), typeID, methodName+" (text_sha256 mismatch)")
		}
		if !a.ticket.used.CompareAndSwap(false, true) {
			return tgerr.DisallowedTLMethod(string(a.mode), typeID, methodName+" (ticket already consumed)")
		}
	default:
		return tgerr.DisallowedTLMethod(string(a.mode), typeID, methodName)
	}

	return a.inner.Invoke(ctx, input, output)
}
