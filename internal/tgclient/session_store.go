package tgclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/gotd/td/session"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/winsec"
)

// SecretEnvelope stores API credentials and MTProto session bytes inside one DPAPI-encrypted blob
// (%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi on Windows; 0600 session.bin on POSIX).
type SecretEnvelope struct {
	APIID       int    `json:"api_id"`
	APIHash     string `json:"api_hash"`
	SessionData []byte `json:"session_data,omitempty"`
}

// SecretStore manages DPAPI-protected credentials and implements gotd/td session.Storage
// using short-phase LockFileEx (never holding state.lock across network I/O).
type SecretStore struct {
	secretPath  string
	lockPath    string
	lockTimeout time.Duration
}

// NewSecretStore creates a SecretStore inside stateDir/secrets/.
func NewSecretStore(stateDir string, lockTimeout time.Duration) *SecretStore {
	if lockTimeout <= 0 {
		lockTimeout = 30 * time.Second
	}
	filename := "session.dpapi"
	if runtime.GOOS != "windows" {
		filename = "session.bin"
	}
	return &SecretStore{
		secretPath:  filepath.Join(stateDir, "secrets", filename),
		lockPath:    filepath.Join(stateDir, "state.lock"),
		lockTimeout: lockTimeout,
	}
}

// Path returns the full path to the encrypted session secret file.
func (s *SecretStore) Path() string { return s.secretPath }

// Load reads and decrypts the SecretEnvelope under a short shared lock.
func (s *SecretStore) Load(ctx context.Context) (*SecretEnvelope, error) {
	fl, err := winsec.AcquireFileLock(ctx, s.lockPath, winsec.LockShared, s.lockTimeout)
	if err != nil {
		return nil, err
	}
	defer fl.Unlock()

	plain, err := winsec.ReadProtectedFile(s.secretPath)
	if err != nil {
		return nil, err
	}
	var env SecretEnvelope
	if err := json.Unmarshal(plain, &env); err != nil {
		return nil, tgerr.AuthRequired("corrupt encrypted session file").WithCause(err)
	}
	if env.APIID <= 0 || env.APIHash == "" {
		return nil, tgerr.AuthRequired("session file is missing api_id or api_hash")
	}
	return &env, nil
}

// Save encrypts and atomically writes the SecretEnvelope under a short exclusive lock.
func (s *SecretStore) Save(ctx context.Context, env *SecretEnvelope) error {
	if env == nil || env.APIID <= 0 || env.APIHash == "" {
		return tgerr.Usage("api_id and api_hash are required")
	}
	fl, err := winsec.AcquireFileLock(ctx, s.lockPath, winsec.LockExclusive, s.lockTimeout)
	if err != nil {
		return err
	}
	defer fl.Unlock()

	plain, err := json.Marshal(env)
	if err != nil {
		return tgerr.Internal("failed to marshal secret envelope", err)
	}
	return winsec.WriteProtectedFile(s.secretPath, plain)
}

// Delete removes the encrypted session secret file under a short exclusive lock.
func (s *SecretStore) Delete(ctx context.Context) error {
	fl, err := winsec.AcquireFileLock(ctx, s.lockPath, winsec.LockExclusive, s.lockTimeout)
	if err != nil {
		return err
	}
	defer fl.Unlock()

	if err := os.Remove(s.secretPath); err != nil && !os.IsNotExist(err) {
		return tgerr.Internal("failed to remove session secret file", err)
	}
	return nil
}

// ForbiddenSecrets returns sensitive strings (api_hash and auth_key hex prefix) for DLP & audit redaction.
// Returns nil if no session exists yet.
func (s *SecretStore) ForbiddenSecrets(ctx context.Context) []string {
	env, err := s.Load(ctx)
	if err != nil || env == nil {
		return nil
	}
	var out []string
	if len(env.APIHash) >= 12 {
		out = append(out, env.APIHash)
	}
	if len(env.SessionData) > 0 {
		var sd session.Data
		if json.Unmarshal(env.SessionData, &sd) == nil && len(sd.AuthKey) >= 16 {
			out = append(out, hex.EncodeToString(sd.AuthKey[:16]))
			out = append(out, hex.EncodeToString(sd.AuthKey))
		}
	}
	return out
}

// SessionStorage adapts SecretStore to gotd/td's session.Storage interface.
type SessionStorage struct {
	secrets *SecretStore
	apiID   int
	apiHash string
}

// NewSessionStorage constructs a gotd/td session.Storage backed by SecretStore.
func NewSessionStorage(secrets *SecretStore, apiID int, apiHash string) *SessionStorage {
	return &SessionStorage{
		secrets: secrets,
		apiID:   apiID,
		apiHash: apiHash,
	}
}

// LoadSession implements session.Storage.
func (ss *SessionStorage) LoadSession(ctx context.Context) ([]byte, error) {
	env, err := ss.secrets.Load(ctx)
	if err != nil {
		if tgerr.ExitCodeOf(err) == tgerr.ExitAuth {
			return nil, session.ErrNotFound
		}
		return nil, err
	}
	if len(env.SessionData) == 0 {
		return nil, session.ErrNotFound
	}
	return env.SessionData, nil
}

// StoreSession implements session.Storage.
func (ss *SessionStorage) StoreSession(ctx context.Context, data []byte) error {
	env := &SecretEnvelope{
		APIID:       ss.apiID,
		APIHash:     ss.apiHash,
		SessionData: append([]byte(nil), data...),
	}
	// Preserve existing credentials if StoreSession is invoked with zero apiID.
	if env.APIID == 0 || env.APIHash == "" {
		if cur, err := ss.secrets.Load(ctx); err == nil && cur != nil {
			env.APIID = cur.APIID
			env.APIHash = cur.APIHash
		}
	}
	return ss.secrets.Save(ctx, env)
}
