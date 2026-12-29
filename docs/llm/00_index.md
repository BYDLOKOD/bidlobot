---
id: llm-index
kind: index
written: 2026-05-14
updated: 2026-12-29
---

# docs/llm - LLM-facing reference (v3)

Operational reference for BidloBot. English only. Short, structured, cheap to load.
Layout: PRD (intent, frozen) -> ROADMAP (epics) -> TODO (current batch) ->
domain specs/guides (code as it IS) -> handoff (session-end snapshot) ->
devlog (immutable history). Run `./validate.sh` after any edit.

## Start here

1. [PRD.md](PRD.md) - product intent, scope in/out, success criteria. FROZEN after approval.
2. [ROADMAP.md](ROADMAP.md) - epics, status, carry-over backlog.
3. [TODO.md](TODO.md) - current work batch, evidence-based acceptance.
4. [handoff.md](handoff.md) - next-session snapshot. Read first after PRD/ROADMAP.

## Entries

- [25_games.md](25_games.md) - mini-games: command/cooldown table, rate-limit + bounded-notice rules, inline (roast/praise moved to reputation)
- [30_stats.md](30_stats.md) - chat statistics: counting rules, buffering, lifetime + monthly nominations, display, MSK day boundary
- [45_summarize.md](45_summarize.md) - admin-only `/summarize`: OMP/Pi CLI + DeepSeek V4 Flash, RAM-only window, weighted digest with cost, deferred retry, privacy
- [50_telegram.md](50_telegram.md) - Telegram API specifics: chat types, anonymous admins, rate limits + per-user cooldown notice, error handling, onboarding + admission gate, captcha, shutdown
- [55_youtube_sanitizer.md](55_youtube_sanitizer.md) - YouTube `si`/`is` share-tracking strip: host scoping, entity-preserving copy-then-delete, preflight exclusions, long-caption split, privacy gate
- [56_tiktok_repost.md](56_tiktok_repost.md) - TikTok repost: video (tikwm mirror + yt-dlp fallback, 50 MiB cap, audio check) and photo slideshows (images + original audio in one rich message, 50 attachments, scaled download budget), repost-then-delete, deferred queue on failure
- [57_xpost.md](57_xpost.md) - X/Twitter post repost: FixTweet API, single-message album (text + photos + videos + canonical link), repost-then-delete, variant size selection, single-slot concurrency
- [58_referral.md](58_referral.md) - referral catalog: /refs /refreg /refreport, chat-scoped buckets, registration UX, moderation
- [59_reputation.md](59_reputation.md) - reputation economy: /praise /roast /rep /reptop, balance rules, live membership check
- [60_architecture.md](60_architecture.md) - layered composition, middleware order, bbolt schema, invariants, failure matrix, deferred queue
- [61_instagram_repost.md](61_instagram_repost.md) - Instagram reel/post repost: yt-dlp only (no mirror), no audio gate, photo/carousel decline, shared repost pipeline, `INSTAGRAM_PROXY` / `INSTAGRAM_COOKIES`
- [65_admission.md](65_admission.md) - owner-only installation gate (BOT_OWNER_ID, LeaveChat) + opt-in new-member captcha with welcome animation
- [66_birthdays.md](66_birthdays.md) - daily profile birth-date greeting: getChat source, 10:00 MSK schedule, 48h marker, privacy and coverage limits
- [70_deployment.md](70_deployment.md) - docker-compose stack (single bot service), env vars, image contents (yt-dlp/ffmpeg/omp), healthcheck, backup, rollback

## Devlog

- [devlog/01_dockerization_and_deploy.md](devlog/01_dockerization_and_deploy.md) - 2026-05-14/15: critic-driven hardening, Docker stack, public release, deploy.
- [devlog/02_privacy_ux_rework.md](devlog/02_privacy_ux_rework.md) - 2026-05-15: history import + DM-only moderation rework after two opus critic passes.
- [devlog/03_load_audit_and_privacy_model.md](devlog/03_load_audit_and_privacy_model.md) - 2026-05-15: load/correctness audit, hot-path fixes (rate-limit/cooldown/zombie), cleanup operating model.
- [devlog/04_monthly_stats_games_yt_dm_import.md](devlog/04_monthly_stats_games_yt_dm_import.md) - 2026-05-15: monthly nominations engine, 7 mini-games, YouTube si= sanitizer, in-process DM history import.
- [devlog/05_cleanup_evidence_grading_and_daily_lifecycle.md](devlog/05_cleanup_evidence_grading_and_daily_lifecycle.md) - 2026-05-15: `/cleanup` evidence grading, live name resolution, window warning; first cut of the daily lifecycle.
- [devlog/06_cleanup_campaign_rework.md](devlog/06_cleanup_campaign_rework.md) - 2026-05-15: reworked `/cleanup` into a command-started campaign; immediate-kick executor removed.
- [devlog/07_privacy_leak_audit.md](devlog/07_privacy_leak_audit.md) - 2026-05-16: PII audit, working-tree sanitize, scrub runbook, creds rotation deferred.
- [devlog/08_content_tools_era.md](devlog/08_content_tools_era.md) - 2026-05-26..08-11: captcha + admission gate, TikTok repost, X-post sidecar, referral, reputation, summarize migrated to OMP/Pi, deferred queue, DM console removed.
- [devlog/09_xpost_v2_and_docs_v3.md](devlog/09_xpost_v2_and_docs_v3.md) - 2026-08-16: X-post reworked to single-message FixTweet repost (xshot sidecar deleted), docs/llm migrated to v3.
- [devlog/10_media_resilience.md](devlog/10_media_resilience.md) - 2026-09-12: panic containment (recover middleware + shared.Go), transport retry class with per-attempt deadlines, TikTok download via the tikwm mirror with yt-dlp fallback.
- [devlog/11_upload_retry_rewind.md](devlog/11_upload_retry_rewind.md) - 2026-09-17: retried media uploads uploaded nothing (telego streams the body once; every media wrapper now rewinds before each attempt).
- [devlog/12_instagram_repost.md](devlog/12_instagram_repost.md) - 2026-09-25: Instagram reel/post repost built on a shared repost pipeline (`repost_common.go`); yt-dlp only (no usable mirror), no audio gate, `INSTAGRAM_PROXY` / `INSTAGRAM_COOKIES`.
- [devlog/13_instagram_repost_audit.md](devlog/13_instagram_repost_audit.md) - 2026-09-25: Instagram repost audited end to end (host normalisation, `/flush` drop policy, shared send-error classifier, testable slot branch), then a live permalink proved the pinned yt-dlp 2026.03.17 could not download at all - pin raised to 2026.07.04.
- [devlog/14_youtube_copy_preserve.md](devlog/14_youtube_copy_preserve.md) - 2026-10-05: PR #3 audited and merged - sanitizer reworked from repost-with-header to an entity-preserving server-side copy; caption splitting, preflight table and offset tests added on top.
- [devlog/15_pr4_media_review_fixes.md](devlog/15_pr4_media_review_fixes.md) - 2026-10-17: PR #4 rebased onto master; review fixes - docs 55/56/60 synced with `is` stripping and the photo slideshow, count-derived download budget, oversized slide made permanent.
- [devlog/16_birthday_greetings.md](devlog/16_birthday_greetings.md) - 2026-10-27: daily birthday greeting from the Telegram profile; marker bucket, service tests, privacy guard, docs.
- [devlog/17_rep_reaction_quote.md](devlog/17_rep_reaction_quote.md) - 2026-11-17: the reaction rep report quotes the reacted message and makes the quote its `t.me/c/` permalink; quotes for bot reposts, length-budget splitting, mention defusing.

- [devlog/18_spotify.md](devlog/18_spotify.md) - 2026-12-29, Spotify track links: oEmbed metadata + yt-dlp audio repost with attribution and `/flush` retries.

## Removed surfaces (code deleted; docs deleted with them)

- `35_history_import.md` - DM `/import` of a Telegram Desktop export. Removed with the DM console (caa8f55, 2026-06). `internal/histimport` was later cut entirely (197d98a).
- `40_moderation.md` - DM moderation console (`/warn /mute /ban /cleanup`). Removed (caa8f55); remaining dead `cleanup`/`gracekick`/`gracekick_repo` code and `CLEANUP_*` env vars were purged in 2026-12.
- `20_profiles.md` - bio/profile registration FSM. Archived 2026-05-14 (`archive/profiles-bio`, `v0-bio-archive`); buckets kept empty.
- `10_scope.md` - superseded by [PRD.md](PRD.md) (absorbed on the 2026-08-16 v3 migration).

## Kinds

- `index` - this file
- `spec` - domain rules. Read before changing related code.
- `guide` - reference material
- `log` - devlog entry, dry facts about what happened

## Update rule

Any change to domain logic updates the matching spec in the same commit.
`validate.sh` must exit 0 before commit; its STALE report is the
actualization queue.
