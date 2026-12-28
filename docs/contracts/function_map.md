# Function & Package Convergence Map (BP-03 Step 3)

Полная карта всех пакетов и основных поверхностей BidloBot к требованиям `TZ.md` (0 unknown, 0 orphan, 0 contradiction).

| Пакет / артефакт | Требования TZ | Наблюдаемый статус | Решение (Disposition) | Примечание / доказательство |
|---|---|---|---|---|
| `cmd/bidlobot` | FR-01, FR-17, FR-18, NFR-02, NFR-05 | partial | change | Точка входа, валидация конфига и shutdown; проверить/починить гонки и дыры валидации. |
| `internal/bot` (core/routes/health/setup/help/cooldown) | FR-01, FR-17, FR-18, NFR-01, NFR-02, NFR-03, NFR-04 | partial | change | Найдены nil-panic (`handleHelpSupergroup`), текст про модерацию в `helpSupergroup`, deadlock `HealthServer.Stop`, гонки `a.handler` и shutdown. |
| `internal/bot` (membership, captcha, owner_chats) | FR-01, FR-02, FR-13, NFR-03 | partial | change | Аудируется на auth/IDOR и edge cases. |
| `internal/bot` (inline, inactivity, professions) | FR-16, NFR-01, NFR-03 | partial | change | Нативные inline-меню; проверяются auth/binding/TTL/лимиты. |
| `internal/bot` (referral, reputation, rep_reaction) | FR-06, FR-07, NFR-01, NFR-03 | partial | change | Каталог рефок, экономика и батчер реакций. |
| `internal/bot` (games_*.go) | FR-05, NFR-01, NFR-02 | partial | change | 9 мини-игр + inline router + cooldown. |
| `internal/bot` (youtube_*, tiktok_*, instagram_*, xpost, repost_common) | FR-08, FR-09, FR-10, FR-11, NFR-01, NFR-03 | partial | change | Контентные middleware; проверяются SSRF/CLI-аргументы/UTF-16/утечки/threadID. |
| `internal/bot` (summarize, deferred, failure_catalog) | FR-12, FR-15, NFR-02, NFR-03 | partial | change | `/summarize` и `/flush`; найдены гонки конкурентного `/flush`, nil-deref `summarize`, расчёт счётчиков. |
| `internal/domain/birthday` | FR-14, NFR-03 | present | keep/change | Ежедневные поздравления; проверить границы дат и concurrency. |
| `internal/domain/captcha` | FR-13, NFR-02, NFR-03 | present | keep/change | Генерация капчи, кик, welcome.mp4. |
| `internal/domain/cleanup` | FR-18, NFR-04 | present (idle) | keep | Используется `cmd/bidlobot/config.go` (`ParsePeriod`) и `gracekick`; без команды запуска. |
| `internal/domain/gracekick` | FR-18, NFR-04 | present (idle) | keep | Подключён в `app.go` как idle-контур (документировано в `PRD.md` и `60_architecture.md`). |
| `internal/domain/membership` | FR-02, NFR-03 | present | keep/change | Bottom-up членство и защита `SourceImport`. |
| `internal/domain/monthstats` | FR-04, NFR-01, NFR-02 | present | keep/change | Помесячные номинации и кэш закрытых месяцев. |
| `internal/domain/referral` | FR-07, NFR-03 | present | keep/change | Валидация и нечёткое сопоставление реферальных сервисов. |
| `internal/domain/reputation` | FR-06, NFR-03 | partial | change | Отсутствуют unit-тесты (0% покрытие). |
| `internal/domain/stats` | FR-03, NFR-01, NFR-02 | partial | change | Буфер и агрегатор статистики (покрытие 37.6%). |
| `internal/domain/summarize` | FR-12, NFR-01, NFR-03 | present | keep/change | RAM ring buffer, cache, prompt, `pi_runner` (`memfd`). |
| `internal/games/*` (`battle`, `dice`, `duel`, `guess`, `hangman`, `quiz`) | FR-05, NFR-02 | partial | change | Проверить гонки `math/rand.Rand` и очистку памяти активных игр. |
| `internal/shared` (`admin`, `format`, `link`, `safe`, `telegram`) | FR-01..FR-17, NFR-02, NFR-03 | partial | change | Общие утилиты, `AdminCache`, экранирование. |
| `internal/shared/ratelimit`, `retry`, `tgclient` | FR-01..FR-17, NFR-01, NFR-02 | partial | change | Исходящий лимит 15/мин, ретраи, rewind загрузок, `MigrateChatID`. |
| `internal/storage` | FR-02..FR-18, NFR-02 | partial | change | Найдены критичные баги `MigrateChatID` (мутация курсора bbolt во время обхода, пропущенные счётчики и бакеты). |
| `internal/testutil` | NFR-02, NFR-04 | present | keep | Тестовые моки и фабрики обновлений (`MockAPI`). |
| `internal/text` | FR-01..FR-16, NFR-04 | present | keep/change | Единый каталог русских сообщений. |
| `internal/farmweb/`, `internal/gameengine/` | NFR-04 | orphan (empty dirs) | retire | Пустые локальные директории после отката; удалить. |
| `Dockerfile`, `docker-compose.yml`, `.github/workflows/*`, `deploy/*`, `scripts/*`, `.omp/skills/bidlobot-deploy/*` | FR-18, NFR-03, NFR-05 | partial | change | Найдены: непиненный `actions/checkout@v4` в `ci.yml`, небезопасный `backup.sh` без trap, предупреждения `shellcheck`, пропущенные env-переменные. |
| `README.md`, `CLAUDE.md`, `AGENTS.md`, `docs/llm/*` | FR-18, NFR-04, NFR-05 | partial | change | Найдены: битые ссылки на `10_scope.md`, неверное число пакетов (29 vs 25), отсутствие закрывающего `---` в `56_tiktok_repost.md`, 33 stale specs. |
