package tgclient

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gotd/td/tg"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
)

// FetchMessagesOptions configures `tg msgs <chat>` (Modes A-D + forum topics).
type FetchMessagesOptions struct {
	Chat     string
	Limit    int
	From     *time.Time
	To       *time.Time
	Around   *time.Time
	TopicID  int
	AfterID  int
	BeforeID int
	Order    string // "asc" (default) | "desc"
	Location *time.Location
}

// FetchMessages implements Modes A-D of `tg msgs` strictly under AllowlistInvoker(ModeRead):
//   - Zero media bytes downloaded (0 upload.* calls)
//   - Zero read-state side effects (0 readHistory calls)
//   - Empty window in existing chat -> ExitOK (0) with count=0
//   - --from > --to or incompatible cursor combos -> ExitUsage (2)
//   - Forum topics: id > 1 via messages.getReplies; General (id == 1) via messages.getHistory +
//     `!(ReplyTo != nil && ReplyTo.ForumTopic)` with max_topic_scan_pages ceiling -> ExitRateLimited (partial=true)
func (e *Engine) FetchMessages(ctx context.Context, opts FetchMessagesOptions) ([]types.Message, types.ResponseMeta, error) {
	if opts.Limit == 0 {
		opts.Limit = 20
	}
	if opts.Limit < 1 || opts.Limit > 250 {
		return nil, types.ResponseMeta{}, tgerr.Usage("--limit must be between 1 and 250")
	}
	order := strings.ToLower(strings.TrimSpace(opts.Order))
	if order == "" {
		order = "asc"
	}
	if order != "asc" && order != "desc" {
		return nil, types.ResponseMeta{}, tgerr.Usage("--order must be 'asc' or 'desc'")
	}
	if opts.TopicID < 0 || opts.AfterID < 0 || opts.BeforeID < 0 {
		return nil, types.ResponseMeta{}, tgerr.Usage("--topic, --after-id, and --before-id must be non-negative")
	}
	if opts.Around != nil && (opts.From != nil || opts.To != nil || opts.AfterID > 0 || opts.BeforeID > 0) {
		return nil, types.ResponseMeta{}, tgerr.Usage("--around cannot be combined with --from, --to, --after-id, or --before-id")
	}
	if opts.From != nil && opts.To != nil && opts.From.After(*opts.To) {
		return nil, types.ResponseMeta{}, tgerr.Usage("--from cannot be after --to")
	}
	if opts.AfterID > 0 && opts.BeforeID > 0 && opts.AfterID >= opts.BeforeID {
		return nil, types.ResponseMeta{}, tgerr.Usage("--after-id must be strictly less than --before-id")
	}

	loc := opts.Location
	if loc == nil {
		loc = time.Local
	}

	rp, err := e.ResolveTarget(ctx, opts.Chat)
	if err != nil {
		return nil, types.ResponseMeta{}, err
	}

	var (
		rawMsgs []*tg.Message
		partial bool
	)

	switch {
	case opts.Around != nil:
		rawMsgs, partial, err = e.fetchAround(ctx, rp, opts)
	case opts.AfterID > 0:
		rawMsgs, partial, err = e.fetchAfterID(ctx, rp, opts)
	case opts.From != nil:
		rawMsgs, partial, err = e.fetchFromWindow(ctx, rp, opts)
	default:
		// Covers Mode A (latest N), --before-id B, and --to T_to (without --from).
		rawMsgs, partial, err = e.fetchBackward(ctx, rp, opts)
	}
	if err != nil {
		return nil, types.ResponseMeta{}, err
	}

	// Deduplicate by msg_id and sort deterministically.
	dedup := deduplicateMessages(rawMsgs)
	if order == "asc" {
		sort.Slice(dedup, func(i, j int) bool { return dedup[i].ID < dedup[j].ID })
	} else {
		sort.Slice(dedup, func(i, j int) bool { return dedup[i].ID > dedup[j].ID })
	}

	out := make([]types.Message, 0, len(dedup))
	for _, m := range dedup {
		out = append(out, e.convertMessage(ctx, rp, m, loc))
	}

	cnt := len(out)
	meta := types.ResponseMeta{
		SchemaVersion:            types.SchemaVersion,
		UntrustedExternalContent: true,
		Scope:                    "msgs",
		ChatID:                   rp.MarkedID,
		Handle:                   rp.Handle,
		Timezone:                 formatLocationLabel(loc, e.now()),
		Order:                    order,
		Count:                    &cnt,
		Partial:                  partial,
	}

	if partial {
		return out, meta, tgerr.RateLimited(
			fmt.Sprintf("General topic scan reached max_topic_scan_pages (%d) before filling --limit %d", e.Config.TopicScanPages(), opts.Limit),
			1,
			true,
		)
	}
	return out, meta, nil
}

func (e *Engine) fetchBackward(ctx context.Context, rp *ResolvedPeer, opts FetchMessagesOptions) ([]*tg.Message, bool, error) {
	var (
		collected  []*tg.Message
		offsetID   = opts.BeforeID
		offsetDate = 0
		pages      = 0
		maxPages   = 10
	)
	if opts.TopicID == 1 {
		maxPages = e.Config.TopicScanPages()
	}
	if opts.To != nil {
		// Backward from T_to inclusive: MTProto offset_date returns strictly older (< offset_date), so use T_to + 1.
		offsetDate = int(opts.To.Unix()) + 1
	}

	// Use full 100-message pages whenever client-side filtering is active (General topic OR --before-id + --to).
	clientFiltering := opts.TopicID == 1 || (opts.BeforeID > 0 && opts.To != nil)

	for len(collected) < opts.Limit {
		if opts.TopicID == 1 && pages >= maxPages {
			return collected, true, nil
		}
		batch := 100
		if !clientFiltering {
			rem := opts.Limit - len(collected)
			if rem < batch {
				batch = rem
			}
		}

		page, err := e.fetchHistoryPage(ctx, rp, opts.TopicID, offsetID, offsetDate, 0, batch)
		if err != nil {
			return nil, false, err
		}
		pages++
		if page.rawCount == 0 {
			break
		}

		for _, m := range page.msgs {
			if opts.BeforeID > 0 && m.ID >= opts.BeforeID {
				continue
			}
			if opts.AfterID > 0 && m.ID <= opts.AfterID {
				continue
			}
			if opts.To != nil && int64(m.Date) > opts.To.Unix() {
				continue
			}
			if opts.TopicID == 1 && !isGeneralTopicMessage(m) {
				continue
			}
			collected = append(collected, m)
			if len(collected) >= opts.Limit {
				break
			}
		}

		if page.exhausted || page.minRawID == 0 || page.minRawID == offsetID {
			break
		}
		offsetID = page.minRawID
		offsetDate = 0 // After first page, paginate cleanly by minRawID cursor.
	}
	return collected, false, nil
}

func (e *Engine) fetchAfterID(ctx context.Context, rp *ResolvedPeer, opts FetchMessagesOptions) ([]*tg.Message, bool, error) {
	var (
		collected []*tg.Message
		cursorID  = opts.AfterID
		pages     = 0
		maxPages  = 10
	)
	if opts.TopicID == 1 {
		maxPages = e.Config.TopicScanPages()
	}

	for len(collected) < opts.Limit {
		if opts.TopicID == 1 && pages >= maxPages {
			return collected, true, nil
		}
		batch := 100
		if opts.TopicID != 1 {
			// Request +1 headroom since when cursorID exists on server, add_offset=-batch returns cursorID + (batch-1) newer.
			rem := opts.Limit - len(collected) + 1
			if rem < batch {
				batch = rem
			}
		}

		// INV-HIST-01: add_offset = -batch guarantees deleted cursorID never skips the oldest msg with id > A!
		page, err := e.fetchHistoryPage(ctx, rp, opts.TopicID, cursorID, 0, -batch, batch)
		if err != nil {
			return nil, false, err
		}
		pages++
		if page.rawCount == 0 {
			break
		}

		// Sort ascending by ID within page for deterministic forward progression.
		sort.Slice(page.msgs, func(i, j int) bool { return page.msgs[i].ID < page.msgs[j].ID })

		hitUpper := false
		for _, m := range page.msgs {
			if m.ID <= cursorID {
				continue
			}
			if opts.BeforeID > 0 && m.ID >= opts.BeforeID {
				hitUpper = true
				break
			}
			if opts.From != nil && int64(m.Date) < opts.From.Unix() {
				continue
			}
			if opts.To != nil && int64(m.Date) > opts.To.Unix() {
				hitUpper = true
				break
			}
			if opts.TopicID == 1 && !isGeneralTopicMessage(m) {
				continue
			}
			collected = append(collected, m)
			if len(collected) >= opts.Limit {
				break
			}
		}

		// Opus audit #4: advance by highest RAW message ID (including MessageService) and stop ONLY
		// on raw page exhaustion or lack of raw ID progression — NEVER on len(filtered msgs) < batch!
		progressed := page.maxRawID > cursorID
		if !progressed || hitUpper || page.exhausted {
			break
		}
		cursorID = page.maxRawID
	}
	return collected, false, nil
}

func (e *Engine) fetchFromWindow(ctx context.Context, rp *ResolvedPeer, opts FetchMessagesOptions) ([]*tg.Message, bool, error) {
	var (
		collected []*tg.Message
		fromUnix  = opts.From.Unix()
		cursorID  = 0
		firstPage = true
		pages     = 0
		maxPages  = 10
	)
	if opts.TopicID == 1 {
		maxPages = e.Config.TopicScanPages()
	}

	for len(collected) < opts.Limit {
		if opts.TopicID == 1 && pages >= maxPages {
			return collected, true, nil
		}
		batch := 100
		if opts.TopicID != 1 {
			rem := opts.Limit - len(collected) + 1
			if rem < batch {
				batch = rem
			}
		}

		var (
			page historyPageResult
			err  error
		)
		if firstPage {
			// INV-HIST-01: forward from T_from with add_offset=-batch; client filters date >= T_from
			// to eliminate server index-0 clamp tails (date < T_from).
			page, err = e.fetchHistoryPage(ctx, rp, opts.TopicID, 0, int(fromUnix), -batch, batch)
			firstPage = false
		} else {
			page, err = e.fetchHistoryPage(ctx, rp, opts.TopicID, cursorID, 0, -batch, batch)
		}
		if err != nil {
			return nil, false, err
		}
		pages++
		if page.rawCount == 0 {
			break
		}

		sort.Slice(page.msgs, func(i, j int) bool { return page.msgs[i].ID < page.msgs[j].ID })

		hitUpper := false
		for _, m := range page.msgs {
			if cursorID > 0 && m.ID <= cursorID {
				continue
			}
			if int64(m.Date) < fromUnix {
				continue
			}
			if opts.To != nil && int64(m.Date) > opts.To.Unix() {
				hitUpper = true
				break
			}
			if opts.BeforeID > 0 && m.ID >= opts.BeforeID {
				hitUpper = true
				break
			}
			if opts.TopicID == 1 && !isGeneralTopicMessage(m) {
				continue
			}
			collected = append(collected, m)
			if len(collected) >= opts.Limit {
				break
			}
		}

		// Opus audit #4: advance by highest RAW message ID (including MessageService) and stop ONLY on raw exhaustion.
		progressed := page.maxRawID > cursorID
		if !progressed || hitUpper || page.exhausted {
			break
		}
		cursorID = page.maxRawID
	}
	return collected, false, nil
}

func (e *Engine) fetchAround(ctx context.Context, rp *ResolvedPeer, opts FetchMessagesOptions) ([]*tg.Message, bool, error) {
	olderCount := opts.Limit / 2
	newerCount := opts.Limit - olderCount
	aroundUnix := opts.Around.Unix()

	// Fast 1-RPC path for N <= 100 outside General topic filtering (INV-HIST-01):
	// offset_date = T, offset_id = 0, add_offset = -(N - N/2), limit = N
	if opts.Limit <= 100 && opts.TopicID != 1 {
		page, err := e.fetchHistoryPage(ctx, rp, opts.TopicID, 0, int(aroundUnix), -newerCount, opts.Limit)
		if err != nil {
			return nil, false, err
		}
		return page.msgs, false, nil
	}

	// For N > 100 or General topic filtering: fetch older strictly before T and newer at/after T cleanly.
	var combined []*tg.Message
	if olderCount > 0 {
		beforeT := time.Unix(aroundUnix-1, 0)
		oldMsgs, partial, err := e.fetchBackward(ctx, rp, FetchMessagesOptions{
			Chat:    opts.Chat,
			Limit:   olderCount,
			To:      &beforeT,
			TopicID: opts.TopicID,
		})
		if err != nil {
			return nil, false, err
		}
		combined = append(combined, oldMsgs...)
		if partial {
			return combined, true, nil
		}
	}
	if newerCount > 0 {
		fromT := *opts.Around
		newMsgs, partial, err := e.fetchFromWindow(ctx, rp, FetchMessagesOptions{
			Chat:    opts.Chat,
			Limit:   newerCount,
			From:    &fromT,
			TopicID: opts.TopicID,
		})
		if err != nil {
			return nil, false, err
		}
		combined = append(combined, newMsgs...)
		if partial {
			return combined, true, nil
		}
	}
	return combined, false, nil
}

type historyPageResult struct {
	msgs      []*tg.Message
	rawCount  int
	minRawID  int
	maxRawID  int
	exhausted bool
}

func (e *Engine) fetchHistoryPage(
	ctx context.Context,
	rp *ResolvedPeer,
	topicID int,
	offsetID int,
	offsetDate int,
	addOffset int,
	limit int,
) (historyPageResult, error) {
	var (
		res tg.MessagesMessagesClass
		err error
	)
	if topicID > 1 {
		res, err = e.readAPI().MessagesGetReplies(ctx, &tg.MessagesGetRepliesRequest{
			Peer:       rp.InputPeer,
			MsgID:      topicID,
			OffsetID:   offsetID,
			OffsetDate: offsetDate,
			AddOffset:  addOffset,
			Limit:      limit,
		})
	} else {
		res, err = e.readAPI().MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
			Peer:       rp.InputPeer,
			OffsetID:   offsetID,
			OffsetDate: offsetDate,
			AddOffset:  addOffset,
			Limit:      limit,
		})
	}
	if err != nil {
		return historyPageResult{}, MapMTProtoError(ctx, e.Store, "read", false, err, e.now())
	}

	var (
		rawList   []tg.MessageClass
		users     []tg.UserClass
		chats     []tg.ChatClass
		exhausted bool
	)
	switch r := res.(type) {
	case *tg.MessagesMessages:
		rawList, users, chats = r.Messages, r.Users, r.Chats
		exhausted = true
	case *tg.MessagesMessagesSlice:
		rawList, users, chats = r.Messages, r.Users, r.Chats
		exhausted = len(rawList) < limit
	case *tg.MessagesChannelMessages:
		rawList, users, chats = r.Messages, r.Users, r.Chats
		exhausted = len(rawList) < limit
	case *tg.MessagesMessagesNotModified:
		exhausted = true
	default:
		exhausted = true
	}

	if ingErr := e.IngestEntities(ctx, users, chats); ingErr != nil {
		return historyPageResult{}, ingErr
	}

	out := historyPageResult{
		rawCount:  len(rawList),
		exhausted: exhausted,
	}
	recordID := func(id int) {
		if id <= 0 {
			return
		}
		if out.minRawID == 0 || id < out.minRawID {
			out.minRawID = id
		}
		if id > out.maxRawID {
			out.maxRawID = id
		}
	}
	for _, mc := range rawList {
		switch m := mc.(type) {
		case *tg.Message:
			recordID(m.ID)
			out.msgs = append(out.msgs, m)
		case *tg.MessageService:
			recordID(m.ID)
		case *tg.MessageEmpty:
			recordID(m.ID)
		}
	}
	return out, nil
}

// isGeneralTopicMessage implements the frozen INV-HIST-01 predicate for General (topic id == 1):
// preserves top-level posts, pre-forum posts, and normal replies inside General while filtering out
// all posts & replies inside thematic forum topics (id > 1).
func isGeneralTopicMessage(m *tg.Message) bool {
	if m == nil || m.ReplyTo == nil {
		return true
	}
	if rh, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok {
		return !rh.ForumTopic
	}
	return true
}

func deduplicateMessages(msgs []*tg.Message) []*tg.Message {
	seen := make(map[int]struct{}, len(msgs))
	out := make([]*tg.Message, 0, len(msgs))
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if _, dup := seen[m.ID]; dup {
			continue
		}
		seen[m.ID] = struct{}{}
		out = append(out, m)
	}
	return out
}

func (e *Engine) convertMessage(ctx context.Context, rp *ResolvedPeer, m *tg.Message, loc *time.Location) types.Message {
	senderID := rp.MarkedID
	senderHandle := rp.Handle
	if m.FromID != nil {
		if id, _, err := types.FromTGPeer(m.FromID); err == nil {
			senderID = id
			senderHandle = ""
			if rec := e.lookupPeerCache(ctx, id); rec != nil && rec.Username != "" {
				senderHandle = "@" + rec.Username
			}
		}
	}

	var replyToID *int
	var topicID *int
	if rh, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok {
		if rh.ReplyToMsgID > 0 {
			v := rh.ReplyToMsgID
			replyToID = &v
		}
		if rh.ForumTopic {
			if rh.ReplyToTopID > 0 {
				t := rh.ReplyToTopID
				topicID = &t
			} else if rh.ReplyToMsgID > 0 {
				t := rh.ReplyToMsgID
				topicID = &t
			}
		}
	}

	var groupedID *int64
	if m.GroupedID != 0 {
		g := m.GroupedID
		groupedID = &g
	}

	var fwd *types.ForwardInfo
	if m.FwdFrom.Date > 0 || m.FwdFrom.FromID != nil || m.FwdFrom.FromName != "" {
		fi := &types.ForwardInfo{
			FromName: m.FwdFrom.FromName,
		}
		if m.FwdFrom.Date > 0 {
			fi.DateISO = time.Unix(int64(m.FwdFrom.Date), 0).In(loc).Format(time.RFC3339)
		}
		if m.FwdFrom.FromID != nil {
			if fid, _, err := types.FromTGPeer(m.FwdFrom.FromID); err == nil {
				fi.FromID = &fid
				if rec := e.lookupPeerCache(ctx, fid); rec != nil {
					if rec.Username != "" {
						fi.FromHandle = "@" + rec.Username
					}
					if fi.FromName == "" {
						fi.FromName = rec.Title
					}
				}
			}
		}
		fwd = fi
	}

	dateUnix := int64(m.Date)
	return types.Message{
		MsgID:        m.ID,
		DateISO:      time.Unix(dateUnix, 0).In(loc).Format(time.RFC3339),
		DateUnix:     dateUnix,
		SenderID:     senderID,
		SenderHandle: senderHandle,
		ReplyToMsgID: replyToID,
		TopicID:      topicID,
		GroupedID:    groupedID,
		FwdFrom:      fwd,
		Text:         m.Message,
		Media:        ExtractMediaStub(m.Media),
	}
}

// ExtractMediaStub builds a zero-byte metadata descriptor from ANY tg.MessageMediaClass (INV-ALLOW-01).
// Never touches PhotoStrippedSize raw bytes or triggers any download RPC.
func ExtractMediaStub(media tg.MessageMediaClass) *types.MediaStub {
	if media == nil {
		return nil
	}
	switch m := media.(type) {
	case *tg.MessageMediaEmpty:
		return nil
	case *tg.MessageMediaPhoto:
		stub := &types.MediaStub{Kind: "photo"}
		if photo, ok := m.Photo.(*tg.Photo); ok {
			w, h, sz := largestPhotoMetrics(photo)
			if w > 0 && h > 0 {
				stub.Width = &w
				stub.Height = &h
			}
			if sz > 0 {
				stub.SizeBytes = &sz
			}
		}
		return stub
	case *tg.MessageMediaDocument:
		stub := &types.MediaStub{Kind: "doc"}
		if doc, ok := m.Document.(*tg.Document); ok {
			if doc.MimeType != "" {
				mt := doc.MimeType
				stub.MimeType = &mt
			}
			if doc.Size > 0 {
				sz := doc.Size
				stub.SizeBytes = &sz
			}
			for _, attr := range doc.Attributes {
				switch a := attr.(type) {
				case *tg.DocumentAttributeFilename:
					if a.FileName != "" {
						fn := a.FileName
						stub.Filename = &fn
					}
				case *tg.DocumentAttributeVideo:
					if a.RoundMessage {
						stub.Kind = "round_video"
					} else {
						stub.Kind = "video"
					}
					if a.W > 0 && a.H > 0 {
						w, h := a.W, a.H
						stub.Width = &w
						stub.Height = &h
					}
					if a.Duration > 0 {
						d := int(a.Duration)
						stub.DurationSec = &d
					}
				case *tg.DocumentAttributeAudio:
					if a.Voice {
						stub.Kind = "voice"
					} else {
						stub.Kind = "audio"
					}
					if a.Duration > 0 {
						d := a.Duration
						stub.DurationSec = &d
					}
				case *tg.DocumentAttributeSticker:
					stub.Kind = "sticker"
				case *tg.DocumentAttributeAnimated:
					stub.Kind = "gif"
				case *tg.DocumentAttributeImageSize:
					if a.W > 0 && a.H > 0 {
						w, h := a.W, a.H
						stub.Width = &w
						stub.Height = &h
					}
				}
			}
		}
		return stub
	case *tg.MessageMediaPoll:
		q := m.Poll.Question.Text
		return &types.MediaStub{Kind: "poll", Filename: nonEmptyStrPtr(q)}
	case *tg.MessageMediaGeo, *tg.MessageMediaGeoLive, *tg.MessageMediaVenue:
		return &types.MediaStub{Kind: "geo"}
	case *tg.MessageMediaContact:
		name := strings.TrimSpace(m.FirstName + " " + m.LastName)
		return &types.MediaStub{Kind: "contact", Filename: nonEmptyStrPtr(name)}
	case *tg.MessageMediaWebPage:
		if wp, ok := m.Webpage.(*tg.WebPage); ok {
			return &types.MediaStub{Kind: "webpage", Filename: nonEmptyStrPtr(wp.URL)}
		}
		return &types.MediaStub{Kind: "webpage"}
	default:
		return &types.MediaStub{Kind: "other"}
	}
}

func largestPhotoMetrics(photo *tg.Photo) (w, h int, size int64) {
	if photo == nil {
		return 0, 0, 0
	}
	bestArea := -1
	for _, sc := range photo.Sizes {
		switch s := sc.(type) {
		case *tg.PhotoSize:
			if area := s.W * s.H; area > bestArea {
				bestArea = area
				w, h, size = s.W, s.H, int64(s.Size)
			}
		case *tg.PhotoSizeProgressive:
			if area := s.W * s.H; area > bestArea {
				bestArea = area
				var maxSz int64
				for _, sz := range s.Sizes {
					if int64(sz) > maxSz {
						maxSz = int64(sz)
					}
				}
				w, h, size = s.W, s.H, maxSz
			}
		}
	}
	return w, h, size
}

func nonEmptyStrPtr(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

func formatLocationLabel(loc *time.Location, now time.Time) string {
	if loc == nil {
		return "UTC"
	}
	name := loc.String()
	if name != "" && name != "Local" {
		return name
	}
	_, off := now.In(loc).Zone()
	sign := "+"
	if off < 0 {
		sign = "-"
		off = -off
	}
	return fmt.Sprintf("%s%02d:%02d", sign, off/3600, (off%3600)/60)
}
