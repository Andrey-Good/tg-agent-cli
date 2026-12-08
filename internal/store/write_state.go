package store

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
)

// SetWriteSession opens a TTL-bounded write session for chatID in `write_sessions`.
func SetWriteSession(tx *bolt.Tx, chatID int64, reason string, ttl time.Duration, now time.Time) (*types.WriteSession, error) {
	if chatID == 0 {
		return nil, tgerr.Usage("chat_id cannot be zero")
	}
	if ttl == 0 {
		ttl = DefaultWriteSessionTTL
	}
	if ttl < MinWriteSessionTTL || ttl > MaxWriteSessionTTL {
		return nil, tgerr.Usage(fmt.Sprintf("write session --ttl must be between %s and %s", MinWriteSessionTTL, MaxWriteSessionTTL))
	}
	if strings.TrimSpace(reason) == "" {
		return nil, tgerr.Usage("--reason is required to enable write mode")
	}

	b := tx.Bucket(BucketWriteSessions)
	if b == nil {
		return nil, tgerr.Internal("write_sessions bucket not initialized", nil)
	}
	sess := &types.WriteSession{
		ChatID:        chatID,
		EnabledAtUnix: now.Unix(),
		ExpiresAtUnix: now.Add(ttl).Unix(),
		Reason:        strings.TrimSpace(reason),
	}
	raw, err := json.Marshal(sess)
	if err != nil {
		return nil, tgerr.Internal("failed to marshal WriteSession", err)
	}
	if err := b.Put(encodeInt64Key(chatID), raw); err != nil {
		return nil, tgerr.Internal("failed to store WriteSession", err)
	}
	return sess, nil
}

// GetActiveWriteSession returns the write session for chatID only if it has not expired.
func GetActiveWriteSession(tx *bolt.Tx, chatID int64, now time.Time) (*types.WriteSession, bool, error) {
	if tx == nil {
		return nil, false, nil
	}
	b := tx.Bucket(BucketWriteSessions)
	if b == nil {
		return nil, false, nil
	}
	raw := b.Get(encodeInt64Key(chatID))
	if raw == nil {
		return nil, false, nil
	}
	var sess types.WriteSession
	if err := json.Unmarshal(raw, &sess); err != nil {
		return nil, false, tgerr.Internal("corrupt WriteSession in state.bolt", err)
	}
	if now.Unix() >= sess.ExpiresAtUnix {
		return nil, false, nil
	}
	return &sess, true, nil
}

// DeleteWriteSession closes write mode for chatID.
func DeleteWriteSession(tx *bolt.Tx, chatID int64) error {
	b := tx.Bucket(BucketWriteSessions)
	if b == nil {
		return nil
	}
	return b.Delete(encodeInt64Key(chatID))
}

// DeleteAllWriteSessions closes write mode for all chats.
func DeleteAllWriteSessions(tx *bolt.Tx) error {
	b := tx.Bucket(BucketWriteSessions)
	if b == nil {
		return nil
	}
	var keys [][]byte
	if err := b.ForEach(func(k, _ []byte) error {
		cp := make([]byte, len(k))
		copy(cp, k)
		keys = append(keys, cp)
		return nil
	}); err != nil {
		return err
	}
	for _, k := range keys {
		if err := b.Delete(k); err != nil {
			return err
		}
	}
	return nil
}

// ListActiveWriteSessions lists all non-expired write sessions.
func ListActiveWriteSessions(tx *bolt.Tx, now time.Time) ([]types.WriteSession, error) {
	if tx == nil {
		return nil, nil
	}
	b := tx.Bucket(BucketWriteSessions)
	if b == nil {
		return nil, nil
	}
	var active []types.WriteSession
	err := b.ForEach(func(_, v []byte) error {
		var sess types.WriteSession
		if err := json.Unmarshal(v, &sess); err != nil {
			return tgerr.Internal("corrupt WriteSession in state.bolt", err)
		}
		if now.Unix() < sess.ExpiresAtUnix {
			active = append(active, sess)
		}
		return nil
	})
	return active, err
}

// CreateDraftInput specifies parameters for staging an immutable UTF-8 draft in state.bolt.
type CreateDraftInput struct {
	ChatID          int64
	ChatHandle      string
	ChatTitle       string
	Reason          string
	RawText         []byte
	ReplyToMsgID    *int
	TopicID         *int
	NoWebpage       bool
	ConfirmRequired types.ConfirmMode
	TTL             time.Duration
}

// CreateDraft strips UTF-8 BOM, normalizes CRLF -> LF, counts exact UTF-16 code units,
// computes SHA-256, persists a non-zero crypto-random 64-bit random_id, and stores the draft as STAGED.
func CreateDraft(tx *bolt.Tx, in CreateDraftInput, now time.Time) (*types.DraftRecord, error) {
	if in.ChatID == 0 {
		return nil, tgerr.Usage("chat_id cannot be zero")
	}
	if strings.TrimSpace(in.Reason) == "" {
		return nil, tgerr.Usage("--reason is required to create a draft")
	}
	cleanText, err := types.NormalizeDraftText(in.RawText)
	if err != nil {
		return nil, err
	}
	if in.TTL <= 0 {
		in.TTL = DefaultWriteSessionTTL
	}
	confirm := in.ConfirmRequired
	if confirm == "" {
		confirm = types.ConfirmNone
	}

	draftID, err := generateDraftID()
	if err != nil {
		return nil, tgerr.Internal("failed to generate draft_id", err)
	}
	randomID, err := generateNonZeroRandomID()
	if err != nil {
		return nil, tgerr.Internal("failed to generate random_id", err)
	}

	exp := now.Add(in.TTL).UTC()
	rec := &types.DraftRecord{
		DraftID:         draftID,
		Status:          types.DraftStatusStaged,
		ChatID:          in.ChatID,
		ChatHandle:      in.ChatHandle,
		ChatTitle:       in.ChatTitle,
		Reason:          strings.TrimSpace(in.Reason),
		ReplyToMsgID:    in.ReplyToMsgID,
		TopicID:         in.TopicID,
		NoWebpage:       in.NoWebpage,
		UTF16Len:        types.UTF16Len(cleanText),
		DraftSHA256:     types.SHA256Hex(cleanText),
		Text:            cleanText,
		RandomID:        randomID,
		ConfirmRequired: confirm,
		CreatedAtUnix:   now.Unix(),
		ExpiresAtUnix:   exp.Unix(),
		ExpiresAtUTC:    exp.Format(time.RFC3339),
	}

	b := tx.Bucket(BucketDrafts)
	if b == nil {
		return nil, tgerr.Internal("drafts bucket not initialized", nil)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return nil, tgerr.Internal("failed to marshal DraftRecord", err)
	}
	if err := b.Put([]byte(draftID), raw); err != nil {
		return nil, tgerr.Internal("failed to store DraftRecord", err)
	}
	return rec, nil
}

// GetDraft loads a draft from `drafts` (read-only safe). Reports EXPIRED when past TTL.
func GetDraft(tx *bolt.Tx, draftID string, now time.Time) (*types.DraftRecord, error) {
	if !types.ValidateDraftID(draftID) {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}
	if tx == nil {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}
	b := tx.Bucket(BucketDrafts)
	if b == nil {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}
	raw := b.Get([]byte(draftID))
	if raw == nil {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}
	var rec types.DraftRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, tgerr.Internal("corrupt DraftRecord in state.bolt", err)
	}
	if (rec.Status == types.DraftStatusStaged || rec.Status == types.DraftStatusInFlight || rec.Status == types.DraftStatusFailedUnknown) &&
		now.Unix() >= rec.ExpiresAtUnix {
		rec.Status = types.DraftStatusExpired
	}
	return &rec, nil
}

// DiscardDraft transitions a STAGED draft to DISCARDED.
func DiscardDraft(tx *bolt.Tx, draftID string, now time.Time) (*types.DraftRecord, error) {
	rec, err := GetDraft(tx, draftID, now)
	if err != nil {
		return nil, err
	}
	if rec.Status != types.DraftStatusStaged {
		return nil, tgerr.WriteGate(fmt.Sprintf("cannot discard draft %s in status %s", draftID, rec.Status))
	}
	rec.Status = types.DraftStatusDiscarded
	if err := saveDraft(tx, rec); err != nil {
		return nil, err
	}
	return rec, nil
}

// BeginSend executes the atomic pre-RPC FSM transition for INV-WRITE-01:
//   - Primary send (!resume): requires status == STAGED (not expired) AND active write_session[chat_id].
//     Atomically deletes write_session[chat_id] (auto-relock BEFORE RPC), transitions draft STAGED -> IN_FLIGHT,
//     and records the sliding-hour rate-limit timestamp.
//   - Resume (resume == true): requires status ∈ {IN_FLIGHT, FAILED_UNKNOWN} (not expired).
//     Skips write_session check, does NOT double-charge rate-limit, keeps the exact persisted random_id,
//     and transitions to IN_FLIGHT.
func BeginSend(tx *bolt.Tx, draftID string, resume bool, now time.Time) (*types.DraftRecord, error) {
	b := tx.Bucket(BucketDrafts)
	if b == nil {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}
	raw := b.Get([]byte(draftID))
	if raw == nil {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}
	var rec types.DraftRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, tgerr.Internal("corrupt DraftRecord in state.bolt", err)
	}

	if now.Unix() >= rec.ExpiresAtUnix {
		if rec.Status != types.DraftStatusSent && rec.Status != types.DraftStatusDiscarded {
			rec.Status = types.DraftStatusExpired
			_ = saveDraft(tx, &rec)
		}
		return nil, tgerr.WriteGate(fmt.Sprintf("draft %s has expired", draftID))
	}

	if !resume {
		if rec.Status != types.DraftStatusStaged {
			return nil, tgerr.WriteGate(fmt.Sprintf("draft %s cannot be sent from status %s (use --resume only for IN_FLIGHT/FAILED_UNKNOWN)", draftID, rec.Status))
		}
		if _, ok, err := GetActiveWriteSession(tx, rec.ChatID, now); err != nil {
			return nil, err
		} else if !ok {
			return nil, tgerr.WriteGate(fmt.Sprintf("no active write session for chat %d (run 'tg write enable --chat %d --reason ...')", rec.ChatID, rec.ChatID))
		}
		// Auto-relock BEFORE network RPC!
		if err := DeleteWriteSession(tx, rec.ChatID); err != nil {
			return nil, tgerr.Internal("failed to auto-relock write session", err)
		}
		// Charge sliding 1-hour rate limit once on primary attempt.
		if err := RecordSendTimestamp(tx, rec.ChatID, now); err != nil {
			return nil, err
		}
		rec.Status = types.DraftStatusInFlight
	} else {
		if rec.Status != types.DraftStatusInFlight && rec.Status != types.DraftStatusFailedUnknown {
			return nil, tgerr.WriteGate(fmt.Sprintf("draft %s cannot be resumed from status %s", draftID, rec.Status))
		}
		rec.Status = types.DraftStatusInFlight
	}

	if err := saveDraft(tx, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// MarkDraftSent commits a sent draft (sentMsgID may be nil on RANDOM_ID_DUPLICATE deduplicated resume).
func MarkDraftSent(tx *bolt.Tx, draftID string, sentMsgID *int) (*types.DraftRecord, error) {
	b := tx.Bucket(BucketDrafts)
	if b == nil {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}
	raw := b.Get([]byte(draftID))
	if raw == nil {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}
	var rec types.DraftRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, tgerr.Internal("corrupt DraftRecord in state.bolt", err)
	}
	rec.Status = types.DraftStatusSent
	rec.SentMsgID = sentMsgID
	if err := saveDraft(tx, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// MarkDraftFailedUnknown transitions an IN_FLIGHT draft to FAILED_UNKNOWN on network ambiguity.
func MarkDraftFailedUnknown(tx *bolt.Tx, draftID string) (*types.DraftRecord, error) {
	b := tx.Bucket(BucketDrafts)
	if b == nil {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}
	raw := b.Get([]byte(draftID))
	if raw == nil {
		return nil, tgerr.NotFound(fmt.Sprintf("draft %q not found", draftID))
	}
	var rec types.DraftRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, tgerr.Internal("corrupt DraftRecord in state.bolt", err)
	}
	rec.Status = types.DraftStatusFailedUnknown
	if err := saveDraft(tx, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func saveDraft(tx *bolt.Tx, rec *types.DraftRecord) error {
	b := tx.Bucket(BucketDrafts)
	if b == nil {
		return tgerr.Internal("drafts bucket not initialized", nil)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return tgerr.Internal("failed to marshal DraftRecord", err)
	}
	return b.Put([]byte(rec.DraftID), raw)
}

func generateDraftID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "drf_" + hex.EncodeToString(b[:]), nil
}

func generateNonZeroRandomID() (int64, error) {
	for i := 0; i < 8; i++ {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return 0, err
		}
		v := int64(binary.BigEndian.Uint64(b[:]))
		if v != 0 {
			return v, nil
		}
	}
	return 1, nil
}

// CountSendsLastHour returns the number of recorded sends in the sliding 1-hour window
// for chatID and globally across the account (read-only safe).
func CountSendsLastHour(tx *bolt.Tx, chatID int64, now time.Time) (chatCount int, globalCount int, err error) {
	if tx == nil {
		return 0, 0, nil
	}
	b := tx.Bucket(BucketRateLimits)
	if b == nil {
		return 0, 0, nil
	}
	cutoff := now.Add(-SlidingRateWindow).Unix()

	chatTS, err := readTimestamps(b, chatRateKey(chatID))
	if err != nil {
		return 0, 0, err
	}
	globalTS, err := readTimestamps(b, []byte("global"))
	if err != nil {
		return 0, 0, err
	}
	return len(pruneTimestamps(chatTS, cutoff)), len(pruneTimestamps(globalTS, cutoff)), nil
}

// RecordSendTimestamp appends now to both the per-chat and global sliding 1-hour rate limit logs,
// pruning timestamps older than 1 hour.
func RecordSendTimestamp(tx *bolt.Tx, chatID int64, now time.Time) error {
	b := tx.Bucket(BucketRateLimits)
	if b == nil {
		return tgerr.Internal("rate_limits bucket not initialized", nil)
	}
	cutoff := now.Add(-SlidingRateWindow).Unix()
	nowUnix := now.Unix()

	for _, key := range [][]byte{chatRateKey(chatID), []byte("global")} {
		ts, err := readTimestamps(b, key)
		if err != nil {
			return err
		}
		pruned := append(pruneTimestamps(ts, cutoff), nowUnix)
		raw, err := json.Marshal(pruned)
		if err != nil {
			return tgerr.Internal("failed to marshal rate timestamps", err)
		}
		if err := b.Put(key, raw); err != nil {
			return tgerr.Internal("failed to persist rate timestamps", err)
		}
	}
	return nil
}

func chatRateKey(chatID int64) []byte {
	return []byte("chat:" + strconv.FormatInt(chatID, 10))
}

func readTimestamps(b *bolt.Bucket, key []byte) ([]int64, error) {
	raw := b.Get(key)
	if raw == nil {
		return nil, nil
	}
	var ts []int64
	if err := json.Unmarshal(raw, &ts); err != nil {
		return nil, tgerr.Internal("corrupt rate_limits entry in state.bolt", err)
	}
	return ts, nil
}

func pruneTimestamps(ts []int64, cutoff int64) []int64 {
	var out []int64
	for _, t := range ts {
		if t > cutoff {
			out = append(out, t)
		}
	}
	return out
}

// CircuitBreakerEntry persists FLOOD_WAIT_X backoff windows across CLI invocations (INV-FLOOD-01).
type CircuitBreakerEntry struct {
	RetryNotBeforeUnix int64  `json:"retry_not_before_unix"`
	Reason             string `json:"reason,omitempty"`
}

// SetCircuitBreaker persists a FloodWait block until now + retryAfter for methodClass.
func SetCircuitBreaker(tx *bolt.Tx, methodClass string, retryAfter time.Duration, reason string, now time.Time) error {
	b := tx.Bucket(BucketRateLimits)
	if b == nil {
		return tgerr.Internal("rate_limits bucket not initialized", nil)
	}
	entry := CircuitBreakerEntry{
		RetryNotBeforeUnix: now.Add(retryAfter).Unix(),
		Reason:             reason,
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return tgerr.Internal("failed to marshal CircuitBreakerEntry", err)
	}
	return b.Put([]byte("cb:"+methodClass), raw)
}

// CheckCircuitBreaker reports whether methodClass is currently blocked by an active FloodWait window.
func CheckCircuitBreaker(tx *bolt.Tx, methodClass string, now time.Time) (blocked bool, retryAfterSec int, err error) {
	if tx == nil {
		return false, 0, nil
	}
	b := tx.Bucket(BucketRateLimits)
	if b == nil {
		return false, 0, nil
	}
	raw := b.Get([]byte("cb:" + methodClass))
	if raw == nil {
		return false, 0, nil
	}
	var entry CircuitBreakerEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return false, 0, tgerr.Internal("corrupt circuit_breaker entry in state.bolt", err)
	}
	rem := entry.RetryNotBeforeUnix - now.Unix()
	if rem > 0 {
		return true, int(rem), nil
	}
	return false, 0, nil
}

type resolveBudgetEntry struct {
	DateUTC string `json:"date_utc"`
	Used    int    `json:"used"`
}

// GetResolveBudgetUsed returns how many contacts.resolveUsername calls were consumed on now's UTC date.
func GetResolveBudgetUsed(tx *bolt.Tx, now time.Time) (int, error) {
	if tx == nil {
		return 0, nil
	}
	b := tx.Bucket(BucketResolveBudget)
	if b == nil {
		return 0, nil
	}
	day := now.UTC().Format("2006-01-02")
	raw := b.Get([]byte(day))
	if raw == nil {
		return 0, nil
	}
	var e resolveBudgetEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		return 0, tgerr.Internal("corrupt resolve_budget entry", err)
	}
	return e.Used, nil
}

// ConsumeResolveBudget increments today's UTC resolveUsername counter, returning ExitRateLimited (7) when exhausted.
func ConsumeResolveBudget(tx *bolt.Tx, dailyLimit int, now time.Time) (remaining int, err error) {
	if dailyLimit <= 0 {
		dailyLimit = DefaultResolveDailyBudget
	}
	b := tx.Bucket(BucketResolveBudget)
	if b == nil {
		return 0, tgerr.Internal("resolve_budget bucket not initialized", nil)
	}
	day := now.UTC().Format("2006-01-02")
	used, err := GetResolveBudgetUsed(tx, now)
	if err != nil {
		return 0, err
	}
	if used >= dailyLimit {
		// Compute seconds remaining until next UTC midnight.
		nextMidnight := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day()+1, 0, 0, 0, 0, time.UTC)
		retrySec := int(nextMidnight.Sub(now.UTC()).Seconds())
		if retrySec < 1 {
			retrySec = 1
		}
		return 0, tgerr.RateLimited(
			fmt.Sprintf("daily contacts.resolveUsername budget exhausted (%d/%d)", used, dailyLimit),
			retrySec,
			false,
		)
	}
	used++
	raw, err := json.Marshal(resolveBudgetEntry{DateUTC: day, Used: used})
	if err != nil {
		return 0, tgerr.Internal("failed to marshal resolve_budget entry", err)
	}
	if err := b.Put([]byte(day), raw); err != nil {
		return 0, tgerr.Internal("failed to persist resolve_budget entry", err)
	}
	return dailyLimit - used, nil
}

// SetMeta stores a string metadata key in the `meta` bucket.
func SetMeta(tx *bolt.Tx, key, value string) error {
	b := tx.Bucket(BucketMeta)
	if b == nil {
		return tgerr.Internal("meta bucket not initialized", nil)
	}
	return b.Put([]byte(key), []byte(value))
}

// GetMeta retrieves a string metadata key from the `meta` bucket.
func GetMeta(tx *bolt.Tx, key string) (string, bool) {
	if tx == nil {
		return "", false
	}
	b := tx.Bucket(BucketMeta)
	if b == nil {
		return "", false
	}
	v := b.Get([]byte(key))
	if v == nil {
		return "", false
	}
	return string(v), true
}
