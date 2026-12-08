//go:build !windows

package winsec

import (
	"fmt"
	"os"
	"path/filepath"

	tgerr "tg-agent-cli/internal/errors"
)

// ProtectData on non-Windows is a pass-through; files are stored with 0600 permissions.
func ProtectData(plaintext []byte) ([]byte, error) {
	out := make([]byte, len(plaintext))
	copy(out, plaintext)
	return out, nil
}

// UnprotectData on non-Windows returns a copy of the stored payload.
func UnprotectData(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, tgerr.AuthRequired("secret payload is empty")
	}
	out := make([]byte, len(ciphertext))
	copy(out, ciphertext)
	return out, nil
}

// WriteProtectedFile atomically writes secret bytes with 0600 permissions on POSIX.
func WriteProtectedFile(path string, plaintext []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return tgerr.Internal("failed to create secrets directory", err)
	}
	tmp, err := os.CreateTemp(dir, ".secret-*.tmp")
	if err != nil {
		return tgerr.Internal("failed to create temporary secret file", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return tgerr.Internal("failed to chmod temporary secret file", err)
	}
	if _, err := tmp.Write(plaintext); err != nil {
		_ = tmp.Close()
		return tgerr.Internal("failed to write temporary secret file", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return tgerr.Internal("failed to sync temporary secret file", err)
	}
	if err := tmp.Close(); err != nil {
		return tgerr.Internal("failed to close temporary secret file", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return tgerr.Internal(fmt.Sprintf("failed to replace %s", path), err)
	}
	cleanup = false
	return nil
}

// ReadProtectedFile reads the secret file on POSIX.
func ReadProtectedFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, tgerr.AuthRequired(fmt.Sprintf("session secret not found at %s", path)).WithCause(err)
		}
		return nil, tgerr.AuthRequired(fmt.Sprintf("cannot read session secret at %s", path)).WithCause(err)
	}
	return UnprotectData(data)
}
