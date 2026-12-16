<a id="en"></a>
<p align="right"><kbd><strong>EN</strong></kbd> &nbsp;·&nbsp; <a href="#ru"><kbd>RU</kbd></a></p>

# `tg-agent-cli`

Minimalist Telegram user-account CLI over MTProto 2.0 (`tg` / `tg.exe`) and cross-agent plugin for **Antigravity**, **Claude Code**, and **OpenAI Codex**.

## Key Properties (`v1`)

- **0 Bytes of Media on Read:** `folders`, `chats`, `topics`, `info`, and `msgs` never download media files and never call `readHistory` (unread badges stay untouched). Attachments are rendered as compact one-line descriptors; downloading happens only via explicit `tg media download`.
- **Read-Only by Default:** sending (`tg send`) is enforced in code behind a sequential gate: `write-policy.json` check, explicit time-bounded `tg write enable`, UTF-8 file-staged draft `tg draft create --text-file`, independent review by the strongest model (`--verdict-file`), and (when configured per chat) manual human confirmation `tg confirm`.
- **Windows PowerShell 5.1 Safe:** message bodies and review verdicts are passed via UTF-8 files (`--text-file`, `--verdict-file`), preventing Cyrillic, quote, and newline corruption.
- **Single Static Binary, No Daemon:** static Go binary (`CGO_ENABLED=0`) using short `LockFileEx` locks (`state.lock`) and local `bbolt` storage (`state.bolt`).

---

## 1. Build & Install (Windows PowerShell 5.1+)

Requirements: Windows 10/11 and Go `1.24+` (or Go `1.23.x` with `GOTOOLCHAIN=auto`).

### Manual Binary Build

```powershell
$env:CGO_ENABLED = "0"
$env:GOTOOLCHAIN = "auto"
go build -trimpath -ldflags "-s -w" -o dist\tg.exe .\cmd\tg
```

### Install via `scripts/install.ps1`

Per-user local install (`%LOCALAPPDATA%\tg-agent-cli\bin\tg.exe`) across all three agent runtimes:

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\install.ps1 -Target all -EnableHooks
```

Recommended hardened install into `C:\Program Files\tg-agent-cli\tg.exe` (requires elevated PowerShell):

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\install.ps1 -Target all -Hardened -EnableHooks
```

Installer parameters:

- `-Target <all|antigravity|claude|codex>` — target runtime (default `all`).
- `-BinPath <path>` — explicit install path for `tg.exe` (defaults to `%LOCALAPPDATA%\tg-agent-cli\bin\tg.exe`, or `%ProgramFiles%\tg-agent-cli\tg.exe` with `-Hardened`).
- `-Hardened` — install into `Program Files` and update machine `PATH`.
- `-EnableHooks` — generate advisory `PreToolUse` UX hooks wired to the exact absolute path of `tg.exe`.
- `-ClaudeHookShell <cmd|powershell>` — shell syntax for Claude Code `hooks\hooks.json` (default `cmd`).
- `-SkipBuild` / `-SkipPath` — skip building `dist\tg.exe` or modifying `PATH`.

The installer is idempotent and never overwrites your personal `%LOCALAPPDATA%\tg-agent-cli\chat-rules.md`.

### Installed Plugin Paths

- **Antigravity:** `~/.gemini/config/plugins/tg-agent-cli/` (`.antigravity-plugin/plugin.json`, `skills/`, `assets/logo.svg`, and root `hooks.json` when `-EnableHooks` is set).
- **Claude Code:** `~/.claude/plugins/tg-agent-cli/` (`.claude-plugin/plugin.json`, `skills/`, `hooks/hooks.json` with `-EnableHooks`). Load with: `claude --plugin-dir "$env:USERPROFILE\.claude\plugins\tg-agent-cli"`.
- **OpenAI Codex:**
  - plugin bundle: `~/.codex/plugins/local/tg-agent-cli/` (`.codex-plugin/plugin.json`, `skills/`);
  - shared skills: `~/.codex/skills/{tg-cli,tg-write,tg-chat-rules}/`;
  - optional reviewer subagent: `~/.codex/agents/tg-write-reviewer.toml`;
  - with `-EnableHooks`: ready-to-merge snippet `~/.codex/hooks.tg-agent-cli.snippet.json` (enable `[features] codex_hooks = true` in `~/.codex/config.toml` and merge into `~/.codex/hooks.json`).

---

## 2. Obtaining `api_id` / `api_hash` & Auth (`tg auth`)

1. Open [my.telegram.org](https://my.telegram.org), sign in with your phone number, and open **API development tools**.
2. Create an app (Desktop platform) and copy your numeric `api_id` and string `api_hash`.
3. Sign in **manually in your interactive terminal** (an agent cannot run `tg auth login` / `tg auth logout` — without `CONIN$` / `/dev/tty` it exits with code `9`):

```powershell
# QR login (supports cross-DC migration and 2FA SRP):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" auth login --qr

# Pass api_hash safely via stdin from clipboard (CLI flags are forbidden for secrets):
Get-Clipboard | & "$env:ProgramFiles\tg-agent-cli\tg.exe" auth login --qr --api-id 123456 --api-hash-stdin

# Alternative — phone login (E.164):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" auth login --phone +79990001122
```

The session key and `api_hash` are encrypted via Windows DPAPI and saved to `%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi`.

Check status and logout:

```powershell
tg auth status
tg auth status --json
tg auth logout
```

---

## 3. Write Policy (`tg policy`) & Personal Chat Rules

Default posture is **`default-deny`** (writing blocked everywhere) with precedence **`denylist > allowlist > default-deny`**. To guard against `PATH` hijacking, run policy mutations manually via the full path to `tg.exe`:

```powershell
# Initialize Hardened policy via UAC (HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy=1,
# %ProgramData%\tg-agent-cli\write-policy.json owned by Administrators/SYSTEM with D:P DACL):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy init --hardened

# Or local dev profile (%LOCALAPPDATA%\tg-agent-cli\write-policy.json):
tg policy init --dev-unprotected

# Allow writing to Saved Messages:
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy allow me --max-len 4000 --max-per-hour 20 --note "Saved Messages"

# Allow a chat requiring replies (--reply-to) and manual UAC confirmation via tg confirm
# (confirm="human" requires --hardened so confirmation runs in a separate UAC High-IL window):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy allow @colleague_ai --max-len 1500 --max-per-hour 5 --replies-only --confirm human --note "Lab chat"

# Hard-deny a chat (blocks even accidental policy allow until explicit remove --from-deny):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy deny -1001234567890 --note "Announcements"

# Remove rules and inspect policy status:
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy remove @colleague_ai --from-allow
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy remove -1001234567890 --from-deny
tg policy status
tg policy check me --json
```

For human-curated tone, language, and per-chat rules, create `%LOCALAPPDATA%\tg-agent-cli\chat-rules.md` (Linux/macOS: `~/.config/tg-agent-cli/chat-rules.md`) — read by `tg-chat-rules` and the review subagent, and preserved across plugin updates.

---

## 4. Daily Usage

Global flags: `--json`, `--ndjson` (for `folders`, `chats`, `topics`, `msgs`, `audit tail`), `--tz <IANA|±HH:MM|local|UTC>` (default `local`), `--timeout <duration>` (default `30s`; `5m` for `media download`).

### Read-Only Queries (0 Bytes Media)

```powershell
# List folders (1 RPC without counts; --counts calculates peers/unread)
tg folders
tg folders --counts --refresh

# List chats & channels (--limit 1..250, default 50)
tg chats --folder main --limit 30
tg chats --folder "AI Research" --unread-only --limit 20
tg chats --type channel --query "arxiv" --limit 20

# Chat info and forum topics (General is id=1)
tg info @arxiv_cs_lg
tg topics -1001849201123 --limit 50

# Message history (--limit 1..250, default 20, --order asc|desc)
tg msgs -1001849201123 --limit 20
tg msgs -1001849201123 --from "2026-12-08 14:30" --to "2026-12-08 14:45" --limit 50
tg msgs -1001849201123 --around "2026-12-08 14:30" --limit 20
tg msgs -1001849201123 --from "-2h" --limit 50
tg msgs -1001849201123 --topic 1 --limit 20
tg msgs -1001849201123 --after-id 4820 --limit 20
tg msgs -1001849201123 --before-id 4820 --limit 20
```

### Explicit Media Downloads

```powershell
# Downloads into %LOCALAPPDATA%\Temp\tg-agent-media\ (with NTFS Zone.Identifier ZoneId=3)
tg media download -1001849201123 4821

# Explicit output path (confined to cwd or media cache; O_EXCL prevents overwrite) & size cap (up to 2GB)
tg media download -1001849201123 4821 --out .\paper.pdf --max-size 50MB
```

### Write-Safe Send Pipeline

```powershell
# 1. Check policy and open a time-bounded write session (TTL 60s..1800s, default 600s)
tg policy check me --json
tg write enable --chat me --reason "Save summary" --ttl 600s --json
tg write status

# 2. Write UTF-8 text file and stage a draft (--reply-to, --topic, --link-preview optional)
tg draft create --chat me --text-file .\tg-draft.txt --reason "Save summary" --json
tg draft show drf_8a3f91c04b12e701 --json

# 3. Independent strongest-model review subagent inspects tg draft show & user request -> tg-verdict.json
#    If chat requires confirm="human", human runs in their own console:
#    & "$env:ProgramFiles\tg-agent-cli\tg.exe" confirm drf_8a3f91c04b12e701

# 4. Dry-run check and atomic send (write session auto-relocks BEFORE RPC)
tg send --draft drf_8a3f91c04b12e701 --verdict-file .\tg-verdict.json --dry-run --json
tg send --draft drf_8a3f91c04b12e701 --verdict-file .\tg-verdict.json --json

# On network failure (exit 1), DO NOT create a new draft — retry with --resume (same random_id):
tg send --draft drf_8a3f91c04b12e701 --verdict-file .\tg-verdict.json --resume --json

# Discard draft / close write session early / inspect audit log:
tg draft discard drf_8a3f91c04b12e701
tg write disable --chat me
tg write disable --all
tg audit tail --limit 20
```

---

## 5. Exit Codes (`0..9`)

- `0` (`OK`) — success (including empty result `count=0` in an existing chat).
- `1` (`E_INTERNAL`) — network failure, I/O error, or `state.lock` timeout (`E_STATE_LOCK_TIMEOUT`).
- `2` (`E_USAGE`) — invalid flags, `--from > --to`, ambiguous folder name, syntax error.
- `3` (`E_AUTH_REQUIRED`) — session missing, revoked, or unreadable.
- `4` (`E_NOT_FOUND`) — chat, folder, topic, `msg_id`, `draft_id`, or attachment not found.
- `5` (`E_POLICY_DENIED`) — blocked by `write-policy.json` (denylist, not in allowlist, `replies_only`/rate-limit violation, or Owner/DACL integrity failure).
- `6` (`E_WRITE_GATE`) — write mode closed, missing `--draft`/`--verdict-file`, `verdict != APPROVE`, `draft_sha256` mismatch, missing `tg confirm`, or secret DLP triggered.
- `7` (`E_RATE_LIMITED`) — `FLOOD_WAIT_X` (with `"partial": true` on interrupted scan), `PEER_FLOOD`, or `resolve_daily_budget` exhausted.
- `8` (`E_MEDIA_LIMIT`) — `--max-size` exceeded, `--out` escapes cwd/media cache, or target file already exists (`O_EXCL`).
- `9` (`E_TTY_REQUIRED`) — human-only command (`auth login/logout`, `policy init/allow/deny/remove`, `confirm`) invoked without interactive `CONIN$` / `/dev/tty` or UAC.

---

## 6. Honest `v1` Security Model

`tg-agent-cli` draws a strict line between **operational guardrails** and **OS kernel boundaries**:

- **What `v1` (`LocalBackend`, `Medium IL`) genuinely protects against:**
  - accidental or hallucinated sends while reading chats (Read-Only + `AllowlistInvoker` + file-staged gate `write enable` → `draft create` → `verdict` → `send`);
  - sending to denied chats or `@username` hijacking via `tg.exe` (enforced on numeric TDLib `marked_id`);
  - direct file edits to `write-policy.json`, `C:\ProgramData` squatting, and automated `ConPTY` key-injection in `--hardened` mode (`HKLM` + `Owner: Administrators/SYSTEM` + `D:P` DACL + UAC `High IL` behind UIPI);
  - PowerShell 5.1 encoding corruption, duplicate sends on network drop (`--resume` + `random_id`), overwriting files via `--out` (`O_EXCL`), and pulling gigabytes of media into LLM context.
- **What `v1` physically CANNOT protect against:**
  - In `v1`, a shell-capable agent and `tg.exe` run under the same `User SID` at `Medium IL`. A compromised agent executing arbitrary code outside `tg.exe` can physically decrypt `%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi` via Win32 DPAPI or compile its own MTProto client.
  - Generated `PreToolUse` hooks (`tg hook pre-tool-use`) are **advisory UX guardrails only** and do not stop arbitrary shell bypasses; for normal tool calls the hook returns empty `{}` (never auto-approving) and emits `deny` only on sensitive paths/commands.
  - True OS-level isolation of `auth_key` and policy from `Medium IL` code requires the `v2` extension profile (local Windows Service `NT SERVICE\tg-agent` behind `internal/backend.Backend`).

Detailed specs and formal invariants live in [`docs/architecture/README.md`](docs/architecture/README.md), [`00-constitution.md`](docs/architecture/00-constitution.md), [`03-cli-and-policy-icd.md`](docs/architecture/03-cli-and-policy-icd.md), [`04-threat-model-and-stpa.md`](docs/architecture/04-threat-model-and-stpa.md), and [`06-multi-agent-plugin-blueprint.md`](docs/architecture/06-multi-agent-plugin-blueprint.md).

---

## 7. Safe Upgrade

`scripts/install.ps1` is fully idempotent and **never overwrites user state**:
- encrypted credentials and session (`%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi`);
- local state cache and audit log (`state.bolt`, `audit.jsonl`);
- personal communication rules (`%LOCALAPPDATA%\tg-agent-cli\chat-rules.md`);
- write policy (`write-policy.json`).

To safely upgrade across all installed agent runtimes (Antigravity, Claude Code, Codex):

```powershell
git pull --ff-only
powershell -ExecutionPolicy Bypass -File .\scripts\install.ps1 -Target all -EnableHooks
```

*(If originally installed with `-Hardened`, re-run with `-Hardened` in an elevated PowerShell console.)*

## License

MIT

---

<a id="ru"></a>
<p align="right"><a href="#en"><kbd>EN</kbd></a> &nbsp;·&nbsp; <kbd><strong>RU</strong></kbd></p>

# `tg-agent-cli`

Минималистичный пользовательский CLI для Telegram по протоколу MTProto 2.0 (`tg` / `tg.exe`) и кросс-агентный плагин для **Antigravity**, **Claude Code** и **OpenAI Codex**.

## Ключевые свойства (`v1`)

- **0 байт медиа при чтении**: команды `folders`, `chats`, `topics`, `info`, `msgs` никогда не загружают медиафайлы и не вызывают `readHistory` (не снимают статус непрочитанного). Вложения выводятся компактными однострочными дескрипторами, а скачивание выполняется только по явному `tg media download`.
- **Read-Only по умолчанию**: отправка (`tg send`) блокируется кодом, пока последовательно не выполнены проверка `write-policy.json`, явное включение временной сессии `tg write enable`, создание UTF-8 черновика `tg draft create --text-file`, независимое ревью сильнейшей моделью (`--verdict-file`) и (если включено для чата) ручное подтверждение `tg confirm`.
- **Устойчивость к Windows PowerShell 5.1**: текст сообщения и вердикт передаются через UTF-8 файлы (`--text-file`, `--verdict-file`), исключая порчу кириллицы, кавычек и переносов строк.
- **Один бинарник без демона**: статический Go-бинарник (`CGO_ENABLED=0`) с короткими фазами блокировки `LockFileEx` (`state.lock`) и локальным хранилищем `bbolt` (`state.bolt`).

---

## 1. Сборка и установка (Windows PowerShell 5.1+)

Требования: Windows 10/11 и Go `1.24+` (или Go `1.23.x` с `GOTOOLCHAIN=auto`).

### Ручная сборка бинарника

```powershell
$env:CGO_ENABLED = "0"
$env:GOTOOLCHAIN = "auto"
go build -trimpath -ldflags "-s -w" -o dist\tg.exe .\cmd\tg
```

### Установка через `scripts/install.ps1`

Локальная установка для текущего пользователя (`%LOCALAPPDATA%\tg-agent-cli\bin\tg.exe`) и всех трёх агентных сред:

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\install.ps1 -Target all -EnableHooks
```

Рекомендуемая установка в защищённый каталог `C:\Program Files\tg-agent-cli\tg.exe` (требует PowerShell от имени администратора):

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\install.ps1 -Target all -Hardened -EnableHooks
```

Доступные параметры установщика:

- `-Target <all|antigravity|claude|codex>` — выбор целевой среды (по умолчанию `all`).
- `-BinPath <path>` — явный путь установки `tg.exe` (по умолчанию `%LOCALAPPDATA%\tg-agent-cli\bin\tg.exe`, а с `-Hardened` — `%ProgramFiles%\tg-agent-cli\tg.exe`).
- `-Hardened` — установка в `Program Files` и добавление в системный `PATH`.
- `-EnableHooks` — генерация рекомендательных UX-хуков `PreToolUse` с точным абсолютным путём к `tg.exe`.
- `-ClaudeHookShell <cmd|powershell>` — синтаксис команды для `hooks\hooks.json` в Claude Code (по умолчанию `cmd`).
- `-SkipBuild` / `-SkipPath` — пропустить сборку `dist\tg.exe` или изменение `PATH`.

Скрипт идемпотентен и никогда не перезаписывает пользовательский файл `%LOCALAPPDATA%\tg-agent-cli\chat-rules.md`.

### Куда устанавливаются компоненты плагина

- **Antigravity**: `~/.gemini/config/plugins/tg-agent-cli/` (манифест `.antigravity-plugin/plugin.json`, `skills/`, `assets/logo.svg` и при `-EnableHooks` корневой `hooks.json`).
- **Claude Code**: `~/.claude/plugins/tg-agent-cli/` (манифест `.claude-plugin/plugin.json`, `skills/`, при `-EnableHooks` — `hooks/hooks.json`). Подключение: `claude --plugin-dir "$env:USERPROFILE\.claude\plugins\tg-agent-cli"`.
- **OpenAI Codex**:
  - бандл плагина: `~/.codex/plugins/local/tg-agent-cli/` (`.codex-plugin/plugin.json`, `skills/`);
  - общие навыки: `~/.codex/skills/{tg-cli,tg-write,tg-chat-rules}/`;
  - опциональный субагент-рецензент: `~/.codex/agents/tg-write-reviewer.toml`;
  - при `-EnableHooks`: готовый сниппет `~/.codex/hooks.tg-agent-cli.snippet.json` (включите `[features] codex_hooks = true` в `~/.codex/config.toml` и объедините сниппет с `~/.codex/hooks.json`).

---

## 2. Получение `api_id` / `api_hash` и авторизация (`tg auth`)

1. Откройте [my.telegram.org](https://my.telegram.org), войдите под своим номером и откройте **API development tools**.
2. Создайте приложение (платформа Desktop) и скопируйте числовой `api_id` и строковый `api_hash`.
3. Выполните вход **вручную в своей интерактивной консоли** (агент не может запускать `tg auth login` / `tg auth logout` — без `CONIN$` / `/dev/tty` команда вернёт `exit code 9`):

```powershell
# Вход по QR-коду (поддерживает кросс-DC миграцию и 2FA SRP):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" auth login --qr

# Безопасная передача api_hash через stdin из буфера обмена (в аргументах CLI запрещено):
Get-Clipboard | & "$env:ProgramFiles\tg-agent-cli\tg.exe" auth login --qr --api-id 123456 --api-hash-stdin

# Альтернатива — вход по номеру телефона (E.164):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" auth login --phone +79990001122
```

Ключ сессии и `api_hash` шифруются через Windows DPAPI и сохраняются в `%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi`.

Проверка статуса и выход:

```powershell
tg auth status
tg auth status --json
tg auth logout
```

---

## 3. Политика записи (`tg policy`) и личные правила общения

По умолчанию действует схема **`default-deny`** (запись запрещена везде) с приоритетом **`denylist > allowlist > default-deny`**. Для защиты от подмены `PATH` выполняйте команды изменения политики вручную по полному пути к `tg.exe`:

```powershell
# Инициализация Hardened-политики через UAC (HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy=1,
# %ProgramData%\tg-agent-cli\write-policy.json с владельцем Administrators/SYSTEM и D:P DACL):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy init --hardened

# Либо незащищённый локальный профиль для разработки (%LOCALAPPDATA%\tg-agent-cli\write-policy.json):
tg policy init --dev-unprotected

# Разрешить запись в «Избранное» (Saved Messages):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy allow me --max-len 4000 --max-per-hour 20 --note "Saved Messages"

# Разрешить чат с обязательными ответами (--reply-to) и ручным UAC-подтверждением tg confirm
# (confirm="human" требует --hardened, чтобы подтверждение шло через отдельное окно UAC High-IL):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy allow @colleague_ai --max-len 1500 --max-per-hour 5 --replies-only --confirm human --note "Lab chat"

# Жёстко запретить чат (блокирует даже случайный policy allow до явного remove --from-deny):
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy deny -1001234567890 --note "Announcements"

# Удаление правил и проверка статуса:
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy remove @colleague_ai --from-allow
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy remove -1001234567890 --from-deny
tg policy status
tg policy check me --json
```

Для человеческих правил тона, языка и исключений создайте файл `%LOCALAPPDATA%\tg-agent-cli\chat-rules.md` (Linux/macOS: `~/.config/tg-agent-cli/chat-rules.md`) — он читается навыком `tg-chat-rules` и ревью-субагентом и сохраняется при обновлениях плагина.

---

## 4. Ежедневная работа

Глобальные флаги для команд: `--json`, `--ndjson` (на `folders`, `chats`, `topics`, `msgs`, `audit tail`), `--tz <IANA|±HH:MM|local|UTC>` (по умолчанию `local`), `--timeout <duration>` (по умолчанию `30s`; для `media download` — `5m`).

### Чтение (Read-Only, 0 байт медиа)

```powershell
# Список папок (1 RPC без счётчиков; --counts считает пиры/непрочитанные)
tg folders
tg folders --counts --refresh

# Список чатов и каналов (--limit 1..250, по умолчанию 50)
tg chats --folder main --limit 30
tg chats --folder "AI Research" --unread-only --limit 20
tg chats --type channel --query "arxiv" --limit 20

# Информация о чате и список форум-топиков (General имеет id=1)
tg info @arxiv_cs_lg
tg topics -1001849201123 --limit 50

# История сообщений (--limit 1..250, по умолчанию 20, --order asc|desc)
tg msgs -1001849201123 --limit 20
tg msgs -1001849201123 --from "2026-12-08 14:30" --to "2026-12-08 14:45" --limit 50
tg msgs -1001849201123 --around "2026-12-08 14:30" --limit 20
tg msgs -1001849201123 --from "-2h" --limit 50
tg msgs -1001849201123 --topic 1 --limit 20
tg msgs -1001849201123 --after-id 4820 --limit 20
tg msgs -1001849201123 --before-id 4820 --limit 20
```

### Явное скачивание вложений

```powershell
# Скачивает в %LOCALAPPDATA%\Temp\tg-agent-media\ (с NTFS Zone.Identifier ZoneId=3)
tg media download -1001849201123 4821

# Явный путь (только внутри cwd или медиа-кеша; O_EXCL — перезапись запрещена) и лимит размера (до 2GB)
tg media download -1001849201123 4821 --out .\paper.pdf --max-size 50MB
```

### Конвейер безопасной отправки

```powershell
# 1. Проверить политику и включить временную сессию записи (TTL 60s..1800s, по умолчанию 600s)
tg policy check me --json
tg write enable --chat me --reason "Save summary" --ttl 600s --json
tg write status

# 2. Записать текст в UTF-8 файл и зарегистрировать черновик (--reply-to, --topic, --link-preview опционально)
tg draft create --chat me --text-file .\tg-draft.txt --reason "Save summary" --json
tg draft show drf_8a3f91c04b12e701 --json

# 3. Независимый ревью-субагент сильнейшей модели проверяет tg draft show и исходный запрос -> tg-verdict.json
#    Если для чата включено confirm="human", человек дополнительно запускает в своей консоли:
#    & "$env:ProgramFiles\tg-agent-cli\tg.exe" confirm drf_8a3f91c04b12e701

# 4. Проверка (--dry-run) и атомарная отправка (сессия записи закрывается ДО отправки RPC)
tg send --draft drf_8a3f91c04b12e701 --verdict-file .\tg-verdict.json --dry-run --json
tg send --draft drf_8a3f91c04b12e701 --verdict-file .\tg-verdict.json --json

# При сетевом сбое (exit 1) НЕ создавайте новый черновик — используйте --resume с тем же random_id:
tg send --draft drf_8a3f91c04b12e701 --verdict-file .\tg-verdict.json --resume --json

# Отмена черновика / досрочное закрытие режима записи / журнал аудита:
tg draft discard drf_8a3f91c04b12e701
tg write disable --chat me
tg write disable --all
tg audit tail --limit 20
```

---

## 5. Коды возврата (`0..9`)

- `0` (`OK`) — успех (включая пустую выборку `count=0` в существующем чате).
- `1` (`E_INTERNAL`) — сетевой сбой, ошибка ввода-вывода или таймаут `state.lock` (`E_STATE_LOCK_TIMEOUT`).
- `2` (`E_USAGE`) — неверные аргументы, `--from > --to`, дублирующееся название папки, синтаксическая ошибка.
- `3` (`E_AUTH_REQUIRED`) — сессия отсутствует, отозвана или не расшифрована.
- `4` (`E_NOT_FOUND`) — чат, папка, топик, `msg_id`, `draft_id` или вложение не найдены.
- `5` (`E_POLICY_DENIED`) — запрет `write-policy.json` (denylist, отсутствие в allowlist, нарушение `replies_only` / лимитов либо целостности Owner/DACL).
- `6` (`E_WRITE_GATE`) — не открыт режим записи, отсутствуют `--draft`/`--verdict-file`, `verdict != APPROVE`, не совпал `draft_sha256`, нет `tg confirm` или сработал DLP секретов.
- `7` (`E_RATE_LIMITED`) — `FLOOD_WAIT_X` (с `"partial": true` при прерванном сканировании), `PEER_FLOOD` или исчерпан `resolve_daily_budget`.
- `8` (`E_MEDIA_LIMIT`) — превышен `--max-size`, путь `--out` выходит за cwd/медиа-кеш или целевой файл уже существует (`O_EXCL`).
- `9` (`E_TTY_REQUIRED`) — команда для человека (`auth login/logout`, `policy init/allow/deny/remove`, `confirm`) вызвана без интерактивной консоли `CONIN$` / `/dev/tty` или UAC.

---

## 6. Честная модель безопасности `v1`

Архитектура `tg-agent-cli` строго разделяет **эксплуатационные предохранители** и **ядерные границы ОС**:

- **От чего профиль `v1` (`LocalBackend`, `Medium IL`) реально защищает**:
  - от случайных и галлюцинированных отправок при чтении чатов (Read-Only + `AllowlistInvoker` + файловый гейт `write enable` → `draft create` → `verdict` → `send`);
  - от отправки в запрещённые чаты и угона `@username` при работе через `tg.exe` (проверка по числовому TDLib `marked_id`);
  - от прямой правки `write-policy.json` инструментами редактирования, squatting-подмены в `C:\ProgramData` и авто-ввода кода через `ConPTY` в режиме `--hardened` (`HKLM` + `Owner: Administrators/SYSTEM` + `D:P` DACL + UAC `High IL` за барьером UIPI);
  - от порчи кириллицы/кавычек в PowerShell 5.1, дублей при обрыве сети (`--resume` + `random_id`), перезаписи файлов через `--out` (`O_EXCL`) и загрузки гигабайт медиа в контекст LLM.
- **От чего профиль `v1` физически НЕ защищает**:
  - В `v1` агент с доступом к shell и процесс `tg.exe` работают под одним и тем же `User SID` в `Medium IL`. Если агент скомпрометирован и исполняет произвольный вредоносный код в обход `tg.exe`, этот код физически способен расшифровать `%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi` через Win32 DPAPI или скомпилировать собственный MTProto-клиент.
  - Генерируемые `PreToolUse`-хуки (`tg hook pre-tool-use`) являются исключительно **рекомендательными UX-предохранителями** и не закрывают обход через произвольный shell-код; для обычных инструментов хук возвращает пустой `{}` (без автоодобрения) и выдаёт `deny` только на чувствительные пути/команды.
  - Настоящая изоляция `auth_key` и политики от кода в `Medium IL` достигается профилем расширения `v2` (локальная служба Windows `NT SERVICE\tg-agent` за интерфейсом `internal/backend.Backend`).

Подробные спецификации и формальные инварианты находятся в [`docs/architecture/README.md`](docs/architecture/README.md), [`00-constitution.md`](docs/architecture/00-constitution.md), [`03-cli-and-policy-icd.md`](docs/architecture/03-cli-and-policy-icd.md), [`04-threat-model-and-stpa.md`](docs/architecture/04-threat-model-and-stpa.md) и [`06-multi-agent-plugin-blueprint.md`](docs/architecture/06-multi-agent-plugin-blueprint.md).

---

## 7. Безопасное обновление (Upgrade)

Установщик `scripts/install.ps1` полностью идемпотентен и **никогда не перезаписывает пользовательские данные**:
- сохранённые учётные данные и сессия (`%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi`);
- локальный кэш состояния и аудита (`state.bolt`, `audit.jsonl`);
- личные правила общения (`%LOCALAPPDATA%\tg-agent-cli\chat-rules.md`);
- политику записи (`write-policy.json`).

Чтобы безопасно обновиться до последней версии во всех подключённых агентах (Antigravity, Claude Code, Codex):

```powershell
git pull --ff-only
powershell -ExecutionPolicy Bypass -File .\scripts\install.ps1 -Target all -EnableHooks
```

*(Если устанавливали с `-Hardened`, повторите запуск с `-Hardened` в консоли администратора.)*

## Лицензия

MIT
