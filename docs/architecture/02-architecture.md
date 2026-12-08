# Архитектура системы `tg-agent-cli` (Rev 2 — One-Shot `v1` Core + `v2` Service Seam)

- **RFD / Spec Status**: `review`
- **Spec Reference**: [`01-spec.md`](./01-spec.md) | **Constitution**: [`00-constitution.md`](./00-constitution.md)
- **Methodology**: `github/spec-kit` `v1.4.9` (`templates/plan-template.md`) + редуцированный **arc42 `v9.1.3`** + **C4 Model (L1–L3)**

---

## 1. Summary & Technical Context

**Summary**: В базовом профиле **`v1`** `tg-agent-cli` построен как **минималистичный одноразовый статический CLI-бинарник `tg` (`CGO_ENABLED=0`)** на базе `gotd/td` `v0.179.0`, транзакционного B+tree хранилища `bbolt` (`state.bolt`), системной файловой блокировки `LockFileEx` (`state.lock`) и единого перехватчика конструкторов TL `AllowlistInvoker`. Отказ от Medium-IL фонового демона в `v1` устраняет целый класс платформенных дефектов Windows (зависание унаследованных дескрипторов `stdout` в `run_command`, принудительное убийство дочерних процессов через Job Object агентной среды, блокировку перезаписи `tg.exe` при обновлении и кеширование неавторизованного состояния). Вся логика изолирована за тонким интерфейсом `internal/backend.Backend`, благодаря чему профиль **`v2`** (`NT SERVICE\tg-agent` — привилегированная служба Windows с отдельным SID для хранения `session.dpapi` и принудительной проверки `write-policy.json`) подключается без изменения ни одной команды CLI или файла `SKILL.md`.

- **Language / Toolchain**: Go `1.24+` (`CGO_ENABLED=0`, `GOTOOLCHAIN=auto` — прозрачная сборка на хостах с Go `1.23.x+`).
- **Primary Dependencies**:
  - `github.com/gotd/td` `v0.179.0` (`MIT`) — MTProto 2.0, `constant.TDLibPeerID`, `telegram/downloader`, `auth/qr`, `auth/srp`.
  - `go.etcd.io/bbolt` `v1.3.11` (`MIT`) — ACID хранилище `state.bolt` на чистом Go (кеш пиров, диалогов, черновиков, сессий записи и FloodWait).
  - `golang.org/x/sys/windows` (`BSD-3-Clause`) — DPAPI (`CryptProtectData`), `LockFileEx`, проверка владельца и `D:P` DACL (`GetNamedSecurityInfo`), чтение `HKLM`, `CONIN$`, UAC `ShellExecuteExW`.
  - `github.com/spf13/cobra` `v1.8.1` (`Apache-2.0`) — разбор CLI без перехвата бизнес-кодов `5`/`6` синтаксическим кодом `2`.
- **Storage Split (Разделение секретов, состояния, политики и медиа-кеша)**:
  - Секреты сессии: `%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi` (POSIX: `~/.config/tg-agent-cli/secrets/session.bin` с правами `0600` или системный Keyring).
  - Состояние и аудит: `%LOCALAPPDATA%\tg-agent-cli\` (`config.json`, `state.lock`, `state.bolt`, `audit.jsonl`, опциональный `chat-rules.md`).
  - Изолированный медиа-кеш (свободно читаемый инструментами агента): `%LOCALAPPDATA%\Temp\tg-agent-media\` (POSIX: `${XDG_CACHE_HOME:-~/.cache}/tg-agent-cli/media/`).
  - Hardened-политика (выбирается только по флагу `HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy = 1`): `%ProgramData%\tg-agent-cli\write-policy.json` (POSIX: `/etc/tg-agent-cli/write-policy.json`).

---

## 2. Контекст системы — C4 Level 1 (arc42 §3)

```mermaid
flowchart LR
    HUMAN["Человек-пользователь (Консоль CONIN$ + Windows UAC High-IL)"]
    AGENT["Основной ИИ-агент (Antigravity / Claude Code / OpenAI Codex)"]
    REV["Независимый Reviewer Subagent (Сильнейшая модель среды)"]
    TGCLI["Система tg-agent-cli (Статический CLI tg + Skills + Advisory UX Hooks)"]
    TGCORE["Серверы Telegram Core (MTProto 2.0 DC 1..5 + CDN)"]

    HUMAN -->|"1. install.ps1, auth login --qr, policy init/allow (UAC)"| TGCLI
    AGENT -->|"2. Чтение и staging черновиков (tg folders/chats/msgs/draft)"| TGCLI
    AGENT -->|"3. Делегирование проверки draft_id"| REV
    REV -->|"4. Чтение tg draft show + исходного запроса -> verdict.json"| AGENT
    AGENT -->|"5. tg send --draft --verdict-file"| TGCLI
    TGCLI <-->|"MTProto 2.0 (0 байт медиа при чтении)"| TGCORE
```

---

## 3. Контейнерная архитектура `v1` и шов расширения `v2` — C4 Level 2 (arc42 §5.1)

```mermaid
flowchart TB
    subgraph HARNESS["Агентная среда (Medium Integrity Level, User SID)"]
        SKILLS["Общие навыки (tg-cli, tg-write, tg-chat-rules)"]
        UXHOOK["Опциональный UX-хук PreToolUse (рекомендательный предохранитель)"]
        CLI["Процесс tg.exe (internal/cli -> internal/backend.Backend)"]
    end

    subgraph V1_LOCAL["Профиль v1: LocalBackend (Внутри процесса tg.exe, LockFileEx)"]
        LOCK["%LOCALAPPDATA%/tg-agent-cli/state.lock (LockFileEx / flock)"]
        BOLT["state.bolt (peers, usernames, dialogs_cache, drafts, write_sessions, rate_limits)"]
        SEC["secrets/session.dpapi (Win32 DPAPI: api_hash + MTProto session)"]
        AUDIT["audit.jsonl (Простой append-only журнал событий)"]
        MEDIA["%LOCALAPPDATA%/Temp/tg-agent-media/ (Скачанные файлы + MOTW ZoneId=3)"]
    end

    subgraph ADMIN_ZONE["Привилегированный контур ОС (HKLM + Admin-Owned D:P DACL)"]
        HKLM["HKLM/SOFTWARE/tg-agent-cli (HardenedPolicy = 1)"]
        POL["%ProgramData%/tg-agent-cli/write-policy.json (Owner: Admins/SYSTEM, User: RX)"]
    end

    subgraph V2_SVC["Профиль расширения v2: ServicePipeBackend (Отдельный субъект ОС)"]
        SVC["Служба Windows NT SERVICE/tg-agent (Собственный DPAPI ключ сессии + Named Pipe + Проверка confirms/)"]
    end

    TG["Telegram MTProto DCs"]

    SKILLS --> UXHOOK --> CLI
    CLI -->|"v1 (по умолчанию)"| LOCK
    LOCK --> BOLT
    LOCK --> SEC
    LOCK --> AUDIT
    CLI --> MEDIA
    CLI -.->|"Проверка HKLM + Owner + D:P DACL"| HKLM
    HKLM -.-> POL
    CLI -.->|"v2 (опциональная изоляция SID без смены CLI ICD)"| SVC
    LOCK <-->|"AllowlistInvoker -> MTProto 2.0"| TG
    SVC <-->|"MTProto 2.0"| TG
```

---

## 4. Структура репозитория и компоненты `internal/*` — C4 Level 3 (arc42 §5.2)

### 4.1 Единое дерево репозитория (без конфликтующих папок `agents/` и без `.cmd`-обёрток)

```text
tg-agent-cli/
├── .antigravity-plugin/
│   └── plugin.json                 # Манифест Antigravity (без неподдерживаемых ключей)
├── .claude-plugin/
│   └── plugin.json                 # Манифест Claude Code (без дублирования agents/)
├── .codex-plugin/
│   └── plugin.json                 # Манифест OpenAI Codex
├── skills/
│   ├── tg-cli/
│   │   └── SKILL.md                # Навык чтения и скачивания медиа
│   ├── tg-write/
│   │   ├── SKILL.md                # Навык сессии записи, UTF-8 черновика и запуска ревью
│   │   └── references/
│   │       └── reviewer-prompt.md  # Единая переносимая инструкция для ревью-субагента всех 3 сред
│   └── tg-chat-rules/
│       └── SKILL.md                # Шаблон человеческих правил общения по чатам
├── scripts/
│   ├── install.ps1                 # Сборка/установка tg.exe в PATH и опциональная генерация OS-хуков
│   └── install.sh                  # Сборка/установка на Linux/macOS
├── assets/
│   └── logo.svg
├── cmd/
│   └── tg/
│       └── main.go                 # Точка входа CLI tg
├── internal/
│   ├── cli/                        # Cobra-команды, приоритеты exit codes, Unicode-safe compact/JSON вывод
│   ├── backend/                    # Интерфейс Backend + реализация LocalBackend (v1) и заглушка ServicePipeBackend (v2)
│   ├── storage/                    # Менеджер state.lock (LockFileEx/flock), bbolt state.bolt и plain audit.jsonl
│   ├── secretstore/                # Шифрование secrets/session.dpapi (Windows) и Keyring/0600 (POSIX)
│   ├── mtproto/                    # Инициализация gotd/td, AllowlistInvoker, QR/MigrateTo/SRP auth, FloodWait persistence
│   ├── peers/                      # constant.TDLibPeerID, защита от min=true, Usernames[], TTL и миграции групп
│   ├── folders/                    # messages.getDialogFilters, getPeerDialogs fast-path, инкрементальный кеш диалогов
│   ├── history/                    # Выборка getHistory / getReplies (General id=1), курсоры ID и окна offset_date
│   ├── media/                      # getMessages vs channels.getMessages, client.DC(), CDN, resume, confinement + MOTW
│   ├── policy/                     # Проверка HKLM + Owner + D:P DACL, оценка Denylist/Allowlist, родительский резолв перед UAC
│   ├── writegate/                  # Сессии write enable, UTF-8/UTF-16 draft create/show, random_id и атомарный send/resume
│   ├── timeparse/                  # Парсинг дат/минут, часовые пояса и консервативная политика DST
│   └── hookguard/                  # Быстрый рекомендательный UX-обработчик tg hook pre-tool-use
├── docs/
│   ├── architecture/               # Настоящая спецификация (README + 00..06)
│   └── research/                   # Меморандум prior-art
├── go.mod
└── go.sum
```

### 4.2 Единый перехватчик `AllowlistInvoker` вместо хрупких запретов импорта

Вместо распределённых по пакетам ограничений `internal/mtproto` оборачивает базовый `tg.Invoker` в `AllowlistInvoker(mode, ticket)` с четырьмя строгими профилями конструкторов TL (возвращая типизированную ошибку `ErrDisallowedTLMethod` -> `exit code 1`, никогда не вызывая `panic`):

```mermaid
flowchart LR
    CALL["Вызов tg.Client RPC"] --> INV["AllowlistInvoker (Проверка tl.Object.TypeID())"]
    INV -->|"ModeAuth: auth.*, account.getPassword, users.getUsers, help.getConfig"| NET["Сеть MTProto"]
    INV -->|"ModeRead: чистые get* / resolveUsername без upload.* и без readHistory"| NET
    INV -->|"ModeMediaDownload: ModeRead + upload.getFile/getCdnFile/getCdnFileHashes/reuploadCdnFile + auth.export/importAuthorization + help.getCdnConfig"| NET
    INV -->|"ModeSend: messages.sendMessage только с writegate.AuthorizedSendTicket"| NET
    INV -->|"Любой иной TypeID (delete*, edit*, readHistory, send без тикета)"| ERR["Возврат ErrDisallowedTLMethod (exit 1)"]
```

Один табличный unit-тест над `AllowlistInvoker` математически закрывает `INV-ALLOW-01` (нулевую загрузку медиа при чтении, отсутствие скрытого снятия непрочитанных и невозможность вызова деструктивных RPC).

---

## 5. Ключевые протокольные и системные алгоритмы (arc42 §6)

### 5.1 Двухфазная блокировка `state.lock`, режим `ReadOnly` и схема корзин `state.bolt`

1. **Никакого удержания лока во время сетевых вызовов**:
   - Чисто локальные команды чтения (`tg draft show`, `tg write status`, `tg policy status`, `tg audit tail`) открывают `state.lock` в режиме разделяемого чтения (`GENERIC_READ` + `LockFileEx(0)` / `LOCK_SH`; если процесс запущен в read-only песочнице вроде Codex `sandbox_mode="read-only"`, где создание/открытие lock-файла запрещено, пропускают создание lock-файла) и открывают `state.bolt` строго с **`bbolt.Options{ReadOnly: true}`**.
   - Сетевые команды захватывают `state.lock` только на две короткие локальные микро-фазы (единицы миллисекунд): (а) *Pre-RPC* — чтение `session.dpapi`, проверка `circuit_breaker` и кеша пиров, после чего **блокировка освобождается перед открытием соединения MTProto**; (б) *Post-RPC* — эксклюзивный `LOCKFILE_EXCLUSIVE_LOCK` для атомарной записи обновлённых солей сессии, кеша `peers`/`dialogs_cache`, статусов `drafts` и строки `audit.jsonl`.
   - Время ожидания блокировки равно глобальному `--timeout` (по умолчанию `30s`); при превышении возвращается `exit code 1` (`E_STATE_LOCK_TIMEOUT`) с явной рекомендацией повтора. Благодаря этому 20 параллельных вызовов `tg` выполняют сетевой ввод-вывод параллельно и никогда не выпадают по 5-секундному хвосту очереди.
2. Под защитой `state.lock` открывается `state.bolt`, содержащий 6 типизированных корзин (`buckets`):
   - `peers`: `int64_be(marked_id) -> JSON{marked_id, peer_type, access_hash, is_min, usernames[], title, is_forum, migrated_to_id, updated_at}`.
   - `usernames`: `lowercase_ascii(handle) -> JSON{marked_id, resolved_at_unix}`.
   - `dialogs_cache`: кеш заголовков диалогов `folder_0` / `folder_1` и метка `watermark_top_date` для быстрых инкрементальных догрузок.
   - `rate_limits`: история вызовов `resolveUsername`, счётчики отправок `send_timestamps[chat_id]` за последний час и персистентные окна `circuit_breaker[method_class] = retry_not_before_unix`.
   - `write_sessions`: `int64_be(chat_id) -> JSON{enabled_at_unix, expires_at_unix, reason}`.
   - `drafts`: `draft_id -> JSON{draft_id, chat_id, text_utf8, text_sha256, utf16_len, random_id, reply_to_msg_id, topic_id, no_webpage, reason, created_at_unix, expires_at_unix, status, sent_msg_id}`.
3. Перед открытием TCP-соединения с Telegram проверяется `circuit_breaker`: если для требуемого класса методов активен `FLOOD_WAIT` (`now < retry_not_before_unix`), процесс завершается за единицы миллисекунд с `exit code 7` без обращения к сети.

### 5.2 Полный цикл QR-авторизации, кросс-DC миграция и проверка консоли `CONIN$`

1. **Проверка физического присутствия консоли**: На Windows `tg auth login` и `tg auth logout` открывают `CreateFileW("CONIN$", GENERIC_READ|GENERIC_WRITE, FILE_SHARE_READ|FILE_SHARE_WRITE, ...)` и вызывают `GetConsoleMode` (на POSIX — `/dev/tty`). Это позволяет безопасно передавать `api_hash` через пайп `--api-hash-stdin` в интерактивном сеансе пользователя, одновременно отсекая фоновые обезглавленные вызовы (`exit code 9`).
2. **Обработка `UpdateLoginToken` и `loginTokenMigrateTo`**:
   - Клиент вызывает `auth.exportLoginToken(api_id, api_hash, except_ids=[])` и отображает компактный UTF-8 QR в консоли.
   - Ожидает push-обновление `tg.UpdateLoginToken` от сервера (с резервным опросом раз в `5 с` до истечения `expires`).
   - При получении сигнала повторяет `auth.exportLoginToken`:
     - Если вернулся `auth.loginTokenSuccess` — сессия готова.
     - Если вернулся **`auth.loginTokenMigrateTo{DCID, Token}`** — клиент переключает домашний дата-центр сессии на `DCID` и вызывает `auth.importLoginToken(Token)` на целевом DC.
     - Если сервер возвращает ошибку `SESSION_PASSWORD_NEEDED` — запрашивает пароль через скрытый ввод `CONIN$`, вычисляет параметры `account.getPassword` + `gotd/td/telegram/auth/srp` и завершает вход вызовом `auth.checkPassword`.

### 5.3 Канонический `TDLibPeerID`, защита от `min=true`, `Usernames[]` и миграции групп

1. **Формула `marked_id`**: Везде используется стандартная биекция `gotd/td/constant.TDLibPeerID`:
   - `peerUser(user_id)` $\leftrightarrow +user\_id$ ($> 0$).
   - `peerChat(chat_id)` $\leftrightarrow -chat\_id$ ($-999\,999\,999\,999 \le id \le -1$).
   - `peerChannel(channel_id)` $\leftrightarrow -1\,000\,000\,000\,000 - channel\_id$ ($< -1\,000\,000\,000\,000$).
   Коллизии между базовыми группами и 6..10-значными каналами математически невозможны, а идентификаторы на 100% совпадают с TDLib, Bot API и Telethon.
2. **Защита от порчи `access_hash` объектами `min=true`**:
   - При обработке векторов `users` и `chats` из любого ответа MTProto: если у входящего `tg.User` или `tg.Channel` установлен флаг `Min == true`, а в `state.bolt` уже хранится запись с `is_min == false`, поле `access_hash` в БД **сохраняется прежним** (обновляются только несекретные метаданные заголовка). Если пир впервые встречен только как `min=true`, запись помечается `is_min = true` (при чтении из контекста конкретного сообщения допускается `InputPeerUserFromMessage` / `InputPeerChannelFromMessage`, а перед прямым запросом к пиру выполняется догрузка диалогов).
3. **Множественные `Usernames[]`, TTL и миграция супергрупп**:
   - В корзину `usernames` индексируются как поле `.Username`, так и все активные элементы вектора `.Usernames` (`tg.Username{Username, Active}`).
   - При запросе `@handle` запись в `usernames` считается свежей в течение `username_cache_ttl_sec` (по умолчанию `24 ч`). По истечении TTL `tg` сначала проверяет обновлённый кеш диалогов, и только при отсутствии совпадения расходует 1 единицу из настраиваемого суточного бюджета `resolve_daily_budget` (`config.json`, по умолчанию `20`).
   - Если у базовой группы `tg.Chat` заполнено поле `MigratedTo` (`tg.InputChannel`), в `PeerRecord` сохраняется `migrated_to_id = -1000000000000 - channel_id`; `tg info` и `tg msgs` явно выводят указатель миграции, но правила `write-policy.json` не переносятся автоматически на новый ID.

### 5.4 Папки (`--counts` Opt-In, `getPeerDialogs` Fast-Path и запрет тихого усечения)

1. **`tg folders` без `--counts`**: делает единственный вызов `messages.getDialogFilters`, извлекая имя из `Title.Text` (`tg.TextWithEntities`) и мгновенно возвращая список папок (`peers`/`unread` выводятся как `-`, либо вычисляются при явном флаге `--counts`).
2. **Правила сопоставления `--folder <selector>`**:
   - Ключевые слова `main` → `0`, `archive` → `1`, либо неотрицательное целое число → поиск по `filter.ID`.
   - Иначе — регистронезависимое сравнение с `strings.TrimSpace(Title.Text)` (после удаления невидимых variation selectors `U+FE0E`/`U+FE0F`). Если найдено `> 1` папки с одинаковым именем — немедленный отказ `exit code 2` с выводом их числовых `id`.
3. **Вычисление состава папки без усечения**:
   - **Fast-Path (`1` RPC)**: Если папка является `DialogFilterChatlist` ИЛИ является `DialogFilter`, у которого все 5 категорийных флагов (`Contacts`, `NonContacts`, `Groups`, `Broadcasts`, `Bots`) равны `false`, полное сканирование диалогов не нужно — `PinnedPeers ∪ IncludePeers` уже содержат `InputPeer` с `access_hash` и запрашиваются батчем через **`messages.getPeerDialogs`**.
   - **Категорийные папки и защита от устаревания статусов (`dialogs_cache_ttl_sec`)**: При первом обращении выполняется полная пагинация `messages.getDialogs(folder_id=0)` (и `folder_id=1`, если `!ExcludeArchived`) с сохранением в `dialogs_cache` (`state.bolt`) и отметкой времени `cached_at_unix`. Поскольку прочтение старого чата или смена `mute_until` не сдвигает `top_message_date`, для любых запросов с `--unread-only` или папок с активными флагами `ExcludeRead` / `ExcludeMuted` при возрасте кеша `> dialogs_cache_ttl_sec` (по умолчанию `60 с`, либо при `--refresh`) выполняется полное обновление страниц диалогов, а инкрементальная догрузка по `watermark_top_date` применяется только для чисто типовых фильтров или внутри окна свежести `60 с`.
   - Если во время догрузки страниц возникает `FLOOD_WAIT_X` (`X > 15s`), команда **никогда не выдаёт неполный список под видом полного** — она сохраняет `circuit_breaker` и возвращает `exit code 7` (в `--json`: `"partial": true, "retry_after_sec": X`).

### 5.5 История сообщений, топики (`General id=1`), курсоры ID и окна `offset_date`

1. **Выбор RPC для форум-топиков (`--topic <id>`)**:
   - Для обычного топика (`id > 1`) вместо `messages.getHistory` вызывается **`messages.getReplies(peer, msg_id=topic_id, offset_id, offset_date, add_offset, limit, max_id, min_id)`**, поддерживающий ту же семантику смещений.
   - Для топика **`General` (`id == 1`)** вызывается `messages.getHistory` с клиентским предикатом принадлежности к `General`: **`!(msg.ReplyTo != nil && msg.ReplyTo.ForumTopic)`** (это сохраняет как сообщения верхнего уровня и посты до конвертации в форум, так и обычные ответы на сообщения внутри `General`, у которых `ForumTopic == false`, отсекая при этом все посты и ответы в тематических топиках `id > 1`). Чтобы избежать бесконечного сканирования активного форума с пустым `General`, число просматриваемых страниц ограничено `max_topic_scan_pages = 10` (до 1,000 сырых сообщений): если `limit` не набран и конец истории чата не достигнут за 10 страниц, команда возвращает `exit code 7` с полем `"partial": true`.
2. **Курсоры `--before-id` и `--after-id` (устойчивость к удалённым сообщениям)**:
   - `--before-id B`: `offset_id = B, add_offset = 0` (возвращает сообщения строго старше `B`: `msg.id < B`).
   - `--after-id A`: пагинация вперёд выполняется с **`offset_id = A, add_offset = -batch, limit = batch`** и клиентским фильтром `msg.id > A`. Использование `-batch` (вместо `-(batch + 1)`) гарантирует, что если сообщение `A` было удалено или несуществующий курсор лежит между сообщениями, самое старое сообщение с `id > A` никогда не будет пропущено (в штатном случае, когда `A` существует, страница возвращает `batch - 1` новых сообщений).
3. **Точная арифметика временных окон (`N ∈ [1, 250]`)**:
   - При `--from > --to` → немедленный `exit code 2`. На пустом результате в существующем чате → `exit code 0` (`count=0`).
   - **Вперёд от `--from T_from [--to T_to]`**: первая страница `offset_date = T_from, offset_id = 0, add_offset = -batch, limit = batch`, фильтрация `T_from <= msg.date <= T_to` (защита от зажима индекса `0` на сервере); последующие страницы при `N > 100` шагают вперёд от `max_id` по тому же безопасному правилу `offset_id = max_id, add_offset = -batch, limit = batch` с отбором `msg.id > max_id`.
   - **Назад от `--to T_to` (без `--from`)**: `offset_date = T_to + 1, offset_id = 0, add_offset = 0, limit = min(N, 100)`.
   - **Вокруг минуты `--around T --limit N` (для чётных и нечётных `N`)**: пусть `older = N / 2`, `newer = N - older`. Запрос `offset_date = T, offset_id = 0, add_offset = -newer, limit = N` возвращает ровно **`older` сообщений строго до `T`** и **`newer` сообщений с `date >= T`** за 1 RPC.

### 5.6 Кросс-DC скачивание медиа, ограничение путей `--out` (`O_EXCL`) и NTFS Mark-of-the-Web

1. **Свежий `file_reference` по типу пира**: для `peerUser` и `peerChat` вызывается `messages.getMessages(id=[InputMessageID(msg_id)])`; для `peerChannel` — `channels.getMessages(channel, id=[InputMessageID(msg_id)])`.
2. **Маршрутизация по DC, CDN и докачка**:
   - Загрузка маршрутизируется в `media.DCID` через `gotd/td` `client.DC(ctx, dcID, ...)` и `telegram/downloader`. *(Чеклист Phase-0 спайка перед реализацией: проверить на живом стенде поведение `gotd/td v0.179.0` `downloader` при ответах `FILE_MIGRATE_X` и `upload.fileCdnRedirect`, а также `messages.search(q="", ...)` и оболочку запуска хуков Claude Code на Windows; при необходимости обернуть `downloader` в явный обработчик редиректов DC/CDN.)*
   - Если во время скачивания крупного файла на смещении `offset` истекает `file_reference` (`FILE_REFERENCE_EXPIRED`), загрузчик повторно запрашивает сообщение один раз, обновляет `Input*FileLocation` и **продолжает запись в `.part`-файл с текущего `offset`**.
3. **Create-Only изоляция пути (`O_CREATE|O_EXCL`) и MOTW (`Zone.Identifier`)**:
   - По умолчанию файлы сохраняются в `%LOCALAPPDATA%\Temp\tg-agent-media\<chat_id>_<msg_id>_<safe_name>` — полностью вне `%LOCALAPPDATA%\tg-agent-cli\`, поэтому инструменты чтения агента открывают их без препятствий.
   - Если передан `--out`, канонический путь родительской директории (`filepath.EvalSymlinks`) обязан находиться строго внутри текущего рабочего каталога (`cwd`) либо внутри каталога медиа-кеша, а финальный файл открывается строго с флагами **`O_WRONLY | O_CREATE | O_EXCL` (Win32 `CREATE_NEW`)**: перезапись любого уже существующего файла категорически запрещена и возвращает `exit code 8` (`E_MEDIA_LIMIT`).
   - На Windows сразу после записи файла создаётся NTFS ADS поток `<target>:Zone.Identifier` со строкой `[ZoneTransfer]\r\nZoneId=3\r\n`.

### 5.7 Файловый конвейер записи, защита политики от Squatting и шов `v2` (`NT SERVICE\tg-agent`)

```mermaid
sequenceDiagram
    participant AG as "Основной Агент"
    participant REV as "Strongest-Model Subagent"
    participant TG as "tg.exe (LocalBackend v1)"
    participant BOLT as "state.bolt + write-policy.json"
    participant MTP as "Telegram MTProto"

    AG->>TG: 1. tg write enable --chat me --reason "Сохранить конспект" --ttl 600s
    TG->>BOLT: Проверка HKLM/Owner/DACL write-policy.json (Denylist -> Allowlist)
    BOLT-->>TG: ALLOW (запись сессии в write_sessions[chat_id])
    AG->>AG: 2. Запись UTF-8 текста в temp/draft.txt (write_file, без порчи кодировки PS 5.1)
    AG->>TG: 3. tg draft create --chat me --text-file temp/draft.txt --reason "..."
    TG->>BOLT: Strip BOM, проверка UTF-16 len <= cap, расчёт SHA-256 + 64-bit random_id
    TG-->>AG: draft_id=drf_8a3f..., text_sha256=..., utf16_len=...
    AG->>REV: 4. Запуск ревью-субагента для draft_id
    REV->>TG: tg draft show drf_8a3f... --json (+ сверка с исходным запросом пользователя)
    REV->>AG: Запись файла temp/verdict.json (APPROVE + draft_id + draft_sha256)
    AG->>TG: 5. tg send --draft drf_8a3f... --verdict-file temp/verdict.json
    TG->>BOLT: Повторная проверка политики + сверка verdict.json + Auto-Relock (STAGED -> IN_FLIGHT)
    TG->>MTP: messages.sendMessage(peer, text, random_id, no_webpage=true)
    MTP-->>TG: Updates (sent_msg_id)
    TG->>BOLT: Статус SENT + запись в audit.jsonl
```

**Архитектурный шов для профиля `v2` (`ServicePipeBackend`)**:
Когда пользователю требуется настоящая изоляция ключа сессии и политики от произвольного кода, исполняемого под его пользовательским `SID` в `Medium IL`, пакет `internal/backend` переключается на `ServicePipeBackend`:
- Локальная служба Windows `NT SERVICE\tg-agent` владеет собственным каталогом сессии (зашифрованным DPAPI на ключ службы, физически нечитаемым для пользовательского PowerShell/Go).
- Клиент `tg.exe` превращается в тонкий прокси над Named Pipe службы.
- Для особо чувствительных чатов из `allowlist` в `write-policy.json` поддерживается поле `"confirm": "human"` (проверяемое **и в `v1` `LocalBackend`** как эксплуатационный предохранитель, **и в `v2` `ServicePipeBackend`** как жёсткая ядерная граница): перед отправкой пользователь запускает UAC-окно `tg confirm <draft_id>`, которое показывает чат и точный текст черновика, принимает код из `CONIN$` в `High IL` и записывает одноразовый принадлежащий администратору файл `%ProgramData%\tg-agent-cli\confirms\<draft_id>.json` (внутри `D:P` директории `confirms\`, привязанный к `{draft_id, chat_id, draft_sha256, expires_at_utc}` и удаляемый при первом потреблении, что исключает повторное использование между чатами и отправками).
