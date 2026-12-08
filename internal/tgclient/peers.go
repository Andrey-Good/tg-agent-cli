package tgclient

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"
	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/store"
	"tg-agent-cli/internal/types"
)

// ResolvedPeer holds a canonical TDLib peer + MTProto InputPeer ready for RPCs.
type ResolvedPeer struct {
	MarkedID   int64
	PeerKind   types.PeerKind
	PlainID    int64
	AccessHash int64
	Handle     string
	Title      string
	IsForum    bool
	MigratedTo int64
	InputPeer  tg.InputPeerClass
}

// IngestEntities extracts tg.User and tg.Chat/tg.Channel metadata into PeerStore
// under one short-phase write transaction, preserving full access_hash against min=true (INV-PEER-01).
func (e *Engine) IngestEntities(ctx context.Context, users []tg.UserClass, chats []tg.ChatClass) error {
	if e.Store == nil || (len(users) == 0 && len(chats) == 0) {
		return nil
	}
	now := e.now()
	records := make([]types.PeerRecord, 0, len(users)+len(chats))

	for _, uc := range users {
		u, ok := uc.(*tg.User)
		if !ok || u.ID <= 0 {
			continue
		}
		mid, err := types.EncodeUserID(u.ID)
		if err != nil {
			continue
		}
		var handles []string
		for _, un := range u.Usernames {
			if un.Active && un.Username != "" {
				handles = append(handles, un.Username)
			}
		}
		title := strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
		if title == "" {
			title = u.Username
		}
		records = append(records, types.PeerRecord{
			MarkedID:   mid,
			PeerType:   types.PeerUser,
			AccessHash: u.AccessHash,
			IsMin:      u.Min,
			Username:   u.Username,
			Usernames:  handles,
			Title:      title,
			IsBot:      u.Bot,
			IsContact:  u.Contact || u.MutualContact,
		})
	}

	for _, cc := range chats {
		switch c := cc.(type) {
		case *tg.Chat:
			if c.ID <= 0 {
				continue
			}
			mid, err := types.EncodeChatID(c.ID)
			if err != nil {
				continue
			}
			var migratedTo int64
			if ic, ok := c.MigratedTo.(*tg.InputChannel); ok && ic.ChannelID > 0 {
				if mID, mErr := types.EncodeChannelID(ic.ChannelID); mErr == nil {
					migratedTo = mID
				}
			}
			records = append(records, types.PeerRecord{
				MarkedID:     mid,
				PeerType:     types.PeerChat,
				Title:        c.Title,
				MigratedToID: migratedTo,
			})
		case *tg.Channel:
			if c.ID <= 0 {
				continue
			}
			mid, err := types.EncodeChannelID(c.ID)
			if err != nil {
				continue
			}
			var handles []string
			for _, un := range c.Usernames {
				if un.Active && un.Username != "" {
					handles = append(handles, un.Username)
				}
			}
			records = append(records, types.PeerRecord{
				MarkedID:    mid,
				PeerType:    types.PeerChannel,
				AccessHash:  c.AccessHash,
				IsMin:       c.Min,
				Username:    c.Username,
				Usernames:   handles,
				Title:       c.Title,
				IsBroadcast: c.Broadcast,
				IsMegagroup: c.Megagroup,
				IsForum:     c.Forum,
			})
		}
	}

	if len(records) == 0 {
		return nil
	}
	return e.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
		for _, rec := range records {
			if err := store.UpsertPeer(tx, rec, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// BuildInputPeer converts a cached PeerRecord into a tg.InputPeerClass.
func BuildInputPeer(rec *types.PeerRecord) (tg.InputPeerClass, error) {
	if rec == nil {
		return nil, tgerr.NotFound("peer record missing")
	}
	kind, plain, err := types.DecodePeerID(rec.MarkedID)
	if err != nil {
		return nil, err
	}
	switch kind {
	case types.PeerUser:
		if rec.IsMin {
			return nil, tgerr.NotFound(fmt.Sprintf("peer %d only has min access_hash; dialogs refresh required", rec.MarkedID))
		}
		return &tg.InputPeerUser{UserID: plain, AccessHash: rec.AccessHash}, nil
	case types.PeerChat:
		return &tg.InputPeerChat{ChatID: plain}, nil
	case types.PeerChannel:
		if rec.IsMin {
			return nil, tgerr.NotFound(fmt.Sprintf("channel %d only has min access_hash; dialogs refresh required", rec.MarkedID))
		}
		return &tg.InputPeerChannel{ChannelID: plain, AccessHash: rec.AccessHash}, nil
	default:
		return nil, tgerr.NotFound(fmt.Sprintf("unsupported peer kind %q", kind))
	}
}

// ResolveTarget resolves "me", "@username", or numeric TDLib marked_id into a ResolvedPeer.
// Resolution order for @username:
//  1. Fresh local username cache (within username_cache_ttl_sec)
//  2. Local dialogs refresh (avoids burning resolveUsername quota!)
//  3. contacts.resolveUsername bounded by daily resolve_budget (ExitRateLimited when exhausted)
func (e *Engine) ResolveTarget(ctx context.Context, rawTarget string) (*ResolvedPeer, error) {
	target, err := types.ParseChatTarget(rawTarget)
	if err != nil {
		return nil, err
	}

	switch target.Kind {
	case types.TargetSelf:
		return e.resolveSelf(ctx)
	case types.TargetMarkedID:
		return e.resolveMarkedID(ctx, target.MarkedID, target.PeerKind)
	case types.TargetUsername:
		return e.resolveUsername(ctx, target.Username)
	default:
		return nil, tgerr.Usage(fmt.Sprintf("unsupported chat target %q", rawTarget))
	}
}

func (e *Engine) resolveSelf(ctx context.Context) (*ResolvedPeer, error) {
	// Fast path: check cached self_user_id in meta bucket.
	var cachedID int64
	var cachedPeer *types.PeerRecord
	if e.Store != nil {
		_ = e.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
			if raw, ok := store.GetMeta(tx, "self_user_id"); ok {
				if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
					cachedID = id
					cachedPeer, _, _ = store.GetPeer(tx, id)
				}
			}
			return nil
		})
	}
	if cachedID > 0 {
		handle := "me"
		title := "Saved Messages"
		var accessHash int64
		if cachedPeer != nil {
			accessHash = cachedPeer.AccessHash
			if cachedPeer.Username != "" {
				handle = "@" + cachedPeer.Username
			}
		}
		return &ResolvedPeer{
			MarkedID:   cachedID,
			PeerKind:   types.PeerUser,
			PlainID:    cachedID,
			AccessHash: accessHash,
			Handle:     handle,
			Title:      title,
			InputPeer:  &tg.InputPeerSelf{},
		}, nil
	}

	// Network lookup via ModeRead: users.getUsers([InputUserSelf]).
	users, err := e.readAPI().UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUserSelf{}})
	if err != nil {
		return nil, MapMTProtoError(ctx, e.Store, "read", false, err, e.now())
	}
	if err := e.IngestEntities(ctx, users, nil); err != nil {
		return nil, err
	}
	for _, uc := range users {
		if u, ok := uc.(*tg.User); ok && u.ID > 0 {
			if e.Store != nil {
				_ = e.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
					return store.SetMeta(tx, "self_user_id", strconv.FormatInt(u.ID, 10))
				})
			}
			handle := "me"
			if u.Username != "" {
				handle = "@" + u.Username
			}
			return &ResolvedPeer{
				MarkedID:   u.ID,
				PeerKind:   types.PeerUser,
				PlainID:    u.ID,
				AccessHash: u.AccessHash,
				Handle:     handle,
				Title:      "Saved Messages",
				InputPeer:  &tg.InputPeerSelf{},
			}, nil
		}
	}
	return nil, tgerr.AuthRequired("failed to resolve authenticated self user")
}

func (e *Engine) resolveMarkedID(ctx context.Context, markedID int64, kind types.PeerKind) (*ResolvedPeer, error) {
	_, plain, err := types.DecodePeerID(markedID)
	if err != nil {
		return nil, err
	}

	// Basic group peerChat does not need access_hash, though we still enrich metadata from cache if present.
	rec := e.lookupPeerCache(ctx, markedID)
	if rec != nil && (!rec.IsMin || kind == types.PeerChat) {
		return e.peerRecordToResolved(rec)
	}
	if kind == types.PeerChat {
		return &ResolvedPeer{
			MarkedID:  markedID,
			PeerKind:  types.PeerChat,
			PlainID:   plain,
			InputPeer: &tg.InputPeerChat{ChatID: plain},
		}, nil
	}

	// Hydrate dialogs (Main then Archive) to recover full access_hash.
	if _, err := e.LoadFolderDialogs(ctx, 0, true); err != nil {
		return nil, err
	}
	if rec = e.lookupPeerCache(ctx, markedID); rec != nil && !rec.IsMin {
		return e.peerRecordToResolved(rec)
	}
	if _, err := e.LoadFolderDialogs(ctx, 1, true); err != nil {
		return nil, err
	}
	if rec = e.lookupPeerCache(ctx, markedID); rec != nil && !rec.IsMin {
		return e.peerRecordToResolved(rec)
	}

	return nil, tgerr.NotFound(fmt.Sprintf("chat %d not found in dialogs or peer cache", markedID))
}

func (e *Engine) resolveUsername(ctx context.Context, username string) (*ResolvedPeer, error) {
	now := e.now()
	ttl := e.Config.UsernameTTL()

	// 1. Check local username cache if still fresh.
	if rp := e.tryUsernameFromCache(ctx, username, ttl, now); rp != nil {
		return rp, nil
	}

	// 2. Refresh dialogs (Main) before burning daily contacts.resolveUsername budget!
	if _, err := e.LoadFolderDialogs(ctx, 0, true); err != nil {
		return nil, err
	}
	if rp := e.tryUsernameFromCache(ctx, username, ttl, now); rp != nil {
		return rp, nil
	}

	// 3. Consume 1 unit from daily resolve_budget (fail with ExitRateLimited if exhausted).
	if e.Store != nil {
		if err := e.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
			_, err := store.ConsumeResolveBudget(tx, e.Config.ResolveBudget(), now)
			return err
		}); err != nil {
			return nil, err
		}
	}

	res, err := e.readAPI().ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{
		Username: username,
	})
	if err != nil {
		return nil, MapMTProtoError(ctx, e.Store, "resolve", false, err, e.now())
	}
	if err := e.IngestEntities(ctx, res.Users, res.Chats); err != nil {
		return nil, err
	}
	markedID, _, err := types.FromTGPeer(res.Peer)
	if err != nil {
		return nil, tgerr.NotFound(fmt.Sprintf("username @%s resolved to unsupported peer", username))
	}
	if rec := e.lookupPeerCache(ctx, markedID); rec != nil && !rec.IsMin {
		return e.peerRecordToResolved(rec)
	}
	return nil, tgerr.NotFound(fmt.Sprintf("username @%s could not be resolved to full peer", username))
}

func (e *Engine) tryUsernameFromCache(ctx context.Context, username string, ttl interface{ Seconds() float64 }, now interface{ Unix() int64 }) *ResolvedPeer {
	if e.Store == nil {
		return nil
	}
	var rec *types.PeerRecord
	_ = e.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		markedID, fresh, found, err := store.LookupUsername(tx, username, e.Config.UsernameTTL(), e.now())
		if err != nil || !found || !fresh {
			return nil
		}
		if p, ok, pErr := store.GetPeer(tx, markedID); pErr == nil && ok && !p.IsMin {
			rec = p
		}
		return nil
	})
	if rec == nil {
		return nil
	}
	rp, err := e.peerRecordToResolved(rec)
	if err != nil {
		return nil
	}
	return rp
}

func (e *Engine) lookupPeerCache(ctx context.Context, markedID int64) *types.PeerRecord {
	if e.Store == nil {
		return nil
	}
	var out *types.PeerRecord
	_ = e.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		if rec, ok, err := store.GetPeer(tx, markedID); err == nil && ok {
			out = rec
		}
		return nil
	})
	return out
}

func (e *Engine) peerRecordToResolved(rec *types.PeerRecord) (*ResolvedPeer, error) {
	ip, err := BuildInputPeer(rec)
	if err != nil {
		return nil, err
	}
	kind, plain, err := types.DecodePeerID(rec.MarkedID)
	if err != nil {
		return nil, err
	}
	handle := ""
	if rec.Username != "" {
		handle = "@" + rec.Username
	}
	return &ResolvedPeer{
		MarkedID:   rec.MarkedID,
		PeerKind:   kind,
		PlainID:    plain,
		AccessHash: rec.AccessHash,
		Handle:     handle,
		Title:      rec.Title,
		IsForum:    rec.IsForum,
		MigratedTo: rec.MigratedToID,
		InputPeer:  ip,
	}, nil
}
