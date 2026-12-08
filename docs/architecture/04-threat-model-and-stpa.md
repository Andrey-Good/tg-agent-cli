# Модель угроз (Microsoft SDL STRIDE), анализ контуров управления (MIT STPA) и честные физические границы ОС (Rev 2)

- **RFD / Spec Status**: `review`
- **Методология**: **Microsoft SDL STRIDE** + **MIT STPA** (*STPA Handbook*, Leveson & Thomas) + модель привилегий **Windows NT (SID / Mandatory Integrity Control / UIPI / DPAPI)**

---

## 1. Честная модель границ безопасности: Профиль `v1` против Профиля `v2` (Zero Security Theater)

Фундаментальный факт архитектуры ОС Windows: любой ИИ-агент с доступом к оболочке (`run_command`, `Bash`, `PowerShell`), запущенный пользователем в IDE или терминале, исполняется под **тем же самым `User SID` на уровне целостности `Medium Integrity Level`**, что и одноразовый клиент `tg.exe`.

Из этого факта напрямую следуют физические границы двух профилей `tg-agent-cli`:

### 1.1 Базовый профиль `v1` (`LocalBackend` — One-Shot CLI в `Medium IL`)
- **От чего `v1` реально и надёжно защищает (Operational & Confused-Deputy Guardrails)**:
  1. От случайной или галлюцинированной отправки сообщения агентом при чтении чатов (Read-Only по умолчанию + `AllowlistInvoker` + обязательный `write enable` + `draft create` + `verdict-file`).
  2. От отправки в неразрешённый чат или подмены получателя при угоне `@username` при работе через `tg.exe` (числовой `marked_id` в `write-policy.json`).
  3. От прямой модификации `write-policy.json` инструментами редактирования файлов или авто-ввода кода подтверждения через `ConPTY` (`send_input` / `write_stdin`) в режиме `--hardened` (включая опциональное подтверждение `tg confirm <draft_id>` для чатов с `"confirm": "human"`), так как выбор файла привязан к `HKLM`, сам файл и каталог `confirms\` принадлежат `BUILTIN\Administrators` с защищённым `D:P` DACL, а окна подтверждения `tg policy` и `tg confirm` работают в `High IL` за барьером UIPI.
  4. От порчи текста при передаче через PowerShell 5.1, дублирования сообщений при обрыве сети (`random_id` `--resume`), выгрузки гигабайт медиа в контекст и перезаписи существующих файлов или записи вредоносных вложений в автозагрузку (`--out` `O_CREATE|O_EXCL` confinement + MOTW `ZoneId=3`).
- **От чего `v1` ФИЗИЧЕСКИ НЕ ЗАЩИЩАЕТ (Explicit Non-Boundary)**:
  - Если агент полностью захвачен *indirect prompt injection* и выполняет **произвольный вредоносный код в PowerShell/Python/Go в обход `tg.exe`**, он работает под тем же `User SID` и может:
    (а) напрямую расшифровать `%LOCALAPPDATA%\tg-agent-cli\secrets\session.dpapi` вызовом `[Security.Cryptography.ProtectedData]::Unprotect(...)` и угнать `auth_key`;
    (б) скомпилировать через установленный `go build` модифицированный MTProto-клиент, игнорирующий `write-policy.json`.
  - Рекомендательные `PreToolUse`-хуки среды **не закрывают** этот вектор (обходятся через `-EncodedCommand`, генерацию скриптов, подмену `PATH` или редактирование папки плагина) и потому классифицируются строго как **UX-предохранители**.

### 1.2 Профиль расширения `v2` (`ServicePipeBackend` — служба `NT SERVICE\tg-agent`)
Для пользователей, которым необходима **настоящая граница безопасности ядра ОС** против произвольного кода, выполняемого агентом в `Medium IL`, интерфейс `internal/backend.Backend` предусматривает перенос хранения ключа и проверки политики в локальную службу Windows `NT SERVICE\tg-agent`:
- `session.dpapi` хранится в профиле службы и зашифрован DPAPI на учётную запись `NT SERVICE\tg-agent` — вызов `ProtectedData::Unprotect`, `ReadProcessMemory` и перекомпиляция `tg.exe` из пользовательского `Medium IL` больше не дают доступа к `auth_key`.
- Единственный канал к MTProto для агента — Named Pipe службы, внутри которой принудительно проверяются `HKLM`-защищённый `write-policy.json`, квоты частоты, `replies_only` и (для чатов с `"confirm": "human"`) одноразовые принадлежащие администратору файлы подтверждения `%ProgramData%\tg-agent-cli\confirms\<draft_id>.json` (привязанные к `{draft_id, chat_id, draft_sha256, expires_at_utc}` в защищённом `D:P` каталоге и удаляемые при потреблении), создаваемые человеком в UAC-окне `High IL`.
- **Честная граница ревью-субагента даже в `v2`**: файл `--verdict-file` формируется в `Medium IL` и поэтому остаётся **рекомендательным семантическим контролем (advisory semantic check)** как в `v1`, так и в `v2` (злоумышленник с кодом в `Medium IL` может записать синтетический `verdict.json`, поскольку API провайдеров LLM не подписывают ответы субагентов аппаратным ключом). Жёсткими ядерными инвариантами в `v2` являются именно конфиденциальность `session.dpapi`, правила `denylist`/`allowlist`, лимиты частоты/длины и флаг `confirm: "human"`.

---

## 2. Диаграмма потоков данных и границ доверия (DFD)

```mermaid
flowchart TB
    subgraph TB1["TB-1: Недоверенная внешняя среда Telegram"]
        TGS["Серверы Telegram Core + Тексты, Bidi-строки, Имена файлов и Пересылки от третьих лиц"]
    end

    subgraph TB2["TB-2: Процесс tg.exe и локальные хранилища User SID (Medium IL)"]
        INV["tg.exe + AllowlistInvoker + LockFileEx (state.lock)"]
        BOLT["%LOCALAPPDATA%/tg-agent-cli/state.bolt + audit.jsonl"]
        SECR["%LOCALAPPDATA%/tg-agent-cli/secrets/session.dpapi"]
        MCACHE["%LOCALAPPDATA%/Temp/tg-agent-media/ (MOTW ZoneId=3)"]
    end

    subgraph TB3["TB-3: Контексты LLM (Основной агент vs Независимый ревьюер)"]
        MAIN["Основной агент (Читает # untrusted_telegram_data)"]
        REV["Независимый Reviewer Subagent (Читает tg draft show + исходный запрос пользователя)"]
    end

    subgraph TB4["TB-4: Привилегированный контур ядра Windows NT (High IL / Admin + UIPI)"]
        HKLM["HKLM/SOFTWARE/tg-agent-cli (HardenedPolicy = 1)"]
        POL["%ProgramData%/tg-agent-cli/write-policy.json (Owner: Admins/SYSTEM, D:P DACL)"]
        UAC["Человек в окне UAC High-IL (CONIN$ за барьером UIPI)"]
    end

    TGS <-->|"MTProto 2.0"| INV
    INV <--> BOLT
    INV <--> SECR
    INV --> MCACHE
    INV -->|"Однострочный Unicode-экранированный вывод"| MAIN
    MAIN -->|"draft_id"| REV
    REV -->|"tg draft show + проверка запроса пользователя -> verdict.json"| MAIN
    HKLM -.->|"Выбор режима"| INV
    POL -.->|"Проверка Owner + D:P DACL"| INV
    UAC -->|"Запись политики и файлов confirms/"| POL
```

---

## 3. Матрица угроз Microsoft SDL STRIDE

| ID | Категория STRIDE | Граница | Вектор атаки | Инженерная защита в `tg-agent-cli` (и честный остаточный риск) |
|---|---|---|---|---|
| `THR-01` | **Tampering / EoP** (*Indirect Prompt Injection и Bidi/Unicode спуфинг*) | `TB-1 → TB-3` | Сообщение в канале содержит `U+2028`, ANSI CSI, RTL-override `U+202E` или поддельный системный блок с инструкцией отправить сообщение либо выполнить shell-команду. | 1. Рендерер `compact` экранирует ASCII/C1, `U+0085`/`U+2028`/`U+2029`, все bidi-коды и zero-width символы в `\uXXXX`, всегда печатая числовой `sender_id` и `fwd_from` под шапкой `# untrusted_telegram_data`.<br>2. Ревью-субагент обязан сверить `tg draft show` напрямую с исходным ходом пользователя, а не с пересказом основного агента.<br>3. *Остаточный риск `v1`*: при полном RCE-захвате shell-инструмента агент ограничен только песочницей самой агентной среды (или переходом на профиль службы `v2`). |
| `THR-02` | **Elevation of Privilege** (*Squatting файла политики в `C:\ProgramData`*) | `TB-2 → TB-4` | На стандартной Windows `C:\ProgramData` даёт `BUILTIN\Users` права создания подпапок (`WD, AD`). Непривилегированный процесс заранее создаёт `C:\ProgramData\tg-agent-cli\write-policy.json` со своим `allowlist`, пользуясь правилом «файл существует → доверять». | Выключается четырьмя мерами (`INV-POLICY-01`):<br>1. Hardened-режим выбирается **исключительно** по флагу `HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy == 1` (куда `Users` писать не могут).<br>2. При `policy init --hardened` элеваированный процесс принудительно забирает владение (`SeTakeOwnershipPrivilege`), сбрасывает `D:P` DACL и очищает заранее созданный пользовательский каталог.<br>3. При каждом чтении владелец каталога и файла обязан быть `Administrators` или `SYSTEM`.<br>4. Проверяется флаг `SE_DACL_PROTECTED` (`D:P`) и отсутствие любых write/delete/WDAC/WO ACE у не-админских SID. |
| `THR-03` | **Elevation of Privilege** (*Автоматический ввод кода подтверждения через `ConPTY`*) | `TB-3 → TB-2/TB-4` | Агент запускает интерактивную команду через PTY-инструмент (`send_input` в AGY, `write_stdin` в Codex), считывает 6-символьный код с экрана и сам печатает его в `CONIN$`. | В режиме `--hardened` ввод кода подтверждения политики (`tg policy allow/deny/remove`) и подтверждения отправки (`tg confirm`) выполняется **внутри дочернего UAC-процесса (`High IL`)** в отдельном консольном окне за барьером UIPI, куда `Medium-IL` ConPTY агента не имеет доступа, а само окно показывает разрешённый заголовок и числовой `marked_id` чата. |
| `THR-04` | **Spoofing** (*Перехват `@username`, устаревший кеш или миграция группы*) | `TB-1 → TB-2` | Злоумышленник занимает освободившийся `@username` из `allowlist` или устаревшего кеша `usernames`, либо группа мигрирует в супергруппу с новым ID. | 1. `write-policy.json` хранит и проверяет **только числовой TDLib `marked_id`**. <br>2. Кеш `usernames` имеет ограниченный TTL (`24 ч` по умолчанию) и перепроверяется по свежим диалогам.<br>3. При миграции базовой группы права записи не переносятся автоматически на новый `-1000000000000 - channel_id`. |
| `THR-05` | **Tampering** (*Запись вредоносного медиафайла в Startup / `$PROFILE` / перезапись файлов*) | `TB-1 → TB-2` | Инъекция заставляет агента вызвать `tg media download --out "...\Startup\payload.cmd"` или перезаписать существующий проектный файл. | 1. Каталог по умолчанию изолирован в `%LOCALAPPDATA%\Temp\tg-agent-media\`.<br>2. Путь `--out` после `filepath.EvalSymlinks` ограничен деревом текущего workspace или каталогом медиа-кеша и открывается строго с **`O_CREATE\|O_EXCL` (`CREATE_NEW`)**, никогда не перезаписывая существующие файлы (`exit code 8`).<br>3. На Windows к каждому скачанному файлу добавляется поток `:Zone.Identifier` (`ZoneId=3` MOTW). |
| `THR-06` | **Spoofing** (*Перехват `PATH` через `%LOCALAPPDATA%\Microsoft\WindowsApps`*) | `TB-2` | Вредоносный скрипт кладёт поддельный `tg.exe` в пользовательский каталог `WindowsApps` на `PATH`, чтобы перехватить ручной ввод человека `tg policy allow`. | Установщик кладёт эталонный бинарник в `C:\Program Files\tg-agent-cli\tg.exe`, генерируемые UX-хуки используют этот полный абсолютный путь, а документация и подсказки CLI для человека предписывают вызов команд `policy` и `auth` через `& "$env:ProgramFiles\tg-agent-cli\tg.exe"`. |
| `THR-07` | **Denial of Service** (*Блокировка аккаунта за FloodWait или порча БД параллельными вызовами*) | `TB-2 → TB-1` | Параллельные вызовы агента устраивают гонку на файлах состояния или шторм запросов во время `FLOOD_WAIT`. | Короткие фазы `LockFileEx` на `state.lock` сериализуют только локальные транзакции `state.bolt` (освобождаясь на время сетевых RPC, а локальные чтения идут в `ReadOnly: true`), при этом `retry_not_before_unix` сохраняется на диск и мгновенно отсекает последующие запуски с `exit code 7`. |

---

## 4. Анализ контуров управления MIT STPA

### 4.1 Потери (Losses) и опасности (Hazards)
- **Losses**: `L-1` (Бан/ограничение аккаунта Telegram), `L-2` (Несанкционированное или искажённое кодировкой сообщение от лица пользователя), `L-3` (Компрометация `auth_key` или запись файлов в чувствительные зоны ОС), `L-4` (Засорение контекста LLM или тихая выдача неполных данных).
- **Hazards**: `H-1` (Вызов `messages.sendMessage` без валидного черновика, разрешения политики и совпадения с намерением пользователя), `H-2` (Шторм MTProto-соединений или `resolveUsername`), `H-3` (Передача бинарного медиа, неэкранированного Bidi/Unicode текста или тихо усечённого списка чатов), `H-4` (Запись файлов вне безопасных директорий или повреждение `state.bolt`).

### 4.2 Структура контуров управления

```mermaid
flowchart TD
    HUM["Человек-пользователь (Физический консоль + High-IL UAC)"]
    AGT["Агентная среда: Основной агент + Изолированный Reviewer Subagent"]
    CLI["Одноразовый контроллер tg.exe (LockFileEx + Policy + WriteGate + AllowlistInvoker)"]
    SYS["Управляемые ресурсы: state.bolt, secrets/session.dpapi, media-cache, Telegram MTProto"]

    HUM -->|"auth login, policy init/allow/deny, confirm (High-IL)"| CLI
    HUM -->|"Прямой запрос в диалоге"| AGT
    AGT -->|"Команды чтения, draft create --text-file, send --draft"| CLI
    CLI -->|"Детерминированный compact/JSON + exit codes 0..9"| AGT
    CLI -->|"Строго типизированные операции под state.lock"| SYS
```

### 4.3 Матрица опасных управляющих действий (UCA) и проектные ограничения

| Управляющее действие (CA) | Не выдано (*Not Providing*) | Выдано небезопасно (*Providing*) | Неверный порядок / тайминг (*Timing / Order*) | Длительность (*Duration*) | Инженерное ограничение (`SC-STPA-*`) |
|---|---|---|---|---|---|
| **`CA-1`: Вычисление папки (`tg folders` / `chats --folder`)** | Тихое усечение сканирования диалогов скрывает важный чат из папки (`H-3`). | Полный скан всех диалогов на каждый вызов `tg folders` сжигает лимиты RPC (`H-2`). | Выдача частичного списка с `exit 0` при `FLOOD_WAIT` (`H-3`). | — | `SC-STPA-01`: `tg folders` делает 1 RPC (`--counts` opt-in); явные папки идут через `getPeerDialogs`; категорийные папки кешируются без усечения и возвращают `exit 7` (`partial=true`) при `FLOOD_WAIT` (`INV-FOLDER-01`). |
| **`CA-2`: Чтение истории (`tg msgs`)** | Отсутствие фильтрации хвоста `date < T_from` или пропуск постов в `General (id=1)` (`H-3`). | Побочный вызов `upload.getFile` или `readHistory`; перезапись полного `access_hash` объектом `min=true` (`H-3, H-4`). | Ошибка `exit 4` вместо `exit 0` на пустом временном окне сбивает логику агента. | `--limit > 250` раздувает контекст. | `SC-STPA-02`: `AllowlistInvoker` блокирует `upload.*` и `readHistory`; защита от `min=true`; специальная ветка `General (id=1)`; потолок `--limit 250` (`INV-ALLOW-01`, `INV-HIST-01/02`, `INV-PEER-01`). |
| **`CA-3`: Скачивание медиа (`tg media download`)** | Отказ на DM/группе из-за вызова `channels.getMessages` или обрыв на старом `file_reference`. | Запись файла через `--out` в `Startup`/`$PROFILE` либо внутрь закрытой папки `secrets\` (`H-3, H-4`). | — | — | `SC-STPA-03`: Ветвление `messages.getMessages` / `channels.getMessages`, докачка с текущего смещения, отдельный кеш `%LOCALAPPDATA%\Temp\tg-agent-media\`, confinement `--out` и запись `:Zone.Identifier` (`ZoneId=3`) (`INV-MEDIA-01`). |
| **`CA-4`: Подготовка черновика (`tg draft create`)** | — | Передача русского текста через ASCII-пайп PowerShell 5.1 превращает кириллицу в `?`; подсчёт байтов вместо UTF-16 пропускает сверхдлинный пост (`H-1`). | Создание черновика до включения `tg write enable` или для чата вне `allowlist` (`H-1`). | Слишком короткий TTL (`180 с`) истекает во время работы флагманского ревьюера. | `SC-STPA-04`: Ввод текста **только** из UTF-8 файла `--text-file` (BOM strip), лимит в UTF-16 code units, `TTL = 600s` по умолчанию, расчёт `SHA-256` и `random_id` внутри бинарника (`INV-WRITE-01`). |
| **`CA-5`: Ревью и отправка (`tg send`)** | Синтаксический `exit 2` вместо `exit 6` на прямом вызове `tg send` искажает обратную связь. | Слепой повтор `tg send` после сетевого сбоя дублирует сообщение в чате (`H-1`). | Ревьюер читает пересказ основного агента вместо реального черновика и запроса пользователя (`H-1`). | Сессия записи остаётся открытой после отправки (`H-1`). | `SC-STPA-05`: Проверка гейта внутри `RunE` (`exit 6`/`5`), ревьюер читает `tg draft show` и исходный ход пользователя, авто-релок сессии **до** RPC и дедупликация повтора `--resume` по сохранённому `random_id` (`INV-WRITE-01`). |
| **`CA-6`: Изменение политики (`tg policy`)** | Дочерний UAC-процесс под другим админ-аккаунтом не может резолвить `@username` без сессии пользователя. | Squatting файла в `C:\ProgramData` до инициализации или ввод кода агентом через `ConPTY` (`H-1`). | — | — | `SC-STPA-06`: Выбор hardened-режима строго по `HKLM`, проверка Owner + `D:P` DACL, резолв `@username` в неэлеваированном родителе и подтверждение кода в `High-IL` UAC консоли (`INV-POLICY-01`). |
