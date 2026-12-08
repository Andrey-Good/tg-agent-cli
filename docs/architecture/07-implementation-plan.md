# План реализации `tg-agent-cli` v1 (Staged Plan)

- **Базовая линия**: `docs/architecture/00..06` (Rev 2, `v1` One-Shot `LocalBackend` + шов `Backend` для будущего `v2`)
- **Принцип параллельности**: строго раздельные контуры без риска рассинхрона. Вся Go-кодовая база пишется **последовательно одним билдером** (Stage 1 → Stage 2); параллельно в Stage 1 собирается только пакет плагина (манифесты, `SKILL.md`, SVG, установщик), жёстко привязанный к замороженному ICD (`03-cli-and-policy-icd.md` и `06-multi-agent-plugin-blueprint.md`), с последующей автоматической проверкой контракта CLI ↔ Skills.
- **Модели**: разработка и тесты — **Gemini 4 Neon**; ревью — один концентрированный проход на нативном **Claude Opus 5.5 (High)** в Stage 3 после полной сборки и зелёных тестов.

## Stage 1 — Ядро Go (без сети) + Пакет плагина (параллельно, 0 общих файлов)

### Поток 1A (`go-builder`, Neon): фундамент Go
1. `git init`, `go.mod` (`gotd/td v0.179.0`, `bbolt`, `cobra`, `golang.org/x/sys`), `.gitignore`.
2. Мини-проверка сборки `gotd/td v0.179.0` с `GOTOOLCHAIN=auto` и `CGO_ENABLED=0` на Windows (`constant.TDLibPeerID`, типы `tg`, `downloader`).
3. Реализация независимых от сети пакетов:
   - `internal/types` и `internal/errors`: коды выхода `0..9`, канонический TDLib `marked_id`, подсчёт UTF-16 code units, JSON-модели из `03-cli-and-policy-icd.md`.
   - `internal/invoker`: `AllowlistInvoker` (4 режима `ModeAuth`/`ModeRead`/`ModeMediaDownload`/`ModeSend`, типизированная ошибка `ErrDisallowedTLMethod`, без паник).
   - `internal/winsec`: Win32 DPAPI (`CryptProtectData`/`CryptUnprotectData`), короткоживущий `LockFileEx` (shared/exclusive), проверка `CONIN$`, запись NTFS `:Zone.Identifier` (`ZoneId=3`), `O_CREATE|O_EXCL` + ограничение `--out`, проверка HKLM + owner + `D:P` DACL (+ кроссплатформенные build-tag стабы).
   - `internal/store`: `bbolt` (`state.bolt`, `ReadOnly: true` для локальных чтений, короткая блокировка `state.lock`), `PeerStore` (защита `min=true`, все `Usernames[]`, TTL, миграция chat→supergroup), кэш диалогов с TTL, `write_sessions`, `drafts` (FSM `DRAFT → IN_FLIGHT → SENT | FAILED_UNKNOWN | EXPIRED` + `random_id`), скользящие лимиты, plain `audit.jsonl`.
   - `internal/policy`: `write-policy.json` (`Fail-Closed`, `Denylist > Allowlist > Default-Deny`, `min(entry, global, 4096)`, ортогональные часовые лимиты, одноразовый `confirm`).
   - `internal/format`: компактный экранированный вывод (`# untrusted_telegram_data`, C0/C1/NEL/U+2028/2029/bidi/ZW, `sender_id`, `fwd_from`, `grouped_id`, `[media:...]`), `--json`, `--ndjson`.
4. **Гейт тестирования Stage 1**: `CGO_ENABLED=0 go vet ./...` и `CGO_ENABLED=0 go test -v ./...` (покрытие инвариантов `INV-PEER-01`, `INV-POLICY-01`, `INV-OUT-01`, `INV-ESCAPING-01`, `INV-WRITE-01`, `AllowlistInvoker`, DPAPI round-trip, `O_EXCL` + MOTW, UTF-16 и BOM/CRLF нормализации).

### Поток 1B (`plugin-builder`, Neon): мультиагентная обвязка
1. Манифесты: `.antigravity-plugin/plugin.json`, `.claude-plugin/plugin.json`, `.codex-plugin/plugin.json`, `.codex/agents/tg-write-reviewer.toml`.
2. Ассеты и скилы: `assets/logo.svg`, `skills/tg-cli/SKILL.md`, `skills/tg-write/SKILL.md`, `skills/tg-write/references/reviewer-prompt.md`, `skills/tg-chat-rules/SKILL.md`.
3. Скрипт установки `scripts/install.ps1` и корневой `README.md`.
4. **Гейт тестирования Stage 1B**: валидация всех JSON-манифестов, проверка frontmatter скилов (строгое совпадение `name` и имени папки), парсер PowerShell на `scripts/install.ps1`, проверка SVG.

## Stage 2 — MTProto-клиент, CLI `cmd/tg`, интеграционные и стресс-тесты (`go-builder`, последовательно)
1. `internal/backend`: интерфейс `Backend` + `LocalBackend` (шов для `v2`).
2. `internal/tgclient`: обёртка `gotd/td` через `AllowlistInvoker`:
   - `auth`: QR (`UpdateLoginToken` + `loginTokenMigrateTo`) и phone + 2FA SRP, хранение `api_id`/`api_hash`/`session` через DPAPI.
   - `folders`: 1-RPC `messages.getDialogFilters` (`TextWithEntities`), опциональные `--counts`, fast-path `messages.getPeerDialogs` для явных папок, кэшированное сканирование с `dialogs_cache_ttl_sec`, `partial: true` + `exit 7` при `FLOOD_WAIT`.
   - `chats`: список, фильтрация, резолв с конфигурируемым бюджетом после кэша диалогов.
   - `msgs`: режимы A–D (`--limit`, `--from`, `--to`, `--around`, `--after-id`/`--before-id` с `add_offset = -batch`, `--topic` через `messages.getReplies` + General `!(ReplyTo != nil && ReplyTo.ForumTopic)` и `max_topic_scan_pages=10`, консервативная политика DST).
   - `media download`: ветвление `messages.getMessages`/`channels.getMessages`, `client.DC()` + `FILE_MIGRATE_X` + `FILE_REFERENCE_EXPIRED` ретрай, отдельный каталог `%LOCALAPPDATA%\Temp\tg-agent-media\`, `O_EXCL`, MOTW.
   - `send`: полный конвейер `write enable` → `draft create` → `draft show` → `send --draft --verdict-file`, burn-before-RPC, `--resume` по `random_id` и обработка `RANDOM_ID_DUPLICATE`.
3. `internal/hook`: `tg hook pre-tool-use [--format auto|agy|claude|codex]`.
4. `cmd/tg`: все команды Cobra в точном соответствии с `03-cli-and-policy-icd.md` и приоритетами кодов выхода `0..9`.
5. **Гейт тестирования Stage 2**:
   - Сборка статического бинарника `CGO_ENABLED=0 go build -trimpath -o dist/tg.exe ./cmd/tg`.
   - Полные unit + mock-MTProto тесты (все 12 `INV-*`, включая `INV-MEDIA-01` = 0 вызовов `upload.getFile` на чтении, `INV-READ-01` = 0 `readHistory`, `INV-HIST-01/02`, `INV-FLOOD-01`).
   - Реальный многопроцессный тест на 20 параллельных запусков `tg.exe` (`INV-LOCK-01`) и read-only `tg draft show`.
   - E2E тест в Windows PowerShell 5.1 с кириллицей, файловыми черновиками, `verdict.json`, `policy` и `hook pre-tool-use`.
   - Автоматический контракт-тест CLI ↔ `skills/*/SKILL.md` (каждая команда и флаг из скилов сверяется с `dist/tg.exe`).

## Stage 3 — Один концентрированный ревью-проход на Claude Opus 5.5 (High) + правки
1. `code-reviewer` (`claude-opus-5-5-high`) делает единый глубокий аудит всей готовой кодовой базы, тестов, edge cases, безопасности Windows и пакета плагина.
2. `go-builder` / `plugin-builder` исправляют все подтверждённые находки и повторно прогоняют `go vet`, `go test`, сборку `dist/tg.exe` и E2E-контракт.

## Stage 4 — Установка и живая проверка плагина
1. Установка бинарника (`%LOCALAPPDATA%\tg-agent-cli\bin\tg.exe`) и бандла плагина в Antigravity (`~/.gemini/config/plugins/tg-agent-cli/`), проверка готовности артефактов для Claude Code и Codex.
2. Верификация регистрации плагина через Antigravity `GetAllPlugins` и живой smoke-прогон команд `tg --help`, `tg policy status`, `tg write status`, `tg hook pre-tool-use`.
