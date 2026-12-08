package invoker

import (
	"context"
	stderrors "errors"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
)

type spyInvoker struct {
	calls int
	last  bin.Encoder
}

func (s *spyInvoker) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	s.calls++
	s.last = input
	return nil
}

type nonTLRequest struct{}

func (nonTLRequest) Encode(b *bin.Buffer) error { return nil }

func TestAllowlistInvokerMatrixAcrossAllFourModes(t *testing.T) {
	ctx := context.Background()

	// Destructive & admin RPCs MUST be blocked in EVERY mode (Hard Non-Goals Firewall).
	globallyForbidden := []bin.Encoder{
		&tg.MessagesDeleteMessagesRequest{},
		&tg.MessagesDeleteHistoryRequest{},
		&tg.ChannelsDeleteMessagesRequest{},
		&tg.ChannelsDeleteHistoryRequest{},
		&tg.AccountDeleteAccountRequest{},
		&tg.ChannelsEditBannedRequest{},
		&tg.ChannelsEditAdminRequest{},
		&tg.AuthResetAuthorizationsRequest{},
		&tg.MessagesEditMessageRequest{},
		&tg.MessagesReadHistoryRequest{},
		&tg.ChannelsReadHistoryRequest{},
		&tg.MessagesReadMessageContentsRequest{},
		&tg.MessagesSendMediaRequest{},
		&tg.MessagesForwardMessagesRequest{},
		&tg.InvokeWithLayerRequest{},
		nonTLRequest{},
		nil,
	}

	modes := []Mode{ModeAuth, ModeRead, ModeMediaDownload, ModeSend}
	for _, m := range modes {
		spy := &spyInvoker{}
		var ticket *AuthorizedSendTicket
		if m == ModeSend {
			var err error
			ticket, err = NewAuthorizedSendTicket("drf_0123456789abcdef", 12345, 99999, types.SHA256Hex("hello"))
			if err != nil {
				t.Fatal(err)
			}
		}
		inv := New(spy, m, ticket)
		for _, req := range globallyForbidden {
			err := inv.Invoke(ctx, req, nil)
			if !stderrors.Is(err, tgerr.ErrDisallowedTLMethod) {
				t.Errorf("mode=%s req=%T: expected ErrDisallowedTLMethod, got %v", m, req, err)
			}
			if tgerr.ExitCodeOf(err) != tgerr.ExitInternal {
				t.Errorf("mode=%s req=%T: expected ExitInternal (1), got %d", m, req, tgerr.ExitCodeOf(err))
			}
		}
		if spy.calls != 0 {
			t.Fatalf("mode=%s: spy recorded %d calls for forbidden RPCs, want 0", m, spy.calls)
		}
	}
}

func TestAllowlistInvokerModeReadZeroMediaZeroReadHistory(t *testing.T) {
	ctx := context.Background()
	spy := &spyInvoker{}
	inv := New(spy, ModeRead, nil)

	allowedInRead := []bin.Encoder{
		&tg.MessagesGetDialogFiltersRequest{},
		&tg.MessagesGetDialogsRequest{},
		&tg.MessagesGetPeerDialogsRequest{},
		&tg.MessagesGetHistoryRequest{},
		&tg.MessagesGetRepliesRequest{},
		&tg.MessagesGetMessagesRequest{},
		&tg.ChannelsGetMessagesRequest{},
		&tg.MessagesGetForumTopicsRequest{},
		&tg.MessagesGetForumTopicsByIDRequest{},
		&tg.ContactsResolveUsernameRequest{},
		&tg.UsersGetUsersRequest{},
		&tg.HelpGetConfigRequest{},
	}
	for _, req := range allowedInRead {
		if err := inv.Invoke(ctx, req, nil); err != nil {
			t.Errorf("ModeRead rejected allowed RPC %T: %v", req, err)
		}
	}
	if spy.calls != len(allowedInRead) {
		t.Fatalf("expected %d calls, got %d", len(allowedInRead), spy.calls)
	}

	// ModeRead MUST reject upload.*, auth.export/importAuthorization, and messages.sendMessage.
	blockedInRead := []bin.Encoder{
		&tg.UploadGetFileRequest{},
		&tg.UploadGetCDNFileRequest{},
		&tg.UploadGetCDNFileHashesRequest{},
		&tg.UploadReuploadCDNFileRequest{},
		&tg.AuthExportAuthorizationRequest{},
		&tg.AuthImportAuthorizationRequest{},
		&tg.MessagesSendMessageRequest{},
		&tg.MessagesReadHistoryRequest{},
		&tg.ChannelsReadHistoryRequest{},
	}
	before := spy.calls
	for _, req := range blockedInRead {
		if err := inv.Invoke(ctx, req, nil); !stderrors.Is(err, tgerr.ErrDisallowedTLMethod) {
			t.Errorf("ModeRead allowed forbidden RPC %T: err=%v", req, err)
		}
	}
	if spy.calls != before {
		t.Fatalf("ModeRead leaked %d blocked RPCs to inner invoker", spy.calls-before)
	}
}

func TestAllowlistInvokerModeMediaDownloadAllowsCrossDCAndCDN(t *testing.T) {
	ctx := context.Background()
	spy := &spyInvoker{}
	inv := New(spy, ModeMediaDownload, nil)

	allowed := []bin.Encoder{
		&tg.MessagesGetMessagesRequest{},
		&tg.ChannelsGetMessagesRequest{},
		&tg.UploadGetFileRequest{},
		&tg.UploadGetFileHashesRequest{},
		&tg.UploadGetCDNFileRequest{},
		&tg.UploadGetCDNFileHashesRequest{},
		&tg.UploadReuploadCDNFileRequest{},
		&tg.AuthExportAuthorizationRequest{},
		&tg.AuthImportAuthorizationRequest{},
		&tg.HelpGetCDNConfigRequest{},
	}
	for _, req := range allowed {
		if err := inv.Invoke(ctx, req, nil); err != nil {
			t.Errorf("ModeMediaDownload rejected allowed RPC %T: %v", req, err)
		}
	}

	// Still blocks sendMessage and readHistory.
	for _, req := range []bin.Encoder{&tg.MessagesSendMessageRequest{}, &tg.MessagesReadHistoryRequest{}, &tg.AuthLogOutRequest{}} {
		if err := inv.Invoke(ctx, req, nil); !stderrors.Is(err, tgerr.ErrDisallowedTLMethod) {
			t.Errorf("ModeMediaDownload allowed forbidden RPC %T", req)
		}
	}
}

func TestAllowlistInvokerModeAuth(t *testing.T) {
	ctx := context.Background()
	spy := &spyInvoker{}
	inv := New(spy, ModeAuth, nil)

	for _, req := range []bin.Encoder{
		&tg.AuthExportLoginTokenRequest{},
		&tg.AuthImportLoginTokenRequest{},
		&tg.AuthSendCodeRequest{},
		&tg.AuthSignInRequest{},
		&tg.AuthCheckPasswordRequest{},
		&tg.AuthLogOutRequest{},
		&tg.AccountGetPasswordRequest{},
		&tg.HelpGetConfigRequest{},
	} {
		if err := inv.Invoke(ctx, req, nil); err != nil {
			t.Errorf("ModeAuth rejected %T: %v", req, err)
		}
	}

	for _, req := range []bin.Encoder{
		&tg.MessagesGetHistoryRequest{},
		&tg.MessagesSendMessageRequest{},
		&tg.UploadGetFileRequest{},
	} {
		if err := inv.Invoke(ctx, req, nil); !stderrors.Is(err, tgerr.ErrDisallowedTLMethod) {
			t.Errorf("ModeAuth allowed %T", req)
		}
	}
}

func TestAllowlistInvokerModeSendTicketEnforcementAndSingleUse(t *testing.T) {
	ctx := context.Background()
	text := "Привет, коллега! 🚀"
	sha := types.SHA256Hex(text)

	// 1. Nil ticket blocks sendMessage.
	spy := &spyInvoker{}
	invNil := New(spy, ModeSend, nil)
	err := invNil.Invoke(ctx, &tg.MessagesSendMessageRequest{RandomID: 777, Message: text}, nil)
	if !stderrors.Is(err, tgerr.ErrDisallowedTLMethod) || spy.calls != 0 {
		t.Fatalf("expected ErrDisallowedTLMethod with nil ticket, got %v (calls=%d)", err, spy.calls)
	}

	// 2. Mismatched random_id or altered text blocks sendMessage without consuming ticket.
	ticket, err := NewAuthorizedSendTicket("drf_abcdef0123456789", 492817263, 777888999, sha)
	if err != nil {
		t.Fatal(err)
	}
	inv := New(spy, ModeSend, ticket)

	if err := inv.Invoke(ctx, &tg.MessagesSendMessageRequest{RandomID: 111, Message: text}, nil); !stderrors.Is(err, tgerr.ErrDisallowedTLMethod) {
		t.Fatalf("expected rejection on random_id mismatch, got %v", err)
	}
	if err := inv.Invoke(ctx, &tg.MessagesSendMessageRequest{RandomID: 777888999, Message: "tampered text"}, nil); !stderrors.Is(err, tgerr.ErrDisallowedTLMethod) {
		t.Fatalf("expected rejection on text_sha256 mismatch, got %v", err)
	}

	// 3. Exact match succeeds once.
	if err := inv.Invoke(ctx, &tg.MessagesSendMessageRequest{RandomID: 777888999, Message: text}, nil); err != nil {
		t.Fatalf("expected valid sendMessage to succeed, got %v", err)
	}
	if spy.calls != 1 {
		t.Fatalf("expected 1 call, got %d", spy.calls)
	}

	// 4. Reusing the same ticket a second time MUST fail (single-use capability).
	if err := inv.Invoke(ctx, &tg.MessagesSendMessageRequest{RandomID: 777888999, Message: text}, nil); !stderrors.Is(err, tgerr.ErrDisallowedTLMethod) {
		t.Fatalf("expected rejection on ticket reuse, got %v", err)
	}
	if spy.calls != 1 {
		t.Fatalf("reused ticket leaked call to inner invoker")
	}

	// 5. Nil receiver / nil inner invoker never panics.
	var zeroInv *AllowlistInvoker
	if err := zeroInv.Invoke(ctx, &tg.HelpGetConfigRequest{}, nil); !stderrors.Is(err, tgerr.ErrDisallowedTLMethod) {
		t.Fatalf("nil receiver returned %v", err)
	}
}
