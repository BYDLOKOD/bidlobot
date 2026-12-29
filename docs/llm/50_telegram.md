---
id: telegram
kind: guide
touches:
  - internal/shared/telegram.go
  - internal/shared/tgclient/
  - internal/bot/cooldown.go
  - internal/bot/setup.go
  - internal/bot/app.go
  - internal/bot/middleware.go
  - internal/bot/membership.go
  - internal/bot/captcha.go
  - internal/domain/birthday/
  - internal/bot/routes.go
  - internal/bot/spotify.go
  - internal/bot/repost_common.go
  - internal/bot/deferred.go
  - internal/bot/inline.go
  - internal/bot/inactivity.go
  - internal/bot/professions.go
  - internal/bot/professions_picker.go
  - internal/bot/professions_store.go
  - internal/storage/migrate.go
written: 2026-05-14
updated: 2026-12-29
---

# Telegram API Reference

Behavior specifics relevant to BidloBot. Not a full API reference - only project-relevant details.

See also: [PRD.md](PRD.md), [30_stats.md](30_stats.md), [60_architecture.md](60_architecture.md).

## Chat types

| Type | Bot behavior |
|------|-------------|
| `private` | `/help` `/start` (same help text), `/chats` (owner console) |
| `group` | Rejected: "Add the bot to a supergroup." |
| `supergroup` | Full functionality |
| `channel` | Ignored |

Groups auto-migrate to supergroup at ~200 members, public username, or persistent history. Migration changes chat_id - handle `migrate_to_chat_id` error.

## Spotify track links

The same supergroup sender check, content claim and repost-then-delete
contract as TikTok and Instagram applies. A member can post an
`open.spotify.com/track/<id>` URL in text, a photo caption or a Telegram text
link. The bot accepts 22 case-sensitive alphanumeric characters, an optional
`intl-xx/` prefix and share parameters. It never follows the URL supplied by
the member; it builds a canonical `https://open.spotify.com/oembed?url=...`
request from the validated ID over the SSRF-safe client (HTTPS only, public
unicast dials, `open.spotify.com` allowlist). Audio messages, voice messages,
attached documents/videos, paid posts, bots and anonymous/channel senders are
ignored. Earlier content handlers have priority on mixed messages.

The public oEmbed response supplies the track title. Spotify currently omits
`author_name` there, so when the artist is missing the bot reads the public
embed page's `__NEXT_DATA__` entity (`artists`) from the same allowlisted host.
A missing usable artist is rejected permanently: a title-only query could
match an unrelated video. It then asks `yt-dlp` to search YouTube for
`ytsearch1:<artist> - <title>` and extract the best audio to mp3
(`-f ba/b -x --audio-format mp3 --audio-quality 0`) via the shared 3-attempt
ladder (45s per attempt, independent deadlines). The result is an
**unverified YouTube search match**, not a Spotify recording; Spotify streams
are DRM-protected, so no Spotify credentials or raw Spotify audio are used,
`ffmpeg` in the image transcodes the result, and the audio caption explicitly
says `Аудио: поиск YouTube по метаданным Spotify (не запись Spotify)`.

The audio is uploaded with `sendAudio` to the same chat/topic, with the same
`👤 Name писал(а):` attribution caption as other reposts and `Title`/`Performer`
from the metadata (capped at 64 characters). Reactions on the bot's audio are
credited to the original sender. The original message is NEVER deleted,
neither live nor on deferred replay: the user can edit the message while the
download/upload is pending, and the Bot API cannot read the current message
back to verify its contents; deleting by ID could destroy the edited text
while posting the old track. This also preserves photos, albums, truncated
captions, hidden link targets and formatting the audio caption does not copy.

A single concurrency slot (`spSlot` = 1) bounds `yt-dlp`/`ffmpeg` work; its
release is deferred so a panic cannot leak the slot. Overflow links and
transient failures (oEmbed/embed network/429/5xx, yt-dlp network/429/5xx,
Telegram transport/429/5xx) are stored in the per-user deferred queue
(`DeferredSpotify`) and replayed by `/flush` (48h TTL) with the same
sender/caption/topic payload. Permanent failures (oEmbed/embed 4xx, empty
title, missing artist, empty yt-dlp search including exit 0 with no file,
"unavailable" markers, files over 50 MiB, Telegram 4xx upload refusal) get
one catalogue decline note, are never queued, and count as `отброшено` in the
`/flush` summary. A failed repost leaves the original untouched. Both the
live worker and the overflow queueing worker are tracked in `App.inFlight`,
use the cancellable app worker context, and are drained on shutdown before
storage closes. The `/flush` batch also derives its context from the app
worker context, so shutdown cancels slot waits and in-progress exports; a
completed job's queue deletion uses a short non-canceled bookkeeping deadline
and runs before `Stop` returns/storage closes.

## Birthdate

`User` carries no birth date. `ChatFullInfo.birthdate` (day, month,
optional year) is returned for private chats by `getChat`. The field is
optional: a missing value means the user hid it or never set it. The
birthday job reads it daily and stores no date of birth. A 29 February
birthday is greeted on 28 February in a non-leap year.

The birthday greeting is the sole sanctioned notifying output: it
mentions the birthday member only, never a bystander. See
[66_birthdays.md](66_birthdays.md).

## Anonymous admins

Messages from anonymous admins arrive with `from.id == 1087968824` (GroupAnonymousBot).

Detection: `from.id == 1087968824` or `from.is_bot == true && from.username == "GroupAnonymousBot"`.

- Stats: not counted; content middlewares skip; summarize recorder skips.
- `/summarize`: rejected - anonymous admins cannot invoke (no identifiable `From.ID`).
- Captcha: never fires for anonymous-admin joins.

## Linked channel messages

Auto-forwarded from linked channel. `sender_chat` field present instead of `from`. Bot ignores entirely (not counted, not sanitized, not reposted).

## Deep linking

Not used anymore (the profile FSM with `reg_`/`upd_` payloads was archived with the bio domain).

## Bot command scopes

Set via `setMyCommands` at startup (`setup.go`):

| Scope | Commands |
|-------|---------|
| `BotCommandScopeAllGroupChats` | stats, summarize, dice, battle, quiz, poll, 8ball, roast, praise, rep, reptop, guess, hangman, duel, trivia, refs, refreg, flush |
| `BotCommandScopeAllChatAdministrators` | group commands + refreport |
| `BotCommandScopeChat(owner)` | start, help, chats |

Telegram resolves most-specific scope per user. Cyrillic aliases
(`/итог`, `/ref`, `/ref-reg`) are typed-only: `setMyCommands` rejects
non-ASCII names. Command menu visibility only - the bot validates
permissions server-side (AdminCache for `/summarize`/`/refreport`).

## Bot onboarding

On `my_chat_member` update (bot added to chat):

1. Actor != `BOT_OWNER_ID` -> immediate `LeaveChat` + owner DM notice
   "Unauthorized bot admission rejected" (suppressed after 2 lifetime
   attempts per actor). Owner-gated installation.
2. Owner, admin status (`administrator`) -> "BidloBot подключён..." message, start working.
3. Owner, member (not admin) -> "I need administrator rights to function. Please promote me with 'Restrict Members' permission."
4. Regular group (not supergroup) -> "I only work in supergroups. Please upgrade this group."

## New-member captcha

On `chat_member` (`left|kicked -> member`) with `CAPTCHA_ENABLED`:
mute newcomer, post `a + b = ?` inline challenge (4 buttons). Wrong
answer -> ban+unban kick (rejoinable). Correct -> unmute + async
welcome animation with onboarding questions. Unanswered ->
`CAPTCHA_TIMEOUT` sweep kicks. Details: [65_admission.md](65_admission.md).

## Edited messages

Bot does not process `edited_message` updates (not subscribed). Standard behavior.

## Inline member menus

Open either menu by selecting a Telegram inline result. The inactivity
menu still requires choosing the source supergroup.

- **Inactivity ([#9](https://github.com/BYDLOKOD/bidlobot/issues/9)).**
  Reuses the per-chat membership message count and last recorded message
  time; no roster or history fetch. The default cutoff is 48 hours.
  Administrators adjust it in hours using the same menu. The list
  includes only people whose last recorded message is older than the
  cutoff. Each page shows the count and independent flags for at least
  7 and 30 elapsed days. A new message clears both on the next read.
- **Professions ([#8](https://github.com/BYDLOKOD/bidlobot/issues/8)).**
  `@botname professions` opens the current supergroup's directory.
  Browse known current members together or by profession. The posted
  via-bot message binds the menu to its chat; the callback must match
  that same post and author. An unbound menu cannot read or write.
  `professions set` and `professions set-stack` open the member's own
  picker. An optional prefix suggests catalog entries and opens their
  page. Buttons toggle several selections across categories; Save
  writes one field and Cancel leaves it unchanged. Built-in professions
  and technologies need no setup. Existing profession assignments stay
  readable. Menus expire after 30 minutes.

Buttons edit the original inline message. Checkmarks in the editor are
visible in the chat; directory member names and profiles appear only in
private callback answers. Inline results are personal and uncached.
A live `getChatMember` check gates protected reads and writes.

## Callback queries

Inline keyboards use `callback_data` (max 64 bytes). Bot must always call `answerCallbackQuery` to dismiss spinner, even on error.

Member-menu callbacks (`ina:`, `pro:`) use `inline_message_id` to edit
the original message. Ordinary group-message callbacks instead have
`callback_query.message.chat.id`.

## Rate limits

Outgoing: bot limits itself to 15 messages/min per chat (below Telegram's 20/min). Excess queued (not dropped). Queue: per-chat, max 50. Overflow: oldest dropped with logging.

Telegram 429 error: respect `retry_after` field (seconds) + 10% jitter. `retry_after` is per-chat since Feb 2025.

Retry classes in `shared/retry` (all with 10% jitter, caller cancellation never retried): 429 -> one retry after `retry_after`; 5xx (Telegram API error or bare HTTP status) -> 1/2/4/8s ladder, 4 attempts; transport (DNS, connect, TLS, read/write timeout, connection reset) -> 1/2/4s ladder, 3 attempts. Every attempt runs under its own deadline: 20s for control calls, 240s for media sends (`tgclient`). The outbound HTTP client bounds a call even when the caller passes a deadline-less context: 65s read (above the 30s long poll), 240s write.

A media retry re-sends the same body: `tgclient` rewinds every file-backed upload body (media, thumbnail, cover, album item) to its start before each attempt, because telego streams a body into the multipart part once and a reader left at EOF uploads an empty part, which Telegram rejects with `400 file must be non-empty` - a class the ladder never retries (fixed 2026-09-17; see `devlog/11_upload_retry_rewind.md`).

Per-user command cooldown (`internal/bot/cooldown.go`, applied by `gateMsg` to games, `/stats`, `/summarize`, `/refs*`, `/flush`): a user may trigger a given command once per its window (5-30s). An over-frequency call is dropped (handler not run) but is **not** fully silent: exactly **one** "slow down" notice is sent per window per (user,command) - bounded so a flooder cannot amplify, while a normal user still gets feedback. A fresh allowed call resets the notice state. The notice goes through the rate-limited sender; absent sender (minimal/test app) -> no notice, drop stays silent.

## Message formatting

HTML parse mode. Escape `<`, `>`, `&` in user-provided text. Max message length: 4096 chars. Summary output is plain text (no ParseMode) + `defuseMentions` (U+2060 after `@`).

## Error handling

API errors not exposed to users. Bot logs original error, responds with human-readable message.

A panic in any route is recovered by `App.recoverMiddleware`, the outermost
handler in the update chain (`app.go`): the panic and its stack are logged as
`update handler panic recovered` and the process keeps serving. Background
work spawned by handlers runs through `shared.Go`, which recovers the same way
(`background goroutine panic recovered`).

| Telegram error | Bot response |
|---------------|-------------|
| `"not enough rights"` | "Bot needs 'Restrict Members' permission." + invalidate cache |
| `"user is an administrator"` | "Can't {action} an administrator." |
| `"bot was blocked by the user"` | Log, no response |
| `"chat not found"` | Log, no response |
| `"query is too old"` | Log, no response |

On `"not enough rights"` mid-operation: invalidate admin cache, re-check via `getChatMember`, respond "Bot lost administrator rights."

## Group migration

On `migrate_to_chat_id` in API response:
1. Snapshot cursors and additively migrate all chat-scoped bbolt buckets from old abs(chat_id) to new abs(chat_id) (stats, members, chats, monthstats, dailystats, birthday markers, referrals, reputation, captcha + index, deferred_jobs, game leaderboards/rounds, inactivity, professions, profession_stacks; clears stale tiktok_videos) ([60_architecture.md](60_architecture.md)).
2. Retry original API call with new chat_id (dropping stale ReplyParameters on replay)
3. Log migration
4. Invalidate admin cache for old chat_id

## Graceful shutdown

Signal: SIGTERM or SIGINT.

1. Stop polling (`App.Stop()` sets `stopped`, stops `BotHandler`)
2. Wait for in-flight handlers and tracked background loops (timeout: 10 seconds)
3. Cancel pending battle timers, flush reaction-rep batches, stop and flush stats/monthstats buffers
4. Stop health server, close rate limiter, close bbolt DB
5. Exit

Heavy media goroutines (TikTok/xpost/captcha welcome) are NOT tracked -
best-effort, may be lost on shutdown. They are launched through
`shared.Go`, so a panic inside one is logged instead of killing the process.

## Logging

Structured JSON. Fields: `chat_id`, `user_id`, `command`, `duration_ms`, `error`.

Levels: ERROR (API/DB failures), WARN (rate limits, permission issues, slow handlers >100ms), INFO (commands), DEBUG (messages).

Never log: message text, profile content, bot token, `DEEPSEEK_API_KEY` (the omp CLI reads it from env; the Go binary never sees it).
