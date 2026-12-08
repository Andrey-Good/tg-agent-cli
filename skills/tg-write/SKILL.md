---
name: tg-write
description: Stage, review, and send a Telegram message safely via `tg`'s file-based draft workflow (`write enable` -> UTF-8 `draft create` -> independent strongest-model subagent review -> `send`). Load ONLY when the user explicitly asks to send a Telegram message.
---

# Telegram File-Staged Write Skill (`tg-write`)

Sending from a personal Telegram account is irreversible. Always execute the full UTF-8 file-staged draft pipeline below — it prevents Windows PowerShell 5.1 quoting and Cyrillic encoding corruption, binds exact text via `SHA-256`, enforces per-chat policy limits, and auto-relocks write mode before network transmission.

## Policy & Non-Tampering Rules

- NEVER create, modify, or delete `write-policy.json` directly, and NEVER run `tg policy init`, `tg policy allow`, `tg policy deny`, `tg policy remove`, or `tg confirm`.
- If any command returns `exit code 5` (`E_POLICY_DENIED`), STOP immediately, report the exact output of `tg policy check <chat> --json`, and show the user the manual command they may run in their own console if they wish to allow the chat (e.g., `& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy allow <chat>` or `tg policy allow <chat>`).
- Never bypass or fabricate the independent reviewer step: in `v1` (`LocalBackend`), this pipeline and reviewer act as operational guardrails against mistakes, encoding loss, and indirect prompt injection.

## Mandatory 5-Step Write Pipeline

### Step 1: Check Human Rules (`tg-chat-rules`), Policy & Context
1. Read `skills/tg-chat-rules/SKILL.md` AND check for the user's personal override file at `%LOCALAPPDATA%\tg-agent-cli\chat-rules.md` (Windows) or `~/.config/tg-agent-cli/chat-rules.md` (macOS/Linux).
2. Run `tg policy check <chat> --json` to obtain the canonical numeric `chat_id`, confirm `"allowed": true`, and read `effective_max_utf16_chars`, `effective_chat_sends_remaining_1h`, `effective_global_sends_remaining_1h`, `replies_only`, and `confirm`.
3. Read recent context (`tg msgs <chat_id> --limit 5`) before drafting.

### Step 2: Explicitly Enable Scoped Write Mode (`TTL = 600s`)
Run:
`tg write enable --chat <chat_id> --reason "<concise justification>" --ttl 600s --json`

*(TTL accepts `60s..1800s`, default `600s`. Inspect active sessions anytime with `tg write status`.)*

### Step 3: Write UTF-8 Text File & Stage Draft in `tg`
1. Write the exact outgoing message text as clean UTF-8 to a scratch/temp file (e.g., `<scratch_or_temp>/tg-draft.txt`) using your native UTF-8 file-writing tool. NEVER pass Russian/Unicode text or quotes through PowerShell `echo`, unconfigured `Out-File`, or stdin pipes.
2. Stage the draft so `tg` strips BOM, normalizes line endings, validates UTF-16 length (`<= min(entry, global, 4096)`), runs secret DLP checks, computes `draft_sha256`, and allocates a persistent 64-bit `random_id`:
   `tg draft create --chat <chat_id> --text-file "<path>/tg-draft.txt" --reason "<concise justification>" --json`
   - Add `--reply-to <msg_id>` when replying (MANDATORY when policy sets `"replies_only": true`, else `exit code 5`).
   - Add `--topic <topic_msg_id>` when posting into a forum topic.
   - Link previews are disabled by default (`no_webpage: true`); add `--link-preview` ONLY when the user explicitly wants a link preview card.

### Step 4: Mandatory Independent Strongest-Model Subagent Review
Spawn a clean, isolated reviewer subagent following `skills/tg-write/references/reviewer-prompt.md` on the **strongest reasoning model available in your runtime** (never hardcode stale model version IDs):
- **Antigravity**: Spawn a fresh reviewer subagent on the strongest available flagship reasoning model/tier.
- **Claude Code**: Invoke the `Agent` tool with `model: "opus"`.
- **OpenAI Codex**: Spawn `tg-write-reviewer` (or a fresh read-only subagent inheriting the active flagship model with `high` reasoning effort).

Provide the reviewer with:
- The `draft_id` so it runs `tg draft show <draft_id> --json` directly (read-only) — or, if the subagent cannot execute commands, the verbatim unmodified JSON output of `tg draft show <draft_id> --json`.
- Access to the user's real original prompt/turn (never rely solely on a paraphrased `--reason`).

Handle the reviewer's output:
- Write the reviewer's exact JSON object to `<path>/tg-verdict.json` using your UTF-8 file-writing tool. (Never ask any LLM to compute SHA-256 — `draft_sha256` must be copied verbatim from `tg draft show <draft_id> --json`.)
- If `"verdict": "REJECT"`: run `tg draft discard <draft_id>` and `tg write disable --chat <chat_id>`, then report the rejection rationale to the user.
- If `confirm_required` (from `tg draft create` / `tg draft show`) or `confirm` (from `tg policy check`) is `"human"`: STOP before Step 5 and ask the user to run `& "$env:ProgramFiles\tg-agent-cli\tg.exe" confirm <draft_id>` (or `tg confirm <draft_id>`) manually in their interactive console (requires `--hardened` UAC console).

### Step 5: Atomic Send, Auto-Relock & Network Uncertainty Recovery
Optional preflight validation without sending:
`tg send --draft <draft_id> --verdict-file "<path>/tg-verdict.json" --dry-run --json`

Send message:
`tg send --draft <draft_id> --verdict-file "<path>/tg-verdict.json" --json`

- **Auto-Relock**: `tg send` closes `write_sessions[chat_id]` (`"write_mode_relocked": true`) and transitions the draft `STAGED -> IN_FLIGHT` BEFORE transmitting the MTProto RPC.
- **Network Drop / Timeout (`exit code 1`, draft in `IN_FLIGHT` or `FAILED_UNKNOWN`)**: NEVER create a new draft and NEVER re-run `tg write enable`! First check `tg msgs <chat_id> --limit 3`. If uncertain whether delivery occurred, retry within the draft TTL using:
  `tg send --draft <draft_id> --verdict-file "<path>/tg-verdict.json" --resume --json`
  `--resume` skips the already-closed write-session check, does not double-count rate limits, reuses the original `random_id`, and returns `"sent_msg_id": null, "deduplicated_resume": true` if Telegram already committed the original send.
- **Abort / Cleanup**: If cancelling before send, run `tg draft discard <draft_id>` and `tg write disable --chat <chat_id>` (or `tg write disable --all`).
