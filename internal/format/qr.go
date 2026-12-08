package format

import (
	"strings"

	"rsc.io/qr"

	tgerr "tg-agent-cli/internal/errors"
)

// RenderQRCompact encodes content (e.g. a tg://login?token=... URL) into a compact
// terminal-friendly UTF-8 QR code using Unicode half-block characters (pure Go, CGO_ENABLED=0).
func RenderQRCompact(content string) (string, error) {
	if strings.TrimSpace(content) == "" {
		return "", tgerr.Usage("QR content cannot be empty")
	}
	code, err := qr.Encode(content, qr.L)
	if err != nil {
		return "", tgerr.Internal("failed to encode QR code", err)
	}

	const quiet = 1
	size := code.Size
	black := func(x, y int) bool {
		if x < 0 || y < 0 || x >= size || y >= size {
			return false
		}
		return code.Black(x, y)
	}

	var b strings.Builder
	for y := -quiet; y < size+quiet; y += 2 {
		for x := -quiet; x < size+quiet; x++ {
			top := black(x, y)
			bottom := black(x, y+1)
			switch {
			case top && bottom:
				b.WriteRune('█')
			case top && !bottom:
				b.WriteRune('▀')
			case !top && bottom:
				b.WriteRune('▄')
			default:
				b.WriteRune(' ')
			}
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}
