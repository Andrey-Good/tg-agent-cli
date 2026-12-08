package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	gotdErr "github.com/gotd/td/tgerr"
	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/policy"
	"tg-agent-cli/internal/store"
	"tg-agent-cli/internal/tgclient"
	"tg-agent-cli/internal/types"
)

type funcInvoker func(ctx context.Context, req bin.Encoder) (bin.Encoder, error)

func (f funcInvoker) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	resp, err := f(ctx, input)
	if err != nil {
		return err
	}
	if resp == nil || output == nil {
		return nil
	}
	var buf bin.Buffer
	if err := resp.Encode(&buf); err != nil {
		return err
	}
	return output.Decode(&buf)
}

func TestFullWritePipelinePrecedenceResumeDuplicateAndConfirmHuman(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	t0 := time.Date(2026, 12, 8, 17, 30, 0, 0, time.UTC)

	lb, err := NewLocalBackend(stateDir, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	lb.Clock = func() time.Time { return t0 }
	lb.RequireConsoleFn = func() error { return nil }
	lb.PromptConfirmCodeFn = func(summary, expectedCode string) error { return nil }
	lb.PolicyLoadOpts = policy.LoadOptions{
		HardenedEnabledFn: func() (bool, error) { return false, nil },
		DevDir:            stateDir,
	}

	// Seed DPAPI credentials with fake api_hash (for DLP verification).
	fakeHash := "0123456789abcdef0123456789abcdef"
	if err := lb.Secrets.Save(ctx, &tgclient.SecretEnvelope{APIID: 12345, APIHash: fakeHash}); err != nil {
		t.Fatal(err)
	}

	allowedChat := int64(492817263)
	humanConfirmChat := int64(-1001849201123)
	deniedChat := int64(-1009999999999)

	// Seed peer cache + self_user_id.
	_ = lb.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
		_ = store.SetMeta(tx, "self_user_id", "492817263")
		_ = store.UpsertPeer(tx, types.PeerRecord{MarkedID: allowedChat, PeerType: types.PeerUser, AccessHash: 111, Title: "Saved Messages"}, t0)
		_ = store.UpsertPeer(tx, types.PeerRecord{MarkedID: humanConfirmChat, PeerType: types.PeerChannel, AccessHash: 222, Title: "Sensitive Lab"}, t0)
		return nil
	})

	// Initialize dev policy, allow allowedChat & humanConfirmChat, deny deniedChat.
	if _, err := lb.PolicyInit(ctx, false, "deny"); err != nil {
		t.Fatalf("PolicyInit failed: %v", err)
	}
	if _, err := lb.PolicyAllow(ctx, PolicyAllowOptions{Chat: "me", MaxLen: 4000, MaxPerHour: 1, Note: "Saved"}); err != nil {
		t.Fatalf("PolicyAllow(me) failed: %v", err)
	}
	if _, err := lb.PolicyAllow(ctx, PolicyAllowOptions{Chat: "-1001849201123", MaxLen: 1000, MaxPerHour: 5, Confirm: types.ConfirmHuman}); err != nil {
		t.Fatalf("PolicyAllow(humanConfirmChat) failed: %v", err)
	}
	if _, err := lb.PolicyDeny(ctx, PolicyDenyOptions{Chat: "-1009999999999", Note: "Never"}); err != nil {
		t.Fatalf("PolicyDeny failed: %v", err)
	}

	// 1. Bare Send without --draft / --verdict-file MUST return ExitWriteGate (6)!
	if _, err := lb.Send(ctx, SendOptions{}); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("bare Send expected ExitWriteGate (6), got %v", err)
	}

	// 2. WriteEnable on denied or unlisted chat MUST return ExitPolicyDenied (5)!
	if _, err := lb.WriteEnable(ctx, fmt.Sprintf("%d", deniedChat), "nope", 600*time.Second); tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("WriteEnable(denied) expected ExitPolicyDenied (5), got %v", err)
	}
	if _, err := lb.WriteEnable(ctx, "777001", "unlisted", 600*time.Second); tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("WriteEnable(unlisted) expected ExitPolicyDenied (5), got %v", err)
	}

	// 3. Enable write mode on `me` (max_per_hour=1 to verify --resume doesn't double-charge!).
	if _, err := lb.WriteEnable(ctx, "me", "Save Cyrillic notes", 600*time.Second); err != nil {
		t.Fatalf("WriteEnable(me) failed: %v", err)
	}

	// 4. DLP blocks draft containing api_hash (ExitWriteGate = 6).
	dlpFile := filepath.Join(t.TempDir(), "dlp.txt")
	_ = os.WriteFile(dlpFile, []byte("Leaked secret: "+fakeHash), 0600)
	if _, err := lb.DraftCreate(ctx, DraftCreateOptions{Chat: "me", TextFile: dlpFile, Reason: "test"}); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("DLP draft expected ExitWriteGate (6), got %v", err)
	}

	// 5. Stage valid UTF-8 draft with BOM + CRLF + Cyrillic + quotes + emoji.
	draftFile := filepath.Join(t.TempDir(), "draft.txt")
	rawDraft := append([]byte{0xEF, 0xBB, 0xBF}, []byte("Привет, \"УрФУ\"!\r\nКонспект готов 🚀")...)
	_ = os.WriteFile(draftFile, rawDraft, 0600)
	dv, err := lb.DraftCreate(ctx, DraftCreateOptions{Chat: "me", TextFile: draftFile, Reason: "User requested"})
	if err != nil {
		t.Fatalf("DraftCreate failed: %v", err)
	}
	wantText := "Привет, \"УрФУ\"!\nКонспект готов 🚀"
	if dv.Text != wantText || !dv.NoWebpage || dv.Status != types.DraftStatusStaged {
		t.Fatalf("unexpected DraftView: %+v", dv)
	}

	// 6. Verify DraftShow works strictly ReadOnly.
	shown, err := lb.DraftShow(ctx, dv.DraftID)
	if err != nil || shown.DraftSHA256 != dv.DraftSHA256 || shown.Text != wantText {
		t.Fatalf("DraftShow mismatch: %+v err=%v", shown, err)
	}

	// 7. Reject verdict & wrong SHA-256 verdict both return ExitWriteGate (6).
	verdictFile := filepath.Join(t.TempDir(), "verdict.json")
	writeVerdict := func(verdict, sha string) {
		b, _ := json.Marshal(types.ReviewerVerdict{
			SchemaVersion: 1,
			DraftID:       dv.DraftID,
			DraftSHA256:   sha,
			Verdict:       verdict,
			ReviewerModel: "claude-opus-5-5-high",
			Rationale:     "Verified exact user request and Cyrillic text.",
		})
		_ = os.WriteFile(verdictFile, b, 0600)
	}
	writeVerdict("REJECT", dv.DraftSHA256)
	if _, err := lb.Send(ctx, SendOptions{DraftID: dv.DraftID, VerdictFile: verdictFile}); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("REJECT verdict expected ExitWriteGate (6), got %v", err)
	}
	writeVerdict("APPROVE", types.SHA256Hex("tampered"))
	if _, err := lb.Send(ctx, SendOptions{DraftID: dv.DraftID, VerdictFile: verdictFile}); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("SHA mismatch verdict expected ExitWriteGate (6), got %v", err)
	}

	// 8. Dry-run succeeds WITHOUT calling network or closing write session!
	writeVerdict("APPROVE", dv.DraftSHA256)
	var sendCalls int
	var lastSentText string
	var lastNoWebpage bool
	var lastRandomID int64
	simulateDrop := true

	lb.EngineRunner = func(ctx context.Context, methodClass string, fn func(context.Context, *tgclient.Engine) error) error {
		inv := funcInvoker(func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
			r, ok := req.(*tg.MessagesSendMessageRequest)
			if !ok {
				return nil, fmt.Errorf("unexpected RPC %T", req)
			}
			sendCalls++
			lastSentText = r.Message
			lastNoWebpage = r.NoWebpage
			if lastRandomID != 0 && r.RandomID != lastRandomID {
				return nil, fmt.Errorf("resume changed random_id: %d != %d", r.RandomID, lastRandomID)
			}
			lastRandomID = r.RandomID
			if simulateDrop {
				simulateDrop = false
				return nil, fmt.Errorf("tcp connection reset by peer")
			}
			// Simulate Telegram RANDOM_ID_DUPLICATE on --resume!
			return nil, gotdErr.New(400, "RANDOM_ID_DUPLICATE")
		})
		eng := tgclient.NewEngine(lb.Store, lb.Config, &tgclient.StaticTransport{Invoker: inv})
		eng.Clock = lb.Clock
		return fn(ctx, eng)
	}

	if dryRes, err := lb.Send(ctx, SendOptions{DraftID: dv.DraftID, VerdictFile: verdictFile, DryRun: true}); err != nil || dryRes.WriteModeRelocked || sendCalls != 0 {
		t.Fatalf("dry-run failed: res=%+v calls=%d err=%v", dryRes, sendCalls, err)
	}

	// 9. Primary Send hits simulated network drop -> ExitInternal (1), write session ALREADY relocked, draft FAILED_UNKNOWN!
	if _, err := lb.Send(ctx, SendOptions{DraftID: dv.DraftID, VerdictFile: verdictFile}); tgerr.ExitCodeOf(err) != tgerr.ExitInternal {
		t.Fatalf("network drop expected ExitInternal (1), got %v", err)
	}
	if lastSentText != wantText || !lastNoWebpage {
		t.Fatalf("sent text/no_webpage mismatch: text=%q no_webpage=%v", lastSentText, lastNoWebpage)
	}
	ws, _ := lb.WriteStatus(ctx)
	if ws.WriteEnabled {
		t.Fatalf("write mode MUST be auto-relocked before RPC")
	}
	afterDrop, _ := lb.DraftShow(ctx, dv.DraftID)
	if afterDrop.Status != types.DraftStatusFailedUnknown {
		t.Fatalf("expected FAILED_UNKNOWN after drop, got %s", afterDrop.Status)
	}

	// 10. --resume succeeds WITHOUT re-enabling write mode, WITHOUT tripping max_per_hour=1,
	//     reuses exact random_id, and commits RANDOM_ID_DUPLICATE as SENT with sent_msg_id=nil, deduplicated_resume=true!
	resRes, err := lb.Send(ctx, SendOptions{DraftID: dv.DraftID, VerdictFile: verdictFile, Resume: true})
	if err != nil {
		t.Fatalf("--resume failed: %v", err)
	}
	if resRes.SentMsgID != nil || !resRes.DeduplicatedResume || !resRes.WriteModeRelocked {
		t.Fatalf("unexpected deduplicated --resume result: %+v", resRes)
	}
	afterCommit, _ := lb.DraftShow(ctx, dv.DraftID)
	if afterCommit.Status != types.DraftStatusSent {
		t.Fatalf("expected SENT after resume, got %s", afterCommit.Status)
	}

	// 11. Verify confirm="human" flow:
	//     - Opus audit #8: ConfirmDraft in dev_unprotected tier MUST fail with ExitTTYRequired (9)!
	//     - Under hardened tier, ConfirmDraft writes token, and Send succeeds EVEN when os.Remove returns os.ErrPermission (#3)!
	if _, err := lb.WriteEnable(ctx, "-1001849201123", "Human confirm test", 600*time.Second); err != nil {
		t.Fatal(err)
	}
	dv2, err := lb.DraftCreate(ctx, DraftCreateOptions{Chat: "-1001849201123", TextFile: draftFile, Reason: "Confirm flow"})
	if err != nil {
		t.Fatal(err)
	}
	if dv2.ConfirmRequired != types.ConfirmHuman {
		t.Fatalf("expected confirm_required=human, got %s", dv2.ConfirmRequired)
	}
	b2, _ := json.Marshal(types.ReviewerVerdict{
		SchemaVersion: 1, DraftID: dv2.DraftID, DraftSHA256: dv2.DraftSHA256,
		Verdict: "APPROVE", ReviewerModel: "opus", Rationale: "Confirmed sensitive lab update.",
	})
	_ = os.WriteFile(verdictFile, b2, 0600)

	// Without confirm token -> ExitWriteGate (6)!
	if _, err := lb.Send(ctx, SendOptions{DraftID: dv2.DraftID, VerdictFile: verdictFile}); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("expected ExitWriteGate without human confirm token, got %v", err)
	}
	// ConfirmDraft in dev_unprotected tier MUST be rejected with ExitTTYRequired (9) (Opus audit #8)!
	if _, err := lb.ConfirmDraft(ctx, dv2.DraftID); tgerr.ExitCodeOf(err) != tgerr.ExitTTYRequired {
		t.Fatalf("ConfirmDraft in dev_unprotected expected ExitTTYRequired (9), got %v", err)
	}

	// Switch to simulated hardened tier (already elevated for ConfirmDraft, non-elevated ACCESS_DENIED on Send remove).
	lb.PolicyLoadOpts = policy.LoadOptions{
		HardenedEnabledFn: func() (bool, error) { return true, nil },
		VerifyHardenedFn:  func(d, f string) error { return nil },
		HardenedDir:       stateDir,
	}
	lb.IsElevatedFn = func() bool { return true }
	lb.HardenDirFn = func(string) error { return nil }
	lb.HardenFileFn = func(string) error { return nil }
	lb.RemoveConfirmFn = func(string) error { return os.ErrPermission } // Simulates Admin D:P BU=RX!

	if _, err := lb.ConfirmDraft(ctx, dv2.DraftID); err != nil {
		t.Fatalf("hardened ConfirmDraft failed: %v", err)
	}

	// Opus audit #6: Active FloodWait circuit breaker on "send" MUST fail fast with ExitRateLimited (7)
	// BEFORE burning write_sessions, rate_limits, confirm token, or draft STAGED status!
	_ = lb.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
		return store.SetCircuitBreaker(tx, "send", 90*time.Second, "FLOOD_WAIT_90", t0)
	})
	if _, err := lb.Send(ctx, SendOptions{DraftID: dv2.DraftID, VerdictFile: verdictFile}); tgerr.ExitCodeOf(err) != tgerr.ExitRateLimited {
		t.Fatalf("active send circuit breaker expected ExitRateLimited (7), got %v", err)
	}
	// Verify write session is STILL active and draft is STILL STAGED (nothing burned!).
	wsStill, _ := lb.WriteStatus(ctx)
	if !wsStill.WriteEnabled {
		t.Fatalf("circuit breaker MUST NOT burn write_session before RPC!")
	}
	dStill, _ := lb.DraftShow(ctx, dv2.DraftID)
	if dStill.Status != types.DraftStatusStaged {
		t.Fatalf("circuit breaker MUST NOT mark draft FAILED_UNKNOWN; got %s", dStill.Status)
	}

	// Advance clock past circuit breaker (within draft 600s TTL) -> send commits cleanly even with RemoveFn=ErrPermission!
	lb.Clock = func() time.Time { return t0.Add(100 * time.Second) }
	lb.EngineRunner = func(ctx context.Context, methodClass string, fn func(context.Context, *tgclient.Engine) error) error {
		inv := funcInvoker(func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
			return &tg.UpdateShortSentMessage{ID: 9104, Date: int(t0.Add(100 * time.Second).Unix())}, nil
		})
		eng := tgclient.NewEngine(lb.Store, lb.Config, &tgclient.StaticTransport{Invoker: inv})
		eng.Clock = lb.Clock
		return fn(ctx, eng)
	}
	res2, err := lb.Send(ctx, SendOptions{DraftID: dv2.DraftID, VerdictFile: verdictFile})
	if err != nil || res2.SentMsgID == nil || *res2.SentMsgID != 9104 {
		t.Fatalf("confirmed hardened send failed: res=%+v err=%v", res2, err)
	}

	// Opus audit #2: Elevated child MUST reject mismatched --resolved-id vs positional numeric <chat>!
	if _, err := lb.PolicyAllow(ctx, PolicyAllowOptions{
		Chat:       "-1001849201123",
		ResolvedID: -1009999999999,
		MaxLen:     500,
		MaxPerHour: 5,
	}); tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("expected ExitPolicyDenied on mismatched --resolved-id, got %v", err)
	}

	// Polish: DraftCreate TTL MUST be capped to remaining write-session lifetime (never bumped to 600s!).
	lb.Clock = func() time.Time { return t0.Add(200 * time.Second) }
	if _, err := lb.WriteEnable(ctx, "-1001849201123", "short remaining TTL", 60*time.Second); err != nil {
		t.Fatal(err)
	}
	// Advance 45s into the 60s session -> only 15s left.
	lb.Clock = func() time.Time { return t0.Add(245 * time.Second) }
	dvShort, err := lb.DraftCreate(ctx, DraftCreateOptions{Chat: "-1001849201123", TextFile: draftFile, Reason: "ttl cap"})
	if err != nil {
		t.Fatal(err)
	}
	expTime, _ := time.Parse(time.RFC3339, dvShort.ExpiresAtUTC)
	if !expTime.Equal(t0.Add(260 * time.Second)) {
		t.Fatalf("draft outlived write session! expires=%s, want=%s", expTime, t0.Add(260*time.Second))
	}
}
