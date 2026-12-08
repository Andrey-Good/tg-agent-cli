# Feature Specification: Cross-Agent Telegram User-Account CLI & Plugin (`tg-agent-cli`, Rev 2)

- **RFD / Spec Status**: `review`
- **Spec Baseline**: `github/spec-kit` `v1.4.9` (`templates/spec-template.md`) + EARS (*Easy Approach to Requirements Syntax*)
- **Updated**: `2026-12-08`
- **Target Runtimes**: Antigravity (Primary), Claude Code, OpenAI Codex

---

## User Scenarios & Testing *(mandatory)*

### User Story 1 — Безопасная первичная авторизация пользовательского аккаунта (Priority: P1)

Пользователь устанавливает бинарник `tg` в `PATH` через `scripts/install.ps1` и один раз входит в личный аккаунт Telegram (`api_id` + `api_hash` с `my.telegram.org`) в интерактивном терминале по QR-коду (включая кросс-DC миграцию токена) или телефону с паролем 2FA SRP. Ключ сессии и `api_hash` сохраняются в зашифрованный DPAPI-контейнер `%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi`.

**Why this priority**: Базовая предпосылка для всех операций с аккаунтом без хранения открытого `auth_key` на диске и без утечки `api_hash` в аргументы командной строки.

**Independent Test**: Установить `tg.exe`, выполнить `tg auth login --qr` (или передать хеш через `--api-hash-stdin` при открытом консольном буфере `CONIN$`), проверить `tg auth status --json` (`authenticated: true`), затем запустить `tg auth login` в обезглавленном процессе без консоли (`DETACHED_PROCESS`) и убедиться в отказе с `exit code 9`.

**Acceptance Scenarios**:

1. **Given** чистая установка без сессии, **When** пользователь запускает `tg auth login --qr` в консоли, вводит `api_id` и скрытый `api_hash` (либо подаёт `api_hash` через `--api-hash-stdin`, пока физическая консоль подтверждена через Win32 `CONIN$`) и сканирует QR-код (включая обработку `UpdateLoginToken`, возможного перенаправления `auth.loginTokenMigrateTo` на другой DC и пароля 2FA SRP), **Then** `tg` записывает `%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi` и возвращает `exit code 0`.
2. **Given** процесс запущен агентом без привязанной консоли (`CreateFileW("CONIN$")` / `/dev/tty` недоступен), **When** вызывается `tg auth login` или `tg auth logout`, **Then** `tg` немедленно завершается с `exit code 9` (`E_TTY_REQUIRED`) до любых сетевых подключений.
3. **Given** сессия отозвана из настроек активных устройств Telegram, **When** агент вызывает любую команду чтения, **Then** одноразовый процесс `tg` возвращает `exit code 3` (`E_AUTH_REQUIRED`) без кеширования устаревшего состояния между запусками.

---

### User Story 2 — Быстрый обзор папок, каналов, чатов и форум-топиков без тихого усечения (Priority: P1)

Агент мгновенно получает список папок пользователя за 1 RPC (`tg folders`), при необходимости запрашивает точные счётчики (`--counts`), просматривает чаты внутри системных (`Main`, `Archive`), пользовательских (`dialogFilter`) и общих (`dialogFilterChatlist`) папок, а также список топиков в форум-супергруппах.

**Why this priority**: Исключает дорогое полное сканирование тысяч диалогов на каждый обзор папок и гарантирует 100% точность состава папки без тихого отбрасывания старых чатов.

**Independent Test**: Вызвать `tg folders` (проверить, что сделан ровно 1 RPC `messages.getDialogFilters`), затем `tg chats --folder "AI Research" --limit 30` на папке только с явными пирами (проверить вызов `messages.getPeerDialogs`) и на папке с флагами категорий (проверить полное кешируемое сканирование в `state.bolt`).

**Acceptance Scenarios**:

1. **Given** аккаунт с пользовательскими папками (`TextWithEntities`) и общими папками (`dialogFilterChatlist`), **When** агент вызывает `tg folders` без `--counts`, **Then** `tg` возвращает список всех папок за 1 RPC без вызова `messages.getDialogs`.
2. **Given** две пользовательские папки случайно имеют одинаковое название `"Work"`, **When** агент вызывает `tg chats --folder "Work"`, **Then** `tg` не угадывает папку наугад, а возвращает `exit code 2` (`E_USAGE`) с перечислением конфликтующих числовых ID папок.
3. **Given** форум-супергруппа (`forum=true`), **When** агент читает ветку обычного топика (`--topic 42`) или ветку `General` (`--topic 1`), **Then** для `id > 1` используется `messages.getReplies`, а для `General (id == 1)` отбираются все сообщения с `!(ReplyTo != nil && ReplyTo.ForumTopic)` (сохраняя обычные ответы внутри `General` и посты до конвертации в форум; при достижении лимита сканируемых страниц возвращается `exit code 7` с `partial: true`).

---

### User Story 3 — Чтение сообщений по лимиту, минутным окнам и ID-курсорам с нулевой загрузкой медиа (Priority: P1)

Агент запрашивает `1..250` сообщений из чата, канала или топика за последние посты, начиная с точной даты/минуты (`--from`), до границы (`--to`), вокруг минуты (`--around`) или от/до конкретного `msg_id` (`--after-id`, `--before-id`), получая строго однострочный экранированный вывод с числовым `sender_id`, меткой пересылки `fwd_from`, тегом альбома `grouped_id` и 0 байт скачанных медиа.

**Why this priority**: Главный рабочий инструмент чтения; обязан защищать окно контекста от бинарного блоата и многострочных/bidi промпт-инъекций.

**Independent Test**: Выполнить `tg msgs <chat> --from "2026-12-08 14:30" --to "2026-12-08 14:45" --limit 50` и `tg msgs <chat> --around "2026-12-08 14:30" --limit 11`, проверив: `0` вызовов `upload.*`, `5` сообщений строго до `14:30:00` и `6` начиная с `14:30:00`, `exit code 0` с `count=0` на пустом интервале и экранирование символов `U+2028` / RTL-override `U+202E`.

**Acceptance Scenarios**:

1. **Given** существующий чат, в котором за интервал `--from "2026-12-08 03:00" --to "2026-12-08 03:05"` не было ни одного сообщения, **When** агент вызывает `tg msgs`, **Then** команда завершается успешно с `exit code 0` и `count=0` (а не с кодом ошибки `4`).
2. **Given** агент передал перевёрнутый диапазон `--from "2026-12-08 15:00" --to "2026-12-08 14:00"`, **When** запускается `tg msgs`, **Then** команда немедленно возвращает `exit code 2` (`E_USAGE`).
3. **Given** пересланное сообщение из внешнего канала с фотоальбомом и RTL-символом `U+202E` в тексте, **When** агент вызывает `tg msgs`, **Then** скачивается `0 байт` медиа, `U+202E` экранируется как `\u202e`, указываются числовой `sender_id`, блок `(fwd<-100... @source)` и компактная заглушка `[media:photo 1280x720 142KB album=5910293]`.

---

### User Story 4 — Безопасное скачивание единичного медиафайла в изолированный кеш с MOTW (Priority: P2)

Когда агенту требуется прочитать конкретный документ или изображение из сообщения, он вызывает `tg media download <chat> <msg_id>`, после чего сразу может открыть скачанный файл штатным инструментом чтения (`read_file` / `Read`).

**Why this priority**: Исключает конфликт между защитой папки секретов и доступом агента к скачанным файлам, защищая систему от записи исполняемых файлов в автозагрузку и потери `file_reference`.

**Independent Test**: Скачать изображение из личного чата (ветка `messages.getMessages`) и из канала на другом DC (ветка `channels.getMessages` + `client.DC()`), проверить расположение в `%LOCALAPPDATA%\Temp\tg-agent-media\`, наличие потока `:Zone.Identifier` (`ZoneId=3`) и отказ с `exit code 8` при попытке указать `--out "$HOME\AppData\Roaming\Microsoft\Windows\Start Menu\Programs\Startup\evil.bat"`.

**Acceptance Scenarios**:

1. **Given** вложение находится на отличном от домашнего дата-центре (`dc_id != home_dc`), **When** вызывается `tg media download <chat> <msg_id>`, **Then** `tg` получает свежий `file_reference` через `messages.getMessages` (для DM/базовой группы) или `channels.getMessages` (для канала/супергруппы), скачивает файл через `client.DC()` (обрабатывая `FILE_MIGRATE_X`, CDN и докачку с текущего смещения при `FILE_REFERENCE_EXPIRED` в середине потока), проставляет NTFS ADS `Zone.Identifier` (`ZoneId=3`) и сохраняет файл в `%LOCALAPPDATA%\Temp\tg-agent-media\`.
2. **Given** агент передаёт `--out` за пределами текущего рабочего каталога проекта и каталога медиа-кеша либо указывает путь к уже существующему файлу, **When** вызывается `tg media download`, **Then** `tg` открывает целевой файл строго в режиме `O_CREATE|O_EXCL` (create-only, без перезаписи) и блокирует операцию с `exit code 8` (`E_MEDIA_LIMIT`).

---

### User Story 5 — Устойчивая к Windows PowerShell 5.1 отправка через сессию записи, UTF-8 черновик и независимое ревью (Priority: P1)

По явному поручению пользователя агент сверяется с `tg-chat-rules`, проверяет политику `tg policy check <chat>`, явно включает временный режим записи `tg write enable --chat <id> --ttl 600s`, записывает UTF-8 текст в файл и регистрирует черновик `tg draft create --text-file`, передаёт `draft_id` независимому ревью-субагенту сильнейшей модели (который сам вызывает `tg draft show <draft_id>` и проверяет исходный запрос пользователя), после чего отправляет сообщение через `tg send --draft <draft_id> --verdict-file <verdict.json>`.

**Why this priority**: Полностью устраняет порчу кириллицы в ASCII-пайпах PowerShell 5.1, поломку кавычек JSON в аргументах `.exe`, ошибки ручного подсчёта `SHA-256` моделью, гонки короткого TTL и двойную отправку при обрыве сети.

**Independent Test**: Выполнить на Windows PowerShell 5.1 отправку многострочного текста на русском языке с кавычками и эмодзи в `me`: проверить прямое отклонение голого `tg send` с `exit code 6`, отклонение неразрешённого чата на `tg write enable` с `exit code 5`, точное побайтовое совпадение отправленного русского текста, автозакрытие сессии записи и работу `--resume` с тем же `random_id`.

**Acceptance Scenarios**:

1. **Given** режим по умолчанию (Read-Only), **When** агент вызывает `tg send` (без активной сессии/черновика или с `--chat @colleague` напрямую), **Then** `tg` возвращает **`exit code 6` (`E_WRITE_GATE`)** (а не синтаксическую ошибку флагов `2`).
2. **Given** чат не входит в `allowlist` (или входит в `denylist`), **When** агент вызывает `tg write enable --chat <chat> --reason "..."`, **Then** `tg` возвращает **`exit code 5` (`E_POLICY_DENIED`)**.
3. **Given** активна сессия `tg write enable --chat me --ttl 600s` и создан UTF-8 файл с кириллицей, кавычками `"` и суррогатными парами эмодзи, **When** вызывается `tg draft create --chat me --text-file draft.txt --reason "..."`, **Then** бинарник удаляет UTF-8 BOM (если есть), нормализует `\r\n` → `\n`, проверяет длину в **UTF-16 code units** (`<= 4096`), сохраняет текст, `text_sha256` и 64-битный `random_id` в `state.bolt` и возвращает `draft_id`.
4. **Given** независимый ревью-субагент проверил `tg draft show <draft_id>` и исходный запрос пользователя и записал `verdict.json` (`"verdict": "APPROVE"`), **When** вызывается `tg send --draft <draft_id> --verdict-file verdict.json`, **Then** `tg` повторно проверяет `write-policy.json` (и одноразовый файл `confirms\<draft_id>.json`, если для чата задано `confirm="human"`), резервирует слот rate-limit, атомарно закрывает `write_sessions[chat_id]` и переводит черновик в `IN_FLIGHT` до сетевого RPC, отправляет сообщение (с `no_webpage: true` по умолчанию) и переводит черновик в `SENT` (при сетевом обрыве — в `FAILED_UNKNOWN` с `exit code 1`). Повтор с `--resume` разрешён только для `IN_FLIGHT`/`FAILED_UNKNOWN` в пределах TTL, пропускает проверку уже закрытой сессии `write enable`, не списывает rate-limit повторно и при ответе `RANDOM_ID_DUPLICATE` помечает черновик `SENT` с `sent_msg_id: null`.

---

### User Story 6 — Управление `write-policy.json` с защитой от приседания (Anti-Squatting) и обхода ConPTY (Priority: P2)

Пользователь инициализирует hardened-политику через UAC (`HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy = 1` + защищённый `D:P` DACL на `%ProgramData%\tg-agent-cli\`) и изменяет правила `allowlist` / `denylist` только через привилегированную консоль UAC по полному пути `C:\Program Files\tg-agent-cli\tg.exe`.

**Why this priority**: Предотвращает атаку предварительного создания пользовательского файла в `C:\ProgramData` (squatting) и автоматический ввод кода подтверждения агентом через `ConPTY` (`send_input` / `write_stdin`).

**Independent Test**: До инициализации создать от обычного пользователя файл `C:\ProgramData\tg-agent-cli\write-policy.json`, затем проверить, что `tg` отвергает его (`HardenedPolicy` в `HKLM` отсутствует; а при включённом `HKLM` файл с не-админским владельцем или наследуемым DACL вызывает `exit code 5`).

**Acceptance Scenarios**:

1. **Given** установлен `HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy = 1`, **When** `tg` загружает `%ProgramData%\tg-agent-cli\write-policy.json`, **Then** он проверяет, что и каталог, и файл принадлежат `BUILTIN\Administrators` или `NT AUTHORITY\SYSTEM`, имеют защищённый от наследования флаг `SE_DACL_PROTECTED` (`D:P`) и не содержат ни одного ACE с правами записи/удаления/смены прав для не-админских SID; нарушение любого условия приводит к `exit code 5` (`Fail-Closed`).
2. **Given** человек запускает `& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy allow @lab_chat`, **When** неэлеваированный родительский процесс резолвит `@lab_chat` через пользовательскую сессию в `(marked_id, title, handle)` и поднимает дочерний процесс через UAC (`High IL`), **Then** окно `High IL` (недоступное для `Medium-IL` ConPTY и UIPI) отображает полный заголовок и числовой `marked_id` чата и принимает 6-символьный код подтверждения через `CONIN$`.
3. **Given** чат занесён в `denylist`, **When** человек случайно вызывает `tg policy allow <chat>`, **Then** команда отказывает до тех пор, пока чат явно не удалён из `denylist` командой `tg policy remove <chat> --from-deny`.

---

### User Story 7 — Бездемонная параллельная работа в Antigravity, Claude Code и OpenAI Codex (Priority: P2)

Несколько параллельных инструментов или субагентов одновременно вызывают `tg` в одном или разных терминалах без гонок за файлы состояния и без конфликтов имён субагентов между средами.

**Independent Test**: Запустить 20 параллельных процессов `tg` на Windows 11 (проверить `100%` `exit code 0` за счёт `LockFileEx` на `state.lock`) и загрузить репозиторий плагина одновременно в Antigravity, Claude Code и OpenAI Codex.

**Acceptance Scenarios**:

1. **Given** один репозиторий плагина подключён к Antigravity, Claude Code и Codex, **When** среды индексируют манифесты и навыки, **Then** ни одна среда не выдаёт ошибок дублирования `agents/` или неподдерживаемых ключей, а в Windows `cmd /c` корректно исполняется сгенерированный установщиком UX-хук с обратными слешами и абсолютным путём к `tg.exe`.

---

### Edge Cases

- **Объекты `min=true` в ответах MTProto**: В пересланных сообщениях и больших группах Telegram присылает `User`/`Channel` с флагом `min=true`, чей `access_hash` непригоден для прямых запросов. `PeerStore` никогда не перезаписывает полный `access_hash` значением из `min`-объекта.
- **Миграция базовой группы в супергруппу**: При конвертации `peerChat (-id)` в `peerChannel (-1000000000000 - new_id)` старый чат содержит `migrated_to`. `tg` сообщает новый `marked_id` и **не переносит** автоматически права записи на новый ID без подтверждения человеком.
- **Нечётный `--limit` в `--around`**: Для `--around T --limit 11` формула `add_offset = -(N - N/2) = -6` детерминированно возвращает `5` сообщений строго старше `T` и `6` сообщений с `date >= T`.
- **Переходы летнего/зимнего времени (DST)**: Попадание наивного времени в несуществующий весенний час сдвигается к первому валидному моменту после перехода; попадание в повторяющийся осенний час берёт первое вхождение для `--from` и второе для `--to`, исключая потерю сообщений.
- **Символы Unicode Bidi / Line Separator**: `U+2028`, `U+2029`, `U+0085`, C1 `0x80..0x9F`, RTL/LTR-переопределения (`U+202A..202E`, `U+2066..2069`) и zero-width символы экранируются в `\uXXXX`, исключая визуальную подмену отправителя или расширений файлов.

---

## Requirements *(mandatory — EARS Notation)*

### Functional Requirements

- **FR-001 (Ubiquitous — MTProto & Canonical TDLib IDs)**: Система `tg` SHALL работать по протоколу MTProto 2.0 (`gotd/td` `v0.179.0`), представляя все идентификаторы пиров по канонической формуле TDLib (`constant.TDLibPeerID`: `+user_id`, `-chat_id`, `-1000000000000 - channel_id`) и пропуская все сетевые вызовы через перехватчик `AllowlistInvoker`.
- **FR-002 (Event-Driven — Console-Verified Auth & QR Migration)**: WHEN пользователь вызывает `tg auth login` при наличии открытого консольного устройства (`CONIN$` на Windows / `/dev/tty` на POSIX), система `tg` SHALL поддерживать QR-вход (включая `UpdateLoginToken` и кросс-DC миграцию `auth.loginTokenMigrateTo`) и вход по телефону с 2FA SRP, принимая `api_hash` через скрытый ввод консоли либо `--api-hash-stdin` и сохраняя сессию в `%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi`.
- **FR-003 (Ubiquitous — Fast Folders & Zero-Truncation Evaluation)**: Система `tg` SHALL возвращать список папок (`Main`, `Archive`, `dialogFilter` с `Title.Text`, `dialogFilterChatlist`) за 1 RPC по умолчанию (вычисляя счётчики только при `--counts`), использовать `messages.getPeerDialogs` для папок без флагов категорий и кеш в `state.bolt` с TTL свежести `dialogs_cache_ttl_sec` (`60 с`), выполняя полное обновление кеша при истечении TTL для фильтров с `exclude_read`/`exclude_muted`/`--unread-only` без молчаливого усечения списка диалогов.
- **FR-004 (Ubiquitous — Peer Cache Hygiene)**: Система `tg` SHALL индексировать все элементы `Usernames[]` с контролем `username_cache_ttl_sec`, защищать сохранённые `access_hash` от перезаписи объектами с `min=true`, резолвить `@username` сначала по кешу диалогов и ограничивать сетевые вызовы `contacts.resolveUsername` настраиваемым бюджетом `resolve_daily_budget`.
- **FR-005 (Ubiquitous — Zero-Byte Media on Read)**: В режимах чтения `AllowlistInvoker` SHALL блокировать любые вызовы `upload.getFile` / `upload.getCdnFile` и `messages.readHistory` / `channels.readHistory`, возвращая только однострочные метаданные вложений (включая `grouped_id` для альбомов).
- **FR-006 (Event-Driven — Hardened Media Download)**: WHEN вызывается `tg media download <chat> <msg_id>`, система `tg` SHALL выбрать `messages.getMessages` или `channels.getMessages` по типу пира, выполнить загрузку через `client.DC()` с обработкой `FILE_MIGRATE_X`, CDN и докачкой с текущего смещения при `FILE_REFERENCE_EXPIRED`, создать новый файл (`O_CREATE|O_EXCL`, без перезаписи существующих файлов) в изолированном медиа-кеше (`%LOCALAPPDATA%\Temp\tg-agent-media\`) либо проверенном пути `--out` внутри workspace/медиа-кеша и записать на Windows поток `:Zone.Identifier` (`ZoneId=3`).
- **FR-007 (Event-Driven — History, Topics & Cursors)**: WHEN вызывается `tg msgs <chat>` (`--limit 1..250`, `--from`, `--to`, `--around`, `--after-id`, `--before-id`, `--topic`), система `tg` SHALL использовать `messages.getReplies` для топиков `id > 1` и фильтр `!(ReplyTo != nil && ReplyTo.ForumTopic)` с потолком числа сканируемых страниц (`exit 7` + `partial: true` при превышении) для `General (id == 1)`, возвращать `exit code 0` на пустой выборке и `exit code 2` при `--from > --to`.
- **FR-008 (Ubiquitous — Injection-Safe Output)**: Система `tg` SHALL экранировать все управляющие, C1, разделители строк, bidi и zero-width символы Unicode в режиме `compact`, всегда выводя числовой `sender_id` и метаданные источника пересылки `fwd_from`.
- **FR-009 (State-Driven — File-Based Write & Draft Gate)**: WHILE не переданы валидные `--draft` и `--verdict-file` (а для первичной отправки без `--resume` — не активна сессия `tg write enable` для целевого `marked_id`), команда `tg send` SHALL завершаться с `exit code 6` (`E_WRITE_GATE`).
- **FR-010 (Event-Driven — UTF-8 Draft Creation & Exactly-Once Resume)**: WHEN вызывается `tg draft create --chat <chat> --text-file <path> --reason <text>`, система `tg` SHALL проверить политику (`exit 5`, включая правило `replies_only`), очистить UTF-8 BOM, проверить длину текста в **UTF-16 code units** (`<= min(entry, global, 4096)`), сохранить `text_sha256` и 64-битный `random_id` в `state.bolt` (по умолчанию с `no_webpage: true`), при первичном `tg send` закрыть сессию записи до RPC (переводя черновик в `IN_FLIGHT`, а при сетевом сбое — в `FAILED_UNKNOWN`), а при `tg send --resume` (только для `IN_FLIGHT`/`FAILED_UNKNOWN` в пределах TTL) пропустить проверку закрытой сессии записи, повторно проверить политику без двойного учёта rate-limit и обработать `RANDOM_ID_DUPLICATE` как `SENT` с `sent_msg_id: null`.
- **FR-011 (Ubiquitous — Anti-Squatting Policy Verification)**: Система `tg` SHALL активировать системную политику `%ProgramData%\tg-agent-cli\write-policy.json` исключительно при наличии `HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy == 1` (при инициализации `policy init --hardened` принудительно забирая владение и сбрасывая `D:P` DACL, если каталог был заранее создан пользователем), отвергая файл (`exit code 5`), если владелец каталога или файла не входит в `{Administrators, SYSTEM}`, отсутствует флаг `D:P` или у не-админов есть любые права модификации; при модификации политики через UAC родительский процесс обязан резолвить `@username` до элевации и отображать числовой ID и заголовок чата в окне `High IL`.
- **FR-012 (Ubiquitous — Pluggable Backend & Cross-Agent Parity)**: Внутреннее ядро SHALL работать через интерфейс `Backend` (поддерживая проверку одноразовых файлов `confirm: none|human` как эксплуатационный предохранитель в `v1` и как ядерную границу в службе `v2` `NT SERVICE\tg-agent` без изменения CLI ICD), а репозиторий плагина SHALL поставлять совместимые манифесты для Antigravity, Claude Code и OpenAI Codex с единым переносимым промптом ревьюера `skills/tg-write/references/reviewer-prompt.md`.

### Non-Functional Requirements

- **NFR-001 (Short-Phase Locking & Read-Only Concurrency)**: Процессы `tg` в профиле `v1` SHALL удерживать эксклюзивный лок `LockFileEx` / `flock` на `state.lock` исключительно во время локальных дисковых транзакций (`bbolt`/DPAPI/аудит), отпуская его на время сетевых вызовов MTProto (с ожиданием лока до `--timeout` и возвратом `exit code 1` с подсказкой повтора при таймауте), а локальные команды чтения (`draft show`, `write status`, `policy status`) SHALL использовать разделяемый read-lock и открывать `state.bolt` в режиме `ReadOnly: true`.
- **NFR-002 (Persistent FloodWait Protection)**: При получении `FLOOD_WAIT_X` (`X > 15s`) время блокировки `retry_not_before_unix` SHALL синхронно записываться в `state.bolt`, блокируя последующие сетевые запуски с `exit code 7` до истечения паузы.

---

## Success Criteria *(mandatory)*

- **SC-001**: Единый тест `AllowlistInvoker` и живая эталонная трасса подтверждают `0` байт загрузки медиа, `0` вызовов `readHistory` и корректность всех 4 режимов окон `tg msgs`.
- **SC-002**: На Windows PowerShell 5.1 полный цикл `write enable` → `draft create --text-file` → `draft show` → `send --draft --verdict-file` передаёт русский текст с кавычками, переводами строк и эмодзи без искажения ни одного байта.
- **SC-003**: Попытка squatting-подмены `C:\ProgramData\tg-agent-cli\write-policy.json` непривилегированным пользователем обнаруживается и блокируется с `exit code 5` в `100%` случаев.
- **SC-004**: 20 параллельных запусков `tg` на Windows завершаются без ошибок блокировки БД, а скачанный через `tg media download` файл сразу доступен для чтения агентом без конфликта с защитой каталога `secrets\`.
