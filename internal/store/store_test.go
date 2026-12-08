package store

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
)

func TestOpenReadOnlyMissingFileDoesNotCreateFiles(t *testing.T) {
	dir := t.TempDir()
	st := New(dir, 2*time.Second)
	ctx := context.Background()

	err := st.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		if tx != nil {
			t.Fatalf("expected nil tx when state.bolt does not exist")
		}
		if _, ok, err := GetPeer(tx, 123); err != nil || ok {
			t.Fatalf("GetPeer on nil tx = (%v, %v)", ok, err)
		}
		if sessions, err := ListActiveWriteSessions(tx, time.Now()); err != nil || len(sessions) != 0 {
			t.Fatalf("ListActiveWriteSessions on nil tx = (%v, %v)", sessions, err)
		}
		if c, g, err := CountSendsLastHour(tx, 123, time.Now()); err != nil || c != 0 || g != 0 {
			t.Fatalf("CountSendsLastHour on nil tx = (%d, %d, %v)", c, g, err)
		}
		if _, err := GetDraft(tx, "drf_0123456789abcdef", time.Now()); tgerr.ExitCodeOf(err) != tgerr.ExitNotFound {
			t.Fatalf("GetDraft on nil tx expected ExitNotFound, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithReadOnly failed: %v", err)
	}

	if _, err := os.Stat(st.DBPath()); !os.IsNotExist(err) {
		t.Fatalf("OpenReadOnly must not create state.bolt")
	}
	if _, err := os.Stat(st.LockPath()); !os.IsNotExist(err) {
		t.Fatalf("OpenReadOnly must not create state.lock")
	}
}

func TestConcurrentOpenReadOnlyReaders(t *testing.T) {
	dir := t.TempDir()
	st := New(dir, 5*time.Second)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)

	// Seed a draft.
	var draftID string
	if err := st.WithWrite(ctx, func(tx *bolt.Tx) error {
		d, err := CreateDraft(tx, CreateDraftInput{
			ChatID:  492817263,
			Reason:  "read-only concurrency test",
			RawText: []byte("Привет!"),
			TTL:     10 * time.Minute,
		}, now)
		if err != nil {
			return err
		}
		draftID = d.DraftID
		return nil
	}); err != nil {
		t.Fatalf("seed WithWrite failed: %v", err)
	}

	// Launch 10 concurrent OpenReadOnly sessions simultaneously (simulates concurrent `tg draft show`).
	const readers = 10
	var wg sync.WaitGroup
	errs := make(chan error, readers)
	ready := make(chan struct{})
	var openWG sync.WaitGroup
	openWG.Add(readers)

	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sess, err := st.OpenReadOnly(ctx)
			openWG.Done()
			if err != nil {
				errs <- err
				return
			}
			defer sess.Close()
			<-ready
			err = sess.DB().View(func(tx *bolt.Tx) error {
				d, err := GetDraft(tx, draftID, now)
				if err != nil {
					return err
				}
				if d.Text != "Привет!" {
					t.Errorf("unexpected draft text %q", d.Text)
				}
				return nil
			})
			if err != nil {
				errs <- err
			}
		}()
	}

	openWG.Wait()
	close(ready)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent OpenReadOnly error: %v", err)
	}
}

func TestPeerStoreMinProtectionUsernamesAndMigration(t *testing.T) {
	dir := t.TempDir()
	st := New(dir, 2*time.Second)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	channelID := int64(-1001849201123)
	basicChatID := int64(-555444)

	if err := st.WithWrite(ctx, func(tx *bolt.Tx) error {
		// 1. Store full channel peer with primary + multiple Usernames[].
		if err := UpsertPeer(tx, types.PeerRecord{
			MarkedID:    channelID,
			PeerType:    types.PeerChannel,
			AccessHash:  998877665544,
			IsMin:       false,
			Username:    "@ArXiv_CS_LG",
			Usernames:   []string{"arxiv_mirror", "ML_Papers"},
			Title:       "arXiv cs.LG",
			IsBroadcast: true,
		}, t0); err != nil {
			return err
		}

		// 2. Incoming min=true object MUST NOT overwrite full access_hash.
		if err := UpsertPeer(tx, types.PeerRecord{
			MarkedID:   channelID,
			PeerType:   types.PeerChannel,
			AccessHash: 111111, // bogus min access_hash
			IsMin:      true,
			Title:      "arXiv cs.LG (updated)",
		}, t0.Add(time.Minute)); err != nil {
			return err
		}

		// 3. First-time min=true user stores IsMin=true, later full update upgrades it.
		if err := UpsertPeer(tx, types.PeerRecord{
			MarkedID:   777001,
			PeerType:   types.PeerUser,
			AccessHash: 222222,
			IsMin:      true,
			Title:      "Min User",
		}, t0); err != nil {
			return err
		}

		// 4. Record basic-group -> supergroup migration cleanly.
		if err := UpsertPeer(tx, types.PeerRecord{
			MarkedID:     basicChatID,
			PeerType:     types.PeerChat,
			Title:        "Old Study Group",
			MigratedToID: channelID,
		}, t0); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Verify read-only assertions.
	if err := st.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		ch, ok, err := GetPeer(tx, channelID)
		if err != nil || !ok {
			t.Fatalf("GetPeer(channel) = (%v, %v)", ok, err)
		}
		if ch.AccessHash != 998877665544 || ch.IsMin {
			t.Fatalf("min=true corrupted full peer: AccessHash=%d IsMin=%v", ch.AccessHash, ch.IsMin)
		}
		if ch.Title != "arXiv cs.LG (updated)" {
			t.Fatalf("expected non-secret title update to persist, got %q", ch.Title)
		}

		// All 3 usernames indexed case-insensitively with TTL check.
		for _, h := range []string{"arxiv_cs_lg", "@arxiv_mirror", "ML_PAPERS"} {
			id, fresh, found, err := LookupUsername(tx, h, DefaultUsernameCacheTTL, t0.Add(2*time.Hour))
			if err != nil || !found || !fresh || id != channelID {
				t.Fatalf("LookupUsername(%q) fresh check = (id=%d fresh=%v found=%v err=%v)", h, id, fresh, found, err)
			}
			// After 25 hours, found=true but fresh=false!
			id, fresh, found, err = LookupUsername(tx, h, DefaultUsernameCacheTTL, t0.Add(25*time.Hour))
			if err != nil || !found || fresh || id != channelID {
				t.Fatalf("LookupUsername(%q) stale check = (id=%d fresh=%v found=%v err=%v)", h, id, fresh, found, err)
			}
		}

		// Verify min user marked IsMin=true.
		mu, ok, err := GetPeer(tx, 777001)
		if err != nil || !ok || !mu.IsMin {
			t.Fatalf("expected min user IsMin=true, got %+v", mu)
		}

		// Verify migration recorded cleanly.
		bg, ok, err := GetPeer(tx, basicChatID)
		if err != nil || !ok || bg.MigratedToID != channelID {
			t.Fatalf("expected MigratedToID=%d, got %+v", channelID, bg)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDialogsCacheTTL(t *testing.T) {
	dir := t.TempDir()
	st := New(dir, 2*time.Second)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	if err := st.WithWrite(ctx, func(tx *bolt.Tx) error {
		return SaveDialogsCache(tx, types.DialogsCache{
			FolderID:         0,
			CachedAtUnix:     t0.Unix(),
			WatermarkTopDate: t0.Unix(),
			Complete:         true,
			Entries: []types.DialogEntry{
				{MarkedID: 492817263, FolderID: 0, UnreadCount: 2},
			},
		})
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		c, ok, err := GetDialogsCache(tx, 0)
		if err != nil || !ok || len(c.Entries) != 1 {
			t.Fatalf("GetDialogsCache = (%+v, %v, %v)", c, ok, err)
		}
		if !IsDialogsCacheFresh(c, DefaultDialogsCacheTTL, t0.Add(30*time.Second)) {
			t.Fatalf("expected cache fresh at +30s")
		}
		if IsDialogsCacheFresh(c, DefaultDialogsCacheTTL, t0.Add(61*time.Second)) {
			t.Fatalf("expected cache stale at +61s")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDraftAndWriteSessionFSMAndResume(t *testing.T) {
	dir := t.TempDir()
	st := New(dir, 2*time.Second)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 8, 17, 0, 0, 0, time.UTC)
	chatID := int64(492817263)

	// 1. Validate write session TTL boundaries & open session.
	if err := st.WithWrite(ctx, func(tx *bolt.Tx) error {
		if _, err := SetWriteSession(tx, chatID, "too short", 10*time.Second, t0); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
			t.Fatalf("expected ExitUsage for 10s TTL, got %v", err)
		}
		if _, err := SetWriteSession(tx, chatID, "too long", 3600*time.Second, t0); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
			t.Fatalf("expected ExitUsage for 3600s TTL, got %v", err)
		}
		_, err := SetWriteSession(tx, chatID, "Save summary", DefaultWriteSessionTTL, t0)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Create draft with BOM + CRLF + Cyrillic + emoji surrogate pair.
	rawText := append([]byte{0xEF, 0xBB, 0xBF}, []byte("Привет!\r\nСтрока 2 🚀")...)
	var draft *types.DraftRecord
	if err := st.WithWrite(ctx, func(tx *bolt.Tx) error {
		var err error
		draft, err = CreateDraft(tx, CreateDraftInput{
			ChatID:     chatID,
			ChatHandle: "me",
			ChatTitle:  "Saved Messages",
			Reason:     "User asked to save notes",
			RawText:    rawText,
			NoWebpage:  true,
			TTL:        10 * time.Minute,
		}, t0)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	wantText := "Привет!\nСтрока 2 🚀"
	if draft.Text != wantText {
		t.Fatalf("draft.Text = %q, want %q", draft.Text, wantText)
	}
	if draft.UTF16Len != types.UTF16Len(wantText) || draft.UTF16Len != 19 {
		t.Fatalf("draft.UTF16Len = %d, want 19", draft.UTF16Len)
	}
	if draft.DraftSHA256 != types.SHA256Hex(wantText) {
		t.Fatalf("draft.DraftSHA256 mismatch")
	}
	if draft.RandomID == 0 || draft.Status != types.DraftStatusStaged {
		t.Fatalf("unexpected draft initial state: random_id=%d status=%s", draft.RandomID, draft.Status)
	}

	// 3. Primary BeginSend: auto-relocks write session BEFORE RPC, transitions STAGED->IN_FLIGHT, charges 1 rate slot.
	var firstRandID int64
	if err := st.WithWrite(ctx, func(tx *bolt.Tx) error {
		rec, err := BeginSend(tx, draft.DraftID, false, t0.Add(time.Minute))
		if err != nil {
			return err
		}
		firstRandID = rec.RandomID
		if rec.Status != types.DraftStatusInFlight {
			t.Fatalf("expected IN_FLIGHT, got %s", rec.Status)
		}
		// Write session MUST already be deleted (auto-relock).
		if _, active, err := GetActiveWriteSession(tx, chatID, t0.Add(time.Minute)); err != nil || active {
			t.Fatalf("expected write_session auto-relocked before RPC, active=%v err=%v", active, err)
		}
		// Rate limit count MUST be (1, 1).
		cc, gc, err := CountSendsLastHour(tx, chatID, t0.Add(time.Minute))
		if err != nil || cc != 1 || gc != 1 {
			t.Fatalf("expected counts (1,1), got (%d,%d) err=%v", cc, gc, err)
		}
		// Concurrent duplicate primary send MUST fail with ExitWriteGate.
		if _, err := BeginSend(tx, draft.DraftID, false, t0.Add(time.Minute)); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
			t.Fatalf("expected ExitWriteGate on concurrent second send, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 4. Simulate network drop -> FAILED_UNKNOWN, then --resume succeeds WITHOUT active write session and WITHOUT double-charging rate limit!
	if err := st.WithWrite(ctx, func(tx *bolt.Tx) error {
		if _, err := MarkDraftFailedUnknown(tx, draft.DraftID); err != nil {
			return err
		}
		rec, err := BeginSend(tx, draft.DraftID, true, t0.Add(2*time.Minute))
		if err != nil {
			return err
		}
		if rec.RandomID != firstRandID {
			t.Fatalf("resume changed random_id: got %d, want %d", rec.RandomID, firstRandID)
		}
		cc, gc, err := CountSendsLastHour(tx, chatID, t0.Add(2*time.Minute))
		if err != nil || cc != 1 || gc != 1 {
			t.Fatalf("resume double-charged rate limit: got (%d,%d), want (1,1)", cc, gc)
		}
		// Deduplicated RANDOM_ID_DUPLICATE commits SENT with sent_msg_id=nil.
		sent, err := MarkDraftSent(tx, draft.DraftID, nil)
		if err != nil {
			return err
		}
		if sent.Status != types.DraftStatusSent || sent.SentMsgID != nil {
			t.Fatalf("unexpected committed deduplicated draft: %+v", sent)
		}
		// Attempting resume on already SENT draft MUST fail with ExitWriteGate.
		if _, err := BeginSend(tx, draft.DraftID, true, t0.Add(3*time.Minute)); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
			t.Fatalf("expected ExitWriteGate resuming SENT draft, got %v", err)
		}

		// 5. DiscardDraft transitions STAGED -> DISCARDED and blocks BeginSend.
		d2, err := CreateDraft(tx, CreateDraftInput{
			ChatID:  chatID,
			Reason:  "discard test",
			RawText: []byte("temp draft"),
			TTL:     5 * time.Minute,
		}, t0)
		if err != nil {
			return err
		}
		if _, err := DiscardDraft(tx, d2.DraftID, t0.Add(time.Minute)); err != nil {
			return err
		}
		if _, err := BeginSend(tx, d2.DraftID, false, t0.Add(time.Minute)); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
			t.Fatalf("expected ExitWriteGate on discarded draft, got %v", err)
		}

		// 6. Expired draft transitions to EXPIRED and blocks BeginSend.
		d3, err := CreateDraft(tx, CreateDraftInput{
			ChatID:  chatID,
			Reason:  "expiry test",
			RawText: []byte("expiring draft"),
			TTL:     2 * time.Minute,
		}, t0)
		if err != nil {
			return err
		}
		gotExp, err := GetDraft(tx, d3.DraftID, t0.Add(3*time.Minute))
		if err != nil || gotExp.Status != types.DraftStatusExpired {
			t.Fatalf("expected EXPIRED view on GetDraft past TTL, got %+v err=%v", gotExp, err)
		}
		if _, err := BeginSend(tx, d3.DraftID, false, t0.Add(3*time.Minute)); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
			t.Fatalf("expected ExitWriteGate on expired draft, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSlidingRateLimitsCircuitBreakerAndResolveBudget(t *testing.T) {
	dir := t.TempDir()
	st := New(dir, 2*time.Second)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 8, 23, 30, 0, 0, time.UTC)

	if err := st.WithWrite(ctx, func(tx *bolt.Tx) error {
		// Record 2 sends for chat A and 1 send for chat B at t0.
		if err := RecordSendTimestamp(tx, 100, t0); err != nil {
			return err
		}
		if err := RecordSendTimestamp(tx, 100, t0.Add(10*time.Minute)); err != nil {
			return err
		}
		if err := RecordSendTimestamp(tx, 200, t0.Add(20*time.Minute)); err != nil {
			return err
		}

		// At t0+30m: chat 100 = 2, global = 3.
		cc, gc, err := CountSendsLastHour(tx, 100, t0.Add(30*time.Minute))
		if err != nil || cc != 2 || gc != 3 {
			t.Fatalf("at +30m got (%d,%d), want (2,3)", cc, gc)
		}
		// At t0+65m: first send at t0 expired -> chat 100 = 1, global = 2.
		cc, gc, err = CountSendsLastHour(tx, 100, t0.Add(65*time.Minute))
		if err != nil || cc != 1 || gc != 2 {
			t.Fatalf("at +65m got (%d,%d), want (1,2)", cc, gc)
		}

		// Persistent FloodWait circuit breaker (INV-FLOOD-01).
		if err := SetCircuitBreaker(tx, "read", 90*time.Second, "FLOOD_WAIT_90", t0); err != nil {
			return err
		}
		blocked, retry, err := CheckCircuitBreaker(tx, "read", t0.Add(10*time.Second))
		if err != nil || !blocked || retry != 80 {
			t.Fatalf("expected blocked=true retry=80, got (%v, %d, %v)", blocked, retry, err)
		}
		blocked, retry, err = CheckCircuitBreaker(tx, "read", t0.Add(91*time.Second))
		if err != nil || blocked || retry != 0 {
			t.Fatalf("expected unblocked after 91s, got (%v, %d, %v)", blocked, retry, err)
		}

		// Daily resolve budget (limit = 2/day).
		rem, err := ConsumeResolveBudget(tx, 2, t0)
		if err != nil || rem != 1 {
			t.Fatalf("1st resolve = (%d, %v), want (1, nil)", rem, err)
		}
		rem, err = ConsumeResolveBudget(tx, 2, t0)
		if err != nil || rem != 0 {
			t.Fatalf("2nd resolve = (%d, %v), want (0, nil)", rem, err)
		}
		if _, err := ConsumeResolveBudget(tx, 2, t0); tgerr.ExitCodeOf(err) != tgerr.ExitRateLimited {
			t.Fatalf("3rd resolve same UTC day expected ExitRateLimited (7), got %v", err)
		}
		// Next UTC day resets budget!
		rem, err = ConsumeResolveBudget(tx, 2, t0.Add(time.Hour))
		if err != nil || rem != 1 {
			t.Fatalf("next UTC day resolve = (%d, %v), want (1, nil)", rem, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAuditLogAppendTailAndSecretRedaction(t *testing.T) {
	dir := t.TempDir()
	st := New(dir, 2*time.Second)
	ctx := context.Background()
	fakeAPIHash := "deadbeef0123456789abcdef01234567"

	for i, evName := range []string{"WRITE_ENABLED", "DRAFT_CREATED", "SEND_COMMITTED"} {
		err := st.AppendAudit(ctx, types.AuditEvent{
			Event:   evName,
			ChatID:  492817263,
			DraftID: "drf_0123456789abcdef",
			Detail:  "attempt " + string(rune('1'+i)) + " leaked=" + fakeAPIHash,
		}, fakeAPIHash)
		if err != nil {
			t.Fatalf("AppendAudit(%s) failed: %v", evName, err)
		}
	}

	raw, err := os.ReadFile(st.AuditPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), fakeAPIHash) {
		t.Fatalf("audit.jsonl leaked secret api_hash to disk!")
	}
	if !strings.Contains(string(raw), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] marker in audit.jsonl")
	}

	tail, err := st.TailAudit(ctx, 2)
	if err != nil {
		t.Fatalf("TailAudit failed: %v", err)
	}
	if len(tail) != 2 || tail[0].Event != "DRAFT_CREATED" || tail[1].Event != "SEND_COMMITTED" {
		t.Fatalf("unexpected TailAudit(2): %+v", tail)
	}
}
