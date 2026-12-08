package tgclient

import (
	"context"
	stderrors "errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/telegram/auth"
	gotdErr "github.com/gotd/td/tgerr"
	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/store"
)

// FloodWaitPersistThreshold: any FLOOD_WAIT_X > 15s is synchronously persisted to state.bolt (INV-FLOOD-01).
const FloodWaitPersistThreshold = DefaultFloodPersistSec * time.Second

// ErrRandomIDDuplicate signals Telegram confirmed a message with the same random_id was already committed.
var ErrRandomIDDuplicate = stderrors.New("RANDOM_ID_DUPLICATE")

// CheckCircuitBreaker fails fast with ExitRateLimited (exit code 7) BEFORE opening any network connection
// whenever state.bolt has an active FloodWait window for methodClass (INV-FLOOD-01).
func CheckCircuitBreaker(ctx context.Context, st *store.Store, methodClass string, now time.Time) error {
	if st == nil {
		return nil
	}
	var (
		blocked  bool
		retrySec int
	)
	if err := st.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		var err error
		blocked, retrySec, err = store.CheckCircuitBreaker(tx, methodClass, now)
		return err
	}); err != nil {
		return err
	}
	if blocked {
		return tgerr.RateLimited(
			fmt.Sprintf("FLOOD_WAIT circuit breaker active for %s; retry after %ds", methodClass, retrySec),
			retrySec,
			false,
		).WithHint(fmt.Sprintf("wait %d seconds before retrying Telegram requests", retrySec))
	}
	return nil
}

// MapMTProtoError translates gotd/td MTProto RPC errors into frozen ICD exit codes (0..9),
// persisting FLOOD_WAIT_X (>15s) into state.bolt circuit breaker synchronously.
func MapMTProtoError(ctx context.Context, st *store.Store, methodClass string, partial bool, err error, now time.Time) error {
	if err == nil {
		return nil
	}
	// Preserve already-classified AppErrors.
	var ae *tgerr.AppError
	if stderrors.As(err, &ae) {
		return ae
	}

	if gotdErr.Is(err, "RANDOM_ID_DUPLICATE") {
		return ErrRandomIDDuplicate
	}

	if waitDur, ok := gotdErr.AsFloodWait(err); ok {
		sec := int(math.Ceil(waitDur.Seconds()))
		if sec < 1 {
			sec = 1
		}
		if waitDur > FloodWaitPersistThreshold && st != nil {
			_ = st.WithWrite(ctx, func(tx *bolt.Tx) error {
				return store.SetCircuitBreaker(tx, methodClass, waitDur, err.Error(), now)
			})
		}
		return tgerr.RateLimited(
			fmt.Sprintf("Telegram FLOOD_WAIT_%d on %s", sec, methodClass),
			sec,
			partial,
		).WithCause(err).WithHint(fmt.Sprintf("wait at least %d seconds before retrying", sec))
	}

	if gotdErr.Is(err, "PEER_FLOOD") {
		return tgerr.RateLimited("Telegram PEER_FLOOD account restriction", 300, partial).WithCause(err)
	}

	if auth.IsUnauthorized(err) || auth.IsKeyUnregistered(err) ||
		gotdErr.Is(err, "SESSION_REVOKED", "SESSION_EXPIRED", "AUTH_KEY_DUPLICATED", "USER_DEACTIVATED", "USER_DEACTIVATED_BAN") {
		return tgerr.AuthRequired("Telegram session is missing, expired, or revoked").WithCause(err)
	}

	if gotdErr.Is(err,
		"CHANNEL_INVALID", "CHANNEL_PRIVATE", "CHAT_ID_INVALID", "PEER_ID_INVALID",
		"USER_ID_INVALID", "USERNAME_NOT_OCCUPIED", "USERNAME_INVALID",
		"MSG_ID_INVALID", "MESSAGE_ID_INVALID", "TOPIC_ID_INVALID", "TOPICS_EMPTY",
	) {
		return tgerr.NotFound("Telegram resource not found: " + err.Error()).WithCause(err)
	}

	return tgerr.Internal("Telegram RPC failed: "+err.Error(), err)
}

// ParseFileMigrateDC extracts the target DC ID from a Telegram FILE_MIGRATE_X RPC error.
func ParseFileMigrateDC(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	if rpcErr, ok := gotdErr.As(err); ok {
		if strings.HasPrefix(rpcErr.Type, "FILE_MIGRATE") {
			if rpcErr.Argument > 0 {
				return rpcErr.Argument, true
			}
			parts := strings.Split(rpcErr.Message, "_")
			if len(parts) > 0 {
				if n, pErr := strconv.Atoi(parts[len(parts)-1]); pErr == nil && n > 0 {
					return n, true
				}
			}
		}
	}
	return 0, false
}
