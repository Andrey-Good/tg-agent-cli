package tgclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
	"tg-agent-cli/internal/winsec"
)

// DownloadMediaOptions configures `tg media download <chat> <msg_id>`.
type DownloadMediaOptions struct {
	Chat          string
	MsgID         int
	Out           string
	MaxSizeBytes  int64
	CWD           string
	MediaCacheDir string
}

type downloadableMedia struct {
	Location    tg.InputFileLocationClass
	DCID        int
	SizeBytes   int64
	Kind        string
	DefaultName string
}

// DownloadMedia implements INV-MEDIA-01 strictly under AllowlistInvoker(ModeMediaDownload):
//   - Branches messages.getMessages (DM/basic group) vs channels.getMessages (channel/supergroup)
//   - Checks --max-size cap (default 50MB, hard max 2GB) both pre-download and during stream
//   - Enforces confined --out (cwd or isolated media cache) + O_WRONLY|O_CREATE|O_EXCL (never overwrites)
//   - Routes to media DC via Transport.DCInvoker, attaches CDNProvider, handles FILE_MIGRATE_X and
//     mid-stream FILE_REFERENCE_EXPIRED refresh resuming from current offset
//   - Writes Windows NTFS :Zone.Identifier (ZoneId=3) MOTW on completion
func (e *Engine) DownloadMedia(ctx context.Context, opts DownloadMediaOptions) (*types.MediaDownloadResult, error) {
	if opts.MsgID <= 0 {
		return nil, tgerr.Usage("msg_id must be a positive integer")
	}
	maxBytes := opts.MaxSizeBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxMediaBytes
	}
	if maxBytes > HardMaxMediaBytes {
		return nil, tgerr.Usage("max-size cannot exceed 2GB")
	}

	rp, err := e.ResolveTarget(ctx, opts.Chat)
	if err != nil {
		return nil, err
	}

	dm, err := e.fetchMediaDescriptor(ctx, rp, opts.MsgID)
	if err != nil {
		return nil, err
	}
	if dm.SizeBytes > 0 && dm.SizeBytes > maxBytes {
		return nil, tgerr.MediaLimit(fmt.Sprintf(
			"media size %d bytes exceeds --max-size limit %d bytes",
			dm.SizeBytes, maxBytes,
		))
	}

	defaultName := fmt.Sprintf("%d_%d_%s", rp.MarkedID, opts.MsgID, winsec.SanitizeFilename(dm.DefaultName))
	targetPath, err := winsec.ResolveSafeOutputPath(opts.Out, opts.CWD, opts.MediaCacheDir, defaultName)
	if err != nil {
		return nil, err
	}

	// Create target file atomically with O_CREATE|O_EXCL (Win32 CREATE_NEW) — NEVER overwrite!
	file, err := winsec.CreateExclusiveFile(targetPath)
	if err != nil {
		return nil, err
	}
	keepFile := false
	defer func() {
		if !keepFile {
			_ = file.Close()
			_ = os.Remove(targetPath)
		}
	}()

	hasher := sha256.New()
	lw := &limitedHashWriter{
		w:   io.MultiWriter(file, hasher),
		max: maxBytes,
	}

	dcID := dm.DCID
	location := dm.Location
	dl := downloader.NewDownloader()

	// Refresh hook for mid-stream FILE_REFERENCE_EXPIRED (refetches message once per refresh event).
	refreshFn := func(rctx context.Context) (tg.InputFileLocationClass, error) {
		fresh, rErr := e.fetchMediaDescriptor(rctx, rp, opts.MsgID)
		if rErr != nil {
			return nil, rErr
		}
		location = fresh.Location
		if fresh.DCID > 0 {
			dcID = fresh.DCID
		}
		return fresh.Location, nil
	}

	// Up to 3 attempts to handle FILE_MIGRATE_X cross-DC redirect or mid-stream resume from lw.written.
	const maxRedirects = 3
	for attempt := 0; attempt < maxRedirects; attempt++ {
		dcInv, closer, dcErr := e.Transport.DCInvoker(ctx, dcID)
		if dcErr != nil {
			return nil, MapMTProtoError(ctx, e.Store, "media", false, dcErr, e.now())
		}

		var rpcClient downloader.Client = e.mediaAPI(dcInv)
		if cdnProv := e.Transport.CDNProvider(); cdnProv != nil {
			rpcClient = downloader.WithCDNProvider(rpcClient, cdnProv)
		}

		builder := dl.Download(rpcClient, location).WithRefresh(refreshFn)
		if lw.written > 0 {
			builder = builder.WithOffset(lw.written)
		}
		if dm.SizeBytes > 0 {
			builder = builder.WithSize(dm.SizeBytes)
		}

		_, streamErr := builder.Stream(ctx, lw)
		if closer != nil {
			_ = closer.Close()
		}

		if streamErr == nil {
			break
		}

		// Handle FILE_MIGRATE_X by switching DC and resuming from current offset lw.written!
		if newDC, ok := ParseFileMigrateDC(streamErr); ok && attempt < maxRedirects-1 {
			dcID = newDC
			continue
		}
		// If downloader hit FILE_REFERENCE_EXPIRED outside its internal refresh loop, refresh & resume once.
		if downloader.IsFileReferenceError(streamErr) && attempt < maxRedirects-1 {
			if _, rErr := refreshFn(ctx); rErr == nil {
				continue
			}
		}

		return nil, MapMTProtoError(ctx, e.Store, "media", false, streamErr, e.now())
	}

	if err := file.Sync(); err != nil {
		return nil, tgerr.MediaLimit("failed to sync downloaded media file").WithCause(err)
	}
	if err := file.Close(); err != nil {
		return nil, tgerr.MediaLimit("failed to close downloaded media file").WithCause(err)
	}

	// Apply Windows Mark-of-the-Web NTFS ADS (:Zone.Identifier ZoneId=3) as best-effort.
	// If the target filesystem does not support ADS (e.g. exFAT --out), keep the completed download
	// and report MOTWSet=false accurately instead of deleting it.
	motwSet := false
	if runtime.GOOS == "windows" {
		if err := winsec.WriteZoneIdentifier(targetPath); err == nil {
			motwSet = true
		}
	}

	keepFile = true
	return &types.MediaDownloadResult{
		ChatID:    rp.MarkedID,
		MsgID:     opts.MsgID,
		Kind:      dm.Kind,
		Path:      targetPath,
		SizeBytes: lw.written,
		SHA256:    hex.EncodeToString(hasher.Sum(nil)),
		MOTWSet:   motwSet,
	}, nil
}

// fetchMediaDescriptor branches messages.getMessages (DM/basic group) vs channels.getMessages (channel/supergroup).
func (e *Engine) fetchMediaDescriptor(ctx context.Context, rp *ResolvedPeer, msgID int) (*downloadableMedia, error) {
	api := e.mediaAPI(e.Transport.RawInvoker())
	var (
		res tg.MessagesMessagesClass
		err error
	)
	ids := []tg.InputMessageClass{&tg.InputMessageID{ID: msgID}}

	if rp.PeerKind == types.PeerChannel {
		res, err = api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{
				ChannelID:  rp.PlainID,
				AccessHash: rp.AccessHash,
			},
			ID: ids,
		})
	} else {
		res, err = api.MessagesGetMessages(ctx, ids)
	}
	if err != nil {
		return nil, MapMTProtoError(ctx, e.Store, "media", false, err, e.now())
	}

	var list []tg.MessageClass
	switch r := res.(type) {
	case *tg.MessagesMessages:
		list = r.Messages
	case *tg.MessagesMessagesSlice:
		list = r.Messages
	case *tg.MessagesChannelMessages:
		list = r.Messages
	}

	for _, mc := range list {
		msg, ok := mc.(*tg.Message)
		if !ok || msg.ID != msgID {
			continue
		}
		return extractDownloadableMedia(msg)
	}
	return nil, tgerr.NotFound(fmt.Sprintf("message %d not found in chat %d", msgID, rp.MarkedID))
}

func extractDownloadableMedia(msg *tg.Message) (*downloadableMedia, error) {
	if msg == nil || msg.Media == nil {
		return nil, tgerr.NotFound(fmt.Sprintf("message %d has no downloadable media", msg.ID))
	}

	switch m := msg.Media.(type) {
	case *tg.MessageMediaPhoto:
		photo, ok := m.Photo.(*tg.Photo)
		if !ok {
			return nil, tgerr.NotFound("photo attachment is empty")
		}
		thumbType, sz := selectLargestPhotoThumb(photo)
		if thumbType == "" {
			return nil, tgerr.NotFound("photo has no downloadable size variant")
		}
		return &downloadableMedia{
			Location: &tg.InputPhotoFileLocation{
				ID:            photo.ID,
				AccessHash:    photo.AccessHash,
				FileReference: photo.FileReference,
				ThumbSize:     thumbType,
			},
			DCID:        photo.DCID,
			SizeBytes:   sz,
			Kind:        "photo",
			DefaultName: fmt.Sprintf("photo_%d.jpg", photo.ID),
		}, nil

	case *tg.MessageMediaDocument:
		doc, ok := m.Document.(*tg.Document)
		if !ok {
			return nil, tgerr.NotFound("document attachment is empty")
		}
		stub := ExtractMediaStub(m)
		name := fmt.Sprintf("doc_%d.bin", doc.ID)
		if stub != nil && stub.Filename != nil && *stub.Filename != "" {
			name = *stub.Filename
		} else if stub != nil {
			switch stub.Kind {
			case "voice":
				name = fmt.Sprintf("voice_%d.ogg", doc.ID)
			case "video", "round_video":
				name = fmt.Sprintf("video_%d.mp4", doc.ID)
			case "audio":
				name = fmt.Sprintf("audio_%d.mp3", doc.ID)
			case "sticker":
				name = fmt.Sprintf("sticker_%d.webp", doc.ID)
			case "gif":
				name = fmt.Sprintf("gif_%d.mp4", doc.ID)
			}
		}
		kind := "doc"
		if stub != nil && stub.Kind != "" {
			kind = stub.Kind
		}
		return &downloadableMedia{
			Location: &tg.InputDocumentFileLocation{
				ID:            doc.ID,
				AccessHash:    doc.AccessHash,
				FileReference: doc.FileReference,
			},
			DCID:        doc.DCID,
			SizeBytes:   doc.Size,
			Kind:        kind,
			DefaultName: name,
		}, nil

	default:
		return nil, tgerr.NotFound(fmt.Sprintf("message %d media type %T is not a downloadable file", msg.ID, msg.Media))
	}
}

func selectLargestPhotoThumb(photo *tg.Photo) (thumbType string, size int64) {
	bestArea := -1
	for _, sc := range photo.Sizes {
		switch s := sc.(type) {
		case *tg.PhotoSize:
			if area := s.W * s.H; area > bestArea {
				bestArea = area
				thumbType = s.Type
				size = int64(s.Size)
			}
		case *tg.PhotoSizeProgressive:
			if area := s.W * s.H; area > bestArea {
				bestArea = area
				thumbType = s.Type
				var maxSz int64
				for _, sz := range s.Sizes {
					if int64(sz) > maxSz {
						maxSz = int64(sz)
					}
				}
				size = maxSz
			}
		}
	}
	return thumbType, size
}

type limitedHashWriter struct {
	w       io.Writer
	written int64
	max     int64
}

func (l *limitedHashWriter) Write(p []byte) (int, error) {
	if l.written+int64(len(p)) > l.max {
		return 0, tgerr.MediaLimit(fmt.Sprintf("download stream exceeded --max-size limit (%d bytes)", l.max))
	}
	n, err := l.w.Write(p)
	l.written += int64(n)
	return n, err
}
