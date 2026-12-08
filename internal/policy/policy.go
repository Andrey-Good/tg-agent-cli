package policy

import (
	"bytes"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/types"
	"tg-agent-cli/internal/winsec"
)

const (
	PolicyFilename               = "write-policy.json"
	ConfirmsDirName              = "confirms"
	DefaultGlobalMaxChars        = types.MaxTelegramUTF16Len
	DefaultGlobalMaxSendsPerHour = 120
	MaxGlobalSendsPerHour        = 120
	MaxEntrySendsPerHour         = 60
	MaxNoteRunes                 = 240
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// LoadedPolicy wraps a parsed, validated Policy along with its provenance tier and path.
type LoadedPolicy struct {
	Policy *types.Policy
	Tier   types.PolicyTier
	Path   string
	Dir    string
}

// LoadOptions allows overriding OS inspection hooks cleanly in tests.
type LoadOptions struct {
	HardenedEnabledFn func() (bool, error)
	VerifyHardenedFn  func(dirPath, filePath string) error
	HardenedDir       string
	DevDir            string
}

// Load selects hardened vs dev_unprotected tier (strictly via HKLM on Windows),
// verifies Owner + D:P DACL in hardened mode, reads write-policy.json, and validates it fail-closed.
// Any missing file, ACL violation, or schema violation returns ExitPolicyDenied (exit code 5).
func Load(opts LoadOptions) (*LoadedPolicy, error) {
	isHardenedFn := opts.HardenedEnabledFn
	if isHardenedFn == nil {
		isHardenedFn = winsec.IsHardenedPolicyEnabled
	}
	verifyFn := opts.VerifyHardenedFn
	if verifyFn == nil {
		verifyFn = winsec.VerifyHardenedPolicyPaths
	}

	hardened, err := isHardenedFn()
	if err != nil {
		return nil, tgerr.PolicyDenied("failed to check hardened policy mode").WithCause(err)
	}

	var (
		tier types.PolicyTier
		dir  string
	)
	if hardened {
		tier = types.PolicyTierHardened
		dir = opts.HardenedDir
		if dir == "" {
			dir = winsec.DefaultHardenedPolicyDir()
		}
	} else {
		tier = types.PolicyTierDevUnprotected
		dir = opts.DevDir
		if dir == "" {
			dir, err = winsec.DefaultStateDir()
			if err != nil {
				return nil, tgerr.PolicyDenied("cannot determine dev policy directory").WithCause(err)
			}
		}
	}

	path := filepath.Join(dir, PolicyFilename)
	if hardened {
		if err := verifyFn(dir, path); err != nil {
			if tgerr.ExitCodeOf(err) == tgerr.ExitPolicyDenied {
				return nil, err
			}
			return nil, tgerr.PolicyDenied("hardened policy ACL/owner verification failed").WithCause(err)
		}
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, tgerr.PolicyDenied(fmt.Sprintf("write-policy.json not found at %s (run 'tg policy init')", path)).WithCause(err)
		}
		return nil, tgerr.PolicyDenied(fmt.Sprintf("failed to read write-policy.json at %s", path)).WithCause(err)
	}

	pol, err := ParsePolicy(raw)
	if err != nil {
		return nil, err
	}
	return &LoadedPolicy{
		Policy: pol,
		Tier:   tier,
		Path:   path,
		Dir:    dir,
	}, nil
}

// ParsePolicy strictly parses and validates write-policy.json per ICD §5.1 (fail-closed -> ExitPolicyDenied).
func ParsePolicy(raw []byte) (*types.Policy, error) {
	trimmed := bytes.TrimPrefix(raw, utf8BOM)
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()

	var p types.Policy
	if err := dec.Decode(&p); err != nil {
		return nil, tgerr.PolicyDenied("invalid write-policy.json: " + err.Error()).WithCause(err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, tgerr.PolicyDenied("write-policy.json contains trailing JSON data")
	}

	if err := ValidatePolicy(&p); err != nil {
		return nil, err
	}
	return &p, nil
}

// ValidatePolicy enforces every schema_version, default_action, numeric marked_id, and bound rule fail-closed.
func ValidatePolicy(p *types.Policy) error {
	if p == nil {
		return tgerr.PolicyDenied("policy is nil")
	}
	if p.SchemaVersion != types.SchemaVersion {
		return tgerr.PolicyDenied(fmt.Sprintf("unsupported policy schema_version %d (expected %d)", p.SchemaVersion, types.SchemaVersion))
	}
	if p.DefaultAction != "deny" && p.DefaultAction != "allow" {
		return tgerr.PolicyDenied(fmt.Sprintf("policy default_action must be \"deny\" or \"allow\", got %q", p.DefaultAction))
	}
	if strings.TrimSpace(p.UpdatedAtUTC) == "" {
		return tgerr.PolicyDenied("policy updated_at_utc is required")
	}
	if _, err := time.Parse(time.RFC3339, p.UpdatedAtUTC); err != nil {
		return tgerr.PolicyDenied("policy updated_at_utc must be valid RFC3339").WithCause(err)
	}
	if p.Denylist == nil {
		return tgerr.PolicyDenied("policy denylist array is required")
	}
	if p.Allowlist == nil {
		return tgerr.PolicyDenied("policy allowlist array is required")
	}

	if p.GlobalLimits != nil {
		if p.GlobalLimits.MaxMessageChars < 1 || p.GlobalLimits.MaxMessageChars > types.MaxTelegramUTF16Len {
			return tgerr.PolicyDenied(fmt.Sprintf("global_limits.max_message_chars %d out of range [1, %d]", p.GlobalLimits.MaxMessageChars, types.MaxTelegramUTF16Len))
		}
		if p.GlobalLimits.MaxSendsPerHour < 1 || p.GlobalLimits.MaxSendsPerHour > MaxGlobalSendsPerHour {
			return tgerr.PolicyDenied(fmt.Sprintf("global_limits.max_sends_per_hour %d out of range [1, %d]", p.GlobalLimits.MaxSendsPerHour, MaxGlobalSendsPerHour))
		}
	}

	seenDeny := make(map[int64]struct{}, len(p.Denylist))
	for i, e := range p.Denylist {
		if _, _, err := types.DecodePeerID(e.ChatID); err != nil {
			return tgerr.PolicyDenied(fmt.Sprintf("denylist[%d] invalid numeric marked_id %d", i, e.ChatID)).WithCause(err)
		}
		if _, dup := seenDeny[e.ChatID]; dup {
			return tgerr.PolicyDenied(fmt.Sprintf("duplicate chat_id %d in denylist", e.ChatID))
		}
		seenDeny[e.ChatID] = struct{}{}
		if utf8.RuneCountInString(e.Note) > MaxNoteRunes {
			return tgerr.PolicyDenied(fmt.Sprintf("denylist[%d] note exceeds %d characters", i, MaxNoteRunes))
		}
	}

	seenAllow := make(map[int64]struct{}, len(p.Allowlist))
	for i := range p.Allowlist {
		e := &p.Allowlist[i]
		if _, _, err := types.DecodePeerID(e.ChatID); err != nil {
			return tgerr.PolicyDenied(fmt.Sprintf("allowlist[%d] invalid numeric marked_id %d", i, e.ChatID)).WithCause(err)
		}
		if _, dup := seenAllow[e.ChatID]; dup {
			return tgerr.PolicyDenied(fmt.Sprintf("duplicate chat_id %d in allowlist", e.ChatID))
		}
		seenAllow[e.ChatID] = struct{}{}
		if e.MaxMessageChars < 1 || e.MaxMessageChars > types.MaxTelegramUTF16Len {
			return tgerr.PolicyDenied(fmt.Sprintf("allowlist[%d] max_message_chars %d out of range [1, %d]", i, e.MaxMessageChars, types.MaxTelegramUTF16Len))
		}
		if e.MaxSendsPerHour < 1 || e.MaxSendsPerHour > MaxEntrySendsPerHour {
			return tgerr.PolicyDenied(fmt.Sprintf("allowlist[%d] max_sends_per_hour %d out of range [1, %d]", i, e.MaxSendsPerHour, MaxEntrySendsPerHour))
		}
		switch e.Confirm {
		case "":
			e.Confirm = types.ConfirmNone
		case types.ConfirmNone, types.ConfirmHuman:
		default:
			return tgerr.PolicyDenied(fmt.Sprintf("allowlist[%d] invalid confirm mode %q (expected none or human)", i, e.Confirm))
		}
		if utf8.RuneCountInString(e.Note) > MaxNoteRunes {
			return tgerr.PolicyDenied(fmt.Sprintf("allowlist[%d] note exceeds %d characters", i, MaxNoteRunes))
		}
	}

	return nil
}

// CheckInput provides runtime context for evaluating write-policy rules on a target chat.
type CheckInput struct {
	ChatID               int64
	Handle               string
	Title                string
	ChatSendsLast1h      int
	GlobalSendsLast1h    int
	UTF16Len             int
	ReplyToMsgID         *int
	CheckSendConstraints bool // Enforce replies_only, UTF-16 length cap, and hourly rate caps
	SkipRateLimits       bool // True on `tg send --resume` (already charged on primary send)
}

// Evaluate enforces Denylist > Allowlist > Default-Deny, min(entry, global, 4096) UTF-16 cap,
// orthogonal per-chat and global hourly caps, and replies_only constraints.
// Always returns a populated PolicyCheckResult; returns ExitPolicyDenied (5) when denied.
func Evaluate(lp *LoadedPolicy, in CheckInput) (*types.PolicyCheckResult, error) {
	if lp == nil || lp.Policy == nil {
		return nil, tgerr.PolicyDenied("policy is not loaded")
	}
	p := lp.Policy
	if err := ValidatePolicy(p); err != nil {
		return nil, err
	}
	if _, _, err := types.DecodePeerID(in.ChatID); err != nil {
		return nil, tgerr.PolicyDenied(fmt.Sprintf("invalid chat_id %d", in.ChatID)).WithCause(err)
	}

	globalMaxChars := DefaultGlobalMaxChars
	globalMaxSends := DefaultGlobalMaxSendsPerHour
	if p.GlobalLimits != nil {
		globalMaxChars = p.GlobalLimits.MaxMessageChars
		globalMaxSends = p.GlobalLimits.MaxSendsPerHour
	}
	globalRem := globalMaxSends - in.GlobalSendsLast1h
	if globalRem < 0 {
		globalRem = 0
	}

	res := &types.PolicyCheckResult{
		ChatID:                        in.ChatID,
		Handle:                        in.Handle,
		Title:                         in.Title,
		PolicyTier:                    lp.Tier,
		Allowed:                       false,
		MatchedRule:                   "default_deny",
		EffectiveGlobalSendsRemaining: globalRem,
		Confirm:                       types.ConfirmNone,
	}

	// Precedence 1: Denylist ALWAYS overrides Allowlist.
	for _, d := range p.Denylist {
		if d.ChatID == in.ChatID {
			res.MatchedRule = "denylist"
			res.Reason = "chat is explicitly blocked in denylist"
			return res, tgerr.PolicyDenied(fmt.Sprintf("chat %d is blocked by denylist", in.ChatID))
		}
	}

	// Precedence 2: Allowlist lookup.
	var matched *types.AllowEntry
	for i := range p.Allowlist {
		if p.Allowlist[i].ChatID == in.ChatID {
			matched = &p.Allowlist[i]
			break
		}
	}

	// Precedence 3: Default-Deny vs explicit Default-Allow (allow all except denylist).
	matchedRule := "allowlist"
	var effectiveMaxChars, chatCap int
	var repliesOnly bool
	confirmMode := types.ConfirmNone

	if matched == nil {
		if p.DefaultAction != "allow" {
			res.MatchedRule = "default_deny"
			res.Reason = "chat is not in allowlist (default_action=deny)"
			return res, tgerr.PolicyDenied(fmt.Sprintf("chat %d is not in write-policy allowlist", in.ChatID))
		}
		matchedRule = "default_allow"
		effectiveMaxChars = minInt(globalMaxChars, globalMaxChars, types.MaxTelegramUTF16Len)
		chatCap = minInt(MaxEntrySendsPerHour, globalMaxSends, MaxEntrySendsPerHour)
	} else {
		effectiveMaxChars = minInt(matched.MaxMessageChars, globalMaxChars, types.MaxTelegramUTF16Len)
		chatCap = matched.MaxSendsPerHour
		repliesOnly = matched.RepliesOnly
		if matched.Confirm != "" {
			confirmMode = matched.Confirm
		}
	}

	chatRem := chatCap - in.ChatSendsLast1h
	if chatRem < 0 {
		chatRem = 0
	}

	res.MatchedRule = matchedRule
	res.Allowed = true
	res.EffectiveMaxUTF16Chars = effectiveMaxChars
	res.EffectiveChatSendsRemaining1h = chatRem
	res.EffectiveGlobalSendsRemaining = globalRem
	res.RepliesOnly = repliesOnly
	res.Confirm = confirmMode

	if !in.CheckSendConstraints {
		return res, nil
	}

	if repliesOnly && (in.ReplyToMsgID == nil || *in.ReplyToMsgID <= 0) {
		res.Allowed = false
		res.Reason = "chat policy enforces replies_only (--reply-to <msg_id> required)"
		return res, tgerr.PolicyDenied(fmt.Sprintf("chat %d requires --reply-to (replies_only=true)", in.ChatID))
	}

	if in.UTF16Len > effectiveMaxChars {
		res.Allowed = false
		res.Reason = fmt.Sprintf("draft UTF-16 length %d exceeds effective cap %d", in.UTF16Len, effectiveMaxChars)
		return res, tgerr.PolicyDenied(fmt.Sprintf("draft UTF-16 length %d exceeds chat limit %d", in.UTF16Len, effectiveMaxChars))
	}

	if !in.SkipRateLimits {
		if in.ChatSendsLast1h >= chatCap {
			res.Allowed = false
			res.Reason = fmt.Sprintf("per-chat hourly send cap reached (%d/%d)", in.ChatSendsLast1h, chatCap)
			return res, tgerr.PolicyDenied(fmt.Sprintf("per-chat hourly send limit reached for chat %d (%d/%d)", in.ChatID, in.ChatSendsLast1h, chatCap))
		}
		if in.GlobalSendsLast1h >= globalMaxSends {
			res.Allowed = false
			res.Reason = fmt.Sprintf("global hourly send cap reached (%d/%d)", in.GlobalSendsLast1h, globalMaxSends)
			return res, tgerr.PolicyDenied(fmt.Sprintf("global hourly send limit reached (%d/%d)", in.GlobalSendsLast1h, globalMaxSends))
		}
	}

	return res, nil
}

// NewDefaultPolicy constructs an empty, default-deny v1 policy.
func NewDefaultPolicy(now time.Time) *types.Policy {
	return NewPolicy(now, "deny")
}

// NewPolicy constructs an empty v1 policy with explicit default_action ("deny" or "allow").
func NewPolicy(now time.Time, defaultAction string) *types.Policy {
	if defaultAction != "allow" {
		defaultAction = "deny"
	}
	return &types.Policy{
		SchemaVersion: types.SchemaVersion,
		DefaultAction: defaultAction,
		GlobalLimits: &types.GlobalLimits{
			MaxMessageChars: DefaultGlobalMaxChars,
			MaxSendsPerHour: DefaultGlobalMaxSendsPerHour,
		},
		Denylist:     []types.DenyEntry{},
		Allowlist:    []types.AllowEntry{},
		UpdatedAtUTC: now.UTC().Format(time.RFC3339),
	}
}

// SetDefaultAction updates default_action ("deny" or "allow") without altering existing lists.
func SetDefaultAction(p *types.Policy, defaultAction string, now time.Time) error {
	if p == nil {
		return tgerr.PolicyDenied("policy is nil")
	}
	action := strings.ToLower(strings.TrimSpace(defaultAction))
	if action != "deny" && action != "allow" {
		return tgerr.Usage(fmt.Sprintf("invalid default_action %q: expected 'deny' or 'allow'", defaultAction))
	}
	p.DefaultAction = action
	p.UpdatedAtUTC = now.UTC().Format(time.RFC3339)
	return ValidatePolicy(p)
}

// AllowChat adds or updates an allowlist rule. Refuses chats currently in denylist until explicitly removed.
func AllowChat(p *types.Policy, entry types.AllowEntry, now time.Time) error {
	if p == nil {
		return tgerr.PolicyDenied("policy is nil")
	}
	if _, _, err := types.DecodePeerID(entry.ChatID); err != nil {
		return tgerr.PolicyDenied(fmt.Sprintf("invalid chat_id %d", entry.ChatID)).WithCause(err)
	}
	for _, d := range p.Denylist {
		if d.ChatID == entry.ChatID {
			return tgerr.PolicyDenied(fmt.Sprintf(
				"chat %d is currently in denylist; run 'tg policy remove %d --from-deny' first",
				entry.ChatID, entry.ChatID,
			))
		}
	}
	if entry.MaxMessageChars == 0 {
		entry.MaxMessageChars = DefaultGlobalMaxChars
	}
	if entry.MaxSendsPerHour == 0 {
		entry.MaxSendsPerHour = 20
	}
	if entry.Confirm == "" {
		entry.Confirm = types.ConfirmNone
	}
	if entry.MaxMessageChars < 1 || entry.MaxMessageChars > types.MaxTelegramUTF16Len {
		return tgerr.Usage(fmt.Sprintf("--max-len must be in [1, %d]", types.MaxTelegramUTF16Len))
	}
	if entry.MaxSendsPerHour < 1 || entry.MaxSendsPerHour > MaxEntrySendsPerHour {
		return tgerr.Usage(fmt.Sprintf("--max-per-hour must be in [1, %d]", MaxEntrySendsPerHour))
	}
	if entry.Confirm != types.ConfirmNone && entry.Confirm != types.ConfirmHuman {
		return tgerr.Usage(fmt.Sprintf("--confirm must be 'none' or 'human', got %q", entry.Confirm))
	}
	if utf8.RuneCountInString(entry.Note) > MaxNoteRunes {
		return tgerr.Usage(fmt.Sprintf("--note exceeds %d characters", MaxNoteRunes))
	}

	replaced := false
	for i := range p.Allowlist {
		if p.Allowlist[i].ChatID == entry.ChatID {
			p.Allowlist[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		p.Allowlist = append(p.Allowlist, entry)
	}
	p.UpdatedAtUTC = now.UTC().Format(time.RFC3339)
	return ValidatePolicy(p)
}

// DenyChat adds or updates a denylist entry for chatID.
func DenyChat(p *types.Policy, entry types.DenyEntry, now time.Time) error {
	if p == nil {
		return tgerr.PolicyDenied("policy is nil")
	}
	if _, _, err := types.DecodePeerID(entry.ChatID); err != nil {
		return tgerr.PolicyDenied(fmt.Sprintf("invalid chat_id %d", entry.ChatID)).WithCause(err)
	}
	if utf8.RuneCountInString(entry.Note) > MaxNoteRunes {
		return tgerr.Usage(fmt.Sprintf("--note exceeds %d characters", MaxNoteRunes))
	}

	replaced := false
	for i := range p.Denylist {
		if p.Denylist[i].ChatID == entry.ChatID {
			p.Denylist[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		p.Denylist = append(p.Denylist, entry)
	}
	p.UpdatedAtUTC = now.UTC().Format(time.RFC3339)
	return ValidatePolicy(p)
}

// RemoveFromAllowlist removes chatID from p.Allowlist and reports whether an entry existed.
func RemoveFromAllowlist(p *types.Policy, chatID int64, now time.Time) (bool, error) {
	if p == nil {
		return false, tgerr.PolicyDenied("policy is nil")
	}
	out := make([]types.AllowEntry, 0, len(p.Allowlist))
	removed := false
	for _, e := range p.Allowlist {
		if e.ChatID == chatID {
			removed = true
			continue
		}
		out = append(out, e)
	}
	p.Allowlist = out
	if removed {
		p.UpdatedAtUTC = now.UTC().Format(time.RFC3339)
	}
	return removed, nil
}

// RemoveFromDenylist removes chatID from p.Denylist and reports whether an entry existed.
func RemoveFromDenylist(p *types.Policy, chatID int64, now time.Time) (bool, error) {
	if p == nil {
		return false, tgerr.PolicyDenied("policy is nil")
	}
	out := make([]types.DenyEntry, 0, len(p.Denylist))
	removed := false
	for _, e := range p.Denylist {
		if e.ChatID == chatID {
			removed = true
			continue
		}
		out = append(out, e)
	}
	p.Denylist = out
	if removed {
		p.UpdatedAtUTC = now.UTC().Format(time.RFC3339)
	}
	return removed, nil
}

// ConfirmVerifyOptions configures single-use confirm="human" verification.
type ConfirmVerifyOptions struct {
	ConfirmsDir      string
	Hardened         bool
	VerifyHardenedFn func(dirPath, filePath string) error
	RemoveFn         func(path string) error // Optional test override; defaults to os.Remove
}

// ConfirmTokenPath returns <confirmsDir>/<draft_id>.json after strictly validating draftID format.
func ConfirmTokenPath(confirmsDir, draftID string) (string, error) {
	if !types.ValidateDraftID(draftID) {
		return "", tgerr.WriteGate(fmt.Sprintf("invalid draft_id %q for confirm token", draftID))
	}
	return filepath.Join(confirmsDir, draftID+".json"), nil
}

// WriteConfirmToken atomically writes a single-use human confirmation file inside confirmsDir.
func WriteConfirmToken(confirmsDir string, tok types.ConfirmToken) (string, error) {
	path, err := ConfirmTokenPath(confirmsDir, tok.DraftID)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(confirmsDir, 0700); err != nil {
		return "", tgerr.Internal("failed to create confirms directory", err)
	}
	if tok.SchemaVersion == 0 {
		tok.SchemaVersion = types.SchemaVersion
	}
	raw, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return "", tgerr.Internal("failed to marshal ConfirmToken", err)
	}
	tmp, err := os.CreateTemp(confirmsDir, ".confirm-*.tmp")
	if err != nil {
		return "", tgerr.Internal("failed to create temp confirm token file", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return "", tgerr.Internal("failed to write confirm token", err)
	}
	if err := tmp.Close(); err != nil {
		return "", tgerr.Internal("failed to close confirm token", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return "", tgerr.Internal("failed to commit confirm token", err)
	}
	cleanup = false
	return path, nil
}

// VerifyAndConsumeConfirmToken validates and atomically deletes the single-use confirmation token
// bound to {draft_id, chat_id, draft_sha256, expires_at_utc}.
// In hardened mode, verifies Owner + D:P DACL on both confirms\ directory and token file first.
func VerifyAndConsumeConfirmToken(opts ConfirmVerifyOptions, draft *types.DraftRecord, now time.Time) (*types.ConfirmToken, error) {
	if draft == nil {
		return nil, tgerr.WriteGate("draft is nil")
	}
	confirmsDir := opts.ConfirmsDir
	if confirmsDir == "" {
		confirmsDir = filepath.Join(winsec.DefaultHardenedPolicyDir(), ConfirmsDirName)
	}
	tokenPath, err := ConfirmTokenPath(confirmsDir, draft.DraftID)
	if err != nil {
		return nil, err
	}

	if _, statErr := os.Stat(tokenPath); os.IsNotExist(statErr) {
		return nil, tgerr.WriteGate(fmt.Sprintf(
			"human confirmation missing for draft %s (chat policy confirm=human; run 'tg confirm %s')",
			draft.DraftID, draft.DraftID,
		))
	}

	if opts.Hardened {
		verifyFn := opts.VerifyHardenedFn
		if verifyFn == nil {
			verifyFn = winsec.VerifyHardenedPolicyPaths
		}
		if err := verifyFn(confirmsDir, tokenPath); err != nil {
			if tgerr.ExitCodeOf(err) == tgerr.ExitPolicyDenied {
				return nil, err
			}
			return nil, tgerr.PolicyDenied("hardened confirms directory/token ACL check failed").WithCause(err)
		}
	}

	raw, err := os.ReadFile(tokenPath)
	if err != nil {
		return nil, tgerr.WriteGate("failed to read human confirmation token").WithCause(err)
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(raw, utf8BOM)))
	dec.DisallowUnknownFields()

	var tok types.ConfirmToken
	if err := dec.Decode(&tok); err != nil {
		return nil, tgerr.WriteGate("invalid confirm token JSON: " + err.Error()).WithCause(err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, tgerr.WriteGate("confirm token JSON contains trailing data")
	}

	if tok.SchemaVersion != types.SchemaVersion {
		return nil, tgerr.WriteGate("invalid confirm token schema_version")
	}
	if tok.DraftID != draft.DraftID {
		return nil, tgerr.WriteGate("confirm token draft_id mismatch")
	}
	if tok.ChatID != draft.ChatID {
		return nil, tgerr.WriteGate("confirm token chat_id mismatch")
	}
	if tok.DraftSHA256 != draft.DraftSHA256 {
		return nil, tgerr.WriteGate("confirm token draft_sha256 mismatch")
	}
	exp, err := time.Parse(time.RFC3339, tok.ExpiresAtUTC)
	if err != nil {
		return nil, tgerr.WriteGate("confirm token has invalid expires_at_utc").WithCause(err)
	}
	if !now.Before(exp) {
		_ = os.Remove(tokenPath)
		return nil, tgerr.WriteGate("human confirmation token has expired")
	}

	// Single-use consumption:
	//   - In dev_unprotected mode: deleting the token is required so it cannot be replayed.
	//   - In hardened mode: %ProgramData%\tg-agent-cli\confirms\ is Admin-owned D:P with BU=RX only
	//     (no DELETE / FILE_DELETE_CHILD), so non-elevated `tg send` receives os.ErrPermission /
	//     ERROR_ACCESS_DENIED on os.Remove. Single-use is already enforced atomically by the
	//     STAGED -> IN_FLIGHT FSM transition on draft_id in state.bolt; attempt best-effort delete
	//     and ignore permission errors in hardened mode (Opus audit #3).
	removeFn := opts.RemoveFn
	if removeFn == nil {
		removeFn = os.Remove
	}
	if err := removeFn(tokenPath); err != nil {
		if !(opts.Hardened && (stderrors.Is(err, os.ErrPermission) || os.IsPermission(err))) {
			return nil, tgerr.WriteGate("failed to consume (delete) single-use confirmation token").WithCause(err)
		}
	}
	return &tok, nil
}

// CheckDraftDLP blocks outbound drafts that accidentally contain known local secrets
// such as api_hash or hex-encoded auth_key material (INV-SECRET-01 -> ExitWriteGate).
func CheckDraftDLP(text string, forbiddenSecrets []string) error {
	lowerText := strings.ToLower(text)
	for _, sec := range forbiddenSecrets {
		s := strings.TrimSpace(sec)
		if len(s) < 12 {
			continue
		}
		if strings.Contains(lowerText, strings.ToLower(s)) {
			return tgerr.WriteGate("draft blocked by outbound DLP filter: text contains local secret material (api_hash/auth_key)")
		}
	}
	return nil
}

func minInt(a, b, c int) int {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}
