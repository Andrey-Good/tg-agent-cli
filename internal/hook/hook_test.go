package hook

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestHookAutoDetectionAndResponsesAcrossAgyClaudeCodex(t *testing.T) {
	// 1. Antigravity payload reading session.dpapi -> deny in AGY decision/reason format.
	agyDenyIn := `{"stepType":"CORTEX_STEP_TYPE_VIEW_FILE","toolName":"read_file","toolInput":{"Path":"C:\\Users\\alice\\AppData\\Local\\tg-agent-cli\\secrets\\session.dpapi"}}`
	dec := EvaluatePreToolUse([]byte(agyDenyIn), FormatAuto)
	if dec.Allow || dec.Format != FormatAgy {
		t.Fatalf("expected AGY deny, got %+v", dec)
	}
	raw, err := FormatResponse(dec)
	if err != nil {
		t.Fatal(err)
	}
	var agyOut map[string]any
	if err := json.Unmarshal(raw, &agyOut); err != nil {
		t.Fatal(err)
	}
	if agyOut["decision"] != "deny" || !strings.Contains(agyOut["reason"].(string), "session.dpapi") {
		t.Fatalf("unexpected AGY response: %s", string(raw))
	}

	// 2. Claude Code payload running `tg policy allow me` -> deny with hookSpecificOutput.permissionDecisionReason.
	claudeDenyIn := `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"tg policy allow me --max-len 1000"}}`
	dec = EvaluatePreToolUse([]byte(claudeDenyIn), FormatAuto)
	if dec.Allow || dec.Format != FormatClaude {
		t.Fatalf("expected Claude deny, got %+v", dec)
	}
	raw, err = FormatResponse(dec)
	if err != nil {
		t.Fatal(err)
	}
	var claudeOut struct {
		HookSpecificOutput struct {
			HookEventName            string `json:"hookEventName"`
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(raw, &claudeOut); err != nil {
		t.Fatal(err)
	}
	if claudeOut.HookSpecificOutput.HookEventName != "PreToolUse" ||
		claudeOut.HookSpecificOutput.PermissionDecision != "deny" ||
		claudeOut.HookSpecificOutput.PermissionDecisionReason == "" {
		t.Fatalf("unexpected Claude hook response: %s", string(raw))
	}

	// 3. Codex payload editing write-policy.json -> deny with permissionDecisionReason.
	codexDenyIn := `{"hook_event_name":"PreToolUse","turn_id":"turn_1","tool_name":"Write","tool_input":{"file_path":"C:\\ProgramData\\tg-agent-cli\\write-policy.json"}}`
	dec = EvaluatePreToolUse([]byte(codexDenyIn), FormatAuto)
	if dec.Allow || dec.Format != FormatCodex {
		t.Fatalf("expected Codex deny, got %+v", dec)
	}
	raw, _ = FormatResponse(dec)
	if !strings.Contains(string(raw), `"permissionDecision":"deny"`) {
		t.Fatalf("unexpected Codex hook response: %s", string(raw))
	}

	// 4. Active TG_AGENT_STATE_DIR secrets/ MUST also be blocked by hook.
	customState := t.TempDir()
	t.Setenv("TG_AGENT_STATE_DIR", customState)
	secFile := filepath.Join(customState, "secrets", "custom.key")
	customPayload, _ := json.Marshal(map[string]any{
		"toolName":  "read_file",
		"toolInput": map[string]any{"Path": secFile},
	})
	dec = EvaluatePreToolUse(customPayload, FormatAuto)
	if dec.Allow {
		t.Fatalf("expected DENY for active TG_AGENT_STATE_DIR secrets path %s", secFile)
	}
}

func TestHookNeutralEmptyObjectOnNonSensitiveCallsNeverAutoApproves(t *testing.T) {
	// CRITICAL regression test for Opus audit #1 + live AGY hooks.md contract:
	// - Claude Code & Codex MUST emit `{}` (neutral pass-through; NEVER "allow").
	// - Antigravity requires `decision` on PreToolUse (`{}` denies with empty reason!), so AGY
	//   emits `{"decision":"ask"}` (respects Always-Allow cache; NEVER auto-approves with "allow").
	allowedInputs := []string{
		`{"hookEventName":"PreToolUse","toolCall":{"id":"t1","name":"read_file","args":{"Path":"C:\\Users\\alice\\AppData\\Local\\Temp\\tg-agent-media\\123_photo.jpg"}}}`,
		`{"toolName":"read_file","toolInput":{"Path":"C:\\Users\\alice\\AppData\\Local\\tg-agent-cli\\chat-rules.md"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"rm -rf /tmp/something"}}`,
		`{"hook_event_name":"PreToolUse","turn_id":"t1","tool_name":"Bash","tool_input":{"command":"tg auth status --json"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg policy check me --json"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg policy status"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg msgs -1001849201123 --limit 20"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg write enable --chat me --reason \"save\" --ttl 600s"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg draft create --chat me --text-file draft.txt --reason \"save\""}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg draft show drf_0123456789abcdef --json"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg send --draft drf_0123456789abcdef --verdict-file verdict.json --json"}}`,
		`{}`,
		``,
	}
	for _, fmtOpt := range []Format{FormatAuto, FormatAgy, FormatClaude, FormatCodex} {
		for _, in := range allowedInputs {
			dec := EvaluatePreToolUse([]byte(in), fmtOpt)
			if !dec.Allow {
				t.Errorf("format=%s: expected neutral pass-through for %s, got DENY (%s)", fmtOpt, in, dec.Reason)
				continue
			}
			raw, err := FormatResponse(dec)
			if err != nil {
				t.Fatalf("FormatResponse failed: %v", err)
			}
			want := "{}"
			if dec.Format == FormatAgy {
				want = `{"decision":"ask"}`
			}
			if string(raw) != want {
				t.Fatalf("format=%s resolved=%s: got %s, want %s (never emit allow!)", fmtOpt, dec.Format, string(raw), want)
			}
		}
	}

	deniedCommands := []string{
		`{"tool_name":"Bash","tool_input":{"command":"tg auth login --qr"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"\"C:\\Program Files\\tg-agent-cli\\tg.exe\" auth logout"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg policy init --hardened"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg policy deny -100123"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg policy remove me --from-deny"}}`,
		`{"tool_name":"Bash","tool_input":{"command":"tg confirm drf_0123456789abcdef"}}`,
		`{"toolName":"write_file","toolInput":{"Path":"C:\\ProgramData\\tg-agent-cli\\confirms\\drf_0123456789abcdef.json"}}`,
	}
	for _, in := range deniedCommands {
		dec := EvaluatePreToolUse([]byte(in), FormatAuto)
		if dec.Allow {
			t.Errorf("expected DENY for %s, got ALLOW", in)
		}
	}
}
