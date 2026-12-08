package format

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
)

func strPtr(s string) *string { return &s }
func intPtr(i int) *int       { return &i }
func int64Ptr(i int64) *int64 { return &i }

func TestEscapeCompactAllForbiddenControlBidiAndZeroWidthChars(t *testing.T) {
	// Test backslash, LF, CR (removed), TAB, C0 (NUL, ESC), DEL, C1 (0x80, NEL 0x85, 0x9F),
	// LS (2028), PS (2029), Bidi (061C, 200E, 200F, 202A..202E, 2066..2069),
	// Zero-Width & invisible smuggling chars (00AD, 034F, 115F, 1160, 180E, 200B..200D, 2060, 3164, FEFF, FFF9..FFFB, E0001..E007F).
	input := "a\\b\r\nc\td\x00\x1b[31m\x7f\u0080\u0085\u009f\u00ad\u034f\u061c\u115f\u1160\u180e\u200b\u200c\u200d\u200e\u200f\u2028\u2029\u202a\u202e\u2060\u2066\u2069\u3164\ufeff\ufff9\ufffb\U000e0001\U000e0041\U000e007fПривет"
	got := EscapeCompact(input)

	// Output MUST be strictly single-line with zero raw CR/LF/TAB/control/bidi/ZW/tag runes.
	if strings.ContainsAny(got, "\r\n\t\x00\x1b\x7f") {
		t.Fatalf("escaped string still contains raw control characters: %q", got)
	}
	for _, r := range got {
		if shouldEscapeRune(r) {
			t.Fatalf("escaped string still contains forbidden rune U+%04X", r)
		}
	}

	wantSubstrings := []string{
		`a\\b\nc\td`,
		`\u0000`,
		`\u001b[31m`,
		`\u007f`,
		`\u0080`,
		`\u0085`,
		`\u009f`,
		`\u00ad`,
		`\u034f`,
		`\u061c`,
		`\u115f`,
		`\u1160`,
		`\u180e`,
		`\u200b`,
		`\u200c`,
		`\u200d`,
		`\u200e`,
		`\u200f`,
		`\u2028`,
		`\u2029`,
		`\u202a`,
		`\u202e`,
		`\u2060`,
		`\u2066`,
		`\u2069`,
		`\u3164`,
		`\ufeff`,
		`\ufff9`,
		`\ufffb`,
		`\U000e0001`,
		`\U000e0041`,
		`\U000e007f`,
		`Привет`,
	}
	for _, sub := range wantSubstrings {
		if !strings.Contains(got, sub) {
			t.Errorf("escaped output %q missing expected escape %q", got, sub)
		}
	}
}

func TestFormatMessagesCompactMatchesICDAndNoDuplicateMediaID(t *testing.T) {
	msgs := []types.Message{
		{
			MsgID:        4821,
			DateISO:      "2026-12-08T14:31:05+05:00",
			DateUnix:     1796722265,
			SenderID:     -1001849201123,
			SenderHandle: "@arxiv_cs_lg",
			Text:         "New preprint\nCode released",
			Media: &types.MediaStub{
				Kind:      "doc",
				Filename:  strPtr("2612.04912.pdf"),
				MimeType:  strPtr("application/pdf"),
				SizeBytes: int64Ptr(1887437),
			},
		},
		{
			MsgID:        4822,
			DateISO:      "2026-12-08T14:34:19+05:00",
			DateUnix:     1796722459,
			SenderID:     -1001849201123,
			SenderHandle: "@arxiv_cs_lg",
			ReplyToMsgID: intPtr(4821),
			GroupedID:    int64Ptr(5910293),
			Text:         "Figure 3",
			Media: &types.MediaStub{
				Kind:      "photo",
				Width:     intPtr(1600),
				Height:    intPtr(900),
				SizeBytes: int64Ptr(188416),
			},
		},
		{
			MsgID:        4823,
			DateISO:      "2026-12-08T14:39:02+05:00",
			DateUnix:     1796722742,
			SenderID:     492817263,
			SenderHandle: "@colleague_ai",
			FwdFrom: &types.ForwardInfo{
				FromID:     int64Ptr(-1001222333444),
				FromHandle: "@ml_news",
				FromName:   "ML News",
			},
			Text: "Audio note\u202e",
			Media: &types.MediaStub{
				Kind:        "voice",
				MimeType:    strPtr("audio/ogg"),
				DurationSec: intPtr(42),
				SizeBytes:   int64Ptr(86016),
			},
		},
	}

	var buf bytes.Buffer
	err := FormatMessagesCompact(&buf, msgs, types.ResponseMeta{
		ChatID:   -1001849201123,
		Handle:   "@arxiv_cs_lg",
		Timezone: "+05:00",
	})
	if err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 lines (header + 3 msgs), got %d:\n%s", len(lines), buf.String())
	}

	wantLines := []string{
		`# untrusted_telegram_data scope=msgs chat=-1001849201123 handle=@arxiv_cs_lg tz=+05:00 count=3`,
		`[4821] 2026-12-08T14:31:05+05:00 from=-1001849201123(@arxiv_cs_lg): New preprint\nCode released [media:doc "2612.04912.pdf" application/pdf 1.8MB]`,
		`[4822] 2026-12-08T14:34:19+05:00 from=-1001849201123(@arxiv_cs_lg) (reply->4821): Figure 3 [media:photo 1600x900 184KB album=5910293]`,
		`[4823] 2026-12-08T14:39:02+05:00 from=492817263(@colleague_ai) (fwd<-1001222333444 @ml_news): Audio note\u202e [media:voice 0:42 audio/ogg 84KB]`,
	}
	for i := range wantLines {
		if lines[i] != wantLines[i] {
			t.Errorf("line %d mismatch:\n got: %s\nwant: %s", i, lines[i], wantLines[i])
		}
		if strings.Contains(lines[i], "id=") {
			t.Errorf("line %d contains forbidden duplicate id= inside media stub: %s", i, lines[i])
		}
	}
}

func TestFormatFoldersChatsTopicsAndJSONNDJSON(t *testing.T) {
	// Folders compact (no counts -> '-')
	var fBuf bytes.Buffer
	folders := []types.Folder{
		{ID: 0, Kind: "system", Title: "Main"},
		{ID: 2, Kind: "custom", Title: "AI\nResearch", Peers: intPtr(12), Unread: intPtr(3)},
	}
	if err := FormatFoldersCompact(&fBuf, folders); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(fBuf.String(), "# untrusted_telegram_data scope=folders count=2\n") {
		t.Fatalf("missing untrusted header in folders output:\n%s", fBuf.String())
	}
	if !strings.Contains(fBuf.String(), "0\tsystem\tMain\t-\t-\n") {
		t.Fatalf("missing dash counts in folders output:\n%s", fBuf.String())
	}
	if !strings.Contains(fBuf.String(), "2\tcustom\tAI\\nResearch\t12\t3\n") {
		t.Fatalf("folder title newline was not escaped:\n%s", fBuf.String())
	}

	// JSON success envelope
	var jBuf bytes.Buffer
	cnt := 2
	if err := WriteSuccessJSON(&jBuf, &types.ResponseMeta{
		UntrustedExternalContent: true,
		Count:                    &cnt,
	}, folders); err != nil {
		t.Fatal(err)
	}
	var env map[string]any
	if err := json.Unmarshal(jBuf.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON envelope: %v", err)
	}
	if env["ok"] != true {
		t.Fatalf("expected ok=true, got %v", env["ok"])
	}

	// JSON error envelope
	var eBuf bytes.Buffer
	if err := WriteErrorJSON(&eBuf, tgerr.PolicyDenied("blocked by denylist")); err != nil {
		t.Fatal(err)
	}
	var errEnv types.ErrorEnvelope
	if err := json.Unmarshal(eBuf.Bytes(), &errEnv); err != nil {
		t.Fatalf("invalid error JSON: %v", err)
	}
	if errEnv.OK || errEnv.Error == nil || errEnv.Error.ExitCode != tgerr.ExitPolicyDenied || errEnv.Error.Code != tgerr.CodePolicyDenied {
		t.Fatalf("unexpected ErrorEnvelope: %+v", errEnv)
	}

	// NDJSON encoder (one JSON object per line, no HTML escaping of '<'/'>')
	var ndBuf bytes.Buffer
	if err := WriteNDJSON(&ndBuf, folders); err != nil {
		t.Fatal(err)
	}
	ndLines := strings.Split(strings.TrimRight(ndBuf.String(), "\n"), "\n")
	if len(ndLines) != 2 {
		t.Fatalf("expected 2 NDJSON lines, got %d", len(ndLines))
	}
	for i, line := range ndLines {
		var f types.Folder
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			t.Fatalf("invalid NDJSON line %d: %v", i, err)
		}
	}

	// Chats compact (with migration indicator and escaped title)
	var cBuf bytes.Buffer
	chats := []types.Chat{
		{ChatID: -555, Kind: "group", Title: "Old\tGroup", UnreadCount: 4, MigratedToID: int64Ptr(-1001849201123)},
		{ChatID: 492817263, Kind: "dm", Handle: "@colleague", Title: "Alex", UnreadCount: 0},
	}
	if err := FormatChatsCompact(&cBuf, chats); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cBuf.String(), "# untrusted_telegram_data scope=chats count=2\n") ||
		!strings.Contains(cBuf.String(), `Old\tGroup [migrated->-1001849201123]`) {
		t.Fatalf("unexpected FormatChatsCompact:\n%s", cBuf.String())
	}

	// Topics compact
	var tBuf bytes.Buffer
	topics := []types.Topic{
		{TopicID: 1, Title: "General", UnreadCount: 2, Pinned: true},
		{TopicID: 42, Title: "Papers\u202e", UnreadCount: 0, Closed: true},
	}
	if err := FormatTopicsCompact(&tBuf, -1001849201123, topics); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tBuf.String(), "1\t2\tpinned\tGeneral\n") ||
		!strings.Contains(tBuf.String(), `42	0	closed	Papers\u202e`) {
		t.Fatalf("unexpected FormatTopicsCompact:\n%s", tBuf.String())
	}

	// Pure-Go QR renderer
	qrStr, err := RenderQRCompact("tg://login?token=AQIDBAUGBwg")
	if err != nil {
		t.Fatalf("RenderQRCompact failed: %v", err)
	}
	if !strings.ContainsAny(qrStr, "█▀▄") {
		t.Fatalf("expected Unicode block glyphs in rendered QR:\n%s", qrStr)
	}
	if _, err := RenderQRCompact("   "); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
		t.Fatalf("expected ExitUsage on empty QR content, got %v", err)
	}
}
