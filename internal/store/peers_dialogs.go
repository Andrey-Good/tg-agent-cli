package store

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
)

// UpsertPeer persists a peer record in `peers` and indexes all active Usernames[] in `usernames`.
// Enforces INV-PEER-01:
//  1. An incoming min=true object NEVER overwrites a stored full (is_min=false) access_hash.
//  2. All active usernames (primary + Usernames[]) are indexed with ResolvedAtUnix for TTL checks.
//  3. Basic-group -> supergroup migration (MigratedToID) is persisted on the chat record without touching policy.
func UpsertPeer(tx *bolt.Tx, rec types.PeerRecord, now time.Time) error {
	if rec.MarkedID == 0 {
		return tgerr.Usage("cannot upsert peer with marked_id == 0")
	}
	peersB := tx.Bucket(BucketPeers)
	usersB := tx.Bucket(BucketUsernames)
	if peersB == nil || usersB == nil {
		return tgerr.Internal("store buckets not initialized", nil)
	}

	key := encodeInt64Key(rec.MarkedID)
	var existing types.PeerRecord
	hasExisting := false
	if raw := peersB.Get(key); raw != nil {
		if err := json.Unmarshal(raw, &existing); err == nil {
			hasExisting = true
		}
	}

	// INV-PEER-01: protect full access_hash from min=true downgrade.
	if rec.IsMin && hasExisting && !existing.IsMin {
		rec.AccessHash = existing.AccessHash
		rec.IsMin = false
		if rec.Title == "" {
			rec.Title = existing.Title
		}
		if rec.MigratedToID == 0 {
			rec.MigratedToID = existing.MigratedToID
		}
		if !rec.IsForum {
			rec.IsForum = existing.IsForum
		}
		if !rec.IsMegagroup {
			rec.IsMegagroup = existing.IsMegagroup
		}
		if !rec.IsBroadcast {
			rec.IsBroadcast = existing.IsBroadcast
		}
		if len(rec.Usernames) == 0 && rec.Username == "" {
			rec.Username = existing.Username
			rec.Usernames = existing.Usernames
		}
	} else if hasExisting && rec.MigratedToID == 0 && existing.MigratedToID != 0 {
		rec.MigratedToID = existing.MigratedToID
	}

	// Collect deduplicated normalized usernames from primary Username + Usernames[].
	seen := make(map[string]struct{})
	var allHandles []string
	addHandle := func(h string) {
		n := types.NormalizeUsername(h)
		if n == "" {
			return
		}
		if _, dup := seen[n]; !dup {
			seen[n] = struct{}{}
			allHandles = append(allHandles, n)
		}
	}
	addHandle(rec.Username)
	for _, u := range rec.Usernames {
		addHandle(u)
	}
	sort.Strings(allHandles)
	rec.Username = types.NormalizeUsername(rec.Username)
	if rec.Username == "" && len(allHandles) > 0 {
		rec.Username = allHandles[0]
	}
	rec.Usernames = allHandles
	rec.UpdatedAtUnix = now.Unix()

	// If this is a non-min update, clean up handles that this peer previously owned but no longer has.
	if hasExisting && !rec.IsMin {
		oldHandles := append([]string{existing.Username}, existing.Usernames...)
		for _, oh := range oldHandles {
			oh = types.NormalizeUsername(oh)
			if oh == "" {
				continue
			}
			if _, stillPresent := seen[oh]; !stillPresent {
				if curRaw := usersB.Get([]byte(oh)); curRaw != nil {
					var cur types.UsernameRecord
					if json.Unmarshal(curRaw, &cur) == nil && cur.MarkedID == rec.MarkedID {
						_ = usersB.Delete([]byte(oh))
					}
				}
			}
		}
	}

	payload, err := json.Marshal(rec)
	if err != nil {
		return tgerr.Internal("failed to marshal PeerRecord", err)
	}
	if err := peersB.Put(key, payload); err != nil {
		return tgerr.Internal("failed to store PeerRecord", err)
	}

	// Index all active usernames.
	for _, h := range allHandles {
		ur, err := json.Marshal(types.UsernameRecord{
			MarkedID:       rec.MarkedID,
			ResolvedAtUnix: now.Unix(),
		})
		if err != nil {
			return tgerr.Internal("failed to marshal UsernameRecord", err)
		}
		if err := usersB.Put([]byte(h), ur); err != nil {
			return tgerr.Internal("failed to store UsernameRecord", err)
		}
	}
	return nil
}

// GetPeer retrieves a cached peer record by canonical TDLib marked_id.
func GetPeer(tx *bolt.Tx, markedID int64) (*types.PeerRecord, bool, error) {
	if tx == nil {
		return nil, false, nil
	}
	b := tx.Bucket(BucketPeers)
	if b == nil {
		return nil, false, nil
	}
	raw := b.Get(encodeInt64Key(markedID))
	if raw == nil {
		return nil, false, nil
	}
	var rec types.PeerRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, false, tgerr.Internal("corrupt PeerRecord in state.bolt", err)
	}
	return &rec, true, nil
}

// LookupUsername resolves a @username (with or without '@') from the local username cache
// and reports whether the entry is still fresh within ttl.
func LookupUsername(tx *bolt.Tx, handle string, ttl time.Duration, now time.Time) (markedID int64, fresh bool, found bool, err error) {
	if tx == nil {
		return 0, false, false, nil
	}
	b := tx.Bucket(BucketUsernames)
	if b == nil {
		return 0, false, false, nil
	}
	norm := types.NormalizeUsername(handle)
	if norm == "" {
		return 0, false, false, nil
	}
	raw := b.Get([]byte(norm))
	if raw == nil {
		return 0, false, false, nil
	}
	var rec types.UsernameRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return 0, false, false, tgerr.Internal("corrupt UsernameRecord in state.bolt", err)
	}
	isFresh := ttl <= 0 || (now.Unix()-rec.ResolvedAtUnix) <= int64(ttl.Seconds())
	return rec.MarkedID, isFresh, true, nil
}

// SaveDialogsCache persists a dialog list snapshot for folder_0 (Main) or folder_1 (Archive).
func SaveDialogsCache(tx *bolt.Tx, cache types.DialogsCache) error {
	b := tx.Bucket(BucketDialogs)
	if b == nil {
		return tgerr.Internal("dialogs bucket not initialized", nil)
	}
	key := []byte(fmt.Sprintf("folder_%d", cache.FolderID))
	raw, err := json.Marshal(cache)
	if err != nil {
		return tgerr.Internal("failed to marshal DialogsCache", err)
	}
	if err := b.Put(key, raw); err != nil {
		return tgerr.Internal("failed to store DialogsCache", err)
	}
	return nil
}

// GetDialogsCache loads a cached folder dialog snapshot.
func GetDialogsCache(tx *bolt.Tx, folderID int) (*types.DialogsCache, bool, error) {
	if tx == nil {
		return nil, false, nil
	}
	b := tx.Bucket(BucketDialogs)
	if b == nil {
		return nil, false, nil
	}
	raw := b.Get([]byte(fmt.Sprintf("folder_%d", folderID)))
	if raw == nil {
		return nil, false, nil
	}
	var cache types.DialogsCache
	if err := json.Unmarshal(raw, &cache); err != nil {
		return nil, false, tgerr.Internal("corrupt DialogsCache in state.bolt", err)
	}
	return &cache, true, nil
}

// IsDialogsCacheFresh returns true if cache is complete and younger than ttl (default 60s).
func IsDialogsCacheFresh(cache *types.DialogsCache, ttl time.Duration, now time.Time) bool {
	if cache == nil || !cache.Complete {
		return false
	}
	if ttl <= 0 {
		ttl = DefaultDialogsCacheTTL
	}
	age := now.Unix() - cache.CachedAtUnix
	return age >= 0 && age <= int64(ttl.Seconds())
}
