# Function & Package Convergence Map (BP-03 Step 3)

Полная карта всех пакетов и основных поверхностей BidloBot к требованиям `TZ.md` (0 unknown, 0 orphan, 0 contradiction). Обновлена по итогам Wave 2 (`RETRO` T08): 23 активных Go-пакета зелёные под `-race`.

| Пакет / артефакт | Требования TZ | Наблюдаемый статус | Решение (Disposition) | Примечание / доказательство |
|---|---|---|---|---|
| `cmd/bidlobot` | FR-01, FR-17, FR-18, NFR-02, NFR-05 | present (fixed T06) | keep | Строгий `Config.Validate`, `tgClient` в капче, `SetBotUsername`, упорядоченный shutdown до `store.Close()`; покрытие 33.3%. |
| `internal/bot` (core/routes/health/setup/help/cooldown) | FR-01, FR-17, FR-18, NFR-01, NFR-02, NFR-03, NFR-04 | present (fixed T06/T07) | keep | `registerGameRoutes` после `sgGroup.Use`, `handlerMu`+`stopped`, безопасный `HealthServer.Stop`, `MessageThreadID` в cooldown/help, убрана строка про модерацию. |
| `internal/bot` (membership, captcha, owner_chats) | FR-01, FR-02, FR-13, NFR-03 | present (fixed T06) | keep | Owner-gate на Group/Supergroup/Channel, rejoin через `MemberIsMember()`, `AnswerExpired` на битый `cap:`, пагинация `/chats` (>25). |
| `internal/bot` (inline, inactivity, professions) | FR-16, NFR-01, NFR-03 | present (fixed T06) | keep | Убран `ModeHTML` в `toResults`, `inactivity.isInlineAdmin` с фильтром ушедших и `AdminCache`, лимит 16 токенов/user в `professions`. |
| `internal/bot` (referral, reputation, rep_reaction) | FR-06, FR-07, NFR-01, NFR-03 | present (fixed T06) | keep | Пер-интеракция `mu`+`closed`+`kind`/`state`, дифф `NewReaction \ OldReaction`, `FlushAll()`, запрет `/praise @bot`, единичное HTML-экранирование. |
| `internal/bot` (games_*.go) | FR-05, NFR-01, NFR-02 | present (fixed T05/T06) | keep | 9 мини-игр + inline router + cooldown; `@`-деактивация и `BattleHandler.Stop()`, проверка рун в метках, `rolled.Date > 0`. |
| `internal/bot` (youtube_*, tiktok_*, instagram_*, xpost, repost_common) | FR-08, FR-09, FR-10, FR-11, NFR-01, NFR-03 | present (fixed T07) | keep | SSRF-клиенты (`safeDialContext`/`safeRoundTripper`/`CheckRedirect`), `ttSlot`, `Setpgid`+`SIGKILL` в `ffprobe`/`yt-dlp`, закрытие FD, `confirmSentMessage*`, `MessageThreadID`, UTF-16/альбом-лимиты, `code`/`pre` skip, `contentClaimMiddleware`; покрытие `internal/bot` 76.6%. |
| `internal/bot` (summarize, deferred, failure_catalog) | FR-12, FR-15, NFR-02, NFR-03 | present (fixed T07) | keep | Пер-пользовательская блокировка `/flush`, `inFlight`, `retrySummarize` с `IsAdmin`/`TryAcquire`/`GlobalAllow`, отброс постоянных ошибок и битого JSON, `MessageThreadID`. |
| `internal/domain/birthday` | FR-14, NFR-03 | present (fixed T05) | keep | `next.Sub(cur)`, `context.WithoutCancel`, trim имён; покрытие 68.6%. |
| `internal/domain/captcha` | FR-13, NFR-02, NFR-03 | present (fixed T05/T06) | keep | Пер-вызов `tryClaim`, `SeekableBytesFile` для `welcome.mp4`, 30s timeout, `chat != nil`; покрытие 78.7%. |
| `internal/domain/cleanup` | FR-18, NFR-04 | retired (T06) | retire | Удалён целиком в T06 вместе с `CLEANUP_*` и `App.AttachDailyCleanup`. |
| `internal/domain/gracekick` | FR-18, NFR-04 | retired (T06) | retire | Удалён целиком в T06 вместе с `gracekick_repo` и бакетом `gracekick`. |
| `internal/domain/membership` | FR-02, NFR-03 | present (fixed T05) | keep | Сохранение admin/creator/restricted при `SourceMessage`; покрытие 77.4%. |
| `internal/domain/monthstats` | FR-04, NFR-01, NFR-02 | present (fixed T05) | keep | Валидация `YYYY-MM`, ациклические замки `flushMu -> mu`, `maxReportUTF16=4000`, отслеживаемая `bgWG`; покрытие 86.5%. |
| `internal/domain/referral` | FR-07, NFR-03 | present (fixed T05) | keep | Fallback `NormalizeName(svc.Name)` в `serviceKey`; покрытие 91.4%. |
| `internal/domain/reputation` | FR-06, NFR-03 | present (fixed T05) | keep | Добавлены доменные тесты (`domain_test.go`, пакет содержит типы/константы). |
| `internal/domain/stats` | FR-03, NFR-01, NFR-02 | present (fixed T05/T08) | keep | `time.FixedZone("MSK")` (80.62 ns/op), копирование `bufferEntry`, `flushMu -> mu`, русские ответы; покрытие 39.0%. |
| `internal/domain/summarize` | FR-12, NFR-01, NFR-03 | present (fixed T05) | keep | `Setpgid`+`-pgid` `SIGKILL`+`WaitDelay`, `filteredEnv`, бюджет `questions`, МСК-таймстемпы, зануление буфера; покрытие 77.3%. |
| `internal/games/*` (`battle`, `dice`, `duel`, `guess`, `hangman`, `quiz`) | FR-05, NFR-02 | present (fixed T05) | keep | Синхронизация RNG и per-chat RMW, составные ключи `(absChatID, msgID)`, TTL+cap в `quiz`; покрытие 77.9%–100.0%. |
| `internal/shared` (`admin`, `format`, `link`, `safe`, `telegram`) | FR-01..FR-17, NFR-02, NFR-03 | present (fixed T03/T08) | keep | `AdminCache` (31.55 ns/op hit, 0 allocs, inflight-дедуп, 15s timeout), `DefuseMentions`, `FormatNumber(MinInt64)`; покрытие 83.2%. |
| `internal/shared/ratelimit`, `retry`, `tgclient` | FR-01..FR-17, NFR-01, NFR-02 | present (fixed T03/T08) | keep | `ratelimit` (767.8 ns/op fast path, 89.0%), `retry` (HTTP 5xx, `Permanent`, 80.6%), `tgclient` (`SeekableBytesFile`, `APIServer`, 52.6%). |
| `internal/storage` | FR-02..FR-18, NFR-02 | present (fixed T02/T06) | keep | `MigrateChatID` (snapshot, аддитивный merge), `captcha_repo`, `deferred_repo`, удалён `gracekick_repo`; покрытие 78.8%. |
| `internal/testutil` | NFR-02, NFR-04 | present | keep | Тестовые моки и фабрики обновлений (`MockAPI`). |
| `internal/text` | FR-01..FR-16, NFR-04 | present (fixed T06) | keep | Единый каталог русских сообщений; мёртвые константы `ErrSummarize*` удалены в T06. |
| `internal/farmweb/`, `internal/gameengine/` | NFR-04 | retired (T01) | retire | Пустые локальные директории удалены в T01. |
| `scripts/backup.sh`, `.omp/skills/bidlobot-deploy/scripts/{deploy,status}.sh` | NFR-04, NFR-05 | retired (T09) | retire | Удалены в T09 (дубль `deploy/backup.sh` и VM100-скрипты). |
| `Dockerfile`, `docker-compose.yml`, `.github/workflows/*`, `deploy/*` | FR-18, NFR-03, NFR-05 | present (fixed T09) | keep | SHA-пининг `ci.yml`, `concurrency`+`-race`+`grep` в `publish.yml`, `YT_DLP_SHA256` в `Dockerfile`, `flock`+`EXIT`-trap+NUL-ротация в `deploy/backup.sh`, актуальные `env.example`. |
| `README.md`, `CLAUDE.md`, `AGENTS.md`, `docs/llm/*` | FR-18, NFR-04, NFR-05 | present (fixed T09) | keep | `validate.sh` (`cd ... \|\| exit 1` + закрывающий `---`), синхронизированы все спецификации (0 errors, 0 warnings, 0 stale, чистый `shellcheck`). |
