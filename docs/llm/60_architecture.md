---
id: architecture
kind: spec
touches:
  - cmd/bidlobot/
  - internal/bot/
  - internal/domain/
  - internal/games/
  - internal/shared/
  - internal/storage/
  - internal/testutil/
  - internal/text/
written: 2026-05-14
updated: 2026-12-29
---

# Architecture

How the binary is composed and where the moving parts live. Read after
`PRD.md` and `50_telegram.md`, before changing wiring. Revised
2026-08-11 for the post-moderation content-tools era (DM console
removed in caa8f55).

## Layout

```
cmd/
  bidlobot/        production entrypoint; wires everything below

internal/
  bot/
    routes.go          registerRoutes: middleware order + command routes
    app.go             App wiring, background goroutines, shutdown
    setup.go           setMyCommands scopes
    membership.go      membership observers + admission gate + onboarding
    captcha.go         new-member captcha wiring (opt-in)
    deferred.go        /flush per-user retry queue
    summarize.go       /summarize + /итог handler
    youtube_sanitizer.go  YT si=/is= strip (copy-then-delete, entity-preserving)
    repost_common.go      shared repost pipeline: SSRF clients, content claim, yt-dlp ladder, upload-then-delete tail, deferred queue
    tiktok_repost.go      TikTok video/photo repost (mirror -> yt-dlp, bounded ttSlot)
    tiktok_source.go      tikwm mirror: resolve + stream the MP4
    tiktok_comment.go     TikTok comment quote pipeline
    instagram_repost.go   Instagram reel/post repost (yt-dlp only, igSlot)
    xpost.go              X/Twitter FixTweet API single-message repost (xpostSlot)
    spotify.go            Spotify track repost (oEmbed metadata + yt-dlp mp3, spSlot)
    referral.go           referral catalog UX
    reputation.go         praise/roast/rep economy
    rep_reaction.go       👍/👎/🤡 reaction-to-rep batcher
    games*.go             game registry + handlers (dice/battle/quiz/...)
    inline.go             read-only inline catalog + inactivity/professions menus
    cooldown.go           per-user per-command flood gate
    failure_catalog.go    randomized Russian decline phrases
  domain/
    membership/  Member + Chat upserts; activity truth source
    birthday/    daily profile birth-date greeting; 48h marker lifecycle
    stats/       lifetime counters + daily + Russian display
    monthstats/  per-calendar-month nominations engine
    captcha/     math challenge lifecycle + welcome animation
    summarize/   RAM ring buffer + OMP/Pi runner (Setpgid/filteredEnv)
    referral/    referral matching/validation
    reputation/  balance economy rules
  games/           dice / battle / duel / guess / hangman / quiz
  shared/          admin cache, target resolve, format
  shared/safe.go   Go(): panic-safe background goroutine launcher
  shared/ratelimit per-chat outgoing token bucket
  shared/retry     429 + 5xx + transport retry policy, per-attempt deadline
  shared/tgclient  composed wrapper: migration -> retry -> rate-limit;
                   standard sends plus server-side copy and the
                   rich-message slideshow sender (photos + audio)
  storage/         bbolt repos + key conventions + additive migration
  testutil/        MockAPI + recorder + update factories
  text/            user-facing Russian strings (single source)
```

## Call graph

```
   Telegram Bot API
          ^
+-----------------------------+
|  shared/tgclient.Client     |  (migration -> retry -> ratelimit)
+-----------------------------+
     ^            ^            ^
 membership   stats svc    summarize
 observers    (read)       svc (Pi)
     ^            ^            ^
     |            |            |
+----+------------+------------+--------------------------+
|              internal/bot routing layer                 |
|                                                         |
|  PRIVATE (privatePredicate):                            |
|   /help /start (same text) + /chats (owner console,     |
|   revoke flow)                                          |
|                                                         |
|  PUBLIC (supergroupPredicate):                          |
|   passive observers, in order:                          |
|     membership -> stats count -> rep author index       |
|     -> professions observer -> summarize recorder       |
|   content claim guard + middlewares, in order:          |
|     contentClaimMiddleware -> youtubeSanitizer ->       |
|     tiktokReposter -> instagramReposter -> xpostReposter|
|     -> spotifyReposter                                  |
|   games routes (slash + callbacks, after observers)     |
|   cooldown-gated commands: /stats /flush /help          |
|     /summarize+/итог /refs /refreg /refreport           |
|   InlineService -> catalog + native member menus       |
|                                                         |
|  fanouts:                                               |
|   message_reaction -> battle observer + rep reactor     |
|     + membership                                        |
|   my_chat_member  -> admission gate + onboarding        |
|   chat_member     -> membership + captcha               |
|  callbacks (order matters):                             |
|   quiz/trivia (g1:) -> inline menus (ina:/pro:) ->      |
|     captcha (cap:) -> referral (rf:) -> owner (oc:)   |
+---------------------------------------------------------+
                            ^
                   telegohandler.BotHandler
                            ^
                   long-poll / GetUpdates
```

Middleware order in `routes.go` (root `loggingHandler` first):
`privateGroup` (/help /start /chats) and `sgGroup` (supergroup).
`sgGroup.Use` chain = `membershipMessageMiddleware` ->
`statsCountHandler` -> `repAuthorIndexMiddleware` -> professions observer ->
`summarizeRecorder` -> `contentClaimMiddleware` -> `youtubeSanitizer` ->
`tiktokReposter` -> `instagramReposter` -> `xpostReposter` -> `spotifyReposter`. The
observers MUST see the original human message before content middlewares
replace it, and `registerGameRoutes` runs AFTER all `sgGroup.Use(...)`
observers so slash commands are observed uniformly. `contentClaimMiddleware`
ensures a multi-platform message is claimed/deleted by at most one content
middleware.

App-level middleware in `Run`: `recoverMiddleware` (outermost - a panic
in any route below becomes a log record instead of a dead process),
then `inFlightMiddleware` (per-update WaitGroup). The /health freshness
window is keyed on the long-poll loop instead (`App.pollUpdates`
heartbeats on every completed `getUpdates` cycle, empty ones included);
the update path no longer feeds health state.

Side-effect axes:
- Every chat-visible send flows through `tgclient.Client` (per-chat
  rate limit -> retry -> migration): stats, games, reputation,
  referrals, summarize placeholder/edit, sanitizer/reposter sends,
  captcha mute/kick/welcome, birthday greetings, onboarding. This
  keeps high-volume public paths inside Telegram's 20 msg/min/chat
  budget under load.
- Heavy media work (TikTok/Instagram/Spotify download/upload, xpost
  render/videos, captcha welcome animation) runs **fire-and-forget** through
  `shared.Go(log, name, fn)`, which spawns the goroutine behind a
  `recover` so a panic there cannot kill the process; the body builds its
  own `context.Background()` because the update loop is sequential and a
  synchronous multi-hundred-KB upload would stall every member's update.
  TikTok/Instagram/xpost/captcha are deliberately NOT in `App.inFlight`
  (best-effort; shutdown may lose one). Spotify's live and overflow-queue
  workers ARE tracked in `App.inFlight` and use the cancellable
  `App.workerContext()` (canceled by `App.Stop()` and by `Run` ctx), so
  shutdown cancels outstanding downloads and drains pending queue writes
  before storage closes. Summarize and `/flush` workers ARE tracked too.
- Callbacks are routed by disjoint prefix predicates (`g1:` quiz/trivia,
  `ina:` inactivity menu, `pro:` professions menu, `cap:` captcha,
  `rf:` referrals, `oc:` owner chats); there is no legacy catch-all
  dispatcher.

## bbolt schema (`storage/bolt.go`)

| Bucket | Key | Value |
|--------|-----|-------|
| `profiles`, `profiles_by_chat` | n/a | empty placeholders (archived bio domain) |
| `members` | `m:<userID>:<absChatID>` | `membership.Member` JSON |
| `members_by_chat` | `mc:<absChatID>:<userID>` | secondary index |
| `chats` | `c:<absChatID>` | `membership.Chat` JSON |
| `stats` | `s:<userID>:<absChatID>` | `stats.Stats` JSON |
| `stats_by_chat` | `sc:<absChatID>:<userID>` | secondary index |
| `stats_daily` | `d:<absChatID>:<YYYY-MM-DD>` | per-day counters (MSK day) |
| `stats_month` / `stats_month_idx` | month counters | per-(chat, "YYYY-MM", user) |
| `stats_month_state` / `stats_month_summary` | per-chat | import HWM, sealed months, memoized HTML |
| `stats_month_imported_ids` | per-chat | dedupe set (import path) |
| `dice_leaderboard`, `quiz_leaderboard`, `guess_round`, `guess_wins`, `hangman_round` | per-chat | game state and leaderboards |
| `reputation` | `r:<absChatID>:<userID>` | `{balance}` |
| `captcha` | `cc:<id>` | challenge |
| `captcha_user_idx` | `ccu:<absChatID>:<userID>` | active challenge lookup |
| `referral_services` | `rfs:<absChatID>:<svcID>` | service |
| `referral_services_name_idx` | `rfsn:<absChatID>:<name>` | name -> service ID |
| `referrals` | `rf:<absChatID>:<refID>` | referral |
| `admission_attempts` | `aa:<userID>` | 8-byte BE counter |
| `deferred_jobs` | `dj:<zero-padded UnixNano>` | JSON `DeferredJob` (FIFO) |
| `birthday_greeted` | `bg:<absChatID>:<YYYY-MM-DD>:<userID>` | 8-byte BE UTC timestamp; 48h TTL |
| `tiktok_videos` | `tv:<absChatID>:<videoID>` | message id of the bot TikTok repost |
| `inactivity_settings` | `c:<absChatID>` | inactivity threshold in elapsed hours |
| `professions` | `c:<absChatID>` | JSON entries with a profession name and stable Telegram user IDs |
| `profession_stacks` | `mc:<absChatID>:<userID>` | JSON list of canonical technology names |

`dm_sessions`, `warnings`, `warns_by_target`, `pending_actions`, and
`gracekick` were removed with the retired moderation/cleanup surfaces.
The short-lived Spotify group-audio library bucket (`spotify_tracks`) is
also no longer created or read; existing databases keep it untouched on
disk until the bot's old data is discarded. Active buckets are created
idempotently in `storage.NewBoltStore`. `MigrateChatID` snapshots cursors
before mutating and additively migrates all chat-scoped buckets (stats,
members, chats, monthstats, dailystats, birthday markers, referrals,
reputation, captcha + index, deferred_jobs, game leaderboards/rounds,
inactivity, professions, profession_stacks, and clears stale
tiktok_videos).

## Key invariants

1. **Membership is bottom-up.** No `getChatMembers`; the bot learns a
   user only from an observed event. No import path anymore (removed
   caa8f55).
2. **Reactions count for the legacy activity lifecycle, not the inline inactivity list.** The inline list reads `LastMessageAt` only.
3. **No moderation surface.** No public or DM moderation commands exist.
   Do not reintroduce public moderation, advertise it in
   `helpSupergroup`/`setCommands` group scope, or route destructive
   actions through inline (inline posts publicly).
4. **Content middlewares are repost-then-delete (YT, TikTok, Instagram,
   xpost)**, never delete-first. A failed repost (or unconfirmed
   `MessageID <= 0`) leaves the original intact. Spotify is add-only: it
   NEVER deletes the original (live or `/flush`) because edits during the
   pending upload cannot be verified through the Bot API; this also keeps
   photos, albums, hidden link targets and formatting intact.
5. **No third-party pings.** No user-triggered command emits
   `@handle` / `tg://user?id=` / `text_mention` for a third party;
   attribution headers render inert display names, and quoted message
   text (the reputation reaction report) is escaped with every `@`
   defused by U+2060 for the same reason. The birthday greeting is a
   scheduled exception that mentions the birthday member only, never a
   bystander.
6. **Owner-gated installation.** Non-owner bot adds trigger immediate
   LeaveChat + owner DM notice (bounded to 2 per actor).
7. **Cooldown is self-evicting.** Per-(user,command) gate sweeps
   entries older than 10m every 5m - bounded memory.
8. **Workers respect app context.** Deferred GC, captcha sweep, birthday
   check, `/flush` workers, summarize, and Spotify live/overflow workers take
   bounded/cancellable contexts and `inFlight`; `App.Stop()` cancels
   `workerContext()` then waits `inFlight` up to `ShutdownTimeout` (10s),
   cancels pending battle timers, flushes reaction-rep batches and
   stats/monthstats buffers, and closes the health server before `main`
   closes bbolt.
9. **Heavy sends never block the loop.** Media workers run through
   `shared.Go` behind bounded concurrency slots (`ttSlot`=2, `igSlot`=1,
   `spSlot`=1, `xpostSlot`=1) and SSRF-hardened HTTP clients. `spSlot` is
   released via `defer` (including panics) both live and on deferred replay.
10. **Privacy + admin guard inputs.** Without `setprivacy: disabled`
    the sanitizer/reposters/summarize recorder never see message
    content; startup logs report `can_read_all`.

## Subscription set

`AllowedUpdates` (`app.go`): `message`, `callback_query`,
`my_chat_member` (admission + onboarding), `chat_member` (membership +
captcha), `message_reaction` (membership + battle + reputation report),
`inline_query`. No `edited_message`, no `chat_join_request`.

## Background goroutines (`App.Run`)

| Goroutine | Period | Notes |
|-----------|--------|-------|
| stats buffer flush | 60s | lifetime counters; stopped + flushed on `App.Stop()` |
| month buffer flush | 60s | monthly nominations; stopped + flushed on `App.Stop()` |
| deferred GC | 10 min | 48h TTL jobs; tracked in `inFlight` |
| captcha sweep | min(timeout/3, 30s), >=5s | kicks unanswered challenges; tracked in `inFlight` |
| birthday check | daily 10:00 MSK | `BIRTHDAY_ENABLED`; startup catch-up 10:00-20:00; tracked in `inFlight` |
| health server | - | /health + /livez + /version |

## Failure handling

| Failure | Where | Response |
|---------|-------|----------|
| 429 | `retry.Do` | sleep `retry_after`+jitter, retry once |
| 5xx (Telegram API error or HTTP status) | `retry.Do` | 1/2/4/8s backoff, 4 attempts |
| transport (DNS, connect, TLS, read/write timeout, reset) | `retry.Do` | 1/2/4s backoff, 3 attempts; caller cancellation is never retried |
| retried media upload | `tgclient` media wrappers | file bodies are rewound before every attempt: telego streams the body into the multipart part once, so a retry reusing the reader would upload an empty part and Telegram would answer `400 file must be non-empty` - a class the ladder never retries |
| hung Bot API call | `retry.Do` + `tgclient` | per-attempt deadline: 20s control, 240s media; no deadline from the caller still leaves the HTTP client's 65s read / 240s write bounds |
| `migrate_to_chat_id` | `tgclient` | `MigrateChatID` + replay |
| panic in any route | `App.recoverMiddleware` | log with stack; the process and the update loop survive |
| bbolt I/O | service | propagate; reply "временная ошибка" |
| TikTok download/audio fail | `tiktok_repost.go` | mirror first, yt-dlp fallback; both failed -> enqueue to deferred queue; original kept |
| TikTok photo post | `tiktok_photos.go` | one rich-message slideshow: photos + original audio, then delete; transient download/send failures -> deferred queue |
| TikTok slideshow over the attachment/size caps | `tiktok_photos.go` | permanent: `images+audio > 50` or a slide >10 MiB -> decline note, never queued (`errTikTokImageTooLarge`, symmetric with `errTikTokAudioTooLarge`) |
| TikTok slideshow download budget | `tiktok_photos.go` | `slideshowDownloadBudget(attachments)` = 30s + 30s per attachment, so 50 sequential fetches are not cut off by a fixed 120s |
| TikTok 4xx send rejection (too large, forbidden) | `tiktok_repost.go` | public decline note; original kept; never queued (the answer is permanent) |
| TikTok transient send failure (transport, 429, 5xx) | `tiktok_repost.go` | enqueue to the deferred queue; `/flush` replays it |
| Instagram download fail (transport, 429, 5xx) | `instagram_repost.go` | yt-dlp retried 3x; still failing -> enqueue to deferred queue; original kept |
| Instagram photo/carousel post | `instagram_repost.go` | decline note; never queued (no retry can produce a video) |
| Instagram login-walled or rate-limited answer | `instagram_repost.go` | retryable: the full ladder, then the deferred queue (`/flush` retries with the same proxy/cookies) |
| Instagram 4xx send rejection (too large, forbidden) | `instagram_repost.go` | public decline note; original kept; never queued |
| Instagram transient send failure (transport, 429, 5xx) | `instagram_repost.go` | enqueue to the deferred queue; `/flush` replays it |
| Spotify metadata/audio unavailable | `spotify.go` | oEmbed/embed 4xx, empty title, missing artist, yt-dlp "No results"/unavailable markers, or exit 0 with no file (empty search) -> catalogue decline, never queued |
| Spotify metadata/download transient failure | `spotify.go` | oEmbed/embed network/429/5xx/missing metadata or yt-dlp transport failure -> deferred queue (`spotify`), `/flush` retries metadata+download+upload |
| Spotify audio over 50 MiB or 4xx send refusal | `spotify.go` | catalogue decline, original kept, never queued |
| Spotify transient send failure (transport, 429, 5xx) | `spotify.go` | deferred queue; `/flush` replays download+upload and keeps the original (contents unverifiable) |
| Spotify original edit / replay | `spotify.go` | original is never deleted (live or `/flush` replay): edits during the pending upload cannot be verified, and photos/albums/hidden link targets/formatting are preserved |
| Spotify temp dir failure / slot panic / shutdown | `spotify.go`, `deferred.go`, `app.go` | temp dir failure queues or declines; `withSpotifySlot` defers release; live+queue workers and `/flush` batches use the cancellable worker context; Stop cancels slot waits/exports, drains completed queue bookkeeping before DB close |
| xpost any failure | `xpost.go` | decline note; original kept (never deleted) |
| YT sanitizer copy fail (any part) | `youtube_sanitizer.go` | original left intact; partial long-caption posts rolled back |
| summarize provider fail | `summarize.go` | enqueue to deferred queue; placeholder stays |
| summarize timeout/budget | `summarize.go` | Russian error, lower N |
| Game/stats flood | `cooldown.gateMsg` | silent drop (bounded notice) |
| reaction on a message the bot never indexed | `rep_reaction.go` | dropped: no attribution and no rep (Bot API cannot read a message back by id) |
| rep report over the length budget | `rep_reaction.go` | split on block boundaries into several messages, never truncated |
| Per-chat rate burst | ratelimit queue | drop oldest + WARN |
| Non-owner bot add | `membership.go` | LeaveChat + owner DM notice |
| birthday `getChat` error or hidden date | `birthday/service.go` | skip the member; no message |
| birthday `getChatMember` error | `birthday/service.go` | skip the member; no message |
| birthday send failure | `birthday/service.go` | `tgclient` retries; markers cleared; no same-day retry |
| birthday marker write failure | `birthday/service.go` | no send; already-written markers cleared |
| birthday chat bot status `left`/`kicked` | `birthday/service.go` | skip the chat |
| Health DB/poll heartbeat/GetMe | `/health` 503 | reason in body; `/livez` stays 200 |
| SIGINT/SIGTERM | `signal.NotifyContext` | cancel -> `App.Stop()` -> flush -> `db.Close()` |

## Deferred queue

`internal/bot/deferred.go` + `storage/deferred_repo.go`. Per-user
retry queue for failed **TikTok, Instagram and Spotify exports** and
**summarize** calls (commits 81f45c9, 47cdd99; Instagram added
2026-09-25, Spotify added 2026-12-29). Public `/flush` (30s cooldown)
processes the caller's own jobs sequentially in a background goroutine:
tiktok -> `tryTikTokExport` (full download->validate->upload->delete
cycle for videos and photo slideshows; a transient error keeps the job,
while a permanent outcome - over-limit slideshow, over-cap
slide/soundtrack, 4xx upload - is reported once and dropped), instagram
-> `tryInstagramExport` (same cycle through the shared tail; a post that
carries no video, or an upload Telegram refuses with a 4xx, is
reported once and dropped), spotify -> `trySpotifyExport` (oEmbed/embed
metadata -> yt-dlp audio -> `sendAudio`, original never deleted;
a missing track/artist, empty search result, oversized file or 4xx refusal
is reported once, returned as `errDeferredPermanent` so it is counted as
dropped, and removed from the queue), summarize -> `retrySummarize` (re-runs
`Summarize`, edits the placeholder with 25s timeout). Success ->
`Delete(key)` (completed-job deletes use a 5s non-canceled bookkeeping
context so shutdown cannot close storage before the entry is removed).
The batch context derives from `App.workerContext()`, so Stop cancels slot
waits and in-progress exports; the tracked flush worker is waited on before
storage closes. Storage: `deferred_jobs`, key `dj:<zero-padded
UnixNano>` (lexicographic FIFO), JSON `DeferredJob{user_id, type,
chat_id, message_id, message_thread_id, payload, created_at}`, TTL
48h, GC every 10 min. `message_thread_id` is optional
(`json:"message_thread_id,omitempty"`): a retried TikTok/photo/Instagram/
Spotify repost returns to its original topic, while older rows without
the field stay readable and land in the general topic.
Always wired; nil queue (tests) -> failures fall back to decline
replies.

## Where to add a feature

| Want | Touch |
|------|-------|
| New public command | `routes.go` (or `registerGameRoutes`); gate with `a.gateMsg` if floodable; add to `setup.go` scopes + `helpSupergroup` |
| New passive content middleware | `routes.go` sgGroup.Use chain, after the observers; repost-then-delete or add-only discipline |
| New persistent entity | `storage/<e>_repo.go` + bucket in `bolt.go` + domain service |
| New background sweep | `app.go` Run() goroutine; share `App.inFlight` if it must block shutdown |
| New daily job | `internal/domain/<name>/` service + `App.Attach<Name>` + a tracked goroutine in `app.go` Run |
| New /health probe | `health.go` healthChecker |
| New callback family | `routes.go` with a unique prefix predicate (`ina:`, `pro:`, `cap:`, `rf:`, `oc:`, `g1:`) |
