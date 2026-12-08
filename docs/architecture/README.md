# Архитектурная спецификация `tg-agent-cli` (Rev 2 — Post-ARID Hardened Baseline)

- **RFD / Spec Status**: `review` (Pass-2 Baseline после независимого аудита и CMU SEI ARID dry-run)
- **Версия спецификации**: `0.2.0`
- **Дата базовой линии**: `2026-12-08`
- **Бинарный артефакт**: `tg` (`tg.exe` на Windows, `tg` на macOS/Linux)
- **Целевые агентные среды**: **Antigravity** (Primary), **Claude Code**, **OpenAI Codex**

---

## 1. Назначение и методологический каркас

Пакет документов в `docs/architecture/` определяет минималистичную, быструю, надёжную и расширяемую предреализационную архитектуру кросс-агентного CLI-инструмента и плагина **`tg-agent-cli`** для работы ИИ-агентов с пользовательским аккаунтом Telegram через **Telegram Core API (MTProto 2.0)**.

Каркас построен на **`github/spec-kit` `v1.4.9`** (`main@fb90d4a478c1`, MIT: `constitution` → `spec` → `plan/architecture` → `contracts/ICD`) с кросс-доменными гейтами системной инженерии:

| Документ | Роль в `spec-kit v1.4.9` | Применённые инженерные стандарты и гейты |
|---|---|---|
| [`00-constitution.md`](./00-constitution.md) | `/speckit-constitution` | Неизменяемые принципы, **Google Design Docs Non-Goals Firewall**, целевые архитектурные бюджеты (**ATAM**), таблица исполняемых инвариантов **AWS Lightweight Formal Methods** (`10.1145/2699417`) |
| [`01-spec.md`](./01-spec.md) | `/speckit-specify` | Приоритизированные сценарии (`P1`–`P2`), краевые случаи MTProto/Windows и строгие требования в нотации **EARS** |
| [`02-architecture.md`](./02-architecture.md) | `/speckit-plan` (System Design) | Редуцированный **arc42 `v9.1.3`** + **C4 Model (L1–L3)**: One-Shot `v1` ядро (`LockFileEx` + `bbolt` + `AllowlistInvoker`), шов `Backend` для `v2` Windows Service, точные алгоритмы MTProto (`TDLibPeerID`, `min=true` пиры, `DialogFilter`, `offset_date`/`add_offset`, кросс-DC медиа с MOTW) |
| [`03-cli-and-policy-icd.md`](./03-cli-and-policy-icd.md) | `/speckit-plan` (`contracts/`) | Замороженный **NASA ICD** (`NASA/SP-2016-6105` Rev 2): дерево команд `tg`, файловый UTF-8 конвейер черновиков (`write enable` → `draft create` → `draft show` → `send`), коды выхода `0..9` с таблицей приоритетов и полные JSON Schema всех входов и выходов |
| [`04-threat-model-and-stpa.md`](./04-threat-model-and-stpa.md) | Security & Safety Gate | DFD с границами доверия, матрица **Microsoft SDL STRIDE**, анализ контуров управления **MIT STPA** (UCA → ограничения) и **предельно честная модель границ ОС Windows** (`v1` same-SID guardrails против `v2` `NT SERVICE\tg-agent` изоляции субъекта) |
| [`05-adrs.md`](./05-adrs.md) | Decision Log | Записи решений **MADR `v4.0.0`** (`ADR-001`..`ADR-005`) с анализом компромиссов и отказом от избыточной сложности (YAGNI) |
| [`06-multi-agent-plugin-blueprint.md`](./06-multi-agent-plugin-blueprint.md) | Packaging & Integration | Единый репозиторий плагина для **Antigravity**, **Claude Code** и **OpenAI Codex**: проверенные манифесты, переносимый ревьюер в `skills/tg-write/references/reviewer-prompt.md`, рекомендательные UX-хуки и чертежи трёх `SKILL.md` |

---

## 2. Порядок чтения и граф зависимостей спецификации

```mermaid
flowchart TD
    CONST["00-constitution.md (Принципы, Non-Goals, Инварианты)"]
    SPEC["01-spec.md (Сценарии P1-P2 и EARS-требования)"]
    ADRS["05-adrs.md (MADR v4: Стек, One-Shot v1 vs Service v2, CLI vs MCP, Write-Gate)"]
    ARCH["02-architecture.md (arc42 + C4 L1-L3 + Backend Seam + Алгоритмы MTProto)"]
    ICD["03-cli-and-policy-icd.md (Замороженный ICD: CLI, Drafts, JSON Schemas, Exit Codes)"]
    SEC["04-threat-model-and-stpa.md (DFD, STRIDE, MIT STPA, Честные границы Windows NT)"]
    PKG["06-multi-agent-plugin-blueprint.md (Манифесты AGY/Claude/Codex, Skills, UX Hooks)"]

    CONST --> SPEC
    CONST --> ADRS
    SPEC --> ARCH
    ADRS --> ARCH
    ARCH --> ICD
    ARCH --> SEC
    ICD --> PKG
    SEC --> PKG
```

---

## 3. Сводка ключевых архитектурных решений (Rev 2)

1. **Стек (`ADR-001`)**: **Go (`1.24+`, `CGO_ENABLED=0`, `GOTOOLCHAIN=auto`) + `github.com/gotd/td` `v0.179.0` (MIT)** + `go.etcd.io/bbolt` + `golang.org/x/sys/windows`. Единый статический бинарник `tg` без внешних зависимостей, использующий каноническое кодирование `constant.TDLibPeerID` (`-1000000000000 - channel_id`) и единый TL-перехватчик `AllowlistInvoker`.
2. **Минималистичное ядро `v1` (One-Shot CLI) + чистый шов `Backend` для `v2` (`ADR-002`)**:
   - В `v1` убран фоновый Medium-IL демон (вместе с рисками зависания унаследованных пайпов, убийства Job Object-ами сред, блокировки обновления `.exe` и рассинхронизации статуса входа). Доступ к локальной БД `state.bolt` и `session.dpapi` синхронизируется короткими фазами `LockFileEx` на `state.lock` **только вокруг локального чтения/записи диска** (блокировка отпускается на время сетевых вызовов MTProto, а чисто локальные read-команды вроде `tg draft show` используют разделяемый read-lock и `bbolt` `ReadOnly: true`).
   - Вся бизнес-логика изолирована за интерфейсом `internal/backend.Backend`, что позволяет в профиле `v2` подключить привилегированную службу **`NT SERVICE\tg-agent`** без изменения ни одной команды CLI или файла `SKILL.md`.
3. **CLI + прогрессивные `SKILL.md` вместо MCP-сервера (`ADR-003`)**: Нулевой расход токенов в неактивных сессиях и единый каталог `skills/{tg-cli,tg-write,tg-chat-rules}/SKILL.md` для всех трёх агентных сред.
4. **Строгая ленивость медиа, изолированный медиа-кеш и точность выборок**:
   - На чтении `AllowlistInvoker` физически блокирует `upload.getFile` и `readHistory` (**0 байт медиа**, статус непрочитанных не меняется).
   - Явное скачивание `tg media download <chat> <msg_id>` выбирает `messages.getMessages` или `channels.getMessages`, маршрутизирует загрузку через `client.DC()` с поддержкой `FILE_MIGRATE_X`, CDN и докачки при `FILE_REFERENCE_EXPIRED`, сохраняет файлы в **отдельный каталог вне папки секретов** (`%LOCALAPPDATA%\Temp\tg-agent-media\`), открывает `--out` строго в режиме `CREATE_NEW` (`O_CREATE|O_EXCL`, без перезаписи существующих файлов) внутри workspace или медиа-кеша и проставляет NTFS **Mark-of-the-Web (`ZoneId=3`)**.
   - `tg folders` работает за 1 быстрый RPC (подсчёт чатов — опционально через `--counts`); папки только с явными пирами вычисляются через `messages.getPeerDialogs` без полного сканирования аккаунта.
5. **Устойчивый к Windows PowerShell 5.1 контур записи и честная модель угроз (`ADR-004`)**:
   - **Файловый конвейер без поломок кодировки и кавычек**: `tg write enable --chat <id> --ttl 600s` → запись UTF-8 текста в файл → `tg draft create --chat <id> --text-file <path> --reason "..."` (бинарник сам удаляет BOM, проверяет лимит в кодовых единицах UTF-16, вычисляет `SHA-256` и сохраняет детерминированный `random_id` для идемпотентного `--resume`) → независимый субагент сильнейшей модели читает `tg draft show <draft_id>` и исходный запрос пользователя, записывая `verdict.json` → `tg send --draft <draft_id> --verdict-file <verdict.json>` атомарно закрывает сессию записи до сетевого вызова.
   - **Защита `write-policy.json` от подмены и приседания (Anti-Squatting)**: выбор hardened-режима определяется строго ключом реестра `HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy = 1` с обязательной проверкой владельца каталога и файла (`Administrators` или `SYSTEM`) и защищённого `D:P` DACL без единого права записи/удаления у не-администраторов.
   - **Честная граница безопасности**: в `v1` (один и тот же `User SID`, `Medium IL`) эти механизмы честно классифицируются как **надёжные эксплуатационные предохранители (operational guardrails)** от ошибок и путаницы агента, но не как граница ядра против произвольного shell-кода того же пользователя (который может вызвать DPAPI `Unprotect` напрямую). Для пользователей, которым нужна жёсткая защита ключа сессии и политики от произвольного кода агента, специфицирован профиль **`v2` (`NT SERVICE\tg-agent`)** с отдельным субъектом ОС и опциональным подтверждением `confirm: "human"` через UAC.
