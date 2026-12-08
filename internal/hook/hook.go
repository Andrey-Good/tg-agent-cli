package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	tgerr "tg-agent-cli/internal/errors"
)

// Format identifies the host agent runtime hook output contract.
type Format string

const (
	FormatAuto   Format = "auto"
	FormatAgy    Format = "agy"
	FormatClaude Format = "claude"
	FormatCodex  Format = "codex"
)

// Decision represents the normalized allow/deny result of the advisory PreToolUse guardrail.
type Decision struct {
	Allow  bool
	Reason string
	Format Format
}

// ParseFormat validates the --format flag value.
func ParseFormat(raw string) (Format, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return FormatAuto, nil
	case "agy", "antigravity":
		return FormatAgy, nil
	case "claude", "claude-code":
		return FormatClaude, nil
	case "codex":
		return FormatCodex, nil
	default:
		return "", tgerr.Usage("invalid --format value: expected auto, agy, claude, or codex")
	}
}

// EvaluatePreToolUse parses a PreToolUse hook payload from stdin and returns an advisory UX guardrail decision.
// Rules (per docs/architecture/06-multi-agent-plugin-blueprint.md §3):
//   - DENY direct file/shell access to secrets/session.dpapi, secrets/session.bin, write-policy.json,
//     confirms/*.json, or active TG_AGENT_STATE_DIR secrets/policy files
//   - DENY agent invocation of human-only commands: tg auth login|logout, tg policy init|allow|deny|remove, tg confirm
//   - NEVER block isolated media cache (%LOCALAPPDATA%\Temp\tg-agent-media\ or ~/.cache/tg-agent-cli/media/) or chat-rules.md
//   - On non-sensitive calls, FormatResponse emits `{}` (neutral pass-through; NEVER auto-approves arbitrary tool calls!).
func EvaluatePreToolUse(stdinJSON []byte, requestedFormat Format) Decision {
	trimmed := strings.TrimSpace(string(stdinJSON))
	if trimmed == "" {
		f := requestedFormat
		if f == "" || f == FormatAuto {
			f = FormatAgy
		}
		return Decision{Allow: true, Format: f}
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		f := requestedFormat
		if f == "" || f == FormatAuto {
			f = FormatAgy
		}
		return Decision{Allow: true, Format: f}
	}

	resolvedFormat := requestedFormat
	if resolvedFormat == "" || resolvedFormat == FormatAuto {
		resolvedFormat = detectFormat(payload)
	}

	toolName := extractToolName(payload)
	paths := extractPaths(payload)
	commands := extractCommands(payload)

	for _, p := range paths {
		if reason := checkProtectedPath(p); reason != "" {
			return Decision{Allow: false, Reason: reason, Format: resolvedFormat}
		}
	}

	for _, cmd := range commands {
		if reason := checkShellCommand(cmd, toolName); reason != "" {
			return Decision{Allow: false, Reason: reason, Format: resolvedFormat}
		}
	}

	return Decision{Allow: true, Format: resolvedFormat}
}

// FormatResponse serializes the hook Decision in the runtime's exact expected JSON schema.
//   - Claude Code & Codex: emit `{}` on Allow (true neutral pass-through; never auto-approves).
//   - Antigravity (hooks.md §1): `decision` is REQUIRED on PreToolUse (`{}` is treated as a hard deny
//     with empty reason!). Emit `{"decision":"ask"}` on Allow so AGY respects the user's Always-Allow
//     cache / auto-execution policy without silently bypassing permission prompts.
func FormatResponse(dec Decision) ([]byte, error) {
	if dec.Allow {
		if dec.Format == FormatAgy {
			return []byte(`{"decision":"ask"}`), nil
		}
		return []byte("{}"), nil
	}
	switch dec.Format {
	case FormatClaude, FormatCodex:
		return json.Marshal(map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":            "PreToolUse",
				"permissionDecision":       "deny",
				"permissionDecisionReason": dec.Reason,
			},
		})
	default: // FormatAgy (Antigravity camelCase decision/reason)
		return json.Marshal(map[string]any{
			"decision": "deny",
			"reason":   dec.Reason,
		})
	}
}

func detectFormat(payload map[string]any) Format {
	if _, ok := payload["toolCall"]; ok {
		return FormatAgy
	}
	if _, ok := payload["hookEventName"]; ok {
		return FormatAgy
	}
	if _, ok := payload["toolName"]; ok {
		return FormatAgy
	}
	if _, ok := payload["toolInput"]; ok {
		return FormatAgy
	}
	if _, ok := payload["stepType"]; ok {
		return FormatAgy
	}
	if _, ok := payload["cortexStepType"]; ok {
		return FormatAgy
	}

	if v, ok := payload["hook_event_name"].(string); ok && v != "" {
		if _, hasCodex := payload["turn_id"]; hasCodex {
			return FormatCodex
		}
		return FormatClaude
	}
	if _, ok := payload["tool_name"]; ok {
		if _, hasCodex := payload["turn_id"]; hasCodex {
			return FormatCodex
		}
		return FormatClaude
	}
	return FormatAgy
}

func extractToolName(payload map[string]any) string {
	if tc, ok := payload["toolCall"].(map[string]any); ok {
		if name, ok := tc["name"].(string); ok && name != "" {
			return name
		}
	}
	for _, k := range []string{"tool_name", "toolName", "tool", "stepType", "cortexStepType"} {
		if s, ok := payload[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func extractPaths(payload map[string]any) []string {
	var out []string
	visitKeys(payload, map[string]bool{
		"path": true, "file_path": true, "filepath": true, "target_file": true,
		"targetfile": true, "absolute_path": true, "absolutepath": true,
	}, &out)
	return out
}

func extractCommands(payload map[string]any) []string {
	var out []string
	visitKeys(payload, map[string]bool{
		"command": true, "commandline": true, "command_line": true, "cmd": true, "script": true,
	}, &out)
	return out
}

func visitKeys(v any, want map[string]bool, out *[]string) {
	switch node := v.(type) {
	case map[string]any:
		for k, val := range node {
			if want[strings.ToLower(k)] {
				if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
					*out = append(*out, s)
				}
			}
			visitKeys(val, want, out)
		}
	case []any:
		for _, item := range node {
			visitKeys(item, want, out)
		}
	}
}

func activeStateSecretsPrefix() string {
	sd := strings.TrimSpace(os.Getenv("TG_AGENT_STATE_DIR"))
	if sd == "" {
		return ""
	}
	abs, err := filepath.Abs(sd)
	if err != nil {
		abs = sd
	}
	return strings.ToLower(strings.ReplaceAll(filepath.Join(abs, "secrets"), `\`, `/`))
}

func checkProtectedPath(rawPath string) string {
	norm := strings.ToLower(strings.ReplaceAll(rawPath, `\`, `/`))

	// Explicitly allow isolated media cache and chat-rules.md.
	if strings.Contains(norm, "/tg-agent-media/") || strings.HasSuffix(norm, "/tg-agent-media") ||
		strings.Contains(norm, "/tg-agent-cli/media/") || strings.HasSuffix(norm, "/chat-rules.md") {
		return ""
	}

	if activeSec := activeStateSecretsPrefix(); activeSec != "" &&
		(norm == activeSec || strings.HasPrefix(norm, activeSec+"/")) {
		return "Advisory guardrail: active TG_AGENT_STATE_DIR secrets/ directory is managed only by tg auth in a human console."
	}

	if strings.Contains(norm, "/tg-agent-cli/secrets/") ||
		strings.HasSuffix(norm, "/session.dpapi") ||
		strings.HasSuffix(norm, "/session.bin") ||
		strings.HasSuffix(norm, "/credentials.dpapi") {
		return "Advisory guardrail: session.dpapi and secrets/ are managed only by tg auth in a human console; never inspect or modify secrets directly."
	}

	if strings.HasSuffix(norm, "/write-policy.json") || strings.EqualFold(norm, "write-policy.json") {
		return "Advisory guardrail: write-policy.json is human-managed only; ask the user to update it via 'tg policy allow|deny|remove' in their console."
	}

	if (strings.Contains(norm, "/tg-agent-cli/confirms/") || strings.Contains(norm, "/confirms/drf_")) && strings.HasSuffix(norm, ".json") {
		return "Advisory guardrail: confirms/<draft_id>.json tokens are created only by the human user via 'tg confirm <draft_id>'."
	}

	return ""
}

var (
	// Matches `tg` or `tg.exe` (with optional quoted full path) invoking human-only subcommands.
	tgHumanAuthRe    = regexp.MustCompile(`(?i)(?:^|[;&|(\s"'\\/])tg(?:\.exe)?["']?\s+(?:--[a-z0-9-]+\s+\S+\s+)*auth\s+(?:login|logout)(?:\s|$|[;&|])`)
	tgHumanPolicyRe  = regexp.MustCompile(`(?i)(?:^|[;&|(\s"'\\/])tg(?:\.exe)?["']?\s+(?:--[a-z0-9-]+\s+\S+\s+)*policy\s+(?:init|mode|allow|deny|remove)(?:\s|$|[;&|])`)
	tgHumanConfirmRe = regexp.MustCompile(`(?i)(?:^|[;&|(\s"'\\/])tg(?:\.exe)?["']?\s+(?:--[a-z0-9-]+\s+\S+\s+)*confirm(?:\s|$|[;&|])`)
)

func checkShellCommand(cmd, _ string) string {
	norm := strings.ToLower(strings.ReplaceAll(cmd, `\`, `/`))

	if activeSec := activeStateSecretsPrefix(); activeSec != "" && strings.Contains(norm, activeSec) {
		return "Advisory guardrail: never access active TG_AGENT_STATE_DIR secrets/ from agent shell commands."
	}
	if strings.Contains(norm, "session.dpapi") || strings.Contains(norm, "tg-agent-cli/secrets") {
		return "Advisory guardrail: never access secrets/session.dpapi from agent shell commands."
	}
	if strings.Contains(norm, "write-policy.json") {
		return "Advisory guardrail: never read/edit write-policy.json directly from agent shell commands; use 'tg policy status' or 'tg policy check <chat>'."
	}
	if strings.Contains(norm, "tg-agent-cli/confirms/") || strings.Contains(norm, "/confirms/drf_") {
		return "Advisory guardrail: confirms/<draft_id>.json is managed exclusively by the human user via 'tg confirm'."
	}

	if tgHumanAuthRe.MatchString(cmd) {
		return "Advisory guardrail: run 'tg auth login/logout' manually in the user's interactive console (exit code 9 in headless agent runs)."
	}
	if tgHumanPolicyRe.MatchString(cmd) {
		return "Advisory guardrail: run 'tg policy init|allow|deny|remove' manually in the user's interactive console; agents may only run 'tg policy status' and 'tg policy check'."
	}
	if tgHumanConfirmRe.MatchString(cmd) {
		return "Advisory guardrail: 'tg confirm <draft_id>' requires manual human confirmation in an interactive console."
	}

	return ""
}
