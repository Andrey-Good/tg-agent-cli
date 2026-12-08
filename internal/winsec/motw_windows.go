//go:build windows

package winsec

import (
	"fmt"
	"os"

	tgerr "tg-agent-cli/internal/errors"
)

const zoneIdentifierContent = "[ZoneTransfer]\r\nZoneId=3\r\n"

// WriteZoneIdentifier writes the Windows Mark-of-the-Web NTFS Alternate Data Stream
// (:Zone.Identifier with ZoneId=3, Internet zone) to path.
func WriteZoneIdentifier(path string) error {
	adsPath := path + ":Zone.Identifier"
	if err := os.WriteFile(adsPath, []byte(zoneIdentifierContent), 0600); err != nil {
		return tgerr.MediaLimit(fmt.Sprintf("failed to write NTFS Zone.Identifier ADS for %s", path)).WithCause(err)
	}
	return nil
}

// ReadZoneIdentifier reads the NTFS :Zone.Identifier ADS of path (used for diagnostics and tests).
func ReadZoneIdentifier(path string) (string, error) {
	b, err := os.ReadFile(path + ":Zone.Identifier")
	if err != nil {
		return "", err
	}
	return string(b), nil
}
