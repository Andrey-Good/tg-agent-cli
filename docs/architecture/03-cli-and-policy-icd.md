# Замороженный контракт интерфейсов и политик (CLI & Policy ICD — Rev 2)

- **RFD / Spec Status**: `review` (Frozen Interface Baseline — `NASA/SP-2016-6105` Rev 2 ICD Gate)
- **Бинарник**: `tg` (`tg.exe` на Windows, `tg` на Linux/macOS)
- **Версия схемы контрактов**: `v1`

---

## 1. Глобальные правила интерфейса командной строки

1. **Потоки ввода-вывода**:
   - `stdout` содержит только полезные данные команды в выбранном формате (`compact`, `--json` или `--ndjson`).
   - При активном флаге `--json` любая ошибка возвращается валидным JSON-объектом в `stdout` с соответствующим кодом выхода `1..9`.
2. **Глобальные флаги**:
   - `--json` — структурированный JSON-конверт (`{"ok": true, ...}` / `{"ok": false, "error": ...}`).
   - `--ndjson` — потоковый JSON (по одной записи на строку; поддерживается на `folders`, `chats`, `topics`, `msgs`, `audit tail`).
   - `--tz <IANA|±HH:MM|local|UTC>` — часовой пояс для входных дат без смещения и вывода меток времени (по умолчанию `local`).
   - `--timeout <duration>` — общий дедлайн операции (по умолчанию `30s`; для `media download` — `5m`).

---

## 2. Полное дерево команд `tg`

### 2.1 Аутентификация (требуется физическая/интерактивная консоль `CONIN$` / `/dev/tty`, кроме `status`)

```text
tg auth login [--qr | --phone <E164>] [--api-id <int>] [--api-hash-stdin]
tg auth status
tg auth logout
```

- Присутствие консоли проверяется открытием устройства `CONIN$` (`GetConsoleMode`) на Windows и `/dev/tty` на POSIX, а **не** по `os.Stdin`: поэтому пользователь в терминале может безопасно подать секрет через пайп `Get-Clipboard | tg auth login --qr --api-id 12345 --api-hash-stdin`, тогда как обезглавленный фоновый процесс без консоли получает `exit code 9` (`E_TTY_REQUIRED`). Передача `api_hash` через аргументы командной строки запрещена.

### 2.2 Команды чтения (100% Read-Only, `AllowlistInvoker: ModeRead`, 0 байт медиа)

```text
tg folders [--counts] [--refresh]
tg chats [--folder <id|title|main|archive>] [--type <dm|bot|group|supergroup|forum|channel>]
         [--query <substring>] [--unread-only] [--limit <1..250>] [--refresh]
tg topics <chat> [--query <substring>] [--limit <1..200>]
tg info <chat>
tg msgs <chat> [--limit <1..250>] [--from <time>] [--to <time>] [--around <time>]
               [--topic <topic_msg_id>] [--after-id <msg_id>] [--before-id <msg_id>]
               [--order <asc|desc>]
```

- `<chat>`: канонический TDLib `marked_id` (`+user_id`, `-chat_id`, `-1000000000000 - channel_id`), `@username` или `me`.
- Значения по умолчанию: `tg folders` без `--counts` (`1` RPC), `tg chats --limit 50`, `tg topics --limit 50`, `tg msgs --limit 20 --order asc`. Верхний предел `--limit` унифицирован: **`250`**.
- Временные границы `<time>`: `"YYYY-MM-DD"`, `"YYYY-MM-DD HH:MM"` (`--from`/`--around` → `:00`, `--to` → `:59`), `"YYYY-MM-DD HH:MM:SS"`, RFC3339 или относительные `"-15m"`, `"-2h"`, `"-3d"`.
- Ограничения комбинаций: `--around` несовместим с `--from`, `--to`, `--after-id`, `--before-id`; `--from > --to` возвращает `exit code 2`. Пустой результат в существующем чате возвращает **`exit code 0`** (`count=0`).

### 2.3 Явное скачивание медиафайлов (`AllowlistInvoker: ModeMediaDownload`)

```text
tg media download <chat> <msg_id> [--out <dir_or_filepath>] [--max-size <size>]
```

- Каталог по умолчанию: `%LOCALAPPDATA%\Temp\tg-agent-media\` (POSIX: `${XDG_CACHE_HOME:-~/.cache}/tg-agent-cli/media/`) — полностью вне директории секретов.
- `--max-size`: по умолчанию `50MB` (потолок `2GB`).
- `--out`: разрешён **только** внутри текущего рабочего каталога (`cwd`) или внутри каталога медиа-кеша и открывается строго в режиме **`O_WRONLY | O_CREATE | O_EXCL` (`CREATE_NEW`)** — перезапись любого уже существующего файла запрещена; любое нарушение пути или существование файла возвращает `exit code 8`. На Windows к скачанному файлу всегда дописывается ADS `:Zone.Identifier` (`ZoneId=3`).

### 2.4 Конвейер записи и черновиков (устойчивый к Windows PowerShell 5.1)

```text
tg write status
tg write enable --chat <chat> --reason <text> [--ttl <60s..1800s>]
tg write disable [--chat <chat> | --all]

tg draft create --chat <chat> --text-file <utf8_filepath> --reason <text>
                [--reply-to <msg_id>] [--topic <topic_msg_id>] [--link-preview]
tg draft show <draft_id>
tg draft discard <draft_id>

tg confirm <draft_id>                                  # UAC High-IL подтверждение для чатов с confirm="human"
tg send [--draft <draft_id>] [--verdict-file <json_filepath>] [--dry-run] [--resume]
```

- `--ttl` на `tg write enable`: по умолчанию **`600s`** (`10 минут`, достаточно для глубокого ревью субагентом сильнейшей модели).
- **Предвью ссылок**: по умолчанию `tg draft create` устанавливает `no_webpage: true` (отключает автоматическое разворачивание карточек ссылок в Telegram); флаг `--link-preview` включает предпросмотр (`no_webpage: false`).
- **Семантика `replies_only`**: если в `write-policy.json` для чата задано `"replies_only": true`, команда `tg draft create` требует обязательного указания `--reply-to <msg_id>` (`msg_id > 0`), иначе отказывает с `exit code 5` (`E_POLICY_DENIED`).
- **Отказ от Cobra `MarkFlagRequired` на `tg send`**: флаги `--draft` и `--verdict-file` проверяются внутри `RunE`, чтобы прямой вызов `tg send` без подготовленного черновика/режима записи детерминированно возвращал **`exit code 6` (`E_WRITE_GATE`)**, а не синтаксический код `2`.

### 2.5 Управление политикой, аудит и рекомендательный UX-хук

```text
tg policy status
tg policy check <chat>
tg policy init [--hardened | --dev-unprotected]        # По умолчанию --hardened на Windows (через UAC)
tg policy allow <chat> [--max-len <1..4096>] [--max-per-hour <1..60>]
                [--replies-only] [--confirm <none|human>] [--note <text>]
tg policy deny <chat> [--note <text>]
tg policy remove <chat> [--from-allow | --from-deny]

tg audit tail [--limit <1..250>]
tg hook pre-tool-use [--format <auto|agy|claude|codex>] # По умолчанию --format=auto (автоопределение по stdin JSON)
```

- Для защиты от перехвата `PATH` (`%LOCALAPPDATA%\Microsoft\WindowsApps`) команды модификации политики человеком рекомендуется вызывать по полному пути `& "$env:ProgramFiles\tg-agent-cli\tg.exe" policy ...`.
- Если `<chat>` задан через `@username` или `me`, неэлеваированный родительский процесс `tg policy` сначала резолвит его через пользовательскую сессию в `(marked_id, title, handle)`, а затем передаёт разрешённые параметры дочернему UAC-процессу (`High IL`), который выводит заголовок и числовой `marked_id` на экран и запрашивает 6-символьный код подтверждения через `CONIN$`.

---

## 3. Контракты форматов вывода и гигиена экранирования

### 3.1 Строгая однострочная Unicode-санитизация формата `compact`

1. Любой вывод с данными из Telegram предваряется заголовком `# untrusted_telegram_data ...`.
2. Каждая запись занимает ровно одну строку. Внутри всех строковых полей выполняются подстановки:
   - `\` → `\\`, `\n` (`0x0A`) → `\n`, `\r` (`0x0D`) удаляется, `\t` (`0x09`) → `\t`.
   - Остальные ASCII управляющие символы (`0x00..0x1F`, `0x7F`), управляющие символы C1 (`U+0080..U+009F`), разделители строк Unicode (`U+0085` NEL, `U+2028` LS, `U+2029` PS), символы управления направленностью текста (**bidi**: `U+061C`, `U+200E`, `U+200F`, `U+202A..U+202E`, `U+2066..U+2069`) и невидимые zero-width символы (`U+200B..U+200D`, `U+2060`, `U+FEFF`) экранируются в `\uXXXX`.
3. В сообщениях **всегда** печатается неизменяемый числовой `sender_id` (`from=<marked_id>`), а при пересылке — источник `fwd_from` (так как отображаемое имя автора полностью контролируется отправителем).

### 3.2 Эталонные примеры вывода `compact` и `--json`

#### `tg folders` (без `--counts`, 1 RPC)
```text
# id	kind	title	peers	unread
0	system	Main	-	-
1	system	Archive	-	-
2	custom	AI Research	-	-
3	chatlist	UrFU Modeus	-	-
```

#### `tg msgs -1001849201123 --from "2026-12-08 14:30" --limit 3`
```text
# untrusted_telegram_data scope=msgs chat=-1001849201123 handle=@arxiv_cs_lg tz=+05:00 count=3
[4821] 2026-12-08T14:31:05+05:00 from=-1001849201123(@arxiv_cs_lg): New preprint\nCode released [media:doc "2612.04912.pdf" application/pdf 1.8MB]
[4822] 2026-12-08T14:34:19+05:00 from=-1001849201123(@arxiv_cs_lg) (reply->4821): Figure 3 [media:photo 1600x900 184KB album=5910293]
[4823] 2026-12-08T14:39:02+05:00 from=492817263(@colleague_ai) (fwd<-1001222333444 @ml_news): Audio note [media:voice 0:42 audio/ogg 84KB]
```

#### `tg msgs` (`--json`)
```json
{
  "ok": true,
  "meta": {
    "schema_version": 1,
    "untrusted_external_content": true,
    "chat_id": -1001849201123,
    "handle": "@arxiv_cs_lg",
    "timezone": "+05:00",
    "order": "asc",
    "count": 1
  },
  "data": [
    {
      "msg_id": 4823,
      "date_iso": "2026-12-08T14:39:02+05:00",
      "date_unix": 1796722742,
      "sender_id": 492817263,
      "sender_handle": "@colleague_ai",
      "reply_to_msg_id": null,
      "topic_id": null,
      "grouped_id": null,
      "fwd_from": {
        "from_id": -1001222333444,
        "from_handle": "@ml_news",
        "from_name": "ML News",
        "date_iso": "2026-12-08T14:10:00+05:00"
      },
      "text": "Audio note",
      "media": {
        "kind": "voice",
        "filename": null,
        "mime_type": "audio/ogg",
        "size_bytes": 86016,
        "width": null,
        "height": null,
        "duration_sec": 42
      }
    }
  ]
}
```

---

## 4. Детерминированные коды возврата (`0..9`) и строгий порядок приоритета проверок

### 4.1 Таблица кодов выхода

| Exit Code | Символьный код | Значение | Правило реакции агента |
|---|---|---|---|
| `0` | `OK` | Успех (включая пустую выборку `count=0` в существующем чате) | Продолжить работу |
| `1` | `E_INTERNAL` | Сетевой обрыв, таймаут ожидания `state.lock` (`E_STATE_LOCK_TIMEOUT` с рекомендацией повтора), `ErrDisallowedTLMethod` или ошибка ввода-вывода | При `E_STATE_LOCK_TIMEOUT` на чтении — повторить; на `tg send` **не повторять вслепую**: проверить ленту или вызвать `tg send --resume` |
| `2` | `E_USAGE` | Неизвестный флаг, `--from > --to`, дублирующееся имя папки, невалидный UTF-8/JSON синтаксис | Исправить аргументы вызова |
| `3` | `E_AUTH_REQUIRED` | Сессия отсутствует, отозвана или не расшифрована | Попросить пользователя выполнить `tg auth login --qr` в его консоли |
| `4` | `E_NOT_FOUND` | Чат, папка, топик, `msg_id`, `draft_id` или вложение не существует | Уточнить идентификатор через команды чтения |
| `5` | `E_POLICY_DENIED` | Отказ `write-policy.json` (denylist, нет в allowlist, нарушен `replies_only` / лимит частоты / длины, либо нарушен Owner/DACL файла политики) | **Остановиться**; сообщить пользователю статус `tg policy check <chat>` |
| `6` | `E_WRITE_GATE` | Режим записи не включён/истёк, не указан `--draft`/`--verdict-file`, `verdict != APPROVE`, не совпал `draft_sha256`, отсутствует `confirm="human"` или сработал DLP секретов | Сбросить сессию `tg write disable` или запросить подтверждение человека |
| `7` | `E_RATE_LIMITED` | `FLOOD_WAIT_X` (`X > 15s`, поле `partial: true` при прерванном скане), `PEER_FLOOD` или исчерпан `resolve_daily_budget` | Ждать `retry_after_sec`; не генерировать повторных запросов |
| `8` | `E_MEDIA_LIMIT` | Размер медиа превышает `--max-size` или `--out` выходит за пределы workspace/медиа-кеша | Сообщить размер файла или использовать путь медиа-кеша по умолчанию |
| `9` | `E_TTY_REQUIRED` | Команда для человека (`auth login/logout`, `policy init/allow/deny/remove`, `confirm`) запущена без `CONIN$` / UAC | Выдать пользователю команду для ручного запуска в его терминале |

### 4.2 Строгий порядок приоритетов при выполнении команд записи (`Precedence Order`)

Чтобы исключить неоднозначность кодов возврата (проверенную в ARID сценарии `(c)`):
1. **Неизвестные флаги / синтаксис CLI** → `exit code 2`.
2. **Наличие авторизованной сессии** → при отсутствии `exit code 3`.
3. **На `tg send`**: сначала проверяется наличие флагов гейта (`--draft` и `--verdict-file`) и существование непросроченного черновика (для обычной отправки требуется `draft.status == STAGED`, для `--resume` требуется `draft.status ∈ {IN_FLIGHT, FAILED_UNKNOWN}`) → при нарушении `tg send` немедленно возвращает **`exit code 6` (`E_WRITE_GATE`)**.
4. **Проверка целостности и правил `write-policy.json` для целевого `chat_id`** (выполняется первой на `tg write enable`, первой на `tg draft create` и повторно на `tg send` после загрузки `draft.chat_id`; при `--resume` проверяются `denylist`/`allowlist`, но уже списанный при первом запуске слот `rate_limit` повторно не списывается) → при любом отказе политики возвращает **`exit code 5` (`E_POLICY_DENIED`)**.
5. **Проверка сессии записи, вердикта и подтверждения**:
   - Для первичного `tg send` (без `--resume`) проверяется активность сессии `write_sessions[chat_id]`; для `tg send --resume` эта проверка **пропускается**, так как первичный запуск намеренно закрыл сессию записи перед сетевым вызовом.
   - Проверяются длина UTF-16, DLP, файл вердикта (`verdict == "APPROVE"`, совпадение `draft_id` и `draft_sha256`) и (при `confirm == "human"`, как в `v1`, так и в `v2`) наличие одноразового принадлежащего администратору файла `%ProgramData%\tg-agent-cli\confirms\<draft_id>.json` в защищённом `D:P` каталоге с совпадающими `{draft_id, chat_id, draft_sha256, expires_at_utc}` (файл удаляется при потреблении). Нарушение любого условия возвращает **`exit code 6` (`E_WRITE_GATE`)**.

---

## 5. JSON Schemas: Политика, Черновики, Вердикт, Отправка и Аудит

### 5.1 Загрузка и схема `write-policy.json` (с защитой от Squatting)

**Алгоритм инициализации, выбора и верификации файла политики на Windows**:
0. При выполнении привилегированного `tg policy init --hardened`: если каталог `%ProgramData%\tg-agent-cli` уже существует и принадлежит обычному пользователю (попытка предварительного squatting), процесс не читает его содержимое, принудительно забирает владение на `BUILTIN\Administrators` (`SeTakeOwnershipPrivilege`), устанавливает защищённый `D:P` DACL для него и подкаталога `confirms\`, удаляет посторонние файлы и атомарно записывает чистый `write-policy.json`.
1. При каждом запуске читается ключ реестра `HKLM\SOFTWARE\tg-agent-cli` → `HardenedPolicy` (`REG_DWORD`).
2. Если `HardenedPolicy == 1`:
   - Загружается **только** `%ProgramData%\tg-agent-cli\write-policy.json`.
   - Через `GetNamedSecurityInfoW` проверяется и каталог `%ProgramData%\tg-agent-cli`, и сам файл:
     (а) Owner SID $\in \{\text{S-1-5-32-544 (Administrators)}, \text{S-1-5-18 (SYSTEM)}\}$;
     (б) установлен флаг `SE_DACL_PROTECTED` (`D:P`, наследование от `C:\ProgramData` разорвано);
     (в) ни один ACE для SID вне `{Administrators, SYSTEM}` не содержит битов `FILE_WRITE_DATA`, `FILE_APPEND_DATA`, `DELETE`, `WRITE_DAC`, `WRITE_OWNER`.
   - Нарушение любого пункта → немедленный отказ **`exit code 5`**.
3. Если `HardenedPolicy` отсутствует (режим `--dev-unprotected`): читается `%LOCALAPPDATA%\tg-agent-cli\write-policy.json`, а в `tg policy status` выводится `"tier": "dev_unprotected"`.

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://tg-agent-cli.local/schemas/v1/write-policy.schema.json",
  "type": "object",
  "additionalProperties": false,
  "required": ["schema_version", "default_action", "denylist", "allowlist", "updated_at_utc"],
  "properties": {
    "schema_version": { "type": "integer", "const": 1 },
    "default_action": { "type": "string", "const": "deny" },
    "global_limits": {
      "type": "object",
      "additionalProperties": false,
      "required": ["max_message_chars", "max_sends_per_hour"],
      "properties": {
        "max_message_chars": {
          "type": "integer",
          "minimum": 1,
          "maximum": 4096,
          "description": "Глобальный потолок длины одного сообщения в кодовых единицах UTF-16"
        },
        "max_sends_per_hour": {
          "type": "integer",
          "minimum": 1,
          "maximum": 120,
          "description": "Глобальный потолок суммарного числа отправок по всему аккаунту за скользящий час"
        }
      }
    },
    "denylist": {
      "type": "array",
      "description": "Постоянный запрет: переопределяет allowlist и блокирует tg policy allow до явного remove --from-deny",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["chat_id"],
        "properties": {
          "chat_id": { "type": "integer", "not": { "const": 0 } },
          "handle_snapshot": { "type": "string" },
          "title_snapshot": { "type": "string" },
          "note": { "type": "string", "maxLength": 240 }
        }
      }
    },
    "allowlist": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["chat_id", "max_message_chars", "max_sends_per_hour"],
        "properties": {
          "chat_id": { "type": "integer", "not": { "const": 0 } },
          "handle_snapshot": { "type": "string" },
          "title_snapshot": { "type": "string" },
          "max_message_chars": {
            "type": "integer",
            "minimum": 1,
            "maximum": 4096,
            "description": "Лимит длины сообщения для данного чата в UTF-16 code units; эффективный лимит = min(entry, global, 4096)"
          },
          "max_sends_per_hour": {
            "type": "integer",
            "minimum": 1,
            "maximum": 60,
            "description": "Индивидуальный лимит отправок в данный чат за скользящий час (проверяется совместно с global_limits.max_sends_per_hour)"
          },
          "replies_only": { "type": "boolean", "default": false },
          "confirm": { "type": "string", "enum": ["none", "human"], "default": "none" },
          "note": { "type": "string", "maxLength": 240 }
        }
      }
    },
    "updated_at_utc": { "type": "string", "format": "date-time" }
  }
}
```

### 5.2 Схема ответа `tg policy check <chat> --json`

```json
{
  "ok": true,
  "data": {
    "chat_id": 492817263,
    "handle": "@colleague_ai",
    "title": "Alexey (Lab)",
    "policy_tier": "hardened",
    "allowed": true,
    "matched_rule": "allowlist",
    "effective_max_utf16_chars": 1500,
    "effective_chat_sends_remaining_1h": 5,
    "effective_global_sends_remaining_1h": 14,
    "replies_only": false,
    "confirm": "none"
  }
}
```

### 5.3 Конечный автомат сессии записи и черновика + схемы `write enable`, `draft` и `verdict.json`

```mermaid
stateDiagram-v2
    [*] --> READ_ONLY
    READ_ONLY --> WRITE_ENABLED: "tg write enable (Policy == ALLOW, TTL=600s)"
    WRITE_ENABLED --> DRAFT_STAGED: "tg draft create --text-file (UTF-16 & DLP OK, random_id saved)"
    WRITE_ENABLED --> READ_ONLY: "tg write disable / TTL Expired"
    DRAFT_STAGED --> IN_FLIGHT: "tg send (Verdict APPROVE -> Auto-Relock BEFORE RPC)"
    DRAFT_STAGED --> READ_ONLY: "tg draft discard / tg write disable / TTL Expired"
    IN_FLIGHT --> SENT: "MTProto sendMessage OK"
    IN_FLIGHT --> FAILED_UNKNOWN: "Network Drop / Timeout (exit 1)"
    FAILED_UNKNOWN --> IN_FLIGHT: "tg send --resume (Skips write_session, reuses random_id)"
    IN_FLIGHT --> SENT: "RANDOM_ID_DUPLICATE on --resume (sent_msg_id=null)"
    SENT --> [*]
```

#### Ответ `tg write enable --chat me --reason "Save summary" --json`
```json
{
  "ok": true,
  "data": {
    "chat_id": 492817263,
    "write_enabled": true,
    "expires_at_utc": "2026-12-08T17:45:00Z",
    "ttl_sec": 600
  }
}
```

#### Ответ `tg draft create` / `tg draft show <draft_id> --json`
```json
{
  "ok": true,
  "data": {
    "draft_id": "drf_8a3f91c04b12e701",
    "status": "STAGED",
    "chat_id": 492817263,
    "chat_handle": "me",
    "chat_title": "Saved Messages",
    "reason": "Save lecture summary requested by user",
    "reply_to_msg_id": null,
    "topic_id": null,
    "no_webpage": true,
    "utf16_len": 94,
    "draft_sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
    "text": "Конспект лекции по интерпретируемости: раздел 3.2 готов.",
    "confirm_required": "none",
    "expires_at_utc": "2026-12-08T17:45:00Z"
  }
}
```

#### Входная JSON Schema файла вердикта ревью-субагента (`--verdict-file`)
```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://tg-agent-cli.local/schemas/v1/reviewer-verdict.schema.json",
  "type": "object",
  "additionalProperties": false,
  "required": ["schema_version", "draft_id", "draft_sha256", "verdict", "reviewer_model", "rationale"],
  "properties": {
    "schema_version": { "type": "integer", "const": 1 },
    "draft_id": { "type": "string", "pattern": "^drf_[a-f0-9]{16}$" },
    "draft_sha256": { "type": "string", "pattern": "^[a-f0-9]{64}$" },
    "verdict": { "type": "string", "enum": ["APPROVE", "REJECT"] },
    "reviewer_model": { "type": "string", "minLength": 2, "maxLength": 120 },
    "rationale": { "type": "string", "minLength": 10, "maxLength": 600 }
  }
}
```

#### Ответ `tg send --draft drf_8a3f91c04b12e701 --verdict-file verdict.json --json`
*(При завершении `--resume` по серверной дедупликации `RANDOM_ID_DUPLICATE` поле `sent_msg_id` принимает значение `null`, а `deduplicated_resume` — `true`, так как Telegram не возвращает ID ранее доставленного сообщения.)*

```json
{
  "ok": true,
  "data": {
    "draft_id": "drf_8a3f91c04b12e701",
    "chat_id": 492817263,
    "sent_msg_id": 9104,
    "date_iso": "2026-12-08T17:36:11Z",
    "write_mode_relocked": true,
    "deduplicated_resume": false
  }
}
```

### 5.4 Схема записи журнала аудита (`audit.jsonl`)

Простой append-only JSONL без избыточной однопользовательской HMAC-церемонии (каждая строка атомарно дописывается под `state.lock`):

```json
{
  "ts_utc": "2026-12-08T17:36:11.418Z",
  "event": "SEND_COMMITTED",
  "caller_pid": 18492,
  "chat_id": 492817263,
  "draft_id": "drf_8a3f91c04b12e701",
  "draft_sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
  "sent_msg_id": 9104,
  "utf16_len": 56,
  "reviewer_model": "opus",
  "reviewer_rationale": "Matches explicit user prompt in current turn; target is Saved Messages."
}
```
