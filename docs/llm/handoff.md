# Handoff

## Spotify track links (2026-12-29)

- Reworked [Spotify links](50_telegram.md#spotify-track-links) into a real
  repost pipeline: public oEmbed title + embed-page artist list (artist
  required) + `yt-dlp`/`ffmpeg` audio download (mp3) + attributed `sendAudio`
  with explicit unverified-YouTube-source note, with `spSlot` (1), deferred
  `/flush` retries, and the same decline/permanent rules as TikTok/Instagram.
- Spotify is add-only: the original is never deleted (live or `/flush`)
  because edits during a pending upload cannot be verified via the Bot API;
  this also preserves photos, albums, hidden link targets and formatting.
  Permanent `/flush` failures return `errDeferredPermanent` so the report
  counts them as dropped.
- Removed the temporary group audio library (`SpotifyRepo`, `spotify_tracks`
  bucket, admin caption indexing and `copyMessage` path).
- Spotify live/overflow workers are tracked in `App.inFlight`, use the
  cancellable worker context, and drain before storage closes; `/flush`
  batches derive from the same context so Stop cancels slot waits and
  in-progress exports, and completed-job queue deletes finish under a short
  non-canceled bookkeeping deadline before storage closes; temp dir failures
  queue or decline; `spSlot` release is deferred (panic-safe).
- Spotify streams are DRM-protected: no Spotify credentials or raw Spotify
  audio; audio is an unverified `yt-dlp` YouTube search ladder result. Live
  download + upload still needs deployment confirmation. No deployment.

## Repost attribution fixes (2026-12-23)

- Upstream `master` pulled to `b04b2ca` (Instagram short-share links).
- YouTube `si=`/`is=` copy restored sender attribution: the copy starts
  with `👤 Name писал(а):` using a bold entity; existing entities shift
  past the header. Regression source: `622430e` (copy rework).
- TikTok comment quotes accept media-bearing messages again (regression
  source: `863fe3a`); media originals are kept, and embedded-video
  originals are not re-downloaded or reposted.
- Verified: `go build ./...`, `go vet ./...`, `go test ./internal/bot`,
  `gofmt -l` on changed files, `docs/llm/validate.sh` (0 errors),
  `guard.py` clean on 5 changed Go files.
- Not deployed; pushing to `master` is the deploy gate.

## Native inline member menus

- [#9](https://github.com/BYDLOKOD/bidlobot/issues/9): `@botname inactive`
  uses stored message counts and timestamps. Admins select a supergroup,
  set its inactivity interval, and read private batches from one menu.
- [#8](https://github.com/BYDLOKOD/bidlobot/issues/8): `@botname professions`
  browses the current group's directory. `professions set` and
  `professions set-stack` edit the author's profile by toggling catalog
  buttons and saving once. Existing profession assignments are preserved.
- See [Telegram API Reference](50_telegram.md#inline-member-menus).
  The redesigned flow has not been deployed. Live Telegram delivery of
  the posted inline result with its keyboard still needs confirmation.

## Games and reputation rollback

- The previous games and reputation rules are restored from `d99d4b0`.
  `/reptop` keeps the table format and ranks the restored single balance.
- Balance reads include both available and reserved funds from records
  written by the reverted release. No bulk conversion or removal of
  stored game data is performed.
- The rollback has not been deployed.

## 1. State (what is true right now)

- **Birthday greetings implemented, not deployed.** `BIRTHDAY_ENABLED`
  defaults to `false`.
- Source: `ChatFullInfo.birthdate` read through `getChat`. The bot
  stores no birth date; it reads the day and month during the daily
  check and discards them.
- Schedule: daily at 10:00 Europe/Moscow (UTC+3), with one startup
  catch-up between 10:00 and 20:00 Moscow if the bot was down at the
  slot.
- Delivery: one public message per chat; several birthdays are listed
  together, more than 10 mentions are split. The mention is
  `<a href="tg://user?id=...">Name</a>` with the name HTML-escaped.
  The birthday member is the only ping - the sanctioned exception to
  the no-third-party-ping rule.
- 29 February is greeted on 28 February in a non-leap year.
- `birthday_greeted` stores `bg:<absChat>:<YYYY-MM-DD>:<userID>` with
  an 8-byte timestamp, 48h TTL. The marker is written before the send
  and cleared on failure; a crash loses one greeting, never duplicates
  it. `MigrateChatID` rekeys the bucket.
- Import-only `FirstName` is refused: it is the exporting account's
  private address-book label. The fallback mention text is
  "именинник".
- Tests: `internal/domain/birthday/service_test.go` and
  `internal/storage/birthday_repo_test.go`.
- **Verified.** `go build ./...` clean; `go vet ./...` clean;
  `gofmt -l internal/ cmd/` empty; `go test ./...` reports 22 packages
  ok and 3 with no tests; `bash docs/llm/validate.sh` reports 0 errors
  (3 warnings for the uncommitted birthday paths, 30 pre-existing
  stale specs).

## 2. Negatives (what does NOT exist / is not proven)

- No live proof that `getChat` returns `birthdate` for a member of a
  common group who never started the bot. The first test-chat run must
  confirm it.
- Telegram may withhold the date under privacy settings; such a member
  is skipped.
- Coverage is observed members only. Bot API has no member
  enumeration; a member who never wrote, reacted, or changed status
  after installation cannot be greeted.
- No opt-out command. Hiding the date in the Telegram profile is the
  only per-user control.
- Not deployed; production still runs the previous build without the
  feature.

## 3. Queue

- Deploy the new master (owner gate).
- Enable `BIRTHDAY_ENABLED=1` in one test chat first. Confirm one live
  greeting and no duplicate after a restart.
- If `getChat` returns no `birthdate` for a known birthday member, stop
  and report: the source is unavailable in that setup.
- Then enable the remaining chats.

## 4. Read order

1. `docs/llm/66_birthdays.md` - source, schedule, markers, privacy,
   limits.
2. `internal/domain/birthday/service.go` - daily service, matching,
   message assembly.
3. `internal/storage/birthday_repo.go` - marker bucket and prune.
4. `docs/llm/60_architecture.md` - bucket, worker, and failure tables.

## 5. Smoke test (run before touching anything)

```sh
go build ./... && go vet ./...
gofmt -l internal/ cmd/
go test ./...
bash docs/llm/validate.sh
```

## 6. Agent errors

- Jev plan review refused the plan three times and released it as an
  OPEN item; no approval was recorded. The implementation proceeded
  under the owner's explicit "приступай к реализации" after the
  release. Do not treat the plan as approved.
