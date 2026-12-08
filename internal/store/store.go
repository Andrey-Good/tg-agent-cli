package store

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/winsec"
)

// Bucket names in state.bolt.
var (
	BucketPeers         = []byte("peers")
	BucketUsernames     = []byte("usernames")
	BucketDialogs       = []byte("dialogs")
	BucketWriteSessions = []byte("write_sessions")
	BucketDrafts        = []byte("drafts")
	BucketRateLimits    = []byte("rate_limits")
	BucketResolveBudget = []byte("resolve_budget")
	BucketMeta          = []byte("meta")

	allBuckets = [][]byte{
		BucketPeers,
		BucketUsernames,
		BucketDialogs,
		BucketWriteSessions,
		BucketDrafts,
		BucketRateLimits,
		BucketResolveBudget,
		BucketMeta,
	}
)

const (
	DefaultLockTimeout        = 30 * time.Second
	DefaultDialogsCacheTTL    = 60 * time.Second
	DefaultUsernameCacheTTL   = 24 * time.Hour
	DefaultResolveDailyBudget = 20
	MinWriteSessionTTL        = 60 * time.Second
	MaxWriteSessionTTL        = 1800 * time.Second
	DefaultWriteSessionTTL    = 600 * time.Second
	SlidingRateWindow         = time.Hour
)

// Store manages short-phase access to state.bolt, state.lock, and audit.jsonl inside StateDir.
// Locks are NEVER held across network I/O; callers open short sessions for local transactions only.
type Store struct {
	stateDir    string
	lockTimeout time.Duration
}

// New creates a Store handle rooted at stateDir. Does not touch the filesystem until opened.
func New(stateDir string, lockTimeout time.Duration) *Store {
	if lockTimeout <= 0 {
		lockTimeout = DefaultLockTimeout
	}
	return &Store{
		stateDir:    stateDir,
		lockTimeout: lockTimeout,
	}
}

func (s *Store) StateDir() string  { return s.stateDir }
func (s *Store) DBPath() string    { return filepath.Join(s.stateDir, "state.bolt") }
func (s *Store) LockPath() string  { return filepath.Join(s.stateDir, "state.lock") }
func (s *Store) AuditPath() string { return filepath.Join(s.stateDir, "audit.jsonl") }

// DBSession wraps an open bbolt.DB paired with its short-phase FileLock.
// Always defer Close() immediately after OpenReadOnly / OpenWrite.
type DBSession struct {
	db       *bolt.DB
	lock     *winsec.FileLock
	readOnly bool
}

// DB exposes the underlying *bbolt.DB (may be nil in OpenReadOnly if state.bolt does not exist yet).
func (d *DBSession) DB() *bolt.DB {
	if d == nil {
		return nil
	}
	return d.db
}

// Exists reports whether state.bolt was present when opened.
func (d *DBSession) Exists() bool {
	return d != nil && d.db != nil
}

// Close closes bbolt.DB and releases the OS file lock. Safe to call multiple times.
func (d *DBSession) Close() error {
	if d == nil {
		return nil
	}
	var dbErr, lockErr error
	if d.db != nil {
		dbErr = d.db.Close()
		d.db = nil
	}
	if d.lock != nil {
		lockErr = d.lock.Unlock()
		d.lock = nil
	}
	if dbErr != nil {
		return dbErr
	}
	return lockErr
}

// OpenReadOnly acquires a shared file lock (best-effort in read-only sandboxes) and opens
// state.bolt with bbolt.Options{ReadOnly: true}. Never creates or modifies files on disk.
// If state.bolt does not exist yet, returns a valid DBSession with Exists() == false.
func (s *Store) OpenReadOnly(ctx context.Context) (*DBSession, error) {
	fl, err := winsec.AcquireFileLock(ctx, s.LockPath(), winsec.LockShared, s.lockTimeout)
	if err != nil {
		return nil, err
	}
	if _, statErr := os.Stat(s.DBPath()); os.IsNotExist(statErr) {
		return &DBSession{lock: fl, readOnly: true}, nil
	} else if statErr != nil {
		_ = fl.Unlock()
		return nil, tgerr.Internal("failed to stat state.bolt", statErr)
	}

	db, err := bolt.Open(s.DBPath(), 0600, &bolt.Options{
		ReadOnly: true,
		Timeout:  s.lockTimeout,
	})
	if err != nil {
		_ = fl.Unlock()
		if errors.Is(err, bolt.ErrTimeout) {
			return nil, tgerr.StateLockTimeout(s.DBPath(), err)
		}
		return nil, tgerr.Internal("failed to open state.bolt read-only", err)
	}
	return &DBSession{
		db:       db,
		lock:     fl,
		readOnly: true,
	}, nil
}

// OpenWrite acquires an exclusive file lock on state.lock, opens state.bolt read-write,
// and ensures all required buckets exist. Hold ONLY for brief local DB mutations.
func (s *Store) OpenWrite(ctx context.Context) (*DBSession, error) {
	if err := os.MkdirAll(s.stateDir, 0700); err != nil {
		return nil, tgerr.Internal("failed to create state directory", err)
	}
	fl, err := winsec.AcquireFileLock(ctx, s.LockPath(), winsec.LockExclusive, s.lockTimeout)
	if err != nil {
		return nil, err
	}

	db, err := bolt.Open(s.DBPath(), 0600, &bolt.Options{
		Timeout: s.lockTimeout,
	})
	if err != nil {
		_ = fl.Unlock()
		if errors.Is(err, bolt.ErrTimeout) {
			return nil, tgerr.StateLockTimeout(s.DBPath(), err)
		}
		return nil, tgerr.Internal("failed to open state.bolt for writing", err)
	}

	if err := db.Update(func(tx *bolt.Tx) error {
		for _, name := range allBuckets {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		_ = db.Close()
		_ = fl.Unlock()
		return nil, tgerr.Internal("failed to initialize state.bolt buckets", err)
	}

	return &DBSession{
		db:       db,
		lock:     fl,
		readOnly: false,
	}, nil
}

// WithReadOnly executes fn inside a read-only bbolt transaction under a short shared lock.
// If state.bolt does not exist yet, fn is invoked with tx == nil so callers can return empty defaults.
func (s *Store) WithReadOnly(ctx context.Context, fn func(tx *bolt.Tx) error) error {
	sess, err := s.OpenReadOnly(ctx)
	if err != nil {
		return err
	}
	defer sess.Close()

	if !sess.Exists() {
		return fn(nil)
	}
	return sess.DB().View(fn)
}

// WithWrite executes fn inside an atomic read-write bbolt transaction under a short exclusive lock.
func (s *Store) WithWrite(ctx context.Context, fn func(tx *bolt.Tx) error) error {
	sess, err := s.OpenWrite(ctx)
	if err != nil {
		return err
	}
	defer sess.Close()

	return sess.DB().Update(fn)
}

func encodeInt64Key(id int64) []byte {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(id))
	return buf[:]
}
