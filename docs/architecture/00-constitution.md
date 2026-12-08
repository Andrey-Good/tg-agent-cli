# `tg-agent-cli` Constitution (Rev 2)

- **RFD / Spec Status**: `review`
- **Baseline Framework**: `github/spec-kit` `v1.4.9` (`templates/constitution-template.md`) + Google Design Docs Non-Goals + CMU SEI ATAM + AWS Lightweight Formal Methods (`10.1145/2699417`)

---

## Core Principles

### I. Нулевой трафик медиа по умолчанию и чистота контекста (NON-NEGOTIABLE)
Любая операция чтения папок, чатов, топиков, метаданных чата или истории сообщений ОБЯЗАНА передавать **0 байт бинарного содержимого медиафайлов** (фотографий, видео, голосовых сообщений, кружков, стикеров, документов и встроенных миниатюр `PhotoStrippedSize`). Вложения отображаются исключительно компактными однострочными дескрипторами метаданных. Загрузка байтов файла допускается только при явном вызове `tg media download <chat> <msg_id>` в изолированный каталог кеша вне директории секретов. Вывод по умолчанию (`compact`) экранирует все управляющие, двунаправленные (bidi) и невидимые Unicode-символы в одну строку на запись.

### II. Read-Only по умолчанию и файловый двухфазный конвейер записи (NON-NEGOTIABLE)
Каждый запуск `tg` по умолчанию находится в состоянии **Read-Only**. Единственная операция модификации удалённого состояния в Telegram (`tg send`) жёстко блокируется кодом (`exit code 6` или `5`), если последовательно не выполнены все условия:
1. Целевой чат (по неизменяемому числовому `marked_id`) разрешён в `write-policy.json` (`allowlist`) и не заблокирован в `denylist`.
2. Явно активирована ограниченная по времени сессия записи для этого чата (`tg write enable --chat <chat> --ttl ...`).
3. Сформирован зафиксированный черновик (`tg draft create --chat <chat> --text-file <utf8_file> --reason ...`), для которого сам бинарник вычислил `SHA-256`, проверил длину в UTF-16 code units и сохранил детерминированный `random_id`.
4. Передан файл вердикта (`--verdict-file`) от независимого ревью-субагента сильнейшей модели со статусом `"APPROVE"` и совпадающим `draft_id` и `draft_sha256`.
5. Перед сетевым вызовом `messages.sendMessage` активная сессия записи автоматически закрывается (auto-relock), черновик переводится в `IN_FLIGHT`, а результат фиксируется в `audit.jsonl`.

### III. Эпистемическая честность границ безопасности (Zero Security Theater)
Архитектура строго разделяет **эксплуатационные предохранители (guardrails)** и **ядерные границы безопасности ОС (security boundaries)**:
- В базовом однопользовательском профиле **`v1` (Local One-Shot, `Medium IL`)** агент и `tg.exe` исполняются под одним `User SID`. Поэтому `write-policy.json` (даже защищённый Admin ACL в `%ProgramData%`), сессии `write enable`, ревью черновика и UX-хуки среды защищают от **ошибочных действий, галлюцинаций, потери кодировки и непрямых манипуляций в рамках штатного использования CLI**, но **не претендуют** на защиту от злонамеренного shell-пейлоада, извлекающего `session.dpapi` через Win32 DPAPI или компилирующего собственный клиент.
- Настоящая граница безопасности против произвольного кода в `Medium IL` достигается только выносом хранения ключа сессии и проверки политики в отдельный субъект ОС — профиль расширения **`v2` (`NT SERVICE\tg-agent`)**, поддерживаемый через интерфейс `internal/backend.Backend`.
- Хуки агентных сред (`PreToolUse`) всегда документируются исключительно как **рекомендательные UX-предохранители (advisory UX guardrails)**, а не как криптографическая или системная защита.

### IV. Сохранность пользовательского аккаунта и отсутствие побочных эффектов
Инструмент ОБЯЗАН беречь пользовательский аккаунт от антифрод-блокировок Telegram и не искажать состояние клиента пользователя:
- Никогда не вызывать `messages.readHistory` / `channels.readHistory` при чтении сообщений.
- Сериализовать локальные операции чтения/записи `state.bolt` и `session.dpapi` короткими фазами `LockFileEx`/`flock` на `state.lock` (отпуская блокировку на время сетевых вызовов MTProto и открывая чисто локальные чтения в режиме `ReadOnly: true` с разделяемым локом), защищая полноценные `access_hash` от перезаписи урезанными (`min=true`) объектами.
- Резолвить `@username` в первую очередь по локальному кешу диалогов с TTL, ограничивая сетевые вызовы `contacts.resolveUsername` настраиваемым суточным бюджетом.
- Сохранять состояние разомкнутого `FloodWait` circuit breaker в `state.bolt` между вызовами CLI, мгновенно отклоняя запросы с `exit code 7` до истечения окна ожидания Telegram.

### V. Изоляция секретов от рабочего каталога и медиа-кеша
Ключ сессии MTProto (`auth_key`) и `api_hash` хранятся строго вне git-репозиториев в подкаталоге `%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi`, зашифрованном через **Windows DPAPI (`CryptProtectData`, `CRYPTPROTECT_UI_FORBIDDEN`)** (на macOS — Keychain; на Linux — SecretService / `0600` файл в `~/.config/tg-agent-cli/secrets/`). Скачанные медиафайлы размещаются в **отдельном несекретном каталоге** (`%LOCALAPPDATA%\Temp\tg-agent-media\`), чтобы агент мог безопасно читать запрошенные вложения, никогда не обращаясь к каталогу `secrets\`.

### VI. Минимализм (YAGNI) и CLI-First прогрессивное раскрытие
В систему не добавляются фоновые демоны, полиглот-скрипты, подделываемые тем же пользователем HMAC-цепочки или постоянные MCP-серверы, пока задача решается простым атомарным механизмом. Интеграция со всеми тремя средами строится через `tg` и прогрессивные `skills/*/SKILL.md` (`0` токенов накладных расходов вне задач Telegram).

### VII. Единый `AllowlistInvoker` и верификация на живых эталонных трассах
Безопасность чтения обеспечивается единым перехватчиком уровня TL (`AllowlistInvoker`), проверяющим конструктор каждого исходящего RPC по белому списку режима. Нетривиальная семантика пагинации MTProto проверяется не только на синтетических моках, но и на записанных эталонных (golden) ответах реального сервера Telegram.

---

## Hard Non-Goals Firewall (Анти-разрастание объёма)

Следующие функции **запрещены к реализации** в `tg-agent-cli`:
1. **Никакого Telegram Bot API и вебхуков** — только пользовательский MTProto 2.0.
2. **Никакой фоновой синхронизации истории и встроенного движка TDLib** — только точечные запросы по команде.
3. **Никакого Medium-IL фонового демона в `v1`** — только одноразовый процесс с `LockFileEx` и `state.bolt` (фоновый процесс допускается только в `v2` как полноценная системная служба `NT SERVICE\tg-agent` с изоляцией SID).
4. **Никаких деструктивных и административных методов в бинарнике** — запрещены `deleteMessages`, `deleteHistory`, `deleteAccount`, `editBanned`, `editAdmin`, смена 2FA, массовые инвайты и сброс чужих сессий. Единственный метод записи — `messages.sendMessage`.
5. **Никакого чтения `tdata` Telegram Desktop**, никаких интерактивных ncurses/TUI и никакого MCP-сервера.

---

## Целевые архитектурные бюджеты (Pre-Implementation Design Targets)

*Эпистемическое примечание*: численные пороги латентности и памяти ниже являются **целевыми проектными ориентирами до реализации**, подлежащими инструментальному замеру на целевом хосте Windows 11 при включённом Windows Defender; оценка токенов рассчитана аналитически по плотности BPE (`~3.6–4.0` байт латиницы / `~2.0–2.5` символов кириллицы на токен).

| Атрибут качества (ISO/IEC 25010) | Сценарий | Проектный ориентир (Design Target) |
|---|---|---|
| **Латентность локальных команд** | Команды без выхода в сеть (`tg write status`, `tg policy check`, `tg hook pre-tool-use`) с учётом запуска процесса Windows | Целевой ориентир `< 100 мс` (подлежит бенчмарку на хосте с Defender) |
| **Латентность сетевого чтения (`v1` One-Shot)** | Полный цикл `tg msgs <chat> --limit 20` (чтение `session.dpapi` + TCP/TLS рукопожатие MTProto + 1 RPC) | Ожидаемый диапазон `~300–900 мс` при тёплом DNS/сети (`< 10%` времени одного шага рассуждения LLM) |
| **Экономия контекста LLM** | Вывод `tg msgs <chat> --limit 20` в режиме `compact` (текстовые сообщения средней длины ~120 симв.) | Расчётный бюджет `<= 900 токенов` (`0 токенов` в простое без активации навыка) |
| **Сетевая бережливость** | Объём загрузки медиафайлов при любом вызове `folders`, `chats`, `topics`, `info`, `msgs` | Строго **`0 байт`** (`0` вызовов `upload.getFile` / `upload.getCdnFile`) |
| **Безопасность отказа (Fail-Closed)** | Повреждённый, отсутствующий или не прошедший проверку владельца/DACL файл `write-policy.json` | `100%` отказ на `tg write enable`, `tg draft create` и `tg send` с `exit code 5` |

---

## Таблица исполняемых инвариантов (AWS Lightweight Formal Methods)

| ID | Формальное утверждение инварианта | Класс | Обязательный автотест верификации |
|---|---|---|---|
| `INV-ALLOW-01` | Единый перехватчик `AllowlistInvoker` разделяет 4 режима: `ModeAuth` (`auth.*`, `account.getPassword`, `help.getConfig`), `ModeRead` (чистые `get*`/`resolveUsername` без `upload.*` и без `readHistory`), `ModeMediaDownload` (`ModeRead` + `upload.getFile`, `upload.getCdnFile`, `upload.getCdnFileHashes`, `upload.reuploadCdnFile`, кросс-DC `auth.exportAuthorization`/`importAuthorization`, `help.getCdnConfig`) и `ModeSend` (`messages.sendMessage` только с `AuthorizedSendTicket`), возвращая типизированную ошибку `ErrDisallowedTLMethod` (никогда не `panic`) на любой иной конструктор TL. | Safety | `internal/mtproto/allowlist_invoker_test.go`: табличный тест по всем 4 режимам, конструкторам TL и корпусу всех типов `MessageMedia*`. |
| `INV-HIST-01` | Запрос `tg msgs` для `N ∈ [1, 250]` корректно обрабатывает `--from`, `--to`, `--around` (`add_offset = -(N - N/2)`), `--after-id` (`add_offset = -batch` + `id > A`, устойчиво к удалённому `A`), `--before-id` и `--topic` (`messages.getReplies` для `id > 1`; предикат `!(ReplyTo != nil && ReplyTo.ForumTopic)` с лимитом сканируемых страниц и `partial=true` + `exit 7` для `General id == 1`), без пропусков, дубликатов и хвостов `date < T_from`. | Correctness | `internal/history/history_prop_test.go` (включая удалённый `after_id` и ответы в `General`) + `history_golden_test.go` (санитизированная живая TL-трасса). |
| `INV-HIST-02` | Пустое окно выборки в существующем чате возвращает `exit code 0` (`count=0`); `--from > --to` возвращает `exit code 2`; минутная верхняя граница `--to "HH:MM"` включает `:59`; неоднозначное время осеннего перевода DST интерпретируется консервативно-включающе (`--from` по первому вхождению, `--to` по второму). | Correctness | `internal/timeparse/window_tz_dst_test.go`: покрытие пустых окон, инверсии и переходов DST (`America/New_York`, `Europe/Berlin`, `+05:00`). |
| `INV-FOLDER-01` | `tg folders` без `--counts` делает ровно `1` RPC (`messages.getDialogFilters`) и читает `Title.Text`; папки только с явными пирами используют `messages.getPeerDialogs`; категорийные папки соблюдают `dialogs_cache_ttl_sec` (выполняя полный рефреш при `exclude_read`/`exclude_muted`/`--unread-only` после истечения TTL, чтобы не скрывать смену статуса старых чатов) и никогда не обрезают список молча (`exit 7` + `partial=true` при `FLOOD_WAIT`). | Correctness | `internal/folders/evaluator_test.go`: проверка fast-path `getPeerDialogs`, истечения TTL для `exclude_read`/`exclude_muted` и отказа от тихого усечения. |
| `INV-PEER-01` | `marked_id` строго следует формуле TDLib (`constant.TDLibPeerID`: `+user_id`, `-chat_id`, `-1000000000000 - channel_id`); объект с `min=true` никогда не затирает полный `access_hash` в `state.bolt`; индексируются все элементы `Usernames[]` с контролем `username_cache_ttl_sec` и фиксацией миграции `Chat -> Supergroup`. | Correctness | `internal/peers/peer_store_test.go`: проверка 6..12-значных `channel_id`, отсутствия коллизий с `peerChat`, флага `Min` и истечения TTL юзернейма. |
| `INV-LOCK-01` | Блокировка `state.lock` удерживается **только** на время локальных дисковых транзакций (`bbolt`/DPAPI/аудит) и освобождается перед сетевыми RPC (ожидание равно `--timeout`, таймаут возвращает `exit code 1` с подсказкой повтора); локальные чтения (`draft show`) используют разделяемый лок и `ReadOnly: true`, обеспечивая `100%` прохождение 20 параллельных процессов `tg`. | Concurrency | `internal/storage/multiprocess_lock_test.go`: параллельный запуск 20 процессов `tg` с искусственной сетевой задержкой `500 мс` и проверкой `ReadOnly` чтения. |
| `INV-POLICY-01` | Hardened-режим политики активируется **только** при `HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy == 1` (при инициализации перехватывая владение и сбрасывая `D:P` DACL, если каталог был заранее создан пользователем); загрузчик отвергает политику (`exit code 5`), если владелец каталога/файла $\notin \{\text{Administrators}, \text{SYSTEM}\}$, нет `D:P` или есть не-админские write/DELETE/WDAC/WO ACE. | Safety & Anti-Squat | `internal/policy/acl_verify_windows_test.go` + `precedence_test.go`: симуляция pre-squatted каталога и слабых ACE. |
| `INV-WRITE-01` | `tg draft create --text-file` очищает BOM, проверяет длину в **UTF-16 code units** (`<= min(entry, global, 4096)`), сохраняет `SHA-256` и 64-битный `random_id`. Первичный `tg send` закрывает `write_sessions[chat_id]` и переводит черновик `STAGED -> IN_FLIGHT` до RPC (при сбое сети — `FAILED_UNKNOWN`); `--resume` допускается только для `IN_FLIGHT`/`FAILED_UNKNOWN` в пределах TTL без повторной проверки `write_sessions` и без двойного списания rate-limit, а при `RANDOM_ID_DUPLICATE` фиксирует `SENT` с `sent_msg_id: null`. | Safety & Exactly-Once | `internal/writegate/draft_send_fsm_test.go`: UTF-16 суррогаты, гонка параллельных `send`, сетевой обрыв → `--resume` и ответ `RANDOM_ID_DUPLICATE`. |
| `INV-MEDIA-01` | `tg media download` использует `messages.getMessages` для DM/групп и `channels.getMessages` для каналов, докачивает с текущего смещения при `FILE_REFERENCE_EXPIRED`, создаёт `--out` строго с `O_CREATE\|O_EXCL` (без перезаписи существующих файлов) внутри workspace или медиа-кеша (`exit code 8` при нарушении) и записывает на Windows ADS `:Zone.Identifier` (`ZoneId=3`). | Safety | `internal/media/downloader_test.go`: ветвление RPC, mid-stream resume, отказ на существующем файле `O_EXCL` и проверка `:Zone.Identifier`. |
| `INV-SANITIZE-01` | Рендерер `compact` экранирует ASCII `0x00..0x1F`/`0x7F`, C1 `0x80..0x9F`, `U+0085`, `U+2028`, `U+2029`, bidi-управление (`U+061C`, `U+200E/F`, `U+202A..E`, `U+2066..9`) и zero-width символы (`U+200B..D`, `U+2060`, `U+FEFF`), всегда печатая числовой `sender_id` и источник пересылки `fwd_from`. | Injection Hygiene | `internal/cli/compact_escape_test.go`: фаззинг строками с RTL-override, переносами параграфов и ANSI-последовательностями. |
| `INV-SECRET-01` | `api_hash` и `auth_key` не хранятся на диске в открытом виде, не принимаются через CLI-флаги, не попадают в `stdout`/`stderr`/`audit.jsonl` и блокируются исходящим DLP-фильтром при создании черновика (`exit code 6`). | Confidentiality | `internal/secretstore/redaction_test.go`: инспекция всех файлов состояния и попытка создать черновик с `api_hash`. |
| `INV-FLOOD-01` | При `FLOOD_WAIT_X` (`X > 15s`) метка `retry_not_before_unix` синхронно сохраняется в `state.bolt`, и следующий запуск `tg` немедленно завершается с `exit code 7` (`retry_after_sec`) без открытия сетевого соединения к Telegram. | Anti-Ban | `internal/mtproto/flood_persist_test.go`: два последовательных запуска клиента при активном окне `FLOOD_WAIT_90`. |

---

## Governance

1. Настоящая Конституция имеет высший приоритет над кодом, файлами `SKILL.md` и планами задач.
2. Ослабление принципов `NON-NEGOTIABLE` (`I`, `II`), подмена честной модели угроз `III` или изменение замороженных кодов выхода и схем в [`03-cli-and-policy-icd.md`](./03-cli-and-policy-icd.md) требует обновления MADR в [`05-adrs.md`](./05-adrs.md) и явного согласования с пользователем.

**Version**: `0.2.0` | **Ratified**: `2026-12-08` | **Last Amended**: `2026-12-08`
