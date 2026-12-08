package types

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gotd/td/constant"
	"github.com/gotd/td/tg"

	tgerr "tg-agent-cli/internal/errors"
)

// PeerKind identifies the underlying Telegram MTProto peer constructor.
type PeerKind string

const (
	PeerUser    PeerKind = "user"
	PeerChat    PeerKind = "chat"
	PeerChannel PeerKind = "channel"
)

// ChannelIDOffset is the TDLib offset applied to channels/supergroups:
// marked_id = -1000000000000 - channel_id.
const ChannelIDOffset int64 = constant.MaxTDLibChatID + 1

// EncodeUserID encodes a positive MTProto user_id into canonical TDLib marked_id (+user_id).
func EncodeUserID(userID int64) (int64, error) {
	if userID <= 0 || userID > constant.MaxTDLibUserID {
		return 0, tgerr.Usage(fmt.Sprintf("invalid user_id %d: must be in [1, %d]", userID, constant.MaxTDLibUserID))
	}
	var id constant.TDLibPeerID
	id.User(userID)
	return int64(id), nil
}

// EncodeChatID encodes a positive MTProto basic-group chat_id into canonical TDLib marked_id (-chat_id).
func EncodeChatID(chatID int64) (int64, error) {
	if chatID <= 0 || chatID > constant.MaxTDLibChatID {
		return 0, tgerr.Usage(fmt.Sprintf("invalid chat_id %d: must be in [1, %d]", chatID, constant.MaxTDLibChatID))
	}
	var id constant.TDLibPeerID
	id.Chat(chatID)
	return int64(id), nil
}

// EncodeChannelID encodes a positive MTProto channel_id (including monoforums) into canonical TDLib marked_id (-1000000000000 - channel_id).
func EncodeChannelID(channelID int64) (int64, error) {
	if channelID <= 0 {
		return 0, tgerr.Usage(fmt.Sprintf("invalid channel_id %d: must be positive", channelID))
	}
	var id constant.TDLibPeerID
	id.Channel(channelID)
	if !id.IsChannel() {
		return 0, tgerr.Usage(fmt.Sprintf("invalid channel_id %d: outside TDLib channel/monoforum range", channelID))
	}
	return int64(id), nil
}

// EncodePeerID encodes (kind, rawID) into canonical TDLib marked_id.
func EncodePeerID(kind PeerKind, rawID int64) (int64, error) {
	switch kind {
	case PeerUser:
		return EncodeUserID(rawID)
	case PeerChat:
		return EncodeChatID(rawID)
	case PeerChannel:
		return EncodeChannelID(rawID)
	default:
		return 0, tgerr.Usage(fmt.Sprintf("unknown peer kind %q", kind))
	}
}

// DecodePeerID decodes a canonical TDLib marked_id into (PeerKind, plain MTProto ID).
// Rejects 0 and boundary-degenerate values (such as -1000000000000 whose plain channel ID is 0).
func DecodePeerID(markedID int64) (PeerKind, int64, error) {
	if markedID == 0 {
		return "", 0, tgerr.Usage("marked_id cannot be 0")
	}
	if markedID == -ChannelIDOffset {
		return "", 0, tgerr.Usage(fmt.Sprintf("invalid marked_id %d: channel_id cannot be 0", markedID))
	}

	td := constant.TDLibPeerID(markedID)
	plain := td.ToPlain()
	switch {
	case td.IsUser():
		if plain <= 0 {
			return "", 0, tgerr.Usage(fmt.Sprintf("invalid user marked_id %d", markedID))
		}
		return PeerUser, plain, nil
	case td.IsChat():
		if plain <= 0 || plain > constant.MaxTDLibChatID {
			return "", 0, tgerr.Usage(fmt.Sprintf("invalid chat marked_id %d", markedID))
		}
		return PeerChat, plain, nil
	case td.IsChannel():
		if plain <= 0 {
			return "", 0, tgerr.Usage(fmt.Sprintf("invalid channel marked_id %d", markedID))
		}
		return PeerChannel, plain, nil
	default:
		return "", 0, tgerr.Usage(fmt.Sprintf("unrecognized TDLib marked_id %d", markedID))
	}
}

// FromTGPeer converts a gotd/td tg.PeerClass into canonical TDLib marked_id and PeerKind.
func FromTGPeer(peer tg.PeerClass) (int64, PeerKind, error) {
	switch p := peer.(type) {
	case *tg.PeerUser:
		id, err := EncodeUserID(p.UserID)
		return id, PeerUser, err
	case *tg.PeerChat:
		id, err := EncodeChatID(p.ChatID)
		return id, PeerChat, err
	case *tg.PeerChannel:
		id, err := EncodeChannelID(p.ChannelID)
		return id, PeerChannel, err
	default:
		return 0, "", tgerr.Usage(fmt.Sprintf("unsupported tg.PeerClass %T", peer))
	}
}

// TargetKind describes how the user addressed a Telegram chat on the CLI.
type TargetKind string

const (
	TargetSelf     TargetKind = "self"
	TargetMarkedID TargetKind = "marked_id"
	TargetUsername TargetKind = "username"
)

// ChatTarget is the parsed representation of a CLI <chat> selector ("me", "@username", or numeric marked_id).
type ChatTarget struct {
	Kind     TargetKind
	Raw      string
	MarkedID int64
	PeerKind PeerKind
	Username string // Normalized lowercase ASCII without leading '@'
}

// ParseChatTarget parses a CLI <chat> argument: "me", "@username", or canonical numeric TDLib marked_id.
func ParseChatTarget(raw string) (ChatTarget, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ChatTarget{}, tgerr.Usage("chat target cannot be empty")
	}

	if strings.EqualFold(s, "me") {
		return ChatTarget{
			Kind: TargetSelf,
			Raw:  s,
		}, nil
	}

	if strings.HasPrefix(s, "@") {
		handle := s[1:]
		if err := ValidateUsername(handle); err != nil {
			return ChatTarget{}, err
		}
		return ChatTarget{
			Kind:     TargetUsername,
			Raw:      s,
			Username: strings.ToLower(handle),
		}, nil
	}

	// Must be a signed base-10 numeric TDLib marked_id.
	markedID, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return ChatTarget{}, tgerr.Usage(fmt.Sprintf("invalid chat target %q: expected numeric marked_id, @username, or 'me'", raw)).WithCause(err)
	}
	kind, _, err := DecodePeerID(markedID)
	if err != nil {
		return ChatTarget{}, err
	}
	return ChatTarget{
		Kind:     TargetMarkedID,
		Raw:      s,
		MarkedID: markedID,
		PeerKind: kind,
	}, nil
}

// ValidateUsername checks that a Telegram handle (without leading '@') is syntactically safe ASCII.
func ValidateUsername(handle string) error {
	if len(handle) < 3 || len(handle) > 64 {
		return tgerr.Usage(fmt.Sprintf("invalid Telegram username %q: length must be 3..64", handle))
	}
	for i := 0; i < len(handle); i++ {
		c := handle[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '_' {
			return tgerr.Usage(fmt.Sprintf("invalid Telegram username %q: disallowed character %q", handle, c))
		}
	}
	return nil
}

// NormalizeUsername strips an optional leading '@' and lowercases ASCII characters.
func NormalizeUsername(handle string) string {
	h := strings.TrimSpace(handle)
	h = strings.TrimPrefix(h, "@")
	return strings.ToLower(h)
}
