package tgclient

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/store"
	"tg-agent-cli/internal/types"
)

// ListChatsOptions configures `tg chats`.
type ListChatsOptions struct {
	Folder     string
	TypeFilter string // dm|bot|group|supergroup|forum|channel
	Query      string
	UnreadOnly bool
	Limit      int
	Refresh    bool
	Location   *time.Location
}

// ListFolders executes `tg folders`.
// Without --counts: performs EXACTLY 1 RPC (`messages.getDialogFilters`) (INV-FOLDER-01).
// With --counts: evaluates exact peer & unread counts per folder using getPeerDialogs fast-path
// for explicit-only folders and cached full dialog scans for category folders.
func (e *Engine) ListFolders(ctx context.Context, withCounts bool, refresh bool) ([]types.Folder, error) {
	dfRes, err := e.readAPI().MessagesGetDialogFilters(ctx)
	if err != nil {
		return nil, MapMTProtoError(ctx, e.Store, "read", false, err, e.now())
	}

	folders := []types.Folder{
		{ID: 0, Kind: "system", Title: "Main"},
		{ID: 1, Kind: "system", Title: "Archive"},
	}

	type filterMeta struct {
		idx int
		raw tg.DialogFilterClass
	}
	var customMetas []filterMeta

	for _, fc := range dfRes.Filters {
		switch f := fc.(type) {
		case *tg.DialogFilter:
			idx := len(folders)
			folders = append(folders, types.Folder{
				ID:    f.ID,
				Kind:  "custom",
				Title: f.Title.Text,
			})
			customMetas = append(customMetas, filterMeta{idx: idx, raw: f})
		case *tg.DialogFilterChatlist:
			idx := len(folders)
			folders = append(folders, types.Folder{
				ID:    f.ID,
				Kind:  "chatlist",
				Title: f.Title.Text,
			})
			customMetas = append(customMetas, filterMeta{idx: idx, raw: f})
		}
	}

	if !withCounts {
		return folders, nil
	}

	// Compute counts for Main (0) and Archive (1).
	mainDialogs, err := e.LoadFolderDialogs(ctx, 0, refresh)
	if err != nil {
		return nil, err
	}
	archDialogs, err := e.LoadFolderDialogs(ctx, 1, refresh)
	if err != nil {
		return nil, err
	}
	setFolderCounts(&folders[0], mainDialogs.Entries)
	setFolderCounts(&folders[1], archDialogs.Entries)

	for _, cm := range customMetas {
		entries, err := e.evaluateCustomFilter(ctx, cm.raw, mainDialogs, archDialogs, refresh)
		if err != nil {
			return nil, err
		}
		setFolderCounts(&folders[cm.idx], entries)
	}

	return folders, nil
}

func setFolderCounts(f *types.Folder, entries []types.DialogEntry) {
	peers := len(entries)
	unread := 0
	for _, de := range entries {
		if de.UnreadCount > 0 || de.UnreadMark {
			unread++
		}
	}
	f.Peers = &peers
	f.Unread = &unread
}

// ListChats executes `tg chats` with optional --folder, --type, --query, --unread-only, --limit, --refresh.
func (e *Engine) ListChats(ctx context.Context, opts ListChatsOptions) ([]types.Chat, error) {
	if opts.Limit == 0 {
		opts.Limit = 50
	}
	if opts.Limit < 1 || opts.Limit > 250 {
		return nil, tgerr.Usage("--limit must be between 1 and 250")
	}
	if opts.TypeFilter != "" {
		switch strings.ToLower(opts.TypeFilter) {
		case "dm", "bot", "group", "supergroup", "forum", "channel":
		default:
			return nil, tgerr.Usage(fmt.Sprintf("invalid --type %q (expected dm|bot|group|supergroup|forum|channel)", opts.TypeFilter))
		}
	}
	loc := opts.Location
	if loc == nil {
		loc = time.Local
	}

	var entries []types.DialogEntry
	sel := strings.TrimSpace(opts.Folder)

	if sel == "" || strings.EqualFold(sel, "main") || sel == "0" {
		forceFull := opts.Refresh || opts.UnreadOnly
		cache, err := e.LoadFolderDialogs(ctx, 0, forceFull)
		if err != nil {
			return nil, err
		}
		entries = cache.Entries
	} else if strings.EqualFold(sel, "archive") || sel == "1" {
		forceFull := opts.Refresh || opts.UnreadOnly
		cache, err := e.LoadFolderDialogs(ctx, 1, forceFull)
		if err != nil {
			return nil, err
		}
		entries = cache.Entries
	} else {
		dfRes, err := e.readAPI().MessagesGetDialogFilters(ctx)
		if err != nil {
			return nil, MapMTProtoError(ctx, e.Store, "read", false, err, e.now())
		}
		matched, err := SelectDialogFilter(dfRes.Filters, sel)
		if err != nil {
			return nil, err
		}
		entries, err = e.evaluateCustomFilter(ctx, matched, nil, nil, opts.Refresh || opts.UnreadOnly)
		if err != nil {
			return nil, err
		}
	}

	// Build enriched Chat slice from peer store.
	queryLower := strings.ToLower(strings.TrimSpace(opts.Query))
	typeFilterLower := strings.ToLower(strings.TrimSpace(opts.TypeFilter))

	var chats []types.Chat
	for _, de := range entries {
		if opts.UnreadOnly && de.UnreadCount == 0 && !de.UnreadMark {
			continue
		}
		rec := e.lookupPeerCache(ctx, de.MarkedID)
		ch := buildChatFromDialog(de, rec, loc)

		if typeFilterLower != "" && ch.Kind != typeFilterLower {
			continue
		}
		if queryLower != "" {
			if !strings.Contains(strings.ToLower(ch.Title), queryLower) &&
				!strings.Contains(strings.ToLower(ch.Handle), queryLower) {
				continue
			}
		}
		chats = append(chats, ch)
		if len(chats) >= opts.Limit {
			break
		}
	}
	return chats, nil
}

// GetChatInfo executes `tg info <chat>` returning chat metadata including migration pointer if present.
func (e *Engine) GetChatInfo(ctx context.Context, rawTarget string) (*types.Chat, error) {
	rp, err := e.ResolveTarget(ctx, rawTarget)
	if err != nil {
		return nil, err
	}
	rec := e.lookupPeerCache(ctx, rp.MarkedID)
	if rec == nil {
		rec = &types.PeerRecord{
			MarkedID:     rp.MarkedID,
			PeerType:     rp.PeerKind,
			Title:        rp.Title,
			Username:     strings.TrimPrefix(rp.Handle, "@"),
			IsForum:      rp.IsForum,
			MigratedToID: rp.MigratedTo,
		}
	}

	ch := &types.Chat{
		ChatID:  rec.MarkedID,
		Kind:    classifyPeerKind(rec),
		Title:   rec.Title,
		IsForum: rec.IsForum,
	}
	if rec.Username != "" {
		ch.Handle = "@" + rec.Username
	}
	if rec.MigratedToID != 0 {
		m := rec.MigratedToID
		ch.MigratedToID = &m
	}

	// Enrich unread/muted status via messages.getPeerDialogs if available.
	if rp.InputPeer != nil {
		if pd, pdErr := e.readAPI().MessagesGetPeerDialogs(ctx, []tg.InputDialogPeerClass{
			&tg.InputDialogPeer{Peer: rp.InputPeer},
		}); pdErr == nil {
			_ = e.IngestEntities(ctx, pd.Users, pd.Chats)
			for _, dc := range pd.Dialogs {
				if d, ok := dc.(*tg.Dialog); ok {
					ch.UnreadCount = d.UnreadCount
					ch.Muted = isDialogMuted(d.NotifySettings, e.now())
					ch.Archived = d.FolderID == 1
					break
				}
			}
		}
	}

	return ch, nil
}

// ListTopics executes `tg topics <chat>` using tg.MessagesGetForumTopicsRequest (gotd/td v0.179.0).
func (e *Engine) ListTopics(ctx context.Context, rawTarget, query string, limit int, loc *time.Location) ([]types.Topic, error) {
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 200 {
		return nil, tgerr.Usage("--limit for topics must be between 1 and 200")
	}
	if loc == nil {
		loc = time.Local
	}

	rp, err := e.ResolveTarget(ctx, rawTarget)
	if err != nil {
		return nil, err
	}

	res, err := e.readAPI().MessagesGetForumTopics(ctx, &tg.MessagesGetForumTopicsRequest{
		Peer:  rp.InputPeer,
		Q:     strings.TrimSpace(query),
		Limit: limit,
	})
	if err != nil {
		return nil, MapMTProtoError(ctx, e.Store, "read", false, err, e.now())
	}
	_ = e.IngestEntities(ctx, res.Users, res.Chats)

	// Index top message timestamps from res.Messages.
	msgDates := make(map[int]int, len(res.Messages))
	for _, mc := range res.Messages {
		if m, ok := mc.(*tg.Message); ok {
			msgDates[m.ID] = m.Date
		}
	}

	qLower := strings.ToLower(strings.TrimSpace(query))
	var topics []types.Topic
	for _, tc := range res.Topics {
		ft, ok := tc.(*tg.ForumTopic)
		if !ok {
			continue
		}
		if qLower != "" && !strings.Contains(strings.ToLower(ft.Title), qLower) {
			continue
		}
		dateISO := ""
		if ts, ok := msgDates[ft.TopMessage]; ok && ts > 0 {
			dateISO = time.Unix(int64(ts), 0).In(loc).Format(time.RFC3339)
		} else if ft.Date > 0 {
			dateISO = time.Unix(int64(ft.Date), 0).In(loc).Format(time.RFC3339)
		}
		topics = append(topics, types.Topic{
			TopicID:       ft.ID,
			Title:         ft.Title,
			UnreadCount:   ft.UnreadCount,
			Closed:        ft.Closed,
			Pinned:        ft.Pinned,
			TopMsgDateISO: dateISO,
		})
		if len(topics) >= limit {
			break
		}
	}
	return topics, nil
}

// SelectDialogFilter matches a folder selector (numeric ID or trimmed case-insensitive title).
// Duplicate custom folder titles return ExitUsage (exit code 2) listing conflicting IDs (INV-FOLDER-01).
func SelectDialogFilter(filters []tg.DialogFilterClass, selector string) (tg.DialogFilterClass, error) {
	sel := strings.TrimSpace(selector)
	if id, err := strconv.Atoi(sel); err == nil && id >= 0 {
		for _, fc := range filters {
			switch f := fc.(type) {
			case *tg.DialogFilter:
				if f.ID == id {
					return f, nil
				}
			case *tg.DialogFilterChatlist:
				if f.ID == id {
					return f, nil
				}
			}
		}
		return nil, tgerr.NotFound(fmt.Sprintf("folder ID %d not found", id))
	}

	wantNorm := normalizeFolderTitle(sel)
	var matches []tg.DialogFilterClass
	var matchIDs []int
	for _, fc := range filters {
		switch f := fc.(type) {
		case *tg.DialogFilter:
			if normalizeFolderTitle(f.Title.Text) == wantNorm {
				matches = append(matches, f)
				matchIDs = append(matchIDs, f.ID)
			}
		case *tg.DialogFilterChatlist:
			if normalizeFolderTitle(f.Title.Text) == wantNorm {
				matches = append(matches, f)
				matchIDs = append(matchIDs, f.ID)
			}
		}
	}
	if len(matches) == 0 {
		return nil, tgerr.NotFound(fmt.Sprintf("folder %q not found", selector))
	}
	if len(matches) > 1 {
		idStrs := make([]string, len(matchIDs))
		for i, id := range matchIDs {
			idStrs[i] = strconv.Itoa(id)
		}
		return nil, tgerr.Usage(fmt.Sprintf(
			"ambiguous folder title %q matches multiple folder IDs: [%s]; specify a numeric folder ID",
			selector, strings.Join(idStrs, ", "),
		))
	}
	return matches[0], nil
}

func normalizeFolderTitle(s string) string {
	// Strip Unicode variation selectors U+FE0E and U+FE0F before case-insensitive comparison (02-architecture §5.4).
	s = strings.ReplaceAll(s, "\uFE0E", "")
	s = strings.ReplaceAll(s, "\uFE0F", "")
	return strings.ToLower(strings.TrimSpace(s))
}

// evaluateCustomFilter evaluates DialogFilter or DialogFilterChatlist with zero silent truncation.
// Uses messages.getPeerDialogs fast-path when no category flags are active (INV-FOLDER-01).
func (e *Engine) evaluateCustomFilter(
	ctx context.Context,
	fc tg.DialogFilterClass,
	cachedMain, cachedArchive *types.DialogsCache,
	forceRefresh bool,
) ([]types.DialogEntry, error) {
	switch f := fc.(type) {
	case *tg.DialogFilterChatlist:
		// Always explicit-only: fast-path via messages.getPeerDialogs!
		return e.fetchPeerDialogsBatch(ctx, mergeInputPeers(f.PinnedPeers, f.IncludePeers), nil)

	case *tg.DialogFilter:
		hasCategoryFlags := f.Contacts || f.NonContacts || f.Groups || f.Broadcasts || f.Bots
		if !hasCategoryFlags {
			// Explicit-only custom folder -> fast-path via messages.getPeerDialogs (1 RPC per 100 peers, zero full scan)!
			return e.fetchPeerDialogsBatch(ctx, mergeInputPeers(f.PinnedPeers, f.IncludePeers), f.ExcludePeers)
		}

		// Category filter: full dialogs scan respecting dialogs_cache_ttl_sec (60s).
		// Note: when ExcludeRead or ExcludeMuted is active and cache is stale, LoadFolderDialogs performs a full refresh.
		needRefresh := forceRefresh
		mainCache := cachedMain
		if mainCache == nil {
			var err error
			mainCache, err = e.LoadFolderDialogs(ctx, 0, needRefresh)
			if err != nil {
				return nil, err
			}
		}

		allEntries := append([]types.DialogEntry(nil), mainCache.Entries...)
		if !f.ExcludeArchived {
			archCache := cachedArchive
			if archCache == nil {
				var err error
				archCache, err = e.LoadFolderDialogs(ctx, 1, needRefresh)
				if err != nil {
					return nil, err
				}
			}
			allEntries = append(allEntries, archCache.Entries...)
		}

		pinnedSet := inputPeerIDSet(f.PinnedPeers)
		includeSet := inputPeerIDSet(f.IncludePeers)
		excludeSet := inputPeerIDSet(f.ExcludePeers)

		var out []types.DialogEntry
		seen := make(map[int64]struct{})
		for _, de := range allEntries {
			if _, dup := seen[de.MarkedID]; dup {
				continue
			}
			if _, excluded := excludeSet[de.MarkedID]; excluded {
				continue
			}

			_, isPinned := pinnedSet[de.MarkedID]
			_, isIncluded := includeSet[de.MarkedID]
			if !isPinned && !isIncluded {
				// Apply exclusion flags & category flags.
				if f.ExcludeMuted && de.Muted {
					continue
				}
				if f.ExcludeRead && de.UnreadCount == 0 && !de.UnreadMark {
					continue
				}
				rec := e.lookupPeerCache(ctx, de.MarkedID)
				if !matchesCategoryFlags(f, rec) {
					continue
				}
			}

			seen[de.MarkedID] = struct{}{}
			out = append(out, de)
		}
		return out, nil
	default:
		return nil, tgerr.NotFound("unsupported dialog filter type")
	}
}

func (e *Engine) fetchPeerDialogsBatch(ctx context.Context, include []tg.InputPeerClass, exclude []tg.InputPeerClass) ([]types.DialogEntry, error) {
	excludeSet := inputPeerIDSet(exclude)
	var reqPeers []tg.InputDialogPeerClass
	seen := make(map[int64]struct{})

	for _, ip := range include {
		if id, ok := inputPeerMarkedID(ip); ok {
			if _, ex := excludeSet[id]; ex {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
		}
		reqPeers = append(reqPeers, &tg.InputDialogPeer{Peer: ip})
	}
	if len(reqPeers) == 0 {
		return nil, nil
	}

	var entries []types.DialogEntry
	const batchSize = 100
	for start := 0; start < len(reqPeers); start += batchSize {
		end := start + batchSize
		if end > len(reqPeers) {
			end = len(reqPeers)
		}
		res, err := e.readAPI().MessagesGetPeerDialogs(ctx, reqPeers[start:end])
		if err != nil {
			return nil, MapMTProtoError(ctx, e.Store, "read", len(entries) > 0, err, e.now())
		}
		_ = e.IngestEntities(ctx, res.Users, res.Chats)
		msgDates := extractMessageDateMap(res.Messages)
		for _, dc := range res.Dialogs {
			if de, ok := dialogClassToEntry(dc, msgDates, e.now()); ok {
				entries = append(entries, de)
			}
		}
	}
	return entries, nil
}

// LoadFolderDialogs returns the complete dialog list for folderID (0=Main, 1=Archive).
// Honors dialogs_cache_ttl_sec (60s) unless forceRefresh is true.
// NEVER silently truncates: if FLOOD_WAIT > 15s occurs mid-pagination, returns ExitRateLimited with Partial=true (INV-FOLDER-01).
func (e *Engine) LoadFolderDialogs(ctx context.Context, folderID int, forceRefresh bool) (*types.DialogsCache, error) {
	now := e.now()
	ttl := e.Config.DialogsTTL()

	if !forceRefresh && e.Store != nil {
		var cached *types.DialogsCache
		_ = e.Store.WithReadOnly(ctx, func(tx *bolt.Tx) error {
			if c, ok, err := store.GetDialogsCache(tx, folderID); err == nil && ok {
				cached = c
			}
			return nil
		})
		if store.IsDialogsCacheFresh(cached, ttl, now) {
			return cached, nil
		}
	}

	var (
		allEntries []types.DialogEntry
		seen       = make(map[int64]struct{})
		offsetDate = 0
		offsetID   = 0
		offsetPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
	)

	const pageSize = 100
	for {
		req := &tg.MessagesGetDialogsRequest{
			OffsetDate: offsetDate,
			OffsetID:   offsetID,
			OffsetPeer: offsetPeer,
			Limit:      pageSize,
		}
		req.SetFolderID(folderID)

		res, err := e.readAPI().MessagesGetDialogs(ctx, req)
		if err != nil {
			// INV-FOLDER-01: NEVER silently truncate on FLOOD_WAIT!
			return nil, MapMTProtoError(ctx, e.Store, "read", len(allEntries) > 0, err, e.now())
		}

		var (
			dialogs  []tg.DialogClass
			messages []tg.MessageClass
			users    []tg.UserClass
			chats    []tg.ChatClass
			done     bool
		)
		switch d := res.(type) {
		case *tg.MessagesDialogs:
			dialogs, messages, users, chats = d.Dialogs, d.Messages, d.Users, d.Chats
			done = true
		case *tg.MessagesDialogsSlice:
			dialogs, messages, users, chats = d.Dialogs, d.Messages, d.Users, d.Chats
			done = len(dialogs) < pageSize
		case *tg.MessagesDialogsNotModified:
			done = true
		default:
			done = true
		}

		if err := e.IngestEntities(ctx, users, chats); err != nil {
			return nil, err
		}
		msgDates := extractMessageDateMap(messages)

		addedThisPage := 0
		var lastEntry types.DialogEntry
		for _, dc := range dialogs {
			de, ok := dialogClassToEntry(dc, msgDates, now)
			if !ok {
				continue
			}
			if _, dup := seen[de.MarkedID]; dup {
				continue
			}
			seen[de.MarkedID] = struct{}{}
			allEntries = append(allEntries, de)
			lastEntry = de
			addedThisPage++
		}

		if done || addedThisPage == 0 {
			break
		}

		// Advance MTProto pagination cursor using the last dialog in the page.
		// Opus audit #5: NEVER silently break and save Complete=true if the cursor peer is missing or min=true!
		offsetDate = int(lastEntry.TopMessageDate)
		offsetID = lastEntry.TopMessageID
		rec := e.lookupPeerCache(ctx, lastEntry.MarkedID)
		if rec == nil {
			err := tgerr.Internal(fmt.Sprintf("dialog pagination incomplete: missing peer %d for next page cursor", lastEntry.MarkedID), nil)
			err.Partial = true
			return nil, err
		}
		ip, ipErr := BuildInputPeer(rec)
		if ipErr != nil {
			err := tgerr.Internal(fmt.Sprintf("dialog pagination incomplete: cannot build full InputPeer for cursor peer %d", lastEntry.MarkedID), ipErr)
			err.Partial = true
			return nil, err
		}
		offsetPeer = ip
	}

	var watermark int64
	for _, de := range allEntries {
		if de.TopMessageDate > watermark {
			watermark = de.TopMessageDate
		}
	}

	cache := &types.DialogsCache{
		FolderID:         folderID,
		CachedAtUnix:     now.Unix(),
		WatermarkTopDate: watermark,
		Complete:         true,
		Entries:          allEntries,
	}
	if e.Store != nil {
		_ = e.Store.WithWrite(ctx, func(tx *bolt.Tx) error {
			return store.SaveDialogsCache(tx, *cache)
		})
	}
	return cache, nil
}

func mergeInputPeers(a, b []tg.InputPeerClass) []tg.InputPeerClass {
	out := make([]tg.InputPeerClass, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	return out
}

func inputPeerMarkedID(ip tg.InputPeerClass) (int64, bool) {
	switch p := ip.(type) {
	case *tg.InputPeerUser:
		id, err := types.EncodeUserID(p.UserID)
		return id, err == nil
	case *tg.InputPeerChat:
		id, err := types.EncodeChatID(p.ChatID)
		return id, err == nil
	case *tg.InputPeerChannel:
		id, err := types.EncodeChannelID(p.ChannelID)
		return id, err == nil
	default:
		return 0, false
	}
}

func inputPeerIDSet(peers []tg.InputPeerClass) map[int64]struct{} {
	set := make(map[int64]struct{}, len(peers))
	for _, p := range peers {
		if id, ok := inputPeerMarkedID(p); ok {
			set[id] = struct{}{}
		}
	}
	return set
}

func matchesCategoryFlags(f *tg.DialogFilter, rec *types.PeerRecord) bool {
	if rec == nil {
		return false
	}
	switch rec.PeerType {
	case types.PeerUser:
		if rec.IsBot {
			return f.Bots
		}
		if rec.IsContact {
			return f.Contacts
		}
		return f.NonContacts
	case types.PeerChat:
		return f.Groups
	case types.PeerChannel:
		if rec.IsMegagroup || rec.IsForum {
			return f.Groups
		}
		return f.Broadcasts
	default:
		return false
	}
}

// dialogMsgKey uniquely identifies a dialog's top message across channels & DMs.
// Channel message IDs are only unique per channel, so keying by msgID alone collides (Opus audit #5).
type dialogMsgKey struct {
	markedID int64
	msgID    int
}

func extractMessageDateMap(msgs []tg.MessageClass) map[dialogMsgKey]int64 {
	m := make(map[dialogMsgKey]int64, len(msgs))
	for _, mc := range msgs {
		switch msg := mc.(type) {
		case *tg.Message:
			if pid, _, err := types.FromTGPeer(msg.PeerID); err == nil {
				m[dialogMsgKey{markedID: pid, msgID: msg.ID}] = int64(msg.Date)
			}
		case *tg.MessageService:
			if pid, _, err := types.FromTGPeer(msg.PeerID); err == nil {
				m[dialogMsgKey{markedID: pid, msgID: msg.ID}] = int64(msg.Date)
			}
		}
	}
	return m
}

func dialogClassToEntry(dc tg.DialogClass, msgDates map[dialogMsgKey]int64, now time.Time) (types.DialogEntry, bool) {
	d, ok := dc.(*tg.Dialog)
	if !ok {
		return types.DialogEntry{}, false
	}
	markedID, _, err := types.FromTGPeer(d.Peer)
	if err != nil {
		return types.DialogEntry{}, false
	}
	return types.DialogEntry{
		MarkedID:       markedID,
		FolderID:       d.FolderID,
		TopMessageID:   d.TopMessage,
		TopMessageDate: msgDates[dialogMsgKey{markedID: markedID, msgID: d.TopMessage}],
		UnreadCount:    d.UnreadCount,
		UnreadMark:     d.UnreadMark,
		Muted:          isDialogMuted(d.NotifySettings, now),
		Pinned:         d.Pinned,
	}, true
}

func isDialogMuted(ns tg.PeerNotifySettings, now time.Time) bool {
	if ns.Silent {
		return true
	}
	if ns.MuteUntil > int(now.Unix()) {
		return true
	}
	return false
}

func classifyPeerKind(rec *types.PeerRecord) string {
	if rec == nil {
		return "dm"
	}
	switch rec.PeerType {
	case types.PeerUser:
		if rec.IsBot {
			return "bot"
		}
		return "dm"
	case types.PeerChat:
		return "group"
	case types.PeerChannel:
		if rec.IsForum {
			return "forum"
		}
		if rec.IsMegagroup {
			return "supergroup"
		}
		return "channel"
	default:
		return "dm"
	}
}

func buildChatFromDialog(de types.DialogEntry, rec *types.PeerRecord, loc *time.Location) types.Chat {
	ch := types.Chat{
		ChatID:      de.MarkedID,
		Kind:        classifyPeerKind(rec),
		UnreadCount: de.UnreadCount,
		Muted:       de.Muted,
		Archived:    de.FolderID == 1,
	}
	if de.TopMessageDate > 0 {
		ch.LastMsgDateISO = time.Unix(de.TopMessageDate, 0).In(loc).Format(time.RFC3339)
	}
	if rec != nil {
		ch.Title = rec.Title
		if rec.Username != "" {
			ch.Handle = "@" + rec.Username
		}
		ch.IsForum = rec.IsForum
		if rec.MigratedToID != 0 {
			m := rec.MigratedToID
			ch.MigratedToID = &m
		}
	}
	return ch
}

// SortChatsStable orders chats deterministically by last activity descending (optional helper).
func SortChatsStable(chats []types.Chat) {
	sort.SliceStable(chats, func(i, j int) bool {
		return chats[i].LastMsgDateISO > chats[j].LastMsgDateISO
	})
}
