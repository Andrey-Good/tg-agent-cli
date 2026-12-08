package types

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/gotd/td/constant"
	"github.com/gotd/td/tg"

	tgerr "tg-agent-cli/internal/errors"
)

func TestTDLibPeerIDEncodeDecodeAndCollisions(t *testing.T) {
	// Users: +user_id
	uid, err := EncodeUserID(492817263)
	if err != nil || uid != 492817263 {
		t.Fatalf("EncodeUserID = (%d, %v), want (492817263, nil)", uid, err)
	}
	kind, plain, err := DecodePeerID(uid)
	if err != nil || kind != PeerUser || plain != 492817263 {
		t.Fatalf("DecodePeerID(user) = (%q, %d, %v)", kind, plain, err)
	}

	// Basic group chats: -chat_id (including boundary near MaxTDLibChatID)
	for _, rawChat := range []int64{1, 42, 987654321, constant.MaxTDLibChatID} {
		cid, err := EncodeChatID(rawChat)
		if err != nil || cid != -rawChat {
			t.Fatalf("EncodeChatID(%d) = (%d, %v), want (%d, nil)", rawChat, cid, err, -rawChat)
		}
		k, p, err := DecodePeerID(cid)
		if err != nil || k != PeerChat || p != rawChat {
			t.Fatalf("DecodePeerID(chat %d) = (%q, %d, %v)", cid, k, p, err)
		}
	}

	// Channels/supergroups & monoforums: -1000000000000 - channel_id (zero collision with PeerChat!)
	for _, rawCh := range []int64{1, 123456, 1849201123, constant.MaxTDLibChannelID, constant.MinMTProtoMonoforumID} {
		chid, err := EncodeChannelID(rawCh)
		want := -1_000_000_000_000 - rawCh
		if err != nil || chid != want {
			t.Fatalf("EncodeChannelID(%d) = (%d, %v), want (%d, nil)", rawCh, chid, err, want)
		}
		var td constant.TDLibPeerID
		td.Channel(rawCh)
		if int64(td) != chid {
			t.Fatalf("mismatch vs gotd constant.TDLibPeerID: got %d, gotd %d", chid, int64(td))
		}
		k, p, err := DecodePeerID(chid)
		if err != nil || k != PeerChannel || p != rawCh {
			t.Fatalf("DecodePeerID(channel %d) = (%q, %d, %v)", chid, k, p, err)
		}
	}

	// Reject degenerate values and secret-chat reserved range (-1999999999999).
	for _, bad := range []int64{0, -1_000_000_000_000, -1_999_999_999_999} {
		if _, _, err := DecodePeerID(bad); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
			t.Errorf("DecodePeerID(%d): expected ExitUsage, got %v", bad, err)
		}
	}
	if _, err := EncodeUserID(0); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
		t.Errorf("EncodeUserID(0) expected ExitUsage, got %v", err)
	}
	if _, err := EncodeChatID(constant.MaxTDLibChatID + 1); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
		t.Errorf("EncodeChatID(overflow) expected ExitUsage, got %v", err)
	}
	if _, err := EncodeChannelID(-5); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
		t.Errorf("EncodeChannelID(-5) expected ExitUsage, got %v", err)
	}
}

func TestFromTGPeer(t *testing.T) {
	id, kind, err := FromTGPeer(&tg.PeerUser{UserID: 777000})
	if err != nil || id != 777000 || kind != PeerUser {
		t.Fatalf("PeerUser = (%d, %q, %v)", id, kind, err)
	}
	id, kind, err = FromTGPeer(&tg.PeerChat{ChatID: 555})
	if err != nil || id != -555 || kind != PeerChat {
		t.Fatalf("PeerChat = (%d, %q, %v)", id, kind, err)
	}
	id, kind, err = FromTGPeer(&tg.PeerChannel{ChannelID: 1849201123})
	if err != nil || id != -1001849201123 || kind != PeerChannel {
		t.Fatalf("PeerChannel = (%d, %q, %v)", id, kind, err)
	}
	if _, _, err := FromTGPeer(nil); err == nil {
		t.Fatalf("expected error on nil PeerClass")
	}
}

func TestParseChatTarget(t *testing.T) {
	// "me"
	tgt, err := ParseChatTarget("me")
	if err != nil || tgt.Kind != TargetSelf {
		t.Fatalf("ParseChatTarget(me) = (%+v, %v)", tgt, err)
	}
	tgt, err = ParseChatTarget("  ME ")
	if err != nil || tgt.Kind != TargetSelf {
		t.Fatalf("ParseChatTarget(ME) = (%+v, %v)", tgt, err)
	}

	// "@username"
	tgt, err = ParseChatTarget("@ArXiv_CS_LG")
	if err != nil || tgt.Kind != TargetUsername || tgt.Username != "arxiv_cs_lg" {
		t.Fatalf("ParseChatTarget(@ArXiv_CS_LG) = (%+v, %v)", tgt, err)
	}

	// Numeric marked IDs
	tgt, err = ParseChatTarget("-1001849201123")
	if err != nil || tgt.Kind != TargetMarkedID || tgt.MarkedID != -1001849201123 || tgt.PeerKind != PeerChannel {
		t.Fatalf("ParseChatTarget(channel) = (%+v, %v)", tgt, err)
	}
	tgt, err = ParseChatTarget("-4200")
	if err != nil || tgt.Kind != TargetMarkedID || tgt.MarkedID != -4200 || tgt.PeerKind != PeerChat {
		t.Fatalf("ParseChatTarget(chat) = (%+v, %v)", tgt, err)
	}
	tgt, err = ParseChatTarget("492817263")
	if err != nil || tgt.Kind != TargetMarkedID || tgt.MarkedID != 492817263 || tgt.PeerKind != PeerUser {
		t.Fatalf("ParseChatTarget(user) = (%+v, %v)", tgt, err)
	}

	// Invalid inputs
	for _, bad := range []string{"", "   ", "0", "-1000000000000", "@", "@ab", "@bad-name", "@space name", "random_word"} {
		if _, err := ParseChatTarget(bad); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
			t.Errorf("ParseChatTarget(%q): expected ExitUsage, got %v", bad, err)
		}
	}
}

func TestUTF16LenAndNormalizeDraftText(t *testing.T) {
	// Surrogate pairs (emoji) MUST count as 2 UTF-16 code units; Cyrillic BMP counts as 1.
	samples := []struct {
		text string
		want int
	}{
		{"hello", 5},
		{"Привет", 6},
		{"😀", 2},
		{"Привет 🌍!", 6 + 1 + 2 + 1},          // 10 UTF-16 units (not 12 bytes, not 9 runes!)
		{"👨‍👩‍👧‍👦", 11},                     // 4 surrogate pairs (8) + 3 ZWJ (3) = 11 UTF-16 units
		{strings.Repeat("🚀", 2048), 4096},     // Exact Telegram 4096 UTF-16 cap
		{strings.Repeat("🚀", 2049), 4098},     // Exceeds Telegram cap
	}
	for _, s := range samples {
		got := UTF16Len(s.text)
		ref := len(utf16.Encode([]rune(s.text)))
		if got != s.want || got != ref {
			t.Errorf("UTF16Len(%q) = %d (ref %d), want %d", s.text, got, ref, s.want)
		}
	}

	// BOM stripping + CRLF normalization + SHA-256 consistency.
	rawWithBOMAndCRLF := append([]byte{0xEF, 0xBB, 0xBF}, []byte("Строка 1\r\nСтрока 2 🌍\r\n")...)
	clean, err := NormalizeDraftText(rawWithBOMAndCRLF)
	if err != nil {
		t.Fatalf("NormalizeDraftText failed: %v", err)
	}
	wantClean := "Строка 1\nСтрока 2 🌍\n"
	if clean != wantClean {
		t.Fatalf("NormalizeDraftText = %q, want %q", clean, wantClean)
	}
	if SHA256Hex(clean) != SHA256Hex(wantClean) || len(SHA256Hex(clean)) != 64 {
		t.Fatalf("SHA256Hex mismatch: %q", SHA256Hex(clean))
	}

	// Invalid UTF-8 rejected with ExitUsage.
	if _, err := NormalizeDraftText([]byte{0xff, 0xfe, 0xfd}); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
		t.Fatalf("expected ExitUsage on invalid UTF-8, got %v", err)
	}
	// Empty / BOM-only / whitespace-only rejected with ExitUsage.
	for _, empty := range [][]byte{{}, {0xEF, 0xBB, 0xBF}, []byte("   \r\n\t  ")} {
		if _, err := NormalizeDraftText(empty); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
			t.Fatalf("expected ExitUsage on empty draft %x, got %v", empty, err)
		}
	}
}

func TestParseAndValidateVerdictAndSendResultNullJSON(t *testing.T) {
	validJSON := `{
		"schema_version": 1,
		"draft_id": "drf_8a3f91c04b12e701",
		"draft_sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"verdict": "APPROVE",
		"reviewer_model": "claude-opus-5-5-high",
		"rationale": "Matches explicit user prompt in current turn; target is Saved Messages."
	}`
	v, err := ParseAndValidateVerdict([]byte(validJSON))
	if err != nil {
		t.Fatalf("valid verdict rejected: %v", err)
	}
	if v.Verdict != "APPROVE" || v.DraftID != "drf_8a3f91c04b12e701" {
		t.Fatalf("unexpected parsed verdict: %+v", v)
	}

	// Unknown fields MUST be rejected (additionalProperties: false).
	withExtra := strings.Replace(validJSON, `"APPROVE",`, `"APPROVE", "extra": true,`, 1)
	if _, err := ParseAndValidateVerdict([]byte(withExtra)); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("expected ExitWriteGate on unknown field, got %v", err)
	}
	// Short rationale (<10 chars) MUST be rejected.
	shortRat := strings.Replace(validJSON, "Matches explicit user prompt in current turn; target is Saved Messages.", "ok", 1)
	if _, err := ParseAndValidateVerdict([]byte(shortRat)); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("expected ExitWriteGate on short rationale, got %v", err)
	}
	// Bad draft_id pattern MUST be rejected.
	badID := strings.Replace(validJSON, "drf_8a3f91c04b12e701", "draft_123", 1)
	if _, err := ParseAndValidateVerdict([]byte(badID)); tgerr.ExitCodeOf(err) != tgerr.ExitWriteGate {
		t.Fatalf("expected ExitWriteGate on invalid draft_id, got %v", err)
	}

	// SendResult with nil SentMsgID MUST serialize explicit `"sent_msg_id":null` (ICD §5.3).
	res := SendResult{
		DraftID:            "drf_8a3f91c04b12e701",
		ChatID:             492817263,
		SentMsgID:          nil,
		DateISO:            "2026-12-08T17:36:11Z",
		WriteModeRelocked:  true,
		DeduplicatedResume: true,
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"sent_msg_id":null`) {
		t.Fatalf("expected explicit sent_msg_id:null in SendResult JSON, got %s", string(b))
	}
}
