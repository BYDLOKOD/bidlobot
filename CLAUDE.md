# CLAUDE.md

## Project state

**BidloBot** - Telegram bot for IT communities. Go, telego + telegohandler
long-poll, embedded bbolt. Content-tools era (since 2026-06): stats,
mini-games, reputation, referral catalog, YouTube/TikTok/Instagram/X
reposters (FixTweet API, no sidecar), OMP/Pi summarization, opt-in
captcha and birthdays, owner-gated installation.

What exists now:
- `00_index.md`, `TZ.md`, `TODO.md`, `AGENTS.md` - RDD process & tracker.
- `docs/llm/` - spec files + handoff. Source of truth for all domain logic.
  `docs/llm/00_index.md` lists them; `docs/llm/handoff.md` is the session
  start.
- `docs/prd.md` - historical PRD (reference only; domain docs in
  `docs/llm/` are authoritative; describes the archived bio/statistics/
  moderation v1 scope, much of it removed since).

What does NOT exist (and must not be assumed):
- Any moderation surface (DM console `/warn /mute /ban /cleanup` and
  `/import` were removed 2026-06 in caa8f55; dead `cleanup`/`gracekick`
  packages and `CLEANUP_*` env vars were purged in 2026-12).
- The GLM summarization provider (replaced by OMP/Pi + DeepSeek).
- Profile/bio registration FSM (archived).
- `xshot` Puppeteer sidecar (replaced by direct FixTweet API repost).

## Start here

Read `00_index.md`, `TZ.md`, and `docs/llm/handoff.md` first.

## Build & test

```sh
go build ./...
go test -race ./...  # 23 active packages (21 with tests)
go vet ./...
bash docs/llm/validate.sh   # docs link graph & frontmatter
```

The image additionally needs `yt-dlp`, `ffmpeg`/`ffprobe`, and the
`omp` CLI (pi-coding-agent) for TikTok/Instagram repost and `/summarize`.

## Scope guard

Current surface: stats, mini-games, reputation, referral catalog,
YouTube `si=`/`is=` sanitizer, TikTok/Instagram/X reposters, `/summarize`,
captcha + admission gate, birthday greetings, `/flush` deferred retries,
`/chats` owner console, inline inactivity/professions menus. Full scope
in `docs/llm/PRD.md` and `TZ.md`.

Dropped and must not return without an explicit ask: DM moderation
console, `/cleanup` campaign (`cleanup`/`gracekick`), `/import`, YouTube
Summary, `xshot` sidecar, inline query DSL, salary field, zen-lang config,
i18n switching, bot-managed admin list. Rationale in `docs/llm/PRD.md`.

## Documentation

All project docs live in `docs/llm/` following the llm-docs skill format.
See `docs/llm/00_index.md` for the full list.

Update rules:
- Domain logic change -> update matching spec in same commit
- Session end -> rewrite `docs/llm/handoff.md`
- Significant work -> write devlog in `docs/llm/devlog/`
