package tgclient

import (
	"context"
	stderrors "errors"
	"strconv"
	"time"

	"github.com/gotd/td/tg"

	"tg-agent-cli/internal/invoker"
	"tg-agent-cli/internal/types"
)

// SendDraft executes the single MTProto write RPC (`messages.sendMessage`) inside AllowlistInvoker(ModeSend)
// bound to a single-use AuthorizedSendTicket (INV-ALLOW-01 & INV-WRITE-01).
// On RANDOM_ID_DUPLICATE during --resume, returns SentMsgID=nil with DeduplicatedResume=true and err=nil.
func (e *Engine) SendDraft(ctx context.Context, draft *types.DraftRecord) (*types.SendResult, error) {
	rp, err := e.ResolveTarget(ctx, strconv.FormatInt(draft.ChatID, 10))
	if err != nil {
		return nil, err
	}

	ticket, err := invoker.NewAuthorizedSendTicket(draft.DraftID, draft.ChatID, draft.RandomID, draft.DraftSHA256)
	if err != nil {
		return nil, err
	}

	req := &tg.MessagesSendMessageRequest{
		Peer:      rp.InputPeer,
		Message:   draft.Text,
		RandomID:  draft.RandomID,
		NoWebpage: draft.NoWebpage,
	}

	// Wire reply_to_msg_id and/or forum topic_id cleanly per Telegram InputReplyToMessage spec.
	hasReply := draft.ReplyToMsgID != nil && *draft.ReplyToMsgID > 0
	hasTopic := draft.TopicID != nil && *draft.TopicID > 1
	if hasReply || hasTopic {
		ir := &tg.InputReplyToMessage{}
		if hasReply {
			ir.ReplyToMsgID = *draft.ReplyToMsgID
			if hasTopic && *draft.TopicID != *draft.ReplyToMsgID {
				ir.SetTopMsgID(*draft.TopicID)
			}
		} else {
			ir.ReplyToMsgID = *draft.TopicID
		}
		req.SetReplyTo(ir)
	}

	updates, err := e.sendAPI(ticket).MessagesSendMessage(ctx, req)
	if err != nil {
		mapped := MapMTProtoError(ctx, e.Store, "send", false, err, e.now())
		if stderrors.Is(mapped, ErrRandomIDDuplicate) {
			return &types.SendResult{
				DraftID:            draft.DraftID,
				ChatID:             draft.ChatID,
				SentMsgID:          nil,
				DateISO:            e.now().UTC().Format(time.RFC3339),
				WriteModeRelocked:  true,
				DeduplicatedResume: true,
			}, nil
		}
		return nil, mapped
	}

	sentID, sentDate := extractSentMessageIDAndDate(updates, e.now())
	return &types.SendResult{
		DraftID:            draft.DraftID,
		ChatID:             draft.ChatID,
		SentMsgID:          sentID,
		DateISO:            sentDate.UTC().Format(time.RFC3339),
		WriteModeRelocked:  true,
		DeduplicatedResume: false,
	}, nil
}

func extractSentMessageIDAndDate(u tg.UpdatesClass, fallback time.Time) (*int, time.Time) {
	switch up := u.(type) {
	case *tg.UpdateShortSentMessage:
		id := up.ID
		d := fallback
		if up.Date > 0 {
			d = time.Unix(int64(up.Date), 0)
		}
		return &id, d
	case *tg.Updates:
		return extractFromUpdateSlice(up.Updates, fallback)
	case *tg.UpdatesCombined:
		return extractFromUpdateSlice(up.Updates, fallback)
	default:
		return nil, fallback
	}
}

func extractFromUpdateSlice(list []tg.UpdateClass, fallback time.Time) (*int, time.Time) {
	for _, item := range list {
		switch u := item.(type) {
		case *tg.UpdateMessageID:
			id := u.ID
			return &id, fallback
		case *tg.UpdateNewMessage:
			if m, ok := u.Message.(*tg.Message); ok {
				id := m.ID
				d := fallback
				if m.Date > 0 {
					d = time.Unix(int64(m.Date), 0)
				}
				return &id, d
			}
		case *tg.UpdateNewChannelMessage:
			if m, ok := u.Message.(*tg.Message); ok {
				id := m.ID
				d := fallback
				if m.Date > 0 {
					d = time.Unix(int64(m.Date), 0)
				}
				return &id, d
			}
		}
	}
	return nil, fallback
}
