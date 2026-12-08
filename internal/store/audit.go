package store

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
	"tg-agent-cli/internal/winsec"
)

// AppendAudit appends a single plain JSONL audit event to audit.jsonl under a short exclusive lock.
// Any sensitive strings passed in forbiddenSecrets are scrubbed before touching disk (INV-SECRET-01).
func (s *Store) AppendAudit(ctx context.Context, ev types.AuditEvent, forbiddenSecrets ...string) error {
	if err := os.MkdirAll(s.stateDir, 0700); err != nil {
		return tgerr.Internal("failed to create state directory for audit log", err)
	}
	fl, err := winsec.AcquireFileLock(ctx, s.LockPath(), winsec.LockExclusive, s.lockTimeout)
	if err != nil {
		return err
	}
	defer fl.Unlock()

	return s.appendAuditLocked(ev, forbiddenSecrets...)
}

func (s *Store) appendAuditLocked(ev types.AuditEvent, forbiddenSecrets ...string) error {
	if ev.TSUTC == "" {
		ev.TSUTC = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if ev.CallerPID == 0 {
		ev.CallerPID = os.Getpid()
	}

	raw, err := json.Marshal(ev)
	if err != nil {
		return tgerr.Internal("failed to marshal AuditEvent", err)
	}
	line := string(raw)
	for _, sec := range forbiddenSecrets {
		if len(sec) >= 6 && strings.Contains(line, sec) {
			line = strings.ReplaceAll(line, sec, "[REDACTED]")
		}
	}

	f, err := os.OpenFile(s.AuditPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return tgerr.Internal("failed to open audit.jsonl", err)
	}
	defer f.Close()

	if _, err := f.WriteString(line + "\n"); err != nil {
		return tgerr.Internal("failed to append audit.jsonl", err)
	}
	return f.Sync()
}

// TailAudit reads up to the last `limit` events from audit.jsonl in read-only mode.
func (s *Store) TailAudit(ctx context.Context, limit int) ([]types.AuditEvent, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 250 {
		limit = 250
	}

	fl, err := winsec.AcquireFileLock(ctx, s.LockPath(), winsec.LockShared, s.lockTimeout)
	if err != nil {
		return nil, err
	}
	defer fl.Unlock()

	f, err := os.Open(s.AuditPath())
	if err != nil {
		if os.IsNotExist(err) {
			return []types.AuditEvent{}, nil
		}
		return nil, tgerr.Internal("failed to open audit.jsonl", err)
	}
	defer f.Close()

	var all []types.AuditEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var ev types.AuditEvent
		if err := json.Unmarshal([]byte(text), &ev); err != nil {
			continue
		}
		all = append(all, ev)
	}
	if err := sc.Err(); err != nil {
		return nil, tgerr.Internal("failed to read audit.jsonl", err)
	}
	if len(all) <= limit {
		return all, nil
	}
	return all[len(all)-limit:], nil
}
