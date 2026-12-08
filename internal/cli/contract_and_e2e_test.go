package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"tg-agent-cli/internal/backend"
	tgerr "tg-agent-cli/internal/errors"
	"tg-agent-cli/internal/policy"
	"tg-agent-cli/internal/tgclient"
	"tg-agent-cli/internal/types"
)

func TestCLIExitCodesAndJSONErrorEnvelopes(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("TG_AGENT_STATE_DIR", stateDir)

	// 1. Bare `tg send` MUST return exit code 6 (E_WRITE_GATE), NOT exit 2!
	var out, errBuf bytes.Buffer
	code := Execute([]string{"send", "--json"}, Options{Stdout: &out, Stderr: &errBuf})
	if code != tgerr.ExitWriteGate {
		t.Fatalf("bare `tg send --json` exit = %d, want %d (stdout=%s stderr=%s)", code, tgerr.ExitWriteGate, out.String(), errBuf.String())
	}
	var env types.ErrorEnvelope
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON error envelope on stdout: %v (%s)", err, out.String())
	}
	if env.OK || env.Error == nil || env.Error.ExitCode != tgerr.ExitWriteGate || env.Error.Code != tgerr.CodeWriteGate {
		t.Fatalf("unexpected ErrorEnvelope: %+v", env)
	}

	// 2. Unknown flag with --json MUST return exit code 2 (E_USAGE) and valid JSON error on stdout!
	out.Reset()
	errBuf.Reset()
	code = Execute([]string{"msgs", "me", "--invented-flag", "--json"}, Options{Stdout: &out, Stderr: &errBuf})
	if code != tgerr.ExitUsage {
		t.Fatalf("unknown flag exit = %d, want %d", code, tgerr.ExitUsage)
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Error.ExitCode != tgerr.ExitUsage {
		t.Fatalf("expected JSON exit 2 envelope, got %s (%v)", out.String(), err)
	}

	// 3. Inverted window --from > --to MUST return exit code 2 (E_USAGE)!
	out.Reset()
	errBuf.Reset()
	code = Execute([]string{"msgs", "492817263", "--from", "2026-12-08 15:00", "--to", "2026-12-08 14:00", "--json"}, Options{Stdout: &out, Stderr: &errBuf})
	if code != tgerr.ExitUsage {
		t.Fatalf("inverted window exit = %d, want %d", code, tgerr.ExitUsage)
	}

	// 4. `tg hook pre-tool-use` works for AGY, Claude, and Codex payloads, and emits `{}` on allow (never auto-approve!).
	out.Reset()
	in := strings.NewReader(`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"tg policy allow me"}}`)
	code = Execute([]string{"hook", "pre-tool-use"}, Options{Stdin: in, Stdout: &out, Stderr: &errBuf})
	if code != 0 || !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("hook pre-tool-use deny failed: code=%d out=%s", code, out.String())
	}
	out.Reset()
	inAllow := strings.NewReader(`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"tg auth status --json"}}`)
	code = Execute([]string{"hook", "pre-tool-use"}, Options{Stdin: inAllow, Stdout: &out, Stderr: &errBuf})
	if code != 0 || strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("hook pre-tool-use pass-through MUST emit exact '{}', got code=%d out=%q", code, out.String())
	}
}

// TestCLIContractMatchesSkillsAndInstallScript verifies EVERY `tg` command and `--flag`
// referenced across skills/*/SKILL.md, references/reviewer-prompt.md, and scripts/install.ps1
// exists identically in our Cobra CLI definitions (0 invented commands, 0 invented flags).
func TestCLIContractMatchesSkillsAndInstallScript(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	rootCmd, _ := NewRootCmd(Options{})

	files := []string{
		filepath.Join(repoRoot, "skills", "tg-cli", "SKILL.md"),
		filepath.Join(repoRoot, "skills", "tg-write", "SKILL.md"),
		filepath.Join(repoRoot, "skills", "tg-write", "references", "reviewer-prompt.md"),
		filepath.Join(repoRoot, "skills", "tg-chat-rules", "SKILL.md"),
		filepath.Join(repoRoot, "scripts", "install.ps1"),
	}

	// Matches backticked CLI commands (`tg ...` or `& "$env:ProgramFiles\...\tg.exe" ...`) and PS lines `& "$resolvedBin" ...`.
	backtickRe := regexp.MustCompile("`([^`\r\n]+)`")
	psLineRe := regexp.MustCompile(`(?m)& "[^"]*tg\.exe" ([^\r\n#]+)|& "\$resolvedBin" ([^\r\n#]+)`)

	checkedCommands := 0
	checkedFlags := 0

	validateInvocation := func(srcFile, rawCmd string) {
		tokens := tokenizeCommand(rawCmd)
		if len(tokens) < 2 {
			return
		}
		// Find starting index of `tg` / `tg.exe` / `$resolvedBin`
		start := -1
		for i, tok := range tokens {
			clean := strings.Trim(tok, `"'`)
			lower := strings.ToLower(clean)
			if lower == "tg" || strings.HasSuffix(lower, `\tg.exe`) || strings.HasSuffix(lower, "/tg.exe") || clean == "$resolvedBin" {
				start = i + 1
				break
			}
		}
		if start < 0 || start >= len(tokens) {
			return
		}
		args := tokens[start:]
		// Expand pipe shorthand such as `tg policy init|allow|deny|remove`.
		expanded := expandPipeAlternatives(args)
		for _, seq := range expanded {
			cmd, flags := resolveCommandAndFlags(rootCmd, seq)
			if cmd == nil {
				t.Errorf("%s: command not found in Cobra tree: %q (tokens=%v)", filepath.Base(srcFile), rawCmd, seq)
				continue
			}
			checkedCommands++
			for _, fl := range flags {
				if cmd.Flags().Lookup(fl) == nil && cmd.InheritedFlags().Lookup(fl) == nil && rootCmd.PersistentFlags().Lookup(fl) == nil {
					t.Errorf("%s: unknown flag --%s on command %q (raw=%q)", filepath.Base(srcFile), fl, cmd.CommandPath(), rawCmd)
				} else {
					checkedFlags++
				}
			}
		}
	}

	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("failed to read %s: %v", f, err)
		}
		content := string(raw)
		for _, m := range backtickRe.FindAllStringSubmatch(content, -1) {
			snippet := strings.TrimSpace(m[1])
			if strings.HasPrefix(snippet, "tg ") || strings.Contains(snippet, `tg.exe" `) {
				validateInvocation(f, snippet)
			}
		}
		if strings.HasSuffix(f, ".ps1") {
			for _, m := range psLineRe.FindAllStringSubmatch(content, -1) {
				tail := strings.TrimSpace(m[1])
				if tail == "" {
					tail = strings.TrimSpace(m[2])
				}
				if tail != "" {
					validateInvocation(f, "tg "+tail)
				}
			}
		}
	}

	if checkedCommands < 30 || checkedFlags < 30 {
		t.Fatalf("contract test checked too few invocations (cmds=%d flags=%d); check parser", checkedCommands, checkedFlags)
	}
	t.Logf("CLI-vs-Skills contract verified: %d command invocations and %d flags matched 100%%", checkedCommands, checkedFlags)
}

func tokenizeCommand(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			continue
		}
		if c == ' ' || c == '\t' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func expandPipeAlternatives(args []string) [][]string {
	if len(args) >= 2 && strings.Contains(args[1], "|") && !strings.HasPrefix(args[1], "<") && !strings.HasPrefix(args[1], "-") {
		alts := strings.Split(args[1], "|")
		var out [][]string
		for _, a := range alts {
			seq := append([]string{args[0], a}, args[2:]...)
			out = append(out, seq)
		}
		return out
	}
	return [][]string{args}
}

func resolveCommandAndFlags(root *cobra.Command, tokens []string) (*cobra.Command, []string) {
	cur := root
	var flags []string
	for i := 0; i < len(tokens); i++ {
		tok := strings.TrimRight(tokens[i], ".,;)")
		if tok == "" || tok == "..." {
			continue
		}
		if strings.HasPrefix(tok, "--") {
			name := strings.TrimPrefix(tok, "--")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
			}
			// Ignore placeholder patterns like --flag or --<x>.
			if name != "" && !strings.ContainsAny(name, "<>|") {
				flags = append(flags, name)
			}
			continue
		}
		if strings.HasPrefix(tok, "<") || strings.HasPrefix(tok, "[") || strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "@") {
			continue
		}
		// Walk down matching Cobra subcommands while available.
		foundChild := false
		for _, sub := range cur.Commands() {
			if sub.Name() == tok {
				cur = sub
				foundChild = true
				break
			}
		}
		if !foundChild && cur == root {
			return nil, nil
		}
	}
	if cur == root {
		return nil, nil
	}
	return cur, flags
}

// TestTwentyParallelTGProcesses runs 20 real concurrent `tg.exe` OS processes sharing one state dir
// to verify INV-LOCK-01 (LockFileEx serialization + ReadOnly: true concurrent reads, 20/20 exit 0).
func TestTwentyParallelTGProcesses(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(repoRoot, "dist", "tg.exe")
	if _, err := os.Stat(binPath); err != nil {
		t.Skipf("dist/tg.exe not built yet (%v); run go build -trimpath -o dist/tg.exe ./cmd/tg first", err)
	}

	stateDir := t.TempDir()
	// Seed a valid dev write-policy.json allowing chat 492817263.
	pol := policy.NewDefaultPolicy(time.Now())
	_ = policy.AllowChat(pol, types.AllowEntry{
		ChatID:          492817263,
		MaxMessageChars: 4000,
		MaxSendsPerHour: 60,
	}, time.Now())
	rawPol, _ := json.MarshalIndent(pol, "", "  ")
	if err := os.WriteFile(filepath.Join(stateDir, policy.PolicyFilename), rawPol, 0600); err != nil {
		t.Fatal(err)
	}

	// Write a UTF-8 Cyrillic draft file.
	draftFile := filepath.Join(t.TempDir(), "cyrillic.txt")
	if err := os.WriteFile(draftFile, []byte("Тест параллельной работы 20 процессов 🚀"), 0600); err != nil {
		t.Fatal(err)
	}

	runTG := func(args ...string) (string, error) {
		cmd := exec.Command(binPath, args...)
		cmd.Env = append(os.Environ(), "TG_AGENT_STATE_DIR="+stateDir)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Enable write mode and stage one initial draft so parallel `draft show` readers can read it concurrently.
	if out, err := runTG("write", "enable", "--chat", "492817263", "--reason", "concurrency seed", "--ttl", "600s", "--json"); err != nil {
		t.Fatalf("seed write enable failed: %v\n%s", err, out)
	}
	createOut, err := runTG("draft", "create", "--chat", "492817263", "--text-file", draftFile, "--reason", "seed draft", "--json")
	if err != nil {
		t.Fatalf("seed draft create failed: %v\n%s", err, createOut)
	}
	var createEnv struct {
		OK   bool            `json:"ok"`
		Data types.DraftView `json:"data"`
	}
	if err := json.Unmarshal([]byte(createOut), &createEnv); err != nil || !createEnv.OK {
		t.Fatalf("failed to parse seed draft create JSON: %v\n%s", err, createOut)
	}
	draftID := createEnv.Data.DraftID

	// Spawn 20 simultaneous tg.exe OS processes (mix of writes & ReadOnly reads)!
	const total = 20
	var wg sync.WaitGroup
	errs := make(chan string, total)
	startGate := make(chan struct{})

	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startGate
			var args []string
			switch idx % 5 {
			case 0:
				args = []string{"draft", "show", draftID, "--json"}
			case 1:
				args = []string{"write", "status", "--json"}
			case 2:
				args = []string{"policy", "check", "492817263", "--json"}
			case 3:
				args = []string{"draft", "create", "--chat", "492817263", "--text-file", draftFile, "--reason", "parallel worker", "--json"}
			case 4:
				args = []string{"audit", "tail", "--limit", "5", "--json"}
			}
			out, runErr := runTG(args...)
			if runErr != nil {
				errs <- "worker " + strings.Join(args, " ") + " failed: " + runErr.Error() + " out=" + out
			}
		}(i)
	}

	close(startGate)
	wg.Wait()
	close(errs)

	for e := range errs {
		t.Errorf("INV-LOCK-01 parallel failure: %s", e)
	}
}

type partialMsgsStubBackend struct {
	backend.ServicePipeBackend
}

func (p *partialMsgsStubBackend) Messages(_ context.Context, _ tgclient.FetchMessagesOptions) ([]types.Message, types.ResponseMeta, error) {
	cnt := 1
	msgs := []types.Message{
		{MsgID: 101, DateISO: "2026-12-08T14:30:00Z", DateUnix: 1796740200, SenderID: 492817263, Text: "already collected"},
	}
	meta := types.ResponseMeta{
		SchemaVersion:            1,
		UntrustedExternalContent: true,
		Scope:                    "msgs",
		ChatID:                   -1001849201123,
		Count:                    &cnt,
		Partial:                  true,
	}
	return msgs, meta, tgerr.RateLimited("scan cap reached", 1, true)
}

func TestCLIPartialMessagesPrintedBeforeExit7(t *testing.T) {
	factory := func(time.Duration) (backend.Backend, error) {
		return &partialMsgsStubBackend{}, nil
	}

	// Compact mode: prints collected messages with partial=true header AND returns exit 7!
	var out, errBuf bytes.Buffer
	code := Execute([]string{"msgs", "-1001849201123", "--topic", "1"}, Options{
		BackendFactory: factory,
		Stdout:         &out,
		Stderr:         &errBuf,
	})
	if code != tgerr.ExitRateLimited {
		t.Fatalf("expected exit 7, got %d", code)
	}
	if !strings.Contains(out.String(), "partial=true") || !strings.Contains(out.String(), "already collected") {
		t.Fatalf("expected partial messages printed before exit 7, got stdout=%q", out.String())
	}

	// --json mode: emits single valid JSON envelope containing error.partial=true AND details.messages!
	out.Reset()
	errBuf.Reset()
	code = Execute([]string{"msgs", "-1001849201123", "--topic", "1", "--json"}, Options{
		BackendFactory: factory,
		Stdout:         &out,
		Stderr:         &errBuf,
	})
	if code != tgerr.ExitRateLimited {
		t.Fatalf("expected exit 7 on --json, got %d", code)
	}
	var env types.ErrorEnvelope
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("expected single valid JSON envelope on --json partial exit 7, got err=%v out=%s", err, out.String())
	}
	if !env.Error.Partial || env.Error.Details == nil || env.Error.Details["messages"] == nil {
		t.Fatalf("expected partial messages in JSON error details, got %+v", env.Error)
	}
}
