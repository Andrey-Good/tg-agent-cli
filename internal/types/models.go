package types

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"unicode/utf8"

	tgerr "tg-agent-cli/internal/errors"
)

// SchemaVersion is the frozen v1 ICD JSON schema version.
const SchemaVersion = 1

// ResponseMeta carries envelope metadata for --json output.
type ResponseMeta struct {
	SchemaVersion            int    `json:"schema_version"`
	UntrustedExternalContent bool   `json:"untrusted_external_content,omitempty"`
	Scope                    string `json:"scope,omitempty"`
	ChatID                   int64  `json:"chat_id,omitempty"`
	Handle                   string `json:"handle,omitempty"`
	Timezone                 string `json:"timezone,omitempty"`
	Order                    string `json:"order,omitempty"`
	Count                    *int   `json:"count,omitempty"`
	Partial                  bool   `json:"partial,omitempty"`
	RetryAfterSec            int    `json:"retry_after_sec,omitempty"`
}

// SuccessEnvelope is the canonical --json success wrapper.
type SuccessEnvelope struct {
	OK   bool          `json:"ok"`
	Meta *ResponseMeta `json:"meta,omitempty"`
	Data any           `json:"data"`
}

// ErrorEnvelope is the canonical --json error wrapper written to stdout on failures.
type ErrorEnvelope struct {
	OK    bool            `json:"ok"`
	Error *tgerr.AppError `json:"error"`
}

// PolicyTier indicates whether write-policy.json is enforced via HKLM/Admin ACL or local dev mode.
type PolicyTier string

const (
	PolicyTierHardened       PolicyTier = "hardened"
	PolicyTierDevUnprotected PolicyTier = "dev_unprotected"
)

// ConfirmMode controls whether a chat requires an additional out-of-band High-IL human confirmation file.
type ConfirmMode string

const (
	ConfirmNone  ConfirmMode = "none"
	ConfirmHuman ConfirmMode = "human"
)

// Policy matches docs/architecture/03-cli-and-policy-icd.md §5.1 write-policy.schema.json.
type Policy struct {
	SchemaVersion int           `json:"schema_version"`
	DefaultAction string        `json:"default_action"`
	GlobalLimits  *GlobalLimits `json:"global_limits,omitempty"`
	Denylist      []DenyEntry   `json:"denylist"`
	Allowlist     []AllowEntry  `json:"allowlist"`
	UpdatedAtUTC  string        `json:"updated_at_utc"`
}

// GlobalLimits caps message UTF-16 length and account-wide sends per sliding hour.
type GlobalLimits struct {
	MaxMessageChars int `json:"max_message_chars"`
	MaxSendsPerHour int `json:"max_sends_per_hour"`
}

// DenyEntry permanently blocks a chat by immutable numeric marked_id.
type DenyEntry struct {
	ChatID         int64  `json:"chat_id"`
	HandleSnapshot string `json:"handle_snapshot,omitempty"`
	TitleSnapshot  string `json:"title_snapshot,omitempty"`
	Note           string `json:"note,omitempty"`
}

// AllowEntry permits sending to a specific numeric marked_id under bounded constraints.
type AllowEntry struct {
	ChatID          int64       `json:"chat_id"`
	HandleSnapshot  string      `json:"handle_snapshot,omitempty"`
	TitleSnapshot   string      `json:"title_snapshot,omitempty"`
	MaxMessageChars int         `json:"max_message_chars"`
	MaxSendsPerHour int         `json:"max_sends_per_hour"`
	RepliesOnly     bool        `json:"replies_only,omitempty"`
	Confirm         ConfirmMode `json:"confirm,omitempty"`
	Note            string      `json:"note,omitempty"`
}

// PolicyCheckResult matches `tg policy check <chat> --json` in ICD §5.2.
type PolicyCheckResult struct {
	ChatID                        int64       `json:"chat_id"`
	Handle                        string      `json:"handle,omitempty"`
	Title                         string      `json:"title,omitempty"`
	PolicyTier                    PolicyTier  `json:"policy_tier"`
	Allowed                       bool        `json:"allowed"`
	MatchedRule                   string      `json:"matched_rule"` // "denylist" | "allowlist" | "default_deny"
	Reason                        string      `json:"reason,omitempty"`
	EffectiveMaxUTF16Chars        int         `json:"effective_max_utf16_chars"`
	EffectiveChatSendsRemaining1h int         `json:"effective_chat_sends_remaining_1h"`
	EffectiveGlobalSendsRemaining int         `json:"effective_global_sends_remaining_1h"`
	RepliesOnly                   bool        `json:"replies_only"`
	Confirm                       ConfirmMode `json:"confirm"`
}

// PolicyStatus matches `tg policy status --json`.
type PolicyStatus struct {
	Tier           PolicyTier    `json:"tier"`
	DefaultAction  string        `json:"default_action,omitempty"`
	Path           string        `json:"path"`
	Valid          bool          `json:"valid"`
	Error          string        `json:"error,omitempty"`
	DenylistCount  int           `json:"denylist_count"`
	AllowlistCount int           `json:"allowlist_count"`
	UpdatedAtUTC   string        `json:"updated_at_utc,omitempty"`
	GlobalLimits   *GlobalLimits `json:"global_limits,omitempty"`
}

// WriteSession is persisted per chat_id in bbolt bucket `write_sessions`.
type WriteSession struct {
	ChatID        int64  `json:"chat_id"`
	EnabledAtUnix int64  `json:"enabled_at_unix"`
	ExpiresAtUnix int64  `json:"expires_at_unix"`
	Reason        string `json:"reason"`
}

// WriteEnableResult matches `tg write enable --json` in ICD §5.3.
type WriteEnableResult struct {
	ChatID       int64  `json:"chat_id"`
	WriteEnabled bool   `json:"write_enabled"`
	ExpiresAtUTC string `json:"expires_at_utc"`
	TTLSec       int    `json:"ttl_sec"`
}

// WriteStatusResult matches `tg write status --json`.
type WriteStatusResult struct {
	WriteEnabled bool                `json:"write_enabled"`
	ActiveChats  []WriteEnableResult `json:"active_chats"`
}

// DraftStatus represents the finite state machine of a staged draft (ICD §5.3).
type DraftStatus string

const (
	DraftStatusStaged        DraftStatus = "STAGED"
	DraftStatusInFlight      DraftStatus = "IN_FLIGHT"
	DraftStatusSent          DraftStatus = "SENT"
	DraftStatusFailedUnknown DraftStatus = "FAILED_UNKNOWN"
	DraftStatusExpired       DraftStatus = "EXPIRED"
	DraftStatusDiscarded     DraftStatus = "DISCARDED"
)

// DraftRecord is the full persisted draft stored in bbolt bucket `drafts`.
type DraftRecord struct {
	DraftID         string      `json:"draft_id"`
	Status          DraftStatus `json:"status"`
	ChatID          int64       `json:"chat_id"`
	ChatHandle      string      `json:"chat_handle,omitempty"`
	ChatTitle       string      `json:"chat_title,omitempty"`
	Reason          string      `json:"reason"`
	ReplyToMsgID    *int        `json:"reply_to_msg_id"`
	TopicID         *int        `json:"topic_id"`
	NoWebpage       bool        `json:"no_webpage"`
	UTF16Len        int         `json:"utf16_len"`
	DraftSHA256     string      `json:"draft_sha256"`
	Text            string      `json:"text"`
	RandomID        int64       `json:"random_id"`
	ConfirmRequired ConfirmMode `json:"confirm_required"`
	CreatedAtUnix   int64       `json:"created_at_unix"`
	ExpiresAtUnix   int64       `json:"expires_at_unix"`
	ExpiresAtUTC    string      `json:"expires_at_utc"`
	SentMsgID       *int        `json:"sent_msg_id,omitempty"`
}

// DraftView matches `tg draft create` and `tg draft show --json` in ICD §5.3.
type DraftView struct {
	DraftID         string      `json:"draft_id"`
	Status          DraftStatus `json:"status"`
	ChatID          int64       `json:"chat_id"`
	ChatHandle      string      `json:"chat_handle,omitempty"`
	ChatTitle       string      `json:"chat_title,omitempty"`
	Reason          string      `json:"reason"`
	ReplyToMsgID    *int        `json:"reply_to_msg_id"`
	TopicID         *int        `json:"topic_id"`
	NoWebpage       bool        `json:"no_webpage"`
	UTF16Len        int         `json:"utf16_len"`
	DraftSHA256     string      `json:"draft_sha256"`
	Text            string      `json:"text"`
	ConfirmRequired ConfirmMode `json:"confirm_required"`
	ExpiresAtUTC    string      `json:"expires_at_utc"`
}

// ToView converts a persisted DraftRecord into the public ICD DraftView (omitting internal random_id).
func (d *DraftRecord) ToView() DraftView {
	confirm := d.ConfirmRequired
	if confirm == "" {
		confirm = ConfirmNone
	}
	return DraftView{
		DraftID:         d.DraftID,
		Status:          d.Status,
		ChatID:          d.ChatID,
		ChatHandle:      d.ChatHandle,
		ChatTitle:       d.ChatTitle,
		Reason:          d.Reason,
		ReplyToMsgID:    d.ReplyToMsgID,
		TopicID:         d.TopicID,
		NoWebpage:       d.NoWebpage,
		UTF16Len:        d.UTF16Len,
		DraftSHA256:     d.DraftSHA256,
		Text:            d.Text,
		ConfirmRequired: confirm,
		ExpiresAtUTC:    d.ExpiresAtUTC,
	}
}

// ReviewerVerdict matches reviewer-verdict.schema.json in ICD §5.3.
type ReviewerVerdict struct {
	SchemaVersion int    `json:"schema_version"`
	DraftID       string `json:"draft_id"`
	DraftSHA256   string `json:"draft_sha256"`
	Verdict       string `json:"verdict"` // "APPROVE" | "REJECT"
	ReviewerModel string `json:"reviewer_model"`
	Rationale     string `json:"rationale"`
}

var (
	draftIDPattern = regexp.MustCompile(`^drf_[a-f0-9]{16}$`)
	sha256Pattern  = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// ValidateDraftID validates the canonical drf_<16 hex> draft identifier syntax.
func ValidateDraftID(id string) bool {
	return draftIDPattern.MatchString(id)
}

// ParseAndValidateVerdict strictly parses and validates a --verdict-file JSON payload
// enforcing additionalProperties=false and every ICD §5.3 field constraint.
func ParseAndValidateVerdict(raw []byte) (*ReviewerVerdict, error) {
	trimmed := bytes.TrimPrefix(raw, utf8BOM)
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()

	var v ReviewerVerdict
	if err := dec.Decode(&v); err != nil {
		return nil, tgerr.WriteGate("invalid verdict JSON: " + err.Error()).WithCause(err)
	}
	// Ensure no trailing garbage after the JSON object.
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, tgerr.WriteGate("verdict JSON contains trailing data")
	}

	if v.SchemaVersion != SchemaVersion {
		return nil, tgerr.WriteGate(fmt.Sprintf("unsupported verdict schema_version %d (expected %d)", v.SchemaVersion, SchemaVersion))
	}
	if !draftIDPattern.MatchString(v.DraftID) {
		return nil, tgerr.WriteGate(fmt.Sprintf("invalid verdict draft_id %q", v.DraftID))
	}
	if !sha256Pattern.MatchString(v.DraftSHA256) {
		return nil, tgerr.WriteGate("invalid verdict draft_sha256 format")
	}
	if v.Verdict != "APPROVE" && v.Verdict != "REJECT" {
		return nil, tgerr.WriteGate(fmt.Sprintf("invalid verdict value %q (expected APPROVE or REJECT)", v.Verdict))
	}
	modelLen := utf8.RuneCountInString(v.ReviewerModel)
	if modelLen < 2 || modelLen > 120 {
		return nil, tgerr.WriteGate("verdict reviewer_model length must be 2..120 characters")
	}
	ratLen := utf8.RuneCountInString(v.Rationale)
	if ratLen < 10 || ratLen > 600 {
		return nil, tgerr.WriteGate("verdict rationale length must be 10..600 characters")
	}
	return &v, nil
}

// ConfirmToken represents a single-use human confirmation file stored in confirms/<draft_id>.json.
type ConfirmToken struct {
	SchemaVersion  int    `json:"schema_version"`
	DraftID        string `json:"draft_id"`
	ChatID         int64  `json:"chat_id"`
	DraftSHA256    string `json:"draft_sha256"`
	ExpiresAtUTC   string `json:"expires_at_utc"`
	ConfirmedAtUTC string `json:"confirmed_at_utc,omitempty"`
}

// SendResult matches `tg send --json` in ICD §5.3.
// Note: SentMsgID does NOT use omitempty so deduplicated_resume emits `"sent_msg_id": null`.
type SendResult struct {
	DraftID            string `json:"draft_id"`
	ChatID             int64  `json:"chat_id"`
	SentMsgID          *int   `json:"sent_msg_id"`
	DateISO            string `json:"date_iso"`
	WriteModeRelocked  bool   `json:"write_mode_relocked"`
	DeduplicatedResume bool   `json:"deduplicated_resume"`
}

// AuditEvent matches audit.jsonl schema in ICD §5.4 (never contains auth_key or api_hash).
type AuditEvent struct {
	TSUTC             string `json:"ts_utc"`
	Event             string `json:"event"`
	CallerPID         int    `json:"caller_pid"`
	ChatID            int64  `json:"chat_id,omitempty"`
	DraftID           string `json:"draft_id,omitempty"`
	DraftSHA256       string `json:"draft_sha256,omitempty"`
	SentMsgID         *int   `json:"sent_msg_id,omitempty"`
	UTF16Len          int    `json:"utf16_len,omitempty"`
	ReviewerModel     string `json:"reviewer_model,omitempty"`
	ReviewerRationale string `json:"reviewer_rationale,omitempty"`
	Reason            string `json:"reason,omitempty"`
	Detail            string `json:"detail,omitempty"`
}

// Folder represents a Telegram dialog folder (system, custom DialogFilter, or DialogFilterChatlist).
type Folder struct {
	ID     int    `json:"id"`
	Kind   string `json:"kind"` // "system" | "custom" | "chatlist"
	Title  string `json:"title"`
	Peers  *int   `json:"peers"`
	Unread *int   `json:"unread"`
}

// Chat represents a chat/dialog item returned by `tg chats` or `tg info`.
type Chat struct {
	ChatID         int64  `json:"chat_id"`
	Kind           string `json:"kind"` // "dm" | "bot" | "group" | "supergroup" | "forum" | "channel"
	Title          string `json:"title"`
	Handle         string `json:"handle,omitempty"`
	UnreadCount    int    `json:"unread_count"`
	Muted          bool   `json:"muted"`
	Archived       bool   `json:"archived"`
	IsForum        bool   `json:"is_forum"`
	MigratedToID   *int64 `json:"migrated_to_id,omitempty"`
	LastMsgDateISO string `json:"last_msg_date_iso,omitempty"`
}

// Topic represents a forum topic returned by `tg topics`.
type Topic struct {
	TopicID       int    `json:"topic_id"`
	Title         string `json:"title"`
	UnreadCount   int    `json:"unread_count"`
	Closed        bool   `json:"closed"`
	Pinned        bool   `json:"pinned"`
	TopMsgDateISO string `json:"top_msg_date_iso,omitempty"`
}

// ForwardInfo carries origin attribution for forwarded messages.
type ForwardInfo struct {
	FromID     *int64 `json:"from_id"`
	FromHandle string `json:"from_handle,omitempty"`
	FromName   string `json:"from_name,omitempty"`
	DateISO    string `json:"date_iso,omitempty"`
}

// MediaStub is the zero-byte metadata descriptor for any Telegram attachment (ICD §3.2).
type MediaStub struct {
	Kind        string  `json:"kind"` // "photo" | "video" | "voice" | "round_video" | "audio" | "sticker" | "gif" | "doc" | "poll" | "geo" | "contact" | "webpage" | "other"
	Filename    *string `json:"filename"`
	MimeType    *string `json:"mime_type"`
	SizeBytes   *int64  `json:"size_bytes"`
	Width       *int    `json:"width"`
	Height      *int    `json:"height"`
	DurationSec *int    `json:"duration_sec"`
}

// Message matches the exact `tg msgs --json` item schema in ICD §3.2.
type Message struct {
	MsgID        int          `json:"msg_id"`
	DateISO      string       `json:"date_iso"`
	DateUnix     int64        `json:"date_unix"`
	SenderID     int64        `json:"sender_id"`
	SenderHandle string       `json:"sender_handle,omitempty"`
	ReplyToMsgID *int         `json:"reply_to_msg_id"`
	TopicID      *int         `json:"topic_id"`
	GroupedID    *int64       `json:"grouped_id"`
	FwdFrom      *ForwardInfo `json:"fwd_from"`
	Text         string       `json:"text"`
	Media        *MediaStub   `json:"media"`
}

// MediaDownloadResult matches `tg media download --json`.
type MediaDownloadResult struct {
	ChatID    int64  `json:"chat_id"`
	MsgID     int    `json:"msg_id"`
	Kind      string `json:"kind"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	MOTWSet   bool   `json:"motw_set"`
}

// AuthStatusResult matches `tg auth status --json`.
type AuthStatusResult struct {
	Authenticated bool       `json:"authenticated"`
	UserID        int64      `json:"user_id,omitempty"`
	Username      string     `json:"username,omitempty"`
	PhoneMasked   string     `json:"phone_masked,omitempty"`
	DCID          int        `json:"dc_id,omitempty"`
	PolicyTier    PolicyTier `json:"policy_tier,omitempty"`
}

// PeerRecord is stored in bbolt bucket `peers` keyed by 8-byte big-endian marked_id.
type PeerRecord struct {
	MarkedID      int64    `json:"marked_id"`
	PeerType      PeerKind `json:"peer_type"`
	AccessHash    int64    `json:"access_hash"`
	IsMin         bool     `json:"is_min"`
	Username      string   `json:"username,omitempty"`
	Usernames     []string `json:"usernames,omitempty"`
	Title         string   `json:"title,omitempty"`
	IsBot         bool     `json:"is_bot,omitempty"`
	IsContact     bool     `json:"is_contact,omitempty"`
	IsBroadcast   bool     `json:"is_broadcast,omitempty"`
	IsMegagroup   bool     `json:"is_megagroup,omitempty"`
	IsForum       bool     `json:"is_forum,omitempty"`
	MigratedToID  int64    `json:"migrated_to_id,omitempty"`
	UpdatedAtUnix int64    `json:"updated_at_unix"`
}

// UsernameRecord maps a lowercase username to a marked_id with resolution timestamp for TTL checks.
type UsernameRecord struct {
	MarkedID       int64 `json:"marked_id"`
	ResolvedAtUnix int64 `json:"resolved_at_unix"`
}

// DialogEntry is a lightweight cached dialog header in bbolt bucket `dialogs`.
type DialogEntry struct {
	MarkedID       int64 `json:"marked_id"`
	FolderID       int   `json:"folder_id"`
	TopMessageID   int   `json:"top_message_id"`
	TopMessageDate int64 `json:"top_message_date"`
	UnreadCount    int   `json:"unread_count"`
	UnreadMark     bool  `json:"unread_mark"`
	Muted          bool  `json:"muted"`
	Pinned         bool  `json:"pinned"`
}

// DialogsCache stores a cached folder dialog snapshot with TTL metadata.
type DialogsCache struct {
	FolderID         int           `json:"folder_id"`
	CachedAtUnix     int64         `json:"cached_at_unix"`
	WatermarkTopDate int64         `json:"watermark_top_date"`
	Complete         bool          `json:"complete"`
	Entries          []DialogEntry `json:"entries"`
}
