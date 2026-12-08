//go:build !windows

package winsec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	tgerr "tg-agent-cli/internal/errors"
)

// LockMode distinguishes shared read-only locks from exclusive write locks.
type LockMode int

const (
	LockShared LockMode = iota
	LockExclusive
)

// FileLock holds an active POSIX flock lease on state.lock.
type FileLock struct {
	mu     sync.Mutex
	file   *os.File
	locked bool
	path   string
}

// AcquireFileLock acquires a short-phase flock on path.
func AcquireFileLock(ctx context.Context, path string, mode LockMode, timeout time.Duration) (*FileLock, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		f        *os.File
		err      error
		flockHow int
	)
	if mode == LockExclusive {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, tgerr.Internal("failed to create lock directory", err)
		}
		f, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
		flockHow = syscall.LOCK_EX | syscall.LOCK_NB
	} else {
		f, err = os.OpenFile(path, os.O_RDONLY, 0)
		if err != nil && (os.IsNotExist(err) || os.IsPermission(err)) {
			return &FileLock{path: path}, nil
		}
		flockHow = syscall.LOCK_SH | syscall.LOCK_NB
	}
	if err != nil {
		return nil, tgerr.Internal("failed to open state.lock", err)
	}

	deadline := time.Time{}
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	backoff := 2 * time.Millisecond

	for {
		err = syscall.Flock(int(f.Fd()), flockHow)
		if err == nil {
			return &FileLock{file: f, locked: true, path: path}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, tgerr.Internal("flock failed", err)
		}
		if timeout <= 0 || (!deadline.IsZero() && !time.Now().Before(deadline)) {
			_ = f.Close()
			return nil, tgerr.StateLockTimeout(path, err)
		}
		waitDur := backoff
		if !deadline.IsZero() {
			if rem := time.Until(deadline); rem < waitDur {
				waitDur = rem
			}
		}
		if waitDur <= 0 {
			_ = f.Close()
			return nil, tgerr.StateLockTimeout(path, err)
		}
		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = f.Close()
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

// Unlock releases the flock and closes the lock file.
func (l *FileLock) Unlock() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		l.locked = false
		return nil
	}
	var unlockErr error
	if l.locked {
		unlockErr = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
		l.locked = false
	}
	closeErr := l.file.Close()
	l.file = nil
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}
