//go:build !windows

package winsec

// WriteZoneIdentifier is a Windows-only NTFS ADS operation; no-op on non-Windows.
func WriteZoneIdentifier(path string) error {
	return nil
}

// ReadZoneIdentifier is unavailable on non-Windows.
func ReadZoneIdentifier(path string) (string, error) {
	return "", nil
}
