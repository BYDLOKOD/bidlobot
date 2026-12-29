# BidloBot

[![CI](https://github.com/BYDLOKOD/bidlobot/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/BYDLOKOD/bidlobot/actions/workflows/ci.yml)
[![Publish](https://github.com/BYDLOKOD/bidlobot/actions/workflows/publish.yml/badge.svg?branch=master)](https://github.com/BYDLOKOD/bidlobot/actions/workflows/publish.yml)
![Go 1.26](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)
![Storage bbolt](https://img.shields.io/badge/storage-bbolt-555555)
![GHCR](https://img.shields.io/badge/image-ghcr.io%2Fbydlokod%2Fbidlobot-2496ED?logo=docker&logoColor=white)

Telegram bot for IT-community supergroups: single Go binary, embedded `bbolt` database, long-polling, and a single non-root container (`tini` + `yt-dlp` + `ffmpeg` + `omp`).

> [!NOTE]
> There is **no moderation surface** in BidloBot — DM moderation (`/warn`, `/mute`, `/ban`, `/cleanup`, `/import`), the GLM provider, bio/profile FSM, and the `xshot` sidecar were permanently retired. Reactions and messages passively feed statistics and reputation.

---

## Capabilities

| Area | Commands & behavior | Access |
|---|---|---|
| **Statistics** | `/stats`, `/stats top`, `/stats today`, `/stats month [YYYY-MM]`, `/stats months`, `/stats @user` — lifetime, daily (MSK), and monthly nominations | Everyone in supergroup |
| **Reputation** | `/praise @user`, `/roast @user`, `/rep`, `/reptop` + `👍` (`+rep`) and `👎`/`🤡` (`-rep`) reactions batched with quote and permalink | Everyone in supergroup |
| **Mini-games** | `/dice`, `/battle X Y`, `/quiz`, `/trivia`, `/poll Q \| a \| b`, `/8ball`, `/guess`, `/hangman`, `/duel @user` | Everyone (per-user cooldown) |
| **Referral catalog** | `/refs` (`/ref`), `/refreg` (`/ref-reg`), `/refreport ID` — chat-scoped referral catalog with duplicate/fuzzy matching | Everyone; `/refreport` admins |
| **YouTube** | Strips `si=` and `is=` share-tracking params (entity-preserving copy-then-delete; leaves `code`/`pre` spans untouched) | Passive in supergroup |
| **TikTok** | Video repost (`tikwm` → `yt-dlp`), photo slideshows with original audio, and comment quoting; bounded `ttSlot` concurrency and `/flush` retries | Passive in supergroup |
| **Instagram** | Reel/post video repost via `yt-dlp` (optional `INSTAGRAM_PROXY` / `INSTAGRAM_COOKIES`), bounded `igSlot` concurrency, and `/flush` retries | Passive in supergroup |
| **Spotify** | Track link repost: public oEmbed metadata + `yt-dlp`/`ffmpeg` audio download (mp3), attributed audio upload, bounded `spSlot` concurrency, and `/flush` retries ([details](docs/llm/50_telegram.md#spotify-track-links)) | Passive in supergroup |
| **X / Twitter** | Single-message repost (text + photos/videos + canonical link) via FixTweet API with Russian auto-translation for non-ru/en posts | Passive in supergroup |
| **Summarization** | `/summarize [N] [questions]` (alias `/итог`) — RAM-window digest via `omp` (DeepSeek V4 Flash) with estimated cost footer | Supergroup admins |
| **Deferred retries** | `/flush` — replay your failed TikTok / Instagram / Spotify exports and `/summarize` calls (48h TTL) | Everyone in supergroup |
| **Inline menus** | `@bidlobot ...` — read-only games/stats launcher + native `inactive` (chat admins) and `professions` (directory & tech stacks) menus | Inline |
| **Admission & greetings** | Owner-only installation gate (`BOT_OWNER_ID`, unauthorized adds trigger `LeaveChat`), opt-in math captcha (`CAPTCHA_ENABLED`), and birthday greetings (`BIRTHDAY_ENABLED`) | System / owner (`/chats` in DM) |

---

## Architecture

```mermaid
flowchart LR
    TG["Telegram Bot API"] <-->|"long-poll / GetUpdates"| APP["App (recover + inFlight)"]
    APP -->|"outgoing"| CLIENT["tgclient (migrate -> retry -> ratelimit)"]
    CLIENT --> TG

    APP --> OBS["Observers (membership -> stats -> rep-index -> professions -> summarize)"]
    OBS --> CLAIM["contentClaimMiddleware"]
    CLAIM --> MEDIA["YouTube -> TikTok -> Instagram -> XPost -> Spotify"]
    MEDIA --> ROUTES["Games & Commands (gateMsg cooldown)"]
    ROUTES --> DB[("bbolt (/var/lib/bidlobot/bidlobot.db)")]
    OBS --> DB
```

- **Repost-then-delete:** originals are deleted only after a confirmed Telegram send (`MessageID > 0`); any failure leaves the original intact. Spotify is add-only and never deletes the original (edits during upload cannot be verified).
- **SSRF & subprocess hardening:** outbound media HTTP clients block loopback/private/link-local/CGNAT IPs in `DialContext` and validate HTTPS/allowlists on every redirect hop; `omp`, `yt-dlp`, and `ffprobe` run in isolated process groups (`Setpgid`) with hard timeouts and stripped secrets.
- **Forum topics:** reposts, declines, `/summarize`, `/flush`, and cooldown notices preserve `MessageThreadID`.

Posting an `https://open.spotify.com/track/…` link in a supergroup makes the
bot read the track's public Spotify metadata (oEmbed title plus the embed
page's artist list), download the best matching audio as mp3 through `yt-dlp`
+ `ffmpeg`, and post it as an attributed Telegram audio message in the same
topic with an explicit note that the file is an unverified YouTube search
match, not a Spotify recording. The original message is never deleted (live
or `/flush` replay) because the user may edit it while the upload is pending
and the Bot API cannot verify its current contents; this also keeps photos,
albums, hidden link targets and formatting intact. Permanent failures
(missing track/artist, empty search, over 50 MiB, 4xx refusal) get one
decline note and are counted as dropped; transient failures are queued for
`/flush`. Spotify streams are DRM-protected, so no Spotify credentials or raw
Spotify audio are used — the audio comes from the same `yt-dlp` ladder as
TikTok and Instagram.

---

## Quick Start

> [!IMPORTANT]
> Content pipelines (YouTube, TikTok, Instagram, X, Spotify, `/summarize`) require full message visibility. In `@BotFather`, run `/setprivacy` → **Disable**, then **remove and re-add the bot** to every chat (Telegram caches privacy mode at join time).

> [!WARNING]
> Telegram allows only one active `getUpdates` poller per bot token. Stop any production instance before running locally with the same `TG_BOT_TOKEN`.

### Local Development

Requires Go 1.26+, `yt-dlp`, `ffmpeg`/`ffprobe`, and `omp` on `PATH`:

```bash
cp .env.example .env
# Fill in TG_BOT_TOKEN, BOT_OWNER_ID, and DEEPSEEK_API_KEY
set -a && source .env && set +a

go run ./cmd/bidlobot --check-config
go run ./cmd/bidlobot
```

### Docker Compose

```bash
cp deploy/env.example ./env
# Fill in TG_BOT_TOKEN and BOT_OWNER_ID (DEEPSEEK_API_KEY is passed from host env)

docker compose build
docker compose up -d
docker compose logs -f bot
```

The runtime container runs non-root as `bidlobot` (`UID 65532`) with `tini` as PID 1, stores `bbolt` in the `bidlobot-data` named volume, and binds `/health`, `/livez`, and `/version` on container loopback only (port `8080` is not published to the host).

---

## Configuration

<details>
<summary>Full environment variable reference</summary>

| Variable | Required | Default | Description |
|---|---|---|---|
| `TG_BOT_TOKEN` | Yes | — | Bot token from `@BotFather` (`\d+:[A-Za-z0-9_-]{35,}`) |
| `BOT_OWNER_ID` | Yes | — | Positive Telegram user ID of the owner (admission gate & `/chats`) |
| `DEEPSEEK_API_KEY` | For `/summarize` | — | Provider credential read directly by `omp` (never parsed or logged by Go) |
| `DB_PATH` | No | `./data` (`/var/lib/bidlobot` in image) | `bbolt` data directory |
| `LOG_LEVEL` | No | `info` | `debug` \| `info` \| `warn` \| `error` |
| `HEALTH_PORT` | No | `8080` | `/health`, `/livez`, `/version` port (`0` disables listener) |
| `PI_BINARY` | No | `omp` | Pi/OMP executable name or path for `/summarize` |
| `PI_MODEL` | No | `deepseek/deepseek-v4-flash` | Fully qualified model selector for `omp` |
| `CAPTCHA_ENABLED` | No | `false` | Enable new-member math captcha (`true`/`false`/`1`/`0`) |
| `CAPTCHA_TIMEOUT` | No | `1m` | Captcha answer window (`1m..30m`) |
| `BIRTHDAY_ENABLED` | No | `false` | Daily 10:00 MSK greetings via `ChatFullInfo.birthdate` |
| `INSTAGRAM_PROXY` | No | — | Optional `yt-dlp` proxy (e.g. `socks5h://127.0.0.1:1080`) |
| `INSTAGRAM_COOKIES` | No | — | Optional Netscape cookie jar path (must exist at startup) |

Templates: [.env.example](.env.example) and [deploy/env.example](deploy/env.example).

</details>

---

## CI/CD, Production Deploy & Backups

- **CI ([ci.yml](.github/workflows/ci.yml)):** `gofmt`, `go vet`, `go test -race -cover`, `go build`, `docs/llm/validate.sh`, Docker build + `--check-config` smoke, and `gitleaks`. All GitHub Actions are SHA-pinned.
- **GitOps Release ([publish.yml](.github/workflows/publish.yml)):** pushes to `master` (excluding docs-only commits) run a serialized linear chain: `test (-race)` → `image (ghcr.io/bydlokod/bidlobot:master-<sha>)` → `smoke + cosign (keyless OIDC)` → digest-pinned bump on the `gitops` branch → Flux reconciles the k3s deployment.
- **Host Backups ([deploy/backup.sh](deploy/backup.sh)):** `flock`-guarded stop → `cp` → `sync` → `mv` → start with an `EXIT` trap guaranteeing bot restart on any error and NUL-delimited retention rotation.

---

## Development & Layout

```bash
gofmt -l cmd/ internal/
go vet ./...
go test -race -count=1 ./...        # 23 active packages (21 with tests)
bash docs/llm/validate.sh           # docs links, frontmatter, and staleness check
shellcheck deploy/backup.sh docs/llm/validate.sh
```

<details>
<summary>Repository layout</summary>

```text
cmd/
  bidlobot/          entrypoint, strict config validation, wiring, graceful shutdown
internal/
  bot/               routing, middleware, media pipelines, games, reputation, referrals, captcha, /flush, inline
  domain/            birthday, captcha, membership, monthstats, referral, reputation, stats, summarize
  games/             battle, dice, duel, guess, hangman, quiz
  shared/            admin cache, formatting, panic-safe goroutines, ratelimit, retry, tgclient
  storage/           bbolt repos, key layout, additive MigrateChatID
  testutil/          MockAPI and update factories
  text/              centralized Russian user-facing strings
deploy/
  backup.sh          host-side bbolt backup script (flock + trap + rotation)
  env.example        production env template
docs/
  contracts/         judge_manifest.md, function_map.md, audit_findings.md
  llm/               domain specs and devlog (00_index.md)
```

</details>

### Reference Docs

- [docs/llm/00_index.md](docs/llm/00_index.md) — domain specifications and devlog index
- [docs/llm/60_architecture.md](docs/llm/60_architecture.md) — composition, middleware order, `bbolt` schema, invariants, and failure matrix
- [docs/llm/70_deployment.md](docs/llm/70_deployment.md) — k3s/Flux GitOps, Docker Compose, env vars, healthcheck, and rollback
- [TZ.md](TZ.md) & [00_index.md](00_index.md) — RDD specification and verification index

## License

Internal.
