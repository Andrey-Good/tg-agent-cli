//go:build windows

package winsec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/windows"

	tgerr "tg-agent-cli/internal/errors"
)

// LockMode distinguishes shared read-only locks from exclusive write locks.
type LockMode int

const (
	LockShared LockMode = iota
	LockExclusive
)

// FileLock holds an active Windows LockFileEx lease on state.lock.
type FileLock struct {
	mu     sync.Mutex
	handle windows.Handle
	locked bool
	path   string
}

// AcquireFileLock acquires a short-phase Windows LockFileEx lock on path.
// For LockShared: opens read-only (OPEN_EXISTING) without writing; if the lock file
// does not exist or cannot be opened due to a read-only sandbox (e.g. Codex read-only),
// returns a no-op FileLock so local read-only commands still succeed.
// For LockExclusive: creates the lock file if needed and waits up to timeout (or ctx cancellation),
// returning ErrStateLockTimeout on contention timeout.
func AcquireFileLock(ctx context.Context, path string, mode LockMode, timeout time.Duration) (*FileLock, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		access uint32
		disp   uint32
		flags  uint32
	)
	if mode == LockExclusive {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, tgerr.Internal("failed to create lock directory", err)
		}
		access = windows.GENERIC_READ | windows.GENERIC_WRITE
		disp = windows.OPEN_ALWAYS
		flags = windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY
	} else {
		access = windows.GENERIC_READ
		disp = windows.OPEN_EXISTING
		flags = windows.LOCKFILE_FAIL_IMMEDIATELY
	}

	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, tgerr.Internal("invalid lock file path", err)
	}
	h, err := windows.CreateFile(
		p,
		access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		disp,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		if mode == LockShared && (errors.Is(err, windows.ERROR_FILE_NOT_FOUND) ||
			errors.Is(err, windows.ERROR_PATH_NOT_FOUND) ||
			errors.Is(err, windows.ERROR_ACCESS_DENIED)) {
			// Read-only sandbox or fresh install with no state.lock yet.
			return &FileLock{path: path}, nil
		}
		return nil, tgerr.Internal("failed to open state.lock", err)
	}

	deadline := time.Time{}
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	backoff := 2 * time.Millisecond

	for {
		var ol windows.Overlapped
		lockErr := windows.LockFileEx(h, flags, 0, ^uint32(0), ^uint32(0), &ol)
		if lockErr == nil {
			return &FileLock{
				handle: h,
				locked: true,
				path:   path,
			}, nil
		}
		if !errors.Is(lockErr, windows.ERROR_LOCK_VIOLATION) {
			_ = windows.CloseHandle(h)
			return nil, tgerr.Internal("LockFileEx failed", lockErr)
		}

		if timeout <= 0 || (!deadline.IsZero() && !time.Now().Before(deadline)) {
			_ = windows.CloseHandle(h)
			return nil, tgerr.StateLockTimeout(path, lockErr)
		}

		waitDur := backoff
		if !deadline.IsZero() {
			if rem := time.Until(deadline); rem < waitDur {
				waitDur = rem
			}
		}
		if waitDur <= 0 {
			_ = windows.CloseHandle(h)
			return nil, tgerr.StateLockTimeout(path, lockErr)
		}

		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = windows.CloseHandle(h)
			return nil, tgerr.StateLockTimeout(path, ctx.Err())
		case <-timer.C:
		}

		if backoff < 15*time.Millisecond {
			backoff *= 2
			if backoff > 15*time.Millisecond {
				backoff = 15 * time.Millisecond
			}
		}
	}
}

// Unlock releases the lock and closes the underlying handle. Safe to call multiple times.
func (l *FileLock) Unlock() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.handle == 0 || l.handle == windows.InvalidHandle {
		l.locked = false
		return nil
	}
	var unlockErr error
	if l.locked {
		var ol windows.Overlapped
		unlockErr = windows.UnlockFileEx(l.handle, 0, ^uint32(0), ^uint32(0), &ol)
		l.locked = false
	}
	closeErr := windows.CloseHandle(l.handle)
	l.handle = 0
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}
