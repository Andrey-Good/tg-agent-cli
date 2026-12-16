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

- **Antigravity**: `~/.gemini/config/plugins/tg-agent-cli/` (манифест `.antigravity-plugin/plugin.json`, `skills/`, `assets/logo.svg` и при `-EnableHooks` корневой `hooks.json` с `"matcher": "*"`).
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
& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy deny -1001234567890 --note "University announcements"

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
