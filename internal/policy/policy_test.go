package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
)

func TestPolicyPrecedenceDenylistAllowlistDefaultDeny(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)
	p := &types.Policy{
		SchemaVersion: 1,
		DefaultAction: "deny",
		GlobalLimits: &types.GlobalLimits{
			MaxMessageChars: 2000,
			MaxSendsPerHour: 10,
		},
		Denylist: []types.DenyEntry{
			{ChatID: -1001111111111, Note: "CEO channel"},
			{ChatID: 492817263, Note: "Also in allowlist to test precedence"},
		},
		Allowlist: []types.AllowEntry{
			{ChatID: 492817263, MaxMessageChars: 1000, MaxSendsPerHour: 5},
			{ChatID: 777001, MaxMessageChars: 3000, MaxSendsPerHour: 5, RepliesOnly: true, Confirm: types.ConfirmHuman},
		},
		UpdatedAtUTC: t0.Format(time.RFC3339),
	}
	lp := &LoadedPolicy{Policy: p, Tier: types.PolicyTierHardened}

	// 1. Denylist MUST override Allowlist when a chat appears in both!
	res, err := Evaluate(lp, CheckInput{ChatID: 492817263})
	if tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied || res.Allowed || res.MatchedRule != "denylist" {
		t.Fatalf("expected denylist override, got res=%+v err=%v", res, err)
	}

	// 2. Unlisted chat MUST hit default_deny.
	res, err = Evaluate(lp, CheckInput{ChatID: 999999})
	if tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied || res.Allowed || res.MatchedRule != "default_deny" {
		t.Fatalf("expected default_deny, got res=%+v err=%v", res, err)
	}

	// 3. Allowed chat enforces min(entry=3000, global=2000, 4096) == 2000 UTF-16 cap.
	replyID := 42
	res, err = Evaluate(lp, CheckInput{
		ChatID:               777001,
		ChatSendsLast1h:      2,
		GlobalSendsLast1h:    8,
		UTF16Len:             2000,
		ReplyToMsgID:         &replyID,
		CheckSendConstraints: true,
	})
	if err != nil || !res.Allowed || res.EffectiveMaxUTF16Chars != 2000 || res.EffectiveChatSendsRemaining1h != 3 || res.EffectiveGlobalSendsRemaining != 2 || res.Confirm != types.ConfirmHuman {
		t.Fatalf("unexpected allow result: res=%+v err=%v", res, err)
	}

	// 4. UTF-16 length 2001 exceeds min(3000, 2000, 4096) -> ExitPolicyDenied.
	if _, err := Evaluate(lp, CheckInput{
		ChatID:               777001,
		UTF16Len:             2001,
		ReplyToMsgID:         &replyID,
		CheckSendConstraints: true,
	}); tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("expected ExitPolicyDenied for utf16 > global cap, got %v", err)
	}

	// 5. replies_only without --reply-to -> ExitPolicyDenied.
	if _, err := Evaluate(lp, CheckInput{
		ChatID:               777001,
		UTF16Len:             10,
		ReplyToMsgID:         nil,
		CheckSendConstraints: true,
	}); tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("expected ExitPolicyDenied for replies_only without reply_to, got %v", err)
	}

	// 6. Orthogonal per-chat cap (5/5) AND global cap (10/10).
	if _, err := Evaluate(lp, CheckInput{
		ChatID:               777001,
		ChatSendsLast1h:      5,
		GlobalSendsLast1h:    5,
		UTF16Len:             10,
		ReplyToMsgID:         &replyID,
		CheckSendConstraints: true,
	}); tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("expected ExitPolicyDenied when per-chat hourly cap reached, got %v", err)
	}
	if _, err := Evaluate(lp, CheckInput{
		ChatID:               777001,
		ChatSendsLast1h:      1,
		GlobalSendsLast1h:    10,
		UTF16Len:             10,
		ReplyToMsgID:         &replyID,
		CheckSendConstraints: true,
	}); tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("expected ExitPolicyDenied when global hourly cap reached, got %v", err)
	}

	// 7. On --resume (SkipRateLimits=true), hourly cap is NOT re-charged, so check passes!
	if _, err := Evaluate(lp, CheckInput{
		ChatID:               777001,
		ChatSendsLast1h:      5,
		GlobalSendsLast1h:    10,
		UTF16Len:             10,
		ReplyToMsgID:         &replyID,
		CheckSendConstraints: true,
		SkipRateLimits:       true,
	}); err != nil {
		t.Fatalf("expected --resume SkipRateLimits to pass, got %v", err)
	}

	// 8. Explicit default_action="allow" allows unlisted chats while STILL enforcing Denylist and caps!
	allowAllPol := NewPolicy(t0, "allow")
	if err := DenyChat(allowAllPol, types.DenyEntry{ChatID: -1001111111111, Note: "Blocked"}, t0); err != nil {
		t.Fatal(err)
	}
	lpAllowAll := &LoadedPolicy{Policy: allowAllPol, Tier: types.PolicyTierDevUnprotected}
	res, err = Evaluate(lpAllowAll, CheckInput{ChatID: 999999, UTF16Len: 100, CheckSendConstraints: true})
	if err != nil || !res.Allowed || res.MatchedRule != "default_allow" {
		t.Fatalf("expected default_allow for unlisted chat, got res=%+v err=%v", res, err)
	}
	res, err = Evaluate(lpAllowAll, CheckInput{ChatID: -1001111111111, UTF16Len: 10, CheckSendConstraints: true})
	if tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied || res.Allowed || res.MatchedRule != "denylist" {
		t.Fatalf("denylist MUST still block under default_action=allow, got res=%+v err=%v", res, err)
	}
}

func TestAllowChatRefusesDeniedChatUntilExplicitlyRemoved(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)
	p := NewDefaultPolicy(t0)
	chatID := int64(-1001849201123)

	if err := DenyChat(p, types.DenyEntry{ChatID: chatID, Note: "Never post here"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := AllowChat(p, types.AllowEntry{ChatID: chatID, MaxMessageChars: 500, MaxSendsPerHour: 5}, t0); tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("AllowChat MUST refuse a chat in denylist, got %v", err)
	}
	removed, err := RemoveFromDenylist(p, chatID, t0)
	if err != nil || !removed {
		t.Fatalf("RemoveFromDenylist = (%v, %v), want (true, nil)", removed, err)
	}
	if err := AllowChat(p, types.AllowEntry{ChatID: chatID, MaxMessageChars: 500, MaxSendsPerHour: 5}, t0); err != nil {
		t.Fatalf("AllowChat after RemoveFromDenylist failed: %v", err)
	}
}

func TestFailClosedParsingAndHardenedACLHook(t *testing.T) {
	badPayloads := []struct {
		name string
		json string
	}{
		{"corrupt_json", `{not json`},
		{"unknown_field", `{"schema_version":1,"default_action":"deny","denylist":[],"allowlist":[],"updated_at_utc":"2026-12-08T12:00:00Z","evil":true}`},
		{"default_action_invalid", `{"schema_version":1,"default_action":"maybe","denylist":[],"allowlist":[],"updated_at_utc":"2026-12-08T12:00:00Z"}`},
		{"missing_denylist", `{"schema_version":1,"default_action":"deny","allowlist":[],"updated_at_utc":"2026-12-08T12:00:00Z"}`},
		{"string_chat_id", `{"schema_version":1,"default_action":"deny","denylist":[{"chat_id":"@handle"}],"allowlist":[],"updated_at_utc":"2026-12-08T12:00:00Z"}`},
		{"zero_chat_id", `{"schema_version":1,"default_action":"deny","denylist":[],"allowlist":[{"chat_id":0,"max_message_chars":100,"max_sends_per_hour":5}],"updated_at_utc":"2026-12-08T12:00:00Z"}`},
		{"max_chars_over_4096", `{"schema_version":1,"default_action":"deny","denylist":[],"allowlist":[{"chat_id":123,"max_message_chars":5000,"max_sends_per_hour":5}],"updated_at_utc":"2026-12-08T12:00:00Z"}`},
		{"max_sends_over_60", `{"schema_version":1,"default_action":"deny","denylist":[],"allowlist":[{"chat_id":123,"max_message_chars":500,"max_sends_per_hour":61}],"updated_at_utc":"2026-12-08T12:00:00Z"}`},
		{"global_sends_over_120", `{"schema_version":1,"default_action":"deny","global_limits":{"max_message_chars":1000,"max_sends_per_hour":121},"denylist":[],"allowlist":[],"updated_at_utc":"2026-12-08T12:00:00Z"}`},
		{"invalid_confirm", `{"schema_version":1,"default_action":"deny","denylist":[],"allowlist":[{"chat_id":123,"max_message_chars":500,"max_sends_per_hour":5,"confirm":"auto"}],"updated_at_utc":"2026-12-08T12:00:00Z"}`},
	}

	for _, tc := range badPayloads {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParsePolicy([]byte(tc.json)); tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
				t.Fatalf("case %s: expected ExitPolicyDenied (5), got %v", tc.name, err)
			}
		})
	}

	// Hardened load with failing ACL verifier MUST fail closed (ExitPolicyDenied) without trusting file contents.
	dir := t.TempDir()
	valid := `{"schema_version":1,"default_action":"deny","denylist":[],"allowlist":[{"chat_id":492817263,"max_message_chars":1000,"max_sends_per_hour":5}],"updated_at_utc":"2026-12-08T12:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, PolicyFilename), []byte(valid), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := Load(LoadOptions{
		HardenedEnabledFn: func() (bool, error) { return true, nil },
		VerifyHardenedFn:  func(d, f string) error { return tgerr.PolicyDenied("non-admin owner") },
		HardenedDir:       dir,
	})
	if tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("expected ExitPolicyDenied on ACL failure, got %v", err)
	}

	// When hardened verifier succeeds, policy loads with PolicyTierHardened.
	lp, err := Load(LoadOptions{
		HardenedEnabledFn: func() (bool, error) { return true, nil },
		VerifyHardenedFn:  func(d, f string) error { return nil },
		HardenedDir:       dir,
	})
	if err != nil || lp.Tier != types.PolicyTierHardened {
		t.Fatalf("expected hardened load success, got lp=%+v err=%v", lp, err)
	}
}

func TestSingleUseConfirmTokenBindingAndDeletion(t *testing.T) {
	confirmsDir := t.TempDir()
	t0 := time.Date(2026, 12, 8, 17, 0, 0, 0, time.UTC)
	draft := &types.DraftRecord{
		DraftID:     "drf_0123456789abcdef",
		ChatID:      492817263,
		DraftSHA256: types.SHA256Hex("Sensitive message"),
	}

	// 1. Missing token -> ExitWriteGate.
	if _, err := VerifyAndConsumeConfirmToken(ConfirmVerifyOptions{ConfirmsDir: confirmsDir}, draft, t0); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("expected ExitWriteGate on missing confirm token, got %v", err)
	}

	// 2. Write mismatched chat_id token -> MUST fail and NOT authorize send.
	tokPath, err := WriteConfirmToken(confirmsDir, types.ConfirmToken{
		SchemaVersion: 1,
		DraftID:       draft.DraftID,
		ChatID:        999999, // wrong chat
		DraftSHA256:   draft.DraftSHA256,
		ExpiresAtUTC:  t0.Add(5 * time.Minute).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyAndConsumeConfirmToken(ConfirmVerifyOptions{ConfirmsDir: confirmsDir}, draft, t0); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("expected ExitWriteGate on chat_id mismatch, got %v", err)
	}

	// 3. Hardened mode checks ACL before trusting token.
	aclChecked := false
	_, err = VerifyAndConsumeConfirmToken(ConfirmVerifyOptions{
		ConfirmsDir: confirmsDir,
		Hardened:    true,
		VerifyHardenedFn: func(d, f string) error {
			aclChecked = true
			return tgerr.PolicyDenied("missing D:P on confirms dir")
		},
	}, draft, t0)
	if !aclChecked || tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("expected hardened ACL check failure (ExitPolicyDenied), checked=%v err=%v", aclChecked, err)
	}

	// 4. Write valid matching token -> succeeds once AND deletes file on consumption!
	_, err = WriteConfirmToken(confirmsDir, types.ConfirmToken{
		SchemaVersion: 1,
		DraftID:       draft.DraftID,
		ChatID:        draft.ChatID,
		DraftSHA256:   draft.DraftSHA256,
		ExpiresAtUTC:  t0.Add(5 * time.Minute).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := VerifyAndConsumeConfirmToken(ConfirmVerifyOptions{
		ConfirmsDir:      confirmsDir,
		Hardened:         true,
		VerifyHardenedFn: func(d, f string) error { return nil },
	}, draft, t0)
	if err != nil || tok.DraftID != draft.DraftID {
		t.Fatalf("expected valid confirm token consumption, got tok=%+v err=%v", tok, err)
	}
	if _, statErr := os.Stat(tokPath); !os.IsNotExist(statErr) {
		t.Fatalf("confirm token file %s MUST be deleted upon single-use consumption", tokPath)
	}

	// 5. Replaying second verification MUST fail (single-use!).
	if _, err := VerifyAndConsumeConfirmToken(ConfirmVerifyOptions{ConfirmsDir: confirmsDir}, draft, t0); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("expected replay rejection (ExitWriteGate), got %v", err)
	}

	// 6. Expired confirm token MUST fail and be deleted.
	expPath, err := WriteConfirmToken(confirmsDir, types.ConfirmToken{
		SchemaVersion: 1,
		DraftID:       draft.DraftID,
		ChatID:        draft.ChatID,
		DraftSHA256:   draft.DraftSHA256,
		ExpiresAtUTC:  t0.Add(-time.Second).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyAndConsumeConfirmToken(ConfirmVerifyOptions{ConfirmsDir: confirmsDir}, draft, t0); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("expected ExitWriteGate on expired confirm token, got %v", err)
	}
	if _, statErr := os.Stat(expPath); !os.IsNotExist(statErr) {
		t.Fatalf("expired confirm token %s should be cleaned up", expPath)
	}

	// 7. Missing write-policy.json in dev mode fails closed with ExitPolicyDenied.
	emptyDir := t.TempDir()
	if _, err := Load(LoadOptions{
		HardenedEnabledFn: func() (bool, error) { return false, nil },
		DevDir:            emptyDir,
	}); tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("expected ExitPolicyDenied on missing dev policy, got %v", err)
	}

	// 8. Regression test for Opus audit #3: hardened confirm token in Admin-owned D:P dir
	//    returns os.ErrPermission on os.Remove from non-elevated tg send; hardened mode MUST succeed!
	//    In dev_unprotected mode, os.ErrPermission on delete MUST still fail with ExitWriteGate.
	roPath, err := WriteConfirmToken(confirmsDir, types.ConfirmToken{
		SchemaVersion: 1,
		DraftID:       draft.DraftID,
		ChatID:        draft.ChatID,
		DraftSHA256:   draft.DraftSHA256,
		ExpiresAtUTC:  t0.Add(5 * time.Minute).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mark read-only on disk AND simulate Windows Admin D:P ACCESS_DENIED on delete.
	_ = os.Chmod(roPath, 0444)
	defer os.Chmod(roPath, 0600)

	if _, err := VerifyAndConsumeConfirmToken(ConfirmVerifyOptions{
		ConfirmsDir:      confirmsDir,
		Hardened:         true,
		VerifyHardenedFn: func(d, f string) error { return nil },
		RemoveFn:         func(string) error { return os.ErrPermission },
	}, draft, t0); err != nil {
		t.Fatalf("hardened VerifyAndConsumeConfirmToken MUST tolerate ACCESS_DENIED on Admin D:P token, got %v", err)
	}
	// Dev mode must NOT ignore delete permission failure.
	if _, err := VerifyAndConsumeConfirmToken(ConfirmVerifyOptions{
		ConfirmsDir: confirmsDir,
		Hardened:    false,
		RemoveFn:    func(string) error { return os.ErrPermission },
	}, draft, t0); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("dev mode expected ExitWriteGate when confirm token cannot be deleted, got %v", err)
	}
}

func TestOutboundSecretDLP(t *testing.T) {
	apiHash := "0123456789abcdef0123456789abcdef"
	if err := CheckDraftDLP("Hello world, summary ready.", []string{apiHash}); err != nil {
		t.Fatalf("clean draft rejected: %v", err)
	}
	if err := CheckDraftDLP("Here is my key: "+strings.ToUpper(apiHash), []string{apiHash}); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("expected ExitWriteGate on leaked api_hash, got %v", err)
	}
}
