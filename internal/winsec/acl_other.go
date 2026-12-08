//go:build !windows

package winsec

import (
	"fmt"
	"os"

	tgerr "tg-agent-cli/internal/errors"
)

const (
	HardenedRegistryPath  = `SOFTWARE\tg-agent-cli`
	HardenedRegistryValue = "HardenedPolicy"
)

// IsHardenedPolicyEnabled checks whether /etc/tg-agent-cli/write-policy.json exists on POSIX.
func IsHardenedPolicyEnabled() (bool, error) {
	_, err := os.Stat("/etc/tg-agent-cli/write-policy.json")
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, tgerr.PolicyDenied("failed to stat hardened policy path").WithCause(err)
}

// SetHardenedPolicyRegistry is a Windows-only registry call.
func SetHardenedPolicyRegistry(enabled bool) error {
	return nil
}

// VerifyHardenedPolicyPaths validates directory and file permissions on non-Windows.
func VerifyHardenedPolicyPaths(dirPath, filePath string) error {
	if err := VerifyHardenedSecurity(dirPath); err != nil {
		return err
	}
	return VerifyHardenedSecurity(filePath)
}

// VerifyHardenedSecurity rejects symlinks and group/world-writable modes on POSIX.
func VerifyHardenedSecurity(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return tgerr.PolicyDenied(fmt.Sprintf("hardened policy path %q cannot be inspected", path)).WithCause(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return tgerr.PolicyDenied(fmt.Sprintf("hardened policy path %q is a symlink (disallowed)", path))
	}
	if info.Mode().Perm()&0022 != 0 {
		return tgerr.PolicyDenied(fmt.Sprintf("hardened policy path %q is group/world writable (mode %o)", path, info.Mode().Perm()))
	}
	return nil
}

// TakeOwnershipAndHardenDir creates and restricts directory mode to 0755 on POSIX.
func TakeOwnershipAndHardenDir(dirPath string) error {
	if err := os.MkdirAll(dirPath, 0755); err != nil {
		return tgerr.PolicyDenied("failed to create hardened policy directory").WithCause(err)
	}
	return os.Chmod(dirPath, 0755)
}

// HardenFile sets 0644 permissions on filePath on POSIX.
func HardenFile(filePath string) error {
	return os.Chmod(filePath, 0644)
}
