# BidloBot — RDD TODO

Индекс этапов, задач, зависимостей и ворот. Детали задач лежат в `tasks/`, сценарии Gherkin — в `scenarios/`, требования — в `TZ.md`.

## Wave 1 — RDD Foundation, Storage & Shared Infrastructure

- [x] 01 RDD migration baseline and repo hygiene -- `tasks/01-rdd-migration-baseline.md` -- no deps -> G1 -- `scenarios/01-rdd-foundation.feature` (bad paths: unignored `/env` secret leak, orphan empty dirs, broken RDD validator state)
- [x] 02 Fix bbolt MigrateChatID and storage repo atomicity -- `tasks/02-storage-bbolt-fixes.md` -- G1 -> G2 -- `scenarios/02-storage-migration.feature` (bad paths: cursor skip on multi-month migration, destination overwrite, captcha index clobber, corrupt deferred row)
- [x] 03 Harden ratelimit, retry, tgclient, AdminCache and format -- `tasks/03-shared-transport-fixes.md` -- G2 -> G3 -- `scenarios/03-shared-transport.feature` (bad paths: idle-exit dual worker race, AdminCache global lock stall, HTTP 5xx misclass / duplicate slideshow, `@` ping via FirstName)
- [x] 04 RETRO Wave 1 business and technical audit -- `tasks/04-retro-wave1.md` -- G3 -> G4 -- `scenarios/01-rdd-foundation.feature` (bad paths: stale tracker/links or race regression blocks Wave 2)

## Wave 2 — Domain, Games, Bot Core & Media Pipelines

- [x] 05 Fix domain and games concurrency, injection, subprocess and logic bugs -- `tasks/05-domain-games-fixes.md` -- G4 -> G5 -- `scenarios/04-domain-games.feature` (bad paths: rand/buffer/quiz races, `/stats month` HTML injection & DB spam, `pi_runner` hang & secret env leak, admin status downgrade)
- [x] 06 Fix bot core routing, shutdown, auth, menus and config validation -- `tasks/06-bot-core-auth-fixes.md` -- G5 -> G6 -- `scenarios/05-bot-core-auth.feature` (bad paths: shutdown use-after-close, `HealthServer.Stop` deadlock, nil-From panic, games bypassing middleware, group-upgrade admission bypass, reaction duplicate rep)
- [x] 07 Fix media pipelines SSRF, flush, concurrency, thread IDs and limits -- `tasks/07-media-pipelines-fixes.md` -- G6 -> G7 -- `scenarios/06-media-pipelines.feature` (bad paths: SSRF redirect to private IP, concurrent `/flush` & auth bypass, OOM TikTok flood, FD leak, lost topic, UTF-16 overflow)
- [x] 08 RETRO Wave 2 security, race and profiling audit -- `tasks/08-retro-wave2.md` -- G7 -> G8 -- `scenarios/05-bot-core-auth.feature` (bad paths: any race, security gap or hot-path regression blocks Wave 3)

## Wave 3 — CI/CD, Deployment, Docs Sync & Final Release

- [x] 09 Harden CI/CD, Docker, backup scripts and synchronize all docs -- `tasks/09-ci-deploy-docs-sync.md` -- G8 -> G9 -- `scenarios/07-ci-deploy-docs.feature` (bad paths: unpinned CI action, concurrent publish rollback, backup leaving bot stopped, stale/broken specs)
- [x] 10 WAVE-EXIT Final RDD acceptance audit, merge to master and push origin -- `tasks/10-wave-exit-acceptance.md` -- G9 -> G10 -- `scenarios/01-rdd-foundation.feature` (bad paths: any failing gate, unmerged branch or dirty working tree blocks push)

## Wave 4 — Post-Deploy TikTok Reliability Claim

- [x] 11 Fix TikTok comment shortlink resolution, Happy Eyeballs dialer, timeouts and tikwm retries -- `tasks/11-tiktok-comment-video-reliability.md` -- G10 -> G11 -- `scenarios/08-tiktok-reliability.feature` (bad paths: SNI EOF on www.tiktok.com drops comment Location, 30s Client.Timeout kills 50MiB video stream, tikwm -1/429/5xx has 0 retries, sequential dial breaks Happy Eyeballs, shared 90s comment timeout starves video post)
- [ ] 12 WAVE-EXIT Wave 4 TikTok reliability acceptance, merge to master and verification -- `tasks/12-wave-exit-tiktok-reliability.md` -- G11 -> G12 -- `scenarios/08-tiktok-reliability.feature` (bad paths: any failing race test, vet/fmt issue or docs/tracker mismatch blocks merge)
