# Master Audit Findings Register

Консолидированный реестр всех подтверждённых дефектов полного пятислойного аудита BidloBot (базовый коммит `10b7581`). Каждая запись привязана к задаче `tasks/NN-*.md` и требует регрессионного теста (bad path red -> fix -> green) и whole-class sweep.

## Сводка по задачам

| Задача | Область | Статус | Критич. / Выс. | Сред. / Низк. |
|---|---|---|---|---|
| `01` | RDD-каркас, пустые директории, `.gitignore`/`.dockerignore` (`/env`, `.omp/`) | `done` | 1 | 2 |
| `02` | `internal/storage/` (`MigrateChatID`, `bolt.go`, `captcha_repo`, `deferred_repo`) | `done` | 4 | 2 |
| `03` | `internal/shared/` (`ratelimit`, `retry`, `tgclient`, `admin`, `format`) | `done` | 4 | 4 |
| `05` | `internal/domain/` и `internal/games/` (гонки, HTML-инъекция, `pi_runner`, `stats`, `quiz`/`battle`, `captcha`, `membership`) | `done` | 8 | 12 |
| `06` | `cmd/bidlobot/` и `internal/bot/` core (wiring, shutdown, `routes.go`, `admission`, `rep_reaction`, `referral`, `inline`, `config`, чистка мёртвого кода) | `done` | 8 | 11 |
| `07` | `internal/bot/` медиа/контент/очередь (SSRF, `/flush`, `tiktok`, `instagram`, `xpost`, `youtube`, `summarize`, `MessageThreadID`) | `done` | 10 | 8 |
| `09` | CI/CD, Docker, backup/deploy-скрипты и синхронизация `docs/llm/*`, `README.md`, `CLAUDE.md` | `done` | 4 | 10 |
| `11` | Post-deploy TikTok comment shortlinks, Happy Eyeballs dialer, streaming timeout & `tikwm` retries (`T1..T7`) | `done` | 5 | 2 |

## Детальный реестр подтверждённых багов

### Задача 01 — RDD-контур и гигиена репозитория (`done`)
- **A01-1 [HIGH]** `.gitignore` и `.dockerignore` не исключают `/env` (рекомендованный файл секретов из `README.md`/`docker-compose.yml`), а `.dockerignore` не исключает `.omp/`.
- **A01-2 [LOW]** Пустые локальные директории `internal/farmweb/` и `internal/gameengine/{automat,farm,prod}/` остались после отката.
- **A01-3 [LOW]** Отсутствует RDD-каркас и `AGENTS.md` с правилами валидации и дисциплины хоста.

### Задача 02 — Хранилище `bbolt` (`internal/storage/`) (`done`)
- **S1 [CRITICAL]** `migrate.go:250-299,344-373,383-399,409-440` — `Put` + `Delete` внутри активного цикла `bbolt.Cursor` пропускает ~50% ключей на материализованных страницах.
- **S2 [HIGH]** `migrate.go:53-86`, `bolt.go:17-45` — `MigrateChatID` пропускает 11 chat-scoped бакетов (`reputation`, `dice_leaderboard`, `quiz_leaderboard`, `guess_round`, `guess_wins`, `hangman_round`, `gracekick`, `captcha`+`captcha_user_idx`, `inactivity_settings`, `professions`, `profession_stacks`, `deferred_jobs`, очистка `tiktok_videos`); `bolt.go` не создаёт `guess_round`, `guess_wins`, `hangman_round`.
- **S3 [HIGH]** `migrate.go:130-139,180-189,262-292,421-434` — `MigrateChatID` перезаписывает уже накопленные данные в `newAbs` вместо аддитивного слияния.
- **S4 [HIGH]** `captcha_repo.go:58-77` — `Delete` неатомарен, может удалить индекс новой капчи другого цикла и глотает ошибки `Delete`.
- **S5 [MEDIUM]** `deferred_repo.go:92-108,120-136` — одна битая JSON-запись в `deferred_jobs` ломает `/flush` для всех пользователей и не удаляется GC.
- **S6 [LOW]** `migrate.go:28-31,66-77,100-101,155-156,196` — 4 счётчика `MigrationReport` не заполняются; в `migrateStats`/`migrateMembers`/`migrateChats` нет проверки `bkt == nil`.

### Задача 03 — Общая инфраструктура (`internal/shared/`) (`done`)
- **R1 [HIGH]** `ratelimit/ratelimit.go:409-420` — гонка `tryExitIfEmpty` -> `deleteBucket` удаляет активный бакет после разблокировки `b.mu`, порождая два воркера на чат и ломая лимит 15/мин.
- **R2 [HIGH]** `shared/admin.go:61-93` — глобальный `c.mu.Lock()` удерживается на время сетевого `GetChatAdministrators(context.Background())` без тайм-аута и без очистки устаревших записей.
- **R3 [HIGH]** `retry/retry.go:228-267`, `tgclient/slideshow.go:157-163` — `classify` не распознаёт реальные HTTP 5xx от `telegoapi` как `kindServerError` и повторно отправляет слайдшоу после `response.Ok == true` при ошибке декодирования, а также ретраит локальные ошибки `rewind`/marshal.
- **R4 [HIGH]** `tgclient/client.go:205-212`, `tgclient/slideshow.go:174` — `rewindUploadBody` тихо пропускает не-`io.Seeker` (`telegoutil.FileFromBytes` в `captcha/welcome.mp4`); `richTransportError.Error()` при пустом токене вставляет `[REDACTED]` между всеми символами.
- **R5 [MEDIUM]** `tgclient/client.go:408-456,475` — `CopyMessage`/`CopyMessages` при кросс-чат копировании может мигрировать не тот чат; реплей `Send*` после миграции оставляет устаревший `ReplyParameters`; `EditMessageText` с `ChatID.ID == 0` передаёт `oldAbs = 0`.
- **R6 [MEDIUM]** `tgclient/slideshow.go:116-145` — захардкожен `https://api.telegram.org` вместо `c.bot.APIServer()`.
- **R7 [MEDIUM]** `shared/format.go:51-77` — `UserDisplay` и `UserDisplayFull` не деактивируют `@` в `firstName` и не экранируют/не очищают `username`.
- **R8 [LOW]** `shared/format.go:11-14` — `FormatNumber(math.MinInt64)` уходит в бесконечную рекурсию.

### Задача 05 — Домены и игры (`internal/domain/`, `internal/games/`) (`done`)
- **D1 [HIGH]** `games/guess/service.go:99`, `games/hangman/service.go:105` (`cmd/bidlobot/games.go:45,49`) — гонка данных на несинхронизированном `*math/rand.Rand`.
- **D2 [HIGH]** `domain/stats/buffer.go:196-226` — гонка чтения `*bufferEntry` в `GetMerged` после снятия `b.mu`.
- **D3 [HIGH]** `games/quiz/store.go:42-97` (`bot/games_quiz.go:203`, `bot/games_trivia.go:58-94`) — гонка чтения `*ActiveQuiz` без блокировки + неограниченная утечка памяти нерешённых викторин + коллизия `message_id` между чатами (`battle.Registry` тоже).
- **D4 [HIGH]** `domain/stats/handler.go:76-81`, `domain/monthstats/service.go:88-124,191` — HTML-инъекция и неограниченное засорение `stats_month_summary` невалидным `/stats month <arg>`, а также отсутствие лимита 4096 символов на отчёт месяца.
- **D5 [HIGH]** `domain/summarize/pi_runner.go:42-69` — нет `Setpgid`/убийства группы процессов/`WaitDelay` (зависание stdout и вечный `ErrBusy`) и утечка секретов окружения (`TG_BOT_TOKEN`, `BOT_OWNER_ID`, `INSTAGRAM_*`) в подпроцесс `omp`.
- **D6 [HIGH]** `domain/stats/buffer.go:21-24,281-282` — игнорируемая ошибка `time.LoadLocation` (nil panic) и чтение tzdata с диска на каждое сообщение.
- **D7 [HIGH]** `domain/membership/service.go:36` — `RecordMessage` понижает статус админа/создателя/restricted до `StatusMember`.
- **D8 [HIGH]** `domain/monthstats/buffer.go:158-174` и `domain/stats/buffer.go:108-115` — окно потери данных при чтении во время `flush` (перманентная мемоизация неполного месяца), отменённый `ctx` при финальном flush, потеря сигнала `Stop()`, неотслеживаемая горутина `SetLiveTrackStart`.
- **D9 [MEDIUM] [RETIRED in T06]** `domain/cleanup/cleanup.go:39-66` — мёртвый пакет `cleanup` удалён целиком в задаче 06 по директиве владельца о вычистке мёртвого кода.
- **D10 [MEDIUM] [RETIRED in T06]** `domain/gracekick/gracekick.go:205,264-292` — мёртвый пакет `gracekick` удалён целиком в задаче 06 вместе с `gracekick_repo` и `AttachDailyCleanup`.
- **D11 [MEDIUM]** `domain/captcha/service.go:103-163,229-275` — повторная попытка после сбоя кика на неверном ответе, гонка `OnAnswer`/`Sweep`, отсутствие проверки `chat == nil` в `chatDefaultPerms`, не-`Seeker` `welcome.mp4`.
- **D12 [MEDIUM]** `games/{guess,hangman,dice}` — неатомарный read-modify-write при конкурентных запросах в одном чате.
- **D13 [MEDIUM]** `domain/summarize/prompt.go:75-111`, `buffer.go:88-100` — `questions` не учтены в бюджете токенов, таймстемпы транскрипта в UTC вместо МСК; `buffer.go` не зануляет вытесненные слоты и условие компакции `> 4*maxPerChat` недостижимо.
- **D14 [LOW]** `referral/match.go` (`NormalizeName` fallback), `battle/battle.go:89` (байты вместо рун), `birthday/service.go:95,211,249` (часы, rollback на отменённом `ctx`, пробельное имя), `stats/service.go:43` (английский пустой ответ), `domain/reputation` (0% тестов).

### Задача 06 — Ядро бота, маршрутизация, авторизация, меню и конфиг (`cmd/bidlobot/`, `internal/bot/`) (`done`)
- **B1 [CRITICAL]** `app.go:305-312,477-508`, `cmd/bidlobot/main.go:296-314` — неотслеживаемые фоновые горутины (`statsBuffer.Run`, `monthBuffer.Run`, `runDeferredGC`, `flushDeferredJobs`) и гонка `app.Run`/`app.Stop`/`limiter.Close`/`store.Close` с доступом к закрытому `bbolt`.
- **B2 [HIGH]** `cmd/bidlobot/main.go:286` — `captcha.NewService` передан голый `tgClient.Bot()` в обход rate-limit/retry/migration.
- **B3 [HIGH]** `internal/bot/app.go:658-671,687` — nil-pointer panic в `handleHelpSupergroup` при `msg.From == nil` и строка `"и модерация"` в `helpSupergroup`.
- **B4 [HIGH]** `internal/bot/app.go:296,478-485`, `health.go:138-177` — гонка данных на `a.handler` и вечный deadlock `HealthServer.Stop()` без `Start()`.
- **B5 [HIGH]** `internal/bot/routes.go:64-97` — `registerGameRoutes` стоит ДО `sgGroup.Use(...)`, из-за чего все 13 игровых/репутационных команд обходят наблюдателей членства, статистики, индекса реакций, профессий и суммаризации.
- **B6 [HIGH]** `internal/bot/membership.go:74-156` — обход owner-only допуска через добавление в обычную группу/канал с последующим апгрейдом в супергруппу.
- **B7 [HIGH]** `internal/bot/rep_reaction.go:292-316` — `Handle` не вычитает `OldReaction` из `NewReaction` (фантомное повторное начисление репутации у Premium-пользователей); `repBatcher` не сбрасывается на `Stop()`.
- **B8 [HIGH]** `internal/bot/referral.go:453-568,774-868,946` — гонка на `*referralInteraction`, отсутствие проверки `kind`/`state`, TOCTOU на позиционном индексе `services[idx]`, поглощение сообщений в `stateAwaitChoice`.
- **B9 [MEDIUM]** `internal/bot/inline.go:268-283` — `ParseMode: ModeHTML` в `toResults` ломает inline-запросы с `<`, `>`, `&`; `inactivity.go` и `professions.go` — API-амплификация `GetChatMember` и вытеснение чужих токенов неавторизованными inline-запросами.
- **B10 [MEDIUM]** `internal/bot/reputation.go`, `rep_reaction.go`, `referral.go`, `games_battle.go` — двойное HTML-экранирование `FirstName`, боты допускаются через `/praise @bot`, утечка `@` пингов в `/battle` и `/refs`, фиксированный массив `[10]string` в `HandleRepTop`.
- **B11 [MEDIUM]** `internal/bot/captcha.go:36-45,67-76` — обход капчи через `restricted(is_member=false)` и неотвеченный `AnswerCallbackQuery` на битый `cap:`.
- **B12 [MEDIUM]** `internal/bot/predicates.go:58-76`, `cooldown.go:88-90`, `games_dice.go:75-78`, `setup.go:22-23`, `text/messages.go:19-22` — `textCommandPredicate` перехватывает команды чужих ботов и чувствителен к регистру; `gateMsg` пропускает `msg.From == nil`; `time.Unix(0,0).IsZero()` мёртвая ветка; английские описания `rep`/`reptop`; мёртвые константы `ErrSummarize*`.
- **B13 [MEDIUM]** `cmd/bidlobot/config.go:88-96,135-157,196-198` — тихий fallback `envInt`/`envBool`, мёртвые поля/парсинг `CLEANUP_*` (удалены вместе с `cleanup`/`gracekick` в T06) и пропуск пустых `PI_BINARY`/`PI_MODEL`.

### Задача 07 — Медиа-пайплайны, SSRF, `/flush` и темы (`internal/bot/`) (`done`)
- **M1 [CRITICAL]** `tiktok_source.go`, `tiktok_comment.go`, `tiktok_repost.go`, `tiktok_audio.go`, `xpost.go` — сквозной SSRF и обход allowlist через редиректы, отсутствие фильтрации приватных/loopback/link-local IP и непроверенные `play`/`final` URL.
- **M2 [HIGH]** `deferred.go:29-132` — параллельный `/flush` дублирует задачи; `retrySummarize` паникует при `nil`, обходит `IsAdmin`, `TryAcquire`, `GlobalAllow()`, `igSlot`, зацикливается на `ErrNoMessages`/4xx, игнорирует ошибку `Delete` и ломает арифметику при неизвестном типе.
- **M3 [HIGH]** `tiktok_repost.go:182-226` — неограниченный запуск горутин/`yt-dlp` (OOM-DoS в контейнере 256 МБ).
- **M4 [HIGH]** `xpost.go`, `tiktok_comment.go`, `repost_common.go`, `youtube_sanitizer.go` — утечка `@` пингов из внешнего контента и неэкранированного/двойного HTML-экранирования.
- **M5 [HIGH]** `xpost.go:520-636` — утечка файловых дескрипторов в `materializeXPostItem`/`materializeXPostItems`, лишняя загрузка видео сверх 10 элементов, `truncateUTF16` при `limit <= 2`.
- **M6 [HIGH]** `tiktok_repost.go:65-76` — `ffprobe` без `context.WithTimeout` и без `--`.
- **M7 [HIGH]** `repost_common.go`, `tiktok_repost.go`, `instagram_repost.go`, `tiktok_comment.go`, `deferred.go`, `summarize.go`, `app.go` — потеря `MessageThreadID` в форумных топиках.
- **M8 [HIGH]** `repost_common.go`, `tiktok_comment.go`, `summarize.go` — нарушения лимитов Telegram UTF-16 (>1024 подпись, >4096 текст, >10 элементов альбома).
- **M9 [HIGH]** `tiktok_repost.go:96,117-136`, `youtube_sanitizer.go:34`, `youtube_entities.go:212` — ложные срабатывания `\b` в URL, отсутствие проверки схемы/userinfo/пути в `tiktokDecision` и мутация URL внутри `code`/`pre` спанов.
- **M10 [HIGH]** `tiktok_repost.go:365`, `instagram_repost.go:341`, `tiktok_source.go:132,165`, `summarize.go:148` — неверная классификация `>50 MiB` / `ErrNoMessages` / `context.Canceled` / битого JSON как временных ошибок.
- **M11 [MEDIUM]** `repost_common.go:136-214,278-319`, `tiktok_comment.go:147-154,743-761`, `instagram_repost.go:293`, `routes.go:104-116` — грязный `workDir` между попытками `ytDlpRetry`, `time.Sleep` без `ctx`, отсутствие проверки `sent == nil || sent.MessageID <= 0`, `tikwmPace` без `ctx` и сканирование комментариев без дедлайна, потеря `msg.Text` в Instagram, конфликт нескольких контент-middleware на одном сообщении.

### Задача 09 — CI/CD, деплой, бэкапы и синхронизация документации (`done`)
- **O1 [HIGH]** `.github/workflows/ci.yml:67` (непиненный `actions/checkout@v4`, лишний `fetch-depth: 0`, нет `gofmt`/`validate.sh`) и `publish.yml` (нет `concurrency`, нет `-race`, избыточный `packages: write`, хрупкий `sed`) — исправлены в T09.
- **O2 [HIGH]** `deploy/backup.sh` (добавлены `trap` перезапуска бота, `flock`, NUL-безопасная ротация, `sync`) и мёртвый дубль `scripts/backup.sh` (удалён в T09).
- **O3 [MEDIUM]** `Dockerfile` (`ARG YT_DLP_SHA256`, удалены `git`/`backups`), `deploy/env.example` и `.env.example` (удалены `CLEANUP_*`, добавлены `HEALTH_PORT`/`CAPTCHA_*`/`BIRTHDAY_ENABLED`), мёртвые VM100-скрипты `.omp/skills/bidlobot-deploy/scripts/{deploy,status}.sh` удалены в T09 с сохранением `deepseek.com/default/key` в `docs/llm/70_deployment.md`.
- **O4 [MEDIUM]** `docs/llm/validate.sh` (`cd "$ROOT" || exit 1` + проверка закрывающего `---`, SHA-256 закреплён в `judge_manifest.md`), `docs/llm/56_tiktok_repost.md` (закрывающий `---`) и полная синхронизация `README.md`, `CLAUDE.md`, `docs/llm/*` (0 errors, 0 warnings, 0 stale).

### Задача 11 — Post-deploy надёжность TikTok-комментариев и скачивания видео (`done`)
- **T1 [CRITICAL]** `tiktok_comment.go:279-292`, `tiktok_repost.go:268-281` — `resolveTikTokURL` делает полный `GET` до конечной страницы `www.tiktok.com` и при SNI-разрыве/ошибке молча отбрасывает уже полученный заголовок `Location` (с `share_comment_id`), без лога откатываясь в обычное видео без комментария.
- **T2 [HIGH]** `tiktok_comment.go:244-275`, `tiktok_repost.go:104-112` — `isTikTokShortLink` не распознаёт короткие ссылки `tiktok.com/t/...`, `isTikTokHost` режет поддомены кроме `www`/`m`/`vm`/`vt`, а `tiktokCommentIDFromURL`/`tiktokVideoID` не распознают `/v/<id>.html` и `/photo/<id>`.
- **T3 [HIGH]** `tiktok_comment.go:127`, `tiktok_source.go:39,113,144` — `tiktokCommentHTTPClient` имеет жёсткий `http.Client.Timeout = 30s`, который обрывает потоковую загрузку 50 MiB видео/аудио на 30-й секунде, перебивая `mirrorDownloadTimeout = 120s`.
- **T4 [HIGH]** `tiktok_source.go:75-175`, `tiktok_comment.go:153-178,342-375` — `fetchTikTokMedia`, `tikwmGet` и CDN-скачивание не делают ни одного ретрая на транзиентный `tikwm` `code=-1` (`Free Api Limit`), HTTP `429`/`5xx` и сетевые сбросы, из-за чего на SNI-фильтрованном провайдере видео сразу проваливается в нерабочий `yt-dlp`.
- **T5 [HIGH]** `repost_common.go:108-148` — последовательный цикл `for _, ip := range ips` с `Timeout: 15s` на IP в `safeDialContext` сломал RFC 6555 Happy Eyeballs; на multi-IP Akamai/Cloudflare хостах или при недоступном IPv6 запрос зависает до таймаута клиента вместо переключения на рабочий IPv4.
- **T6 [MEDIUM]** `tiktok_repost.go:223,241,270`, `tiktok_comment.go:837-905` — общий 90-секундный контекст `processTikTokComment` делится между сканированием комментариев (`fetchTikTokComment`, до 40 запросов × 1.5с + RTT) и `postTikTokVideo`/`sendTikTokComment`, урезая бюджет загрузки видео.
- **T7 [MEDIUM]** `tiktok_comment.go:279-292`, `repost_common.go:159` — ссылки и редиректы `http://` на TikTok-хостах принимаются `validTikTokURL`, но отклоняются `safeRoundTripper` без апгрейда на `https://`.
