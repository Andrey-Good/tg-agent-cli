package types

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	tgerr "tg-agent-cli/internal/errors"
)

// MaxTelegramUTF16Len is Telegram's hard single-message limit in UTF-16 code units.
const MaxTelegramUTF16Len = 4096

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// UTF16Len returns the exact number of UTF-16 code units required to encode s,
// matching Telegram's message length accounting (surrogate pairs count as 2 units).
func UTF16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

// NormalizeDraftText validates strict UTF-8, strips a leading UTF-8 BOM if present,
// normalizes CRLF ("\r\n") to LF ("\n"), and rejects empty/whitespace-only drafts.
func NormalizeDraftText(raw []byte) (string, error) {
	b := bytes.TrimPrefix(raw, utf8BOM)
	if !utf8.Valid(b) {
		return "", tgerr.Usage("draft text file is not valid UTF-8")
	}
	normalized := strings.ReplaceAll(string(b), "\r\n", "\n")
	if strings.TrimSpace(normalized) == "" {
		return "", tgerr.Usage("draft text cannot be empty or whitespace-only")
	}
	return normalized, nil
}

// SHA256Hex returns the lowercase 64-character hexadecimal SHA-256 digest of s.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
