//go:build !windows

package winsec

import (
	"os"

	tgerr "tg-agent-cli/internal/errors"
)

// IsProcessElevated reports whether the current POSIX process runs as root (euid == 0).
func IsProcessElevated() bool {
	return os.Geteuid() == 0
}

// RunElevatedSelf is a Windows UAC helper; POSIX users invoke sudo explicitly.
func RunElevatedSelf(args []string) error {
	return tgerr.TTYRequired("run this hardened policy command with sudo in an interactive terminal")
}
