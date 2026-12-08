package format

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
)

// EscapeCompact sanitizes untrusted Telegram text into a single-line representation per ICD §3.1:
//   - '\' -> '\\', '\n' -> '\n', '\r' removed, '\t' -> '\t'
//   - ASCII C0 (0x00..0x1F) & DEL (0x7F) -> \uXXXX
//   - C1 controls (U+0080..U+009F, including U+0085 NEL) -> \uXXXX
//   - Unicode line/paragraph separators (U+2028, U+2029) -> \uXXXX
//   - Bidi overrides/isolates/marks (U+061C, U+200E, U+200F, U+202A..U+202E, U+2066..U+2069) -> \uXXXX
//   - Zero-width & invisible smuggling chars (U+00AD, U+034F, U+115F, U+1160, U+180E, U+200B..U+200D,
//     U+2060, U+3164, U+FEFF, U+FFF9..U+FFFB, and Unicode Tags U+E0000..U+E007F) -> \uXXXX / \UXXXXXXXX
func EscapeCompact(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			// ICD §3.1: \r (0x0D) is removed.
			continue
		case r == '\t':
			b.WriteString(`\t`)
		case shouldEscapeRune(r):
			if r > 0xFFFF {
				fmt.Fprintf(&b, `\U%08x`, r)
			} else {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func shouldEscapeRune(r rune) bool {
	switch {
	case r >= 0x0000 && r <= 0x001F: // Remaining C0 controls (including ESC 0x1B)
		return true
	case r == 0x007F: // DEL
		return true
	case r >= 0x0080 && r <= 0x009F: // C1 controls (includes U+0085 NEL)
		return true
	case r == 0x00AD: // Soft Hyphen
		return true
	case r == 0x034F: // Combining Grapheme Joiner
		return true
	case r == 0x061C: // Arabic Letter Mark (bidi)
		return true
	case r == 0x115F || r == 0x1160 || r == 0x3164: // Hangul Filler invisible chars
		return true
	case r == 0x180E: // Mongolian Vowel Separator
		return true
	case r >= 0x200B && r <= 0x200F: // ZWSP/ZWNJ/ZWJ (200B..200D) + LRM/RLM (200E..200F)
		return true
	case r == 0x2028 || r == 0x2029: // Line Separator / Paragraph Separator
		return true
	case r >= 0x202A && r <= 0x202E: // LRE/RLE/PDF/LRO/RLO bidi controls
		return true
	case r == 0x2060: // Word Joiner (zero-width)
		return true
	case r >= 0x2066 && r <= 0x2069: // LRI/RLI/FSI/PDI bidi isolates
		return true
	case r == 0xFEFF: // BOM / ZWNBSP
		return true
	case r >= 0xFFF9 && r <= 0xFFFB: // Interlinear annotation anchors/terminators
		return true
	case r >= 0xE0000 && r <= 0xE007F: // Unicode Tags block (LLM prompt smuggling)
		return true
	default:
		return false
	}
}

// FormatHumanSize formats byte counts concisely (e.g. 84KB, 1.8MB).
func FormatHumanSize(size int64) string {
	if size < 0 {
		size = 0
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case size >= gb:
		return fmt.Sprintf("%.1fGB", float64(size)/float64(gb))
	case size >= mb:
		return fmt.Sprintf("%.1fMB", float64(size)/float64(mb))
	case size >= kb:
		return fmt.Sprintf("%dKB", (size+kb/2)/kb)
	default:
		return fmt.Sprintf("%dB", size)
	}
}

// FormatDuration formats seconds into M:SS or H:MM:SS.
func FormatDuration(sec int) string {
	if sec < 0 {
		sec = 0
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

// FormatMediaStub formats a zero-byte attachment descriptor matching ICD §3.2 with zero duplicate id=.
// Examples:
//
//	[media:doc "2612.04912.pdf" application/pdf 1.8MB]
//	[media:photo 1600x900 184KB album=5910293]
//	[media:voice 0:42 audio/ogg 84KB]
func FormatMediaStub(m *types.MediaStub, groupedID *int64) string {
	if m == nil {
		return ""
	}
	kind := EscapeCompact(m.Kind)
	if kind == "" {
		kind = "other"
	}
	parts := []string{"media:" + kind}

	if m.Filename != nil && *m.Filename != "" {
		safeName := strings.ReplaceAll(EscapeCompact(*m.Filename), `"`, `\"`)
		parts = append(parts, `"`+safeName+`"`)
	}
	if m.Width != nil && m.Height != nil && *m.Width > 0 && *m.Height > 0 {
		parts = append(parts, fmt.Sprintf("%dx%d", *m.Width, *m.Height))
	}
	if m.DurationSec != nil && *m.DurationSec >= 0 {
		parts = append(parts, FormatDuration(*m.DurationSec))
	}
	if m.MimeType != nil && *m.MimeType != "" {
		parts = append(parts, EscapeCompact(*m.MimeType))
	}
	if m.SizeBytes != nil && *m.SizeBytes >= 0 {
		parts = append(parts, FormatHumanSize(*m.SizeBytes))
	}
	if groupedID != nil && *groupedID != 0 {
		parts = append(parts, fmt.Sprintf("album=%d", *groupedID))
	}

	return "[" + strings.Join(parts, " ") + "]"
}

// FormatMessageCompactLine renders a single escaped line for one Telegram message (ICD §3.2).
// Mandatory fields: numeric sender_id (`from=<marked_id>`), fwd_from when forwarded, grouped_id in media stub.
func FormatMessageCompactLine(m types.Message) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%d] %s from=%d", m.MsgID, EscapeCompact(m.DateISO), m.SenderID)
	if m.SenderHandle != "" {
		fmt.Fprintf(&b, "(%s)", EscapeCompact(m.SenderHandle))
	}
	if m.ReplyToMsgID != nil && *m.ReplyToMsgID > 0 {
		fmt.Fprintf(&b, " (reply->%d)", *m.ReplyToMsgID)
	}
	if m.TopicID != nil && *m.TopicID > 0 {
		fmt.Fprintf(&b, " (topic=%d)", *m.TopicID)
	}
	if m.FwdFrom != nil {
		b.WriteString(" (fwd<")
		switch {
		case m.FwdFrom.FromID != nil && *m.FwdFrom.FromID != 0:
			b.WriteString(strconv.FormatInt(*m.FwdFrom.FromID, 10))
			if m.FwdFrom.FromHandle != "" {
				b.WriteByte(' ')
				b.WriteString(EscapeCompact(m.FwdFrom.FromHandle))
			} else if m.FwdFrom.FromName != "" {
				b.WriteByte(' ')
				b.WriteString(EscapeCompact(m.FwdFrom.FromName))
			}
		case m.FwdFrom.FromHandle != "":
			b.WriteString(EscapeCompact(m.FwdFrom.FromHandle))
		case m.FwdFrom.FromName != "":
			b.WriteString(EscapeCompact(m.FwdFrom.FromName))
		default:
			b.WriteString("unknown")
		}
		b.WriteByte(')')
	}

	b.WriteString(": ")
	escapedText := EscapeCompact(m.Text)
	b.WriteString(escapedText)

	if m.Media != nil {
		if escapedText != "" {
			b.WriteByte(' ')
		}
		b.WriteString(FormatMediaStub(m.Media, m.GroupedID))
	} else if m.GroupedID != nil && *m.GroupedID != 0 {
		if escapedText != "" {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "[album=%d]", *m.GroupedID)
	}

	return b.String()
}

// FormatMessagesCompact writes the `# untrusted_telegram_data` header followed by single-line messages.
func FormatMessagesCompact(w io.Writer, msgs []types.Message, meta types.ResponseMeta) error {
	var hdr strings.Builder
	hdr.WriteString("# untrusted_telegram_data scope=msgs")
	if meta.ChatID != 0 {
		fmt.Fprintf(&hdr, " chat=%d", meta.ChatID)
	}
	if meta.Handle != "" {
		fmt.Fprintf(&hdr, " handle=%s", EscapeCompact(meta.Handle))
	}
	if meta.Timezone != "" {
		fmt.Fprintf(&hdr, " tz=%s", EscapeCompact(meta.Timezone))
	}
	fmt.Fprintf(&hdr, " count=%d", len(msgs))
	if meta.Partial {
		hdr.WriteString(" partial=true")
	}
	hdr.WriteByte('\n')

	if _, err := io.WriteString(w, hdr.String()); err != nil {
		return err
	}
	for _, m := range msgs {
		if _, err := io.WriteString(w, FormatMessageCompactLine(m)+"\n"); err != nil {
			return err
		}
	}
	return nil
}

// FormatFoldersCompact writes the compact tab-separated folder listing with `# untrusted_telegram_data` header.
func FormatFoldersCompact(w io.Writer, folders []types.Folder) error {
	if _, err := fmt.Fprintf(w, "# untrusted_telegram_data scope=folders count=%d\n# id\tkind\ttitle\tpeers\tunread\n", len(folders)); err != nil {
		return err
	}
	for _, f := range folders {
		peersStr := "-"
		if f.Peers != nil {
			peersStr = strconv.Itoa(*f.Peers)
		}
		unreadStr := "-"
		if f.Unread != nil {
			unreadStr = strconv.Itoa(*f.Unread)
		}
		if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n",
			f.ID, EscapeCompact(f.Kind), EscapeCompact(f.Title), peersStr, unreadStr,
		); err != nil {
			return err
		}
	}
	return nil
}

// FormatChatsCompact writes the compact tab-separated chat list under `# untrusted_telegram_data`.
func FormatChatsCompact(w io.Writer, chats []types.Chat) error {
	if _, err := fmt.Fprintf(w, "# untrusted_telegram_data scope=chats count=%d\n# chat_id\tkind\thandle\tunread\ttitle\n", len(chats)); err != nil {
		return err
	}
	for _, c := range chats {
		handle := "-"
		if c.Handle != "" {
			handle = EscapeCompact(c.Handle)
		}
		title := EscapeCompact(c.Title)
		if c.MigratedToID != nil && *c.MigratedToID != 0 {
			title = fmt.Sprintf("%s [migrated->%d]", title, *c.MigratedToID)
		}
		if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%d\t%s\n",
			c.ChatID, EscapeCompact(c.Kind), handle, c.UnreadCount, title,
		); err != nil {
			return err
		}
	}
	return nil
}

// FormatTopicsCompact writes the compact tab-separated forum topics list under `# untrusted_telegram_data`.
func FormatTopicsCompact(w io.Writer, chatID int64, topics []types.Topic) error {
	if _, err := fmt.Fprintf(w, "# untrusted_telegram_data scope=topics chat=%d count=%d\n# topic_id\tunread\tflags\ttitle\n", chatID, len(topics)); err != nil {
		return err
	}
	for _, tp := range topics {
		var flags []string
		if tp.Pinned {
			flags = append(flags, "pinned")
		}
		if tp.Closed {
			flags = append(flags, "closed")
		}
		flagStr := "-"
		if len(flags) > 0 {
			flagStr = strings.Join(flags, ",")
		}
		if _, err := fmt.Fprintf(w, "%d\t%d\t%s\t%s\n",
			tp.TopicID, tp.UnreadCount, flagStr, EscapeCompact(tp.Title),
		); err != nil {
			return err
		}
	}
	return nil
}

// WriteJSON encodes v as pretty-printed JSON without HTML escaping.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// WriteSuccessJSON emits the frozen ICD --json success envelope (`{"ok": true, ...}`).
func WriteSuccessJSON(w io.Writer, meta *types.ResponseMeta, data any) error {
	if meta != nil && meta.SchemaVersion == 0 {
		meta.SchemaVersion = types.SchemaVersion
	}
	return WriteJSON(w, types.SuccessEnvelope{
		OK:   true,
		Meta: meta,
		Data: data,
	})
}

// WriteErrorJSON emits the frozen ICD --json error envelope (`{"ok": false, "error": ...}`).
func WriteErrorJSON(w io.Writer, err error) error {
	return WriteJSON(w, types.ErrorEnvelope{
		OK:    false,
		Error: tgerr.AsAppError(err),
	})
}

// WriteNDJSON encodes each item as one compact single-line JSON object terminated by '\n'.
func WriteNDJSON[T any](w io.Writer, items []T) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, item := range items {
		if err := enc.Encode(item); err != nil {
			return err
		}
	}
	return nil
}
