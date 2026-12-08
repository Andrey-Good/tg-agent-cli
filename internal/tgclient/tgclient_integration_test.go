package tgclient

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	gotdErr "github.com/gotd/td/tgerr"
	bolt "go.etcd.io/bbolt"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/store"
	"tg-agent-cli/internal/types"
	"tg-agent-cli/internal/winsec"
)

type recordedRPC struct {
	TypeName string
	Req      bin.Encoder
}

type mockInvoker struct {
	mu      sync.Mutex
	calls   []recordedRPC
	handler func(ctx context.Context, req bin.Encoder) (bin.Encoder, error)
}

func (m *mockInvoker) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	name := fmt.Sprintf("%T", input)
	if n, ok := input.(interface{ TypeName() string }); ok {
		name = n.TypeName()
	}
	m.mu.Lock()
	m.calls = append(m.calls, recordedRPC{TypeName: name, Req: input})
	h := m.handler
	m.mu.Unlock()

	if h == nil {
		return fmt.Errorf("unexpected RPC %s", name)
	}
	resp, err := h(ctx, input)
	if err != nil {
		return err
	}
	if resp == nil || output == nil {
		return nil
	}
	var buf bin.Buffer
	if err := resp.Encode(&buf); err != nil {
		return err
	}
	return output.Decode(&buf)
}

func (m *mockInvoker) count(typeName string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.calls {
		if c.TypeName == typeName {
			n++
		}
	}
	return n
}

func (m *mockInvoker) assertZeroUploadAndReadHistory(t *testing.T) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.calls {
		if strings.HasPrefix(c.TypeName, "upload.") {
			t.Fatalf("INV-ALLOW-01 VIOLATION: read operation invoked %s", c.TypeName)
		}
		if strings.Contains(strings.ToLower(c.TypeName), "readhistory") {
			t.Fatalf("INV-READ-01 VIOLATION: read operation invoked %s", c.TypeName)
		}
	}
}

func TestFoldersOneRPCFastPathDuplicateTitleAndFloodWaitNoSilentTruncation(t *testing.T) {
	ctx := context.Background()
	st := store.New(t.TempDir(), 2*time.Second)
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	mock := &mockInvoker{}
	mock.handler = func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
		switch r := req.(type) {
		case *tg.MessagesGetDialogFiltersRequest:
			return &tg.MessagesDialogFilters{
				Filters: []tg.DialogFilterClass{
					&tg.DialogFilter{
						ID:    2,
						Title: tg.TextWithEntities{Text: "AI Research"},
						IncludePeers: []tg.InputPeerClass{
							&tg.InputPeerChannel{ChannelID: 1849201123, AccessHash: 111},
						},
					},
					&tg.DialogFilterChatlist{
						ID:    3,
						Title: tg.TextWithEntities{Text: "Work"},
						IncludePeers: []tg.InputPeerClass{
							&tg.InputPeerUser{UserID: 492817263, AccessHash: 222},
						},
					},
					&tg.DialogFilter{
						ID:     4,
						Title:  tg.TextWithEntities{Text: "Work"}, // Duplicate title!
						Groups: true,
					},
				},
			}, nil

		case *tg.MessagesGetPeerDialogsRequest:
			return &tg.MessagesPeerDialogs{
				Dialogs: []tg.DialogClass{
					&tg.Dialog{
						Peer:        &tg.PeerChannel{ChannelID: 1849201123},
						TopMessage:  50,
						UnreadCount: 3,
					},
				},
				Messages: []tg.MessageClass{
					&tg.Message{ID: 50, PeerID: &tg.PeerChannel{ChannelID: 1849201123}, Date: int(t0.Unix())},
				},
				Chats: []tg.ChatClass{
					&tg.Channel{ID: 1849201123, AccessHash: 111, Title: "arXiv cs.LG", Username: "arxiv_cs_lg", Broadcast: true, Photo: &tg.ChatPhotoEmpty{}},
				},
			}, nil

		case *tg.MessagesGetDialogsRequest:
			// Simulate FLOOD_WAIT_90 on page 2 (OffsetID != 0) to verify zero silent truncation!
			if r.OffsetID != 0 {
				return nil, gotdErr.New(420, "FLOOD_WAIT_90")
			}
			// Return full page of 100 dialogs to trigger page 2.
			dialogs := make([]tg.DialogClass, 100)
			msgs := make([]tg.MessageClass, 100)
			users := make([]tg.UserClass, 100)
			for i := 0; i < 100; i++ {
				uid := int64(1000 + i)
				dialogs[i] = &tg.Dialog{Peer: &tg.PeerUser{UserID: uid}, TopMessage: i + 1, UnreadCount: 1}
				msgs[i] = &tg.Message{ID: i + 1, PeerID: &tg.PeerUser{UserID: uid}, Date: int(t0.Unix()) - i}
				users[i] = &tg.User{ID: uid, AccessHash: uid * 10, FirstName: fmt.Sprintf("User%d", i)}
			}
			return &tg.MessagesDialogsSlice{
				Count:    150,
				Dialogs:  dialogs,
				Messages: msgs,
				Users:    users,
			}, nil
		default:
			return nil, fmt.Errorf("unexpected RPC %T", req)
		}
	}

	eng := NewEngine(st, DefaultConfig(), &StaticTransport{Invoker: mock})
	eng.Clock = func() time.Time { return t0 }

	// 1. INV-FOLDER-01: `tg folders` without --counts makes EXACTLY 1 RPC!
	folders, err := eng.ListFolders(ctx, false, false)
	if err != nil {
		t.Fatalf("ListFolders failed: %v", err)
	}
	if len(folders) != 5 || folders[2].Title != "AI Research" || folders[2].Peers != nil {
		t.Fatalf("unexpected folders: %+v", folders)
	}
	if len(mock.calls) != 1 || mock.count("messages.getDialogFilters") != 1 {
		t.Fatalf("expected exactly 1 RPC (messages.getDialogFilters), got %d calls", len(mock.calls))
	}

	// 2. Explicit-only folder uses `messages.getPeerDialogs` fast-path (ZERO messages.getDialogs!).
	chats, err := eng.ListChats(ctx, ListChatsOptions{Folder: "AI Research", Limit: 20})
	if err != nil {
		t.Fatalf("ListChats explicit folder failed: %v", err)
	}
	if len(chats) != 1 || chats[0].ChatID != -1001849201123 || chats[0].Handle != "@arxiv_cs_lg" {
		t.Fatalf("unexpected explicit folder chats: %+v", chats)
	}
	if mock.count("messages.getPeerDialogs") != 1 || mock.count("messages.getDialogs") != 0 {
		t.Fatalf("expected fast-path getPeerDialogs=1 and getDialogs=0, got %d / %d",
			mock.count("messages.getPeerDialogs"), mock.count("messages.getDialogs"))
	}

	// 3. Duplicate folder title "Work" MUST return ExitUsage (2) listing conflicting IDs!
	if _, err := eng.ListChats(ctx, ListChatsOptions{Folder: "Work", Limit: 20}); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
		t.Fatalf("expected ExitUsage on ambiguous folder title 'Work', got %v", err)
	}

	// 4. Category folder hitting FLOOD_WAIT_90 on page 2 MUST NOT silently truncate (ExitRateLimited + Partial=true)
	//    AND MUST persist circuit breaker in state.bolt (INV-FLOOD-01)!
	_, err = eng.ListChats(ctx, ListChatsOptions{Folder: "4", Limit: 50})
	ae := tgerr.AsAppError(err)
	if ae == nil || ae.ExitCode != tgerr.ExitRateLimited || !ae.Partial || ae.RetryAfterSec != 90 {
		t.Fatalf("expected ExitRateLimited partial=true retry=90, got %+v", ae)
	}
	// Verify persistent FloodWait blocks next call BEFORE opening any network socket!
	if cbErr := CheckCircuitBreaker(ctx, st, "read", t0.Add(10*time.Second)); tgerr.ExitCodeOf(cbErr) != tgerr.ExitRateLimited {
		t.Fatalf("expected active circuit breaker (exit 7), got %v", cbErr)
	}

	mock.assertZeroUploadAndReadHistory(t)
}

func TestHistoryModesADTopicsGeneralDeletedAfterIDAndZeroMedia(t *testing.T) {
	ctx := context.Background()
	st := store.New(t.TempDir(), 2*time.Second)
	tBase := time.Date(2026, 12, 8, 14, 30, 0, 0, time.UTC)
	chatID := int64(-1001849201123)

	// Seed peer cache so ResolveTarget resolves without extra RPCs.
	_ = st.WithWrite(ctx, func(tx *bolt.Tx) error {
		return store.UpsertPeer(tx, types.PeerRecord{
			MarkedID:   chatID,
			PeerType:   types.PeerChannel,
			AccessHash: 999,
			Username:   "arxiv_cs_lg",
			Title:      "arXiv cs.LG",
			IsForum:    true,
		}, tBase)
	})

	// Build a deterministic 20-message timeline (IDs 1..20, spaced 1 minute apart; ID 10 is at tBase).
	// Notice msg ID 8 is intentionally deleted to verify --after-id 8 resilience!
	var allMsgs []*tg.Message
	for id := 1; id <= 20; id++ {
		if id == 8 {
			continue // Deleted message!
		}
		m := &tg.Message{
			ID:      id,
			PeerID:  &tg.PeerChannel{ChannelID: 1849201123},
			Date:    int(tBase.Unix()) + (id-10)*60,
			FromID:  &tg.PeerUser{UserID: 492817263},
			Message: fmt.Sprintf("msg-%d", id),
		}
		// Attach varied media to verify 0-byte stub extraction & 0 upload.* calls.
		if id == 10 {
			m.GroupedID = 5910293
			m.Media = &tg.MessageMediaPhoto{
				Photo: &tg.Photo{
					ID: 1001,
					Sizes: []tg.PhotoSizeClass{
						&tg.PhotoStrippedSize{Type: "i", Bytes: []byte{1, 2, 3}},
						&tg.PhotoSize{Type: "y", W: 1600, H: 900, Size: 188416},
					},
				},
			}
		}
		if id == 12 {
			m.ReplyTo = &tg.MessageReplyHeader{ReplyToMsgID: 42, ReplyToTopID: 42, ForumTopic: true}
		}
		if id == 13 {
			// Normal reply inside General topic (ForumTopic == false -> MUST be kept in General!).
			m.ReplyTo = &tg.MessageReplyHeader{ReplyToMsgID: 11, ForumTopic: false}
		}
		allMsgs = append(allMsgs, m)
	}

	// Simulate MTProto getHistory offset semantics faithfully.
	simulateGetHistory := func(offsetID, offsetDate, addOffset, limit int) []tg.MessageClass {
		// Desc order (newest first, as MTProto stores history).
		desc := make([]*tg.Message, len(allMsgs))
		for i, m := range allMsgs {
			desc[len(allMsgs)-1-i] = m
		}
		anchor := 0
		if offsetID > 0 {
			anchor = len(desc)
			for i, m := range desc {
				if m.ID < offsetID {
					anchor = i
					break
				}
			}
		} else if offsetDate > 0 {
			anchor = len(desc)
			for i, m := range desc {
				if m.Date < offsetDate {
					anchor = i
					break
				}
			}
		}
		start := anchor + addOffset
		if start < 0 {
			start = 0
		}
		var res []tg.MessageClass
		for i := start; i < len(desc) && len(res) < limit; i++ {
			res = append(res, desc[i])
		}
		return res
	}

	var lastAroundAddOffset int
	mock := &mockInvoker{}
	mock.handler = func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
		switch r := req.(type) {
		case *tg.MessagesGetHistoryRequest:
			if r.OffsetDate == int(tBase.Unix()) && r.AddOffset < 0 && r.Limit == 11 {
				lastAroundAddOffset = r.AddOffset
			}
			return &tg.MessagesChannelMessages{
				Messages: simulateGetHistory(r.OffsetID, r.OffsetDate, r.AddOffset, r.Limit),
				Users:    []tg.UserClass{&tg.User{ID: 492817263, AccessHash: 777, Username: "colleague_ai"}},
			}, nil
		case *tg.MessagesGetRepliesRequest:
			if r.MsgID == 42 {
				return &tg.MessagesChannelMessages{
					Messages: []tg.MessageClass{
						&tg.Message{ID: 12, PeerID: &tg.PeerChannel{ChannelID: 1849201123}, Date: int(tBase.Unix()) + 120, FromID: &tg.PeerUser{UserID: 492817263}, Message: "topic-42-post"},
					},
				}, nil
			}
			return &tg.MessagesChannelMessages{}, nil
		default:
			return nil, fmt.Errorf("unexpected RPC %T", req)
		}
	}

	eng := NewEngine(st, DefaultConfig(), &StaticTransport{Invoker: mock})
	eng.Clock = func() time.Time { return tBase }

	// 1. Mode D: --around tBase --limit 11 (odd N!) -> add_offset = -(11 - 5) = -6; 5 strictly before, 6 at/after!
	msgs, _, err := eng.FetchMessages(ctx, FetchMessagesOptions{
		Chat:     "-1001849201123",
		Limit:    11,
		Around:   &tBase,
		Order:    "asc",
		Location: time.UTC,
	})
	if err != nil {
		t.Fatalf("Mode D --around failed: %v", err)
	}
	if lastAroundAddOffset != -6 {
		t.Fatalf("Mode D odd limit 11: add_offset = %d, want -6", lastAroundAddOffset)
	}
	if len(msgs) != 11 {
		t.Fatalf("Mode D expected 11 msgs, got %d", len(msgs))
	}
	beforeCnt, atOrAfterCnt := 0, 0
	for _, m := range msgs {
		if m.DateUnix < tBase.Unix() {
			beforeCnt++
		} else {
			atOrAfterCnt++
		}
	}
	if beforeCnt != 5 || atOrAfterCnt != 6 {
		t.Fatalf("Mode D split = (%d before, %d at/after), want (5, 6)", beforeCnt, atOrAfterCnt)
	}

	// 2. Mode B: --after-id 8 (deleted message ID!) MUST return msg 9 first (never skipped!).
	afterMsgs, _, err := eng.FetchMessages(ctx, FetchMessagesOptions{
		Chat:    "-1001849201123",
		Limit:   3,
		AfterID: 8,
		Order:   "asc",
	})
	if err != nil || len(afterMsgs) != 3 || afterMsgs[0].MsgID != 9 || afterMsgs[1].MsgID != 10 || afterMsgs[2].MsgID != 11 {
		t.Fatalf("--after-id 8 (deleted) got %+v err=%v", afterMsgs, err)
	}
	if afterMsgs[1].Media == nil || afterMsgs[1].Media.Kind != "photo" || afterMsgs[1].GroupedID == nil || *afterMsgs[1].GroupedID != 5910293 {
		t.Fatalf("expected photo stub + grouped_id on msg 10, got %+v", afterMsgs[1])
	}

	// 3. Mode C: --from .. --to eliminates server clamp tails < T_from; empty window returns ExitOK count=0!
	emptyFrom := tBase.Add(5 * time.Hour)
	emptyTo := tBase.Add(6 * time.Hour)
	emptyMsgs, meta, err := eng.FetchMessages(ctx, FetchMessagesOptions{
		Chat: "-1001849201123", Limit: 10, From: &emptyFrom, To: &emptyTo,
	})
	if err != nil || len(emptyMsgs) != 0 || *meta.Count != 0 {
		t.Fatalf("empty window expected ExitOK count=0, got len=%d err=%v", len(emptyMsgs), err)
	}

	// 4. Forum topic id > 1 uses messages.getReplies.
	t42, _, err := eng.FetchMessages(ctx, FetchMessagesOptions{
		Chat: "-1001849201123", Limit: 10, TopicID: 42,
	})
	if err != nil || len(t42) != 1 || t42[0].MsgID != 12 || mock.count("messages.getReplies") != 1 {
		t.Fatalf("topic 42 failed: msgs=%+v repliesCalls=%d err=%v", t42, mock.count("messages.getReplies"), err)
	}

	// 5. General topic (id == 1) keeps msg 13 (normal reply, ForumTopic=false) and excludes msg 12 (ForumTopic=true).
	genMsgs, _, err := eng.FetchMessages(ctx, FetchMessagesOptions{
		Chat: "-1001849201123", Limit: 20, TopicID: 1,
	})
	if err != nil {
		t.Fatalf("General topic failed: %v", err)
	}
	found12, found13 := false, false
	for _, m := range genMsgs {
		if m.MsgID == 12 {
			found12 = true
		}
		if m.MsgID == 13 {
			found13 = true
		}
	}
	if found12 || !found13 {
		t.Fatalf("General topic predicate wrong: found12(should be false)=%v found13(should be true)=%v", found12, found13)
	}

	mock.assertZeroUploadAndReadHistory(t)
}

func TestGeneralTopicMaxScanPagesPartialExit7(t *testing.T) {
	ctx := context.Background()
	st := store.New(t.TempDir(), 2*time.Second)
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	chatID := int64(-1001849201123)
	_ = st.WithWrite(ctx, func(tx *bolt.Tx) error {
		return store.UpsertPeer(tx, types.PeerRecord{MarkedID: chatID, PeerType: types.PeerChannel, AccessHash: 1}, t0)
	})

	// Return pages full of thematic forum topic messages (ForumTopic=true) so General never fills limit.
	nextID := 10000
	mock := &mockInvoker{
		handler: func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
			r := req.(*tg.MessagesGetHistoryRequest)
			list := make([]tg.MessageClass, r.Limit)
			for i := 0; i < r.Limit; i++ {
				nextID--
				list[i] = &tg.Message{
					ID:      nextID,
					PeerID:  &tg.PeerChannel{ChannelID: 1849201123},
					Date:    int(t0.Unix()),
					Message: "other-topic",
					ReplyTo: &tg.MessageReplyHeader{ReplyToMsgID: 99, ForumTopic: true},
				}
			}
			return &tg.MessagesChannelMessages{Messages: list}, nil
		},
	}

	cfg := DefaultConfig()
	cfg.MaxTopicScanPages = 3
	eng := NewEngine(st, cfg, &StaticTransport{Invoker: mock})
	_, meta, err := eng.FetchMessages(ctx, FetchMessagesOptions{Chat: "-1001849201123", Limit: 5, TopicID: 1})
	ae := tgerr.AsAppError(err)
	if ae == nil || ae.ExitCode != tgerr.ExitRateLimited || !ae.Partial || !meta.Partial {
		t.Fatalf("expected ExitRateLimited partial=true after max_topic_scan_pages, got err=%+v meta=%+v", ae, meta)
	}
	if mock.count("messages.getHistory") != 3 {
		t.Fatalf("expected exactly 3 scanned pages, got %d", mock.count("messages.getHistory"))
	}
}

func TestMediaDownloadBranchingCrossDCMidStreamRefreshOExclAndMOTW(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	st := store.New(filepath.Join(base, "state"), 2*time.Second)
	mediaDir := filepath.Join(base, "media-cache")
	cwd := filepath.Join(base, "work")
	_ = os.MkdirAll(cwd, 0700)
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	dmID := int64(492817263)
	chID := int64(-1001849201123)
	_ = st.WithWrite(ctx, func(tx *bolt.Tx) error {
		_ = store.UpsertPeer(tx, types.PeerRecord{MarkedID: dmID, PeerType: types.PeerUser, AccessHash: 11}, t0)
		return store.UpsertPeer(tx, types.PeerRecord{MarkedID: chID, PeerType: types.PeerChannel, AccessHash: 22}, t0)
	})

	filePayload := bytes.Repeat([]byte("A"), 128*1024) // 128KB payload
	refVersion := 1
	expiredOnce := false

	// Home DC mock handles getMessages / channels.getMessages.
	homeMock := &mockInvoker{
		handler: func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
			switch req.(type) {
			case *tg.MessagesGetMessagesRequest:
				return &tg.MessagesMessages{
					Messages: []tg.MessageClass{
						&tg.Message{
							ID:     101,
							PeerID: &tg.PeerUser{UserID: 492817263},
							Media: &tg.MessageMediaDocument{
								Document: &tg.Document{
									ID:            7001,
									AccessHash:    555,
									FileReference: []byte{byte(refVersion)},
									DCID:          4,
									Size:          int64(len(filePayload)),
									MimeType:      "application/pdf",
									Attributes:    []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "paper.pdf"}},
								},
							},
						},
					},
				}, nil
			case *tg.ChannelsGetMessagesRequest:
				refVersion++
				return &tg.MessagesChannelMessages{
					Messages: []tg.MessageClass{
						&tg.Message{
							ID:     202,
							PeerID: &tg.PeerChannel{ChannelID: 1849201123},
							Media: &tg.MessageMediaPhoto{
								Photo: &tg.Photo{
									ID:            8002,
									AccessHash:    666,
									FileReference: []byte{byte(refVersion)},
									DCID:          5,
									Sizes:         []tg.PhotoSizeClass{&tg.PhotoSize{Type: "y", W: 800, H: 600, Size: len(filePayload)}},
								},
							},
						},
					},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected home RPC %T", req)
			}
		},
	}

	// DC 4 serves DM file cleanly; DC 5 injects mid-stream FILE_REFERENCE_EXPIRED once!
	dc4Mock := &mockInvoker{
		handler: func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
			r := req.(*tg.UploadGetFileRequest)
			off := int(r.Offset)
			if off >= len(filePayload) {
				return &tg.UploadFile{Type: &tg.StorageFilePdf{}, Bytes: nil}, nil
			}
			end := off + r.Limit
			if end > len(filePayload) {
				end = len(filePayload)
			}
			return &tg.UploadFile{Type: &tg.StorageFilePdf{}, Bytes: filePayload[off:end]}, nil
		},
	}
	dc5Mock := &mockInvoker{
		handler: func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
			r := req.(*tg.UploadGetFileRequest)
			if !expiredOnce {
				expiredOnce = true
				return nil, gotdErr.New(400, "FILE_REFERENCE_EXPIRED")
			}
			off := int(r.Offset)
			if off >= len(filePayload) {
				return &tg.UploadFile{Type: &tg.StorageFileJpeg{}, Bytes: nil}, nil
			}
			end := off + r.Limit
			if end > len(filePayload) {
				end = len(filePayload)
			}
			return &tg.UploadFile{Type: &tg.StorageFileJpeg{}, Bytes: filePayload[off:end]}, nil
		},
	}

	eng := NewEngine(st, DefaultConfig(), &StaticTransport{
		Invoker:    homeMock,
		DCInvokers: map[int]tg.Invoker{4: dc4Mock, 5: dc5Mock},
	})

	// 1. DM download uses messages.getMessages + DC 4 + writes MOTW on Windows!
	resDM, err := eng.DownloadMedia(ctx, DownloadMediaOptions{
		Chat:          "492817263",
		MsgID:         101,
		CWD:           cwd,
		MediaCacheDir: mediaDir,
	})
	if err != nil {
		t.Fatalf("DM DownloadMedia failed: %v", err)
	}
	if homeMock.count("messages.getMessages") != 1 || homeMock.count("channels.getMessages") != 0 {
		t.Fatalf("DM download wrong RPC branch: getMessages=%d channels.getMessages=%d",
			homeMock.count("messages.getMessages"), homeMock.count("channels.getMessages"))
	}
	if resDM.SizeBytes != int64(len(filePayload)) || dc4Mock.count("upload.getFile") == 0 {
		t.Fatalf("unexpected DM download result: %+v", resDM)
	}
	if runtime.GOOS == "windows" {
		motw, mErr := winsec.ReadZoneIdentifier(resDM.Path)
		if mErr != nil || motw != "[ZoneTransfer]\r\nZoneId=3\r\n" {
			t.Fatalf("expected Windows MOTW ZoneId=3, got %q err=%v", motw, mErr)
		}
	}

	// 2. Channel download uses channels.getMessages + recovers from FILE_REFERENCE_EXPIRED!
	resCh, err := eng.DownloadMedia(ctx, DownloadMediaOptions{
		Chat:          "-1001849201123",
		MsgID:         202,
		CWD:           cwd,
		MediaCacheDir: mediaDir,
	})
	if err != nil {
		t.Fatalf("Channel DownloadMedia with FILE_REFERENCE_EXPIRED failed: %v", err)
	}
	if homeMock.count("channels.getMessages") < 2 {
		t.Fatalf("expected channels.getMessages refresh call (>=2), got %d", homeMock.count("channels.getMessages"))
	}
	if resCh.SizeBytes != int64(len(filePayload)) {
		t.Fatalf("channel payload truncated: got %d, want %d", resCh.SizeBytes, len(filePayload))
	}

	// 3. Re-downloading to the exact existing file path MUST fail with ExitMediaLimit (8, O_EXCL)!
	if _, err := eng.DownloadMedia(ctx, DownloadMediaOptions{
		Chat:          "492817263",
		MsgID:         101,
		Out:           resDM.Path,
		CWD:           cwd,
		MediaCacheDir: mediaDir,
	}); tgerr.ExitCodeOf(err) != tgerr.ExitMediaLimit {
		t.Fatalf("expected ExitMediaLimit (O_EXCL) on existing file, got %v", err)
	}

	// 4. Size exceeding --max-size MUST fail with ExitMediaLimit (8)!
	if _, err := eng.DownloadMedia(ctx, DownloadMediaOptions{
		Chat:          "492817263",
		MsgID:         101,
		MaxSizeBytes:  1024, // 1KB < 128KB
		CWD:           cwd,
		MediaCacheDir: mediaDir,
	}); tgerr.ExitCodeOf(err) != tgerr.ExitMediaLimit {
		t.Fatalf("expected ExitMediaLimit on oversized attachment, got %v", err)
	}
}

func TestTopicsAndUsernameResolveDailyBudget(t *testing.T) {
	ctx := context.Background()
	st := store.New(t.TempDir(), 2*time.Second)
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	mock := &mockInvoker{}
	mock.handler = func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
		switch r := req.(type) {
		case *tg.MessagesGetDialogsRequest:
			return &tg.MessagesDialogs{}, nil
		case *tg.ContactsResolveUsernameRequest:
			return &tg.ContactsResolvedPeer{
				Peer: &tg.PeerChannel{ChannelID: 1849201123},
				Chats: []tg.ChatClass{
					&tg.Channel{ID: 1849201123, AccessHash: 333, Title: "AI Forum", Username: r.Username, Forum: true, Photo: &tg.ChatPhotoEmpty{}},
				},
			}, nil
		case *tg.MessagesGetForumTopicsRequest:
			return &tg.MessagesForumTopics{
				Topics: []tg.ForumTopicClass{
					&tg.ForumTopic{ID: 1, Title: "General", TopMessage: 50, UnreadCount: 2, Pinned: true, FromID: &tg.PeerUser{UserID: 492817263}, Peer: &tg.PeerChannel{ChannelID: 1849201123}},
					&tg.ForumTopic{ID: 42, Title: "Paper Reviews", TopMessage: 51, UnreadCount: 1, FromID: &tg.PeerUser{UserID: 492817263}, Peer: &tg.PeerChannel{ChannelID: 1849201123}},
				},
				Messages: []tg.MessageClass{
					&tg.Message{ID: 50, PeerID: &tg.PeerChannel{ChannelID: 1849201123}, Date: int(t0.Unix())},
					&tg.Message{ID: 51, PeerID: &tg.PeerChannel{ChannelID: 1849201123}, Date: int(t0.Unix()) + 60},
				},
			}, nil
		default:
			return nil, fmt.Errorf("unexpected RPC %T", req)
		}
	}

	cfg := DefaultConfig()
	cfg.ResolveDailyBudget = 1
	eng := NewEngine(st, cfg, &StaticTransport{Invoker: mock})
	eng.Clock = func() time.Time { return t0 }

	// 1. First @username consumes budget (1/1) via contacts.resolveUsername & lists topics via MessagesGetForumTopicsRequest!
	topics, err := eng.ListTopics(ctx, "@ai_forum", "", 20, time.UTC)
	if err != nil {
		t.Fatalf("ListTopics failed: %v", err)
	}
	if len(topics) != 2 || topics[0].TopicID != 1 || topics[1].TopicID != 42 || mock.count("messages.getForumTopics") != 1 {
		t.Fatalf("unexpected topics: %+v", topics)
	}

	// 2. Resolving same @ai_forum again uses local cache (0 extra resolveUsername calls!).
	if _, err := eng.ResolveTarget(ctx, "@ai_forum"); err != nil {
		t.Fatalf("cached ResolveTarget failed: %v", err)
	}
	if mock.count("contacts.resolveUsername") != 1 {
		t.Fatalf("expected cached username to make 0 extra resolveUsername RPCs, got %d", mock.count("contacts.resolveUsername"))
	}

	// 3. Resolving a brand-new unknown @username exceeds daily budget (1/1) -> ExitRateLimited (7)!
	if _, err := eng.ResolveTarget(ctx, "@some_other_channel"); tgerr.ExitCodeOf(err) != tgerr.ExitRateLimited {
		t.Fatalf("expected ExitRateLimited (7) when resolve_daily_budget exhausted, got %v", err)
	}
	mock.assertZeroUploadAndReadHistory(t)
}

// Regression test for Opus audit #4: forward and backward history pagination MUST NOT stop early
// when pages contain Telegram MessageService items (join/pin events), and cursor MUST advance by raw max/min ID.
func TestHistoryPaginationDoesNotStopEarlyOnServiceMessages(t *testing.T) {
	ctx := context.Background()
	st := store.New(t.TempDir(), 2*time.Second)
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	chatID := int64(-1001849201123)
	_ = st.WithWrite(ctx, func(tx *bolt.Tx) error {
		return store.UpsertPeer(tx, types.PeerRecord{MarkedID: chatID, PeerType: types.PeerChannel, AccessHash: 1}, t0)
	})

	// Build 12 raw items (IDs 1..12) where even IDs are MessageService (join/pin) and odd IDs are regular Messages!
	// Even when limit=4, a page of 4 raw items has only 2 regular messages; loop MUST fetch subsequent pages
	// instead of terminating early due to len(filteredMsgs) < batch!
	var timeline []tg.MessageClass
	for id := 1; id <= 12; id++ {
		ts := int(t0.Unix()) + id*60
		if id%2 == 0 {
			timeline = append(timeline, &tg.MessageService{
				ID:     id,
				PeerID: &tg.PeerChannel{ChannelID: 1849201123},
				Date:   ts,
				Action: &tg.MessageActionPinMessage{},
			})
		} else {
			timeline = append(timeline, &tg.Message{
				ID:      id,
				PeerID:  &tg.PeerChannel{ChannelID: 1849201123},
				Date:    ts,
				FromID:  &tg.PeerUser{UserID: 492817263},
				Message: fmt.Sprintf("regular-%d", id),
			})
		}
	}

	rawID := func(mc tg.MessageClass) int {
		switch m := mc.(type) {
		case *tg.Message:
			return m.ID
		case *tg.MessageService:
			return m.ID
		default:
			return 0
		}
	}
	rawDate := func(mc tg.MessageClass) int {
		switch m := mc.(type) {
		case *tg.Message:
			return m.Date
		case *tg.MessageService:
			return m.Date
		default:
			return 0
		}
	}

	mock := &mockInvoker{
		handler: func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
			r := req.(*tg.MessagesGetHistoryRequest)
			desc := make([]tg.MessageClass, len(timeline))
			for i, m := range timeline {
				desc[len(timeline)-1-i] = m
			}
			anchor := 0
			if r.OffsetID > 0 {
				anchor = len(desc)
				for i, m := range desc {
					if rawID(m) < r.OffsetID {
						anchor = i
						break
					}
				}
			} else if r.OffsetDate > 0 {
				anchor = len(desc)
				for i, m := range desc {
					if rawDate(m) < r.OffsetDate {
						anchor = i
						break
					}
				}
			}
			start := anchor + r.AddOffset
			if start < 0 {
				start = 0
			}
			var out []tg.MessageClass
			for i := start; i < len(desc) && len(out) < r.Limit; i++ {
				out = append(out, desc[i])
			}
			return &tg.MessagesChannelMessages{Messages: out}, nil
		},
	}

	eng := NewEngine(st, DefaultConfig(), &StaticTransport{Invoker: mock})
	eng.Clock = func() time.Time { return t0 }

	// Forward --after-id 2 requesting 5 regular messages: MUST cross multiple service-mixed pages -> [3, 5, 7, 9, 11]!
	fwd, _, err := eng.FetchMessages(ctx, FetchMessagesOptions{
		Chat:    "-1001849201123",
		Limit:   5,
		AfterID: 2,
		Order:   "asc",
	})
	if err != nil {
		t.Fatalf("forward after-id with service msgs failed: %v", err)
	}
	wantFwd := []int{3, 5, 7, 9, 11}
	if len(fwd) != len(wantFwd) {
		t.Fatalf("forward stopped early on service messages: got %d msgs (%+v), want %v", len(fwd), fwd, wantFwd)
	}
	for i, w := range wantFwd {
		if fwd[i].MsgID != w {
			t.Fatalf("fwd[%d].MsgID = %d, want %d", i, fwd[i].MsgID, w)
		}
	}

	// Forward --from t0+120s requesting 4 regular messages: MUST cross service messages -> [3, 5, 7, 9]!
	fromT := t0.Add(2 * time.Minute)
	fromMsgs, _, err := eng.FetchMessages(ctx, FetchMessagesOptions{
		Chat:  "-1001849201123",
		Limit: 4,
		From:  &fromT,
		Order: "asc",
	})
	if err != nil || len(fromMsgs) != 4 || fromMsgs[3].MsgID != 9 {
		t.Fatalf("forward --from with service msgs got %+v err=%v", fromMsgs, err)
	}

	// Backward --before-id 12 requesting 4 regular messages: MUST cross service messages -> [5, 7, 9, 11]!
	bwd, _, err := eng.FetchMessages(ctx, FetchMessagesOptions{
		Chat:     "-1001849201123",
		Limit:    4,
		BeforeID: 12,
		Order:    "asc",
	})
	if err != nil || len(bwd) != 4 || bwd[0].MsgID != 5 || bwd[3].MsgID != 11 {
		t.Fatalf("backward --before-id with service msgs got %+v err=%v", bwd, err)
	}
}

// Regression test for Opus audit #5:
//  1. Two different channels sharing the exact same TopMessage ID (50) MUST keep their own distinct timestamps.
//  2. Missing or min=true cursor peer mid-pagination MUST return a partial error instead of saving Complete=true.
func TestDialogsSharedTopMessageIDAcrossChannelsAndMissingCursorPeer(t *testing.T) {
	ctx := context.Background()
	st := store.New(t.TempDir(), 2*time.Second)
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	tOld := t0.Add(-10 * time.Hour)

	chA := int64(1111111111)
	chB := int64(2222222222)

	mock1 := &mockInvoker{
		handler: func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
			return &tg.MessagesDialogs{
				Dialogs: []tg.DialogClass{
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: chA}, TopMessage: 50, UnreadCount: 1},
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: chB}, TopMessage: 50, UnreadCount: 2},
				},
				Messages: []tg.MessageClass{
					&tg.Message{ID: 50, PeerID: &tg.PeerChannel{ChannelID: chA}, Date: int(t0.Unix())},
					&tg.Message{ID: 50, PeerID: &tg.PeerChannel{ChannelID: chB}, Date: int(tOld.Unix())},
				},
				Chats: []tg.ChatClass{
					&tg.Channel{ID: chA, AccessHash: 11, Title: "Channel A", Broadcast: true, Photo: &tg.ChatPhotoEmpty{}},
					&tg.Channel{ID: chB, AccessHash: 22, Title: "Channel B", Broadcast: true, Photo: &tg.ChatPhotoEmpty{}},
				},
			}, nil
		},
	}

	eng1 := NewEngine(st, DefaultConfig(), &StaticTransport{Invoker: mock1})
	eng1.Clock = func() time.Time { return t0 }
	cache, err := eng1.LoadFolderDialogs(ctx, 0, true)
	if err != nil || len(cache.Entries) != 2 {
		t.Fatalf("LoadFolderDialogs shared TopMessage failed: cache=%+v err=%v", cache, err)
	}
	if cache.Entries[0].TopMessageDate != t0.Unix() || cache.Entries[1].TopMessageDate != tOld.Unix() {
		t.Fatalf("TopMessage date collision! chA=%d (want %d), chB=%d (want %d)",
			cache.Entries[0].TopMessageDate, t0.Unix(), cache.Entries[1].TopMessageDate, tOld.Unix())
	}

	// Part 2: 100-dialog slice whose last cursor peer is min=true -> MUST NOT break & save Complete=true!
	st2 := store.New(t.TempDir(), 2*time.Second)
	mock2 := &mockInvoker{
		handler: func(ctx context.Context, req bin.Encoder) (bin.Encoder, error) {
			dialogs := make([]tg.DialogClass, 100)
			msgs := make([]tg.MessageClass, 100)
			users := make([]tg.UserClass, 100)
			for i := 0; i < 100; i++ {
				uid := int64(2000 + i)
				dialogs[i] = &tg.Dialog{Peer: &tg.PeerUser{UserID: uid}, TopMessage: i + 1}
				msgs[i] = &tg.Message{ID: i + 1, PeerID: &tg.PeerUser{UserID: uid}, Date: int(t0.Unix()) - i}
				users[i] = &tg.User{ID: uid, AccessHash: uid, FirstName: "U", Min: i == 99} // Last cursor peer is min=true!
			}
			return &tg.MessagesDialogsSlice{Count: 150, Dialogs: dialogs, Messages: msgs, Users: users}, nil
		},
	}
	eng2 := NewEngine(st2, DefaultConfig(), &StaticTransport{Invoker: mock2})
	eng2.Clock = func() time.Time { return t0 }
	_, err = eng2.LoadFolderDialogs(ctx, 0, true)
	ae := tgerr.AsAppError(err)
	if ae == nil || !ae.Partial {
		t.Fatalf("expected partial error when cursor peer is min=true, got err=%+v", ae)
	}
	// Verify Complete=true was NEVER persisted to state.bolt!
	_ = st2.WithReadOnly(ctx, func(tx *bolt.Tx) error {
		if c, ok, _ := store.GetDialogsCache(tx, 0); ok && c.Complete {
			t.Fatalf("truncated dialog cache MUST NOT be persisted with Complete=true")
		}
		return nil
	})
}
