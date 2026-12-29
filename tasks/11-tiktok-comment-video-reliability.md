---
id: "11"
title: "Fix TikTok comment shortlink resolution, Happy Eyeballs dialer, timeouts and tikwm retries"
priority: "P0"
status: done
depends_on: ["G10"]
gate_out: "G11"
tz: ["FR-09", "NFR-01", "NFR-02", "NFR-03"]
scenarios: ["scenarios/08-tiktok-reliability.feature"]
contracts: ["docs/contracts/audit_findings.md"]
files: ["internal/bot/repost_common.go", "internal/bot/tiktok_comment.go", "internal/bot/tiktok_repost.go", "internal/bot/tiktok_source.go", "internal/bot/tiktok_audio.go", "internal/bot/tiktok_photos.go", "internal/bot/tiktok_comment_test.go", "internal/bot/tiktok_source_test.go", "internal/bot/tiktok_audio_test.go", "internal/bot/media_audit_test.go", "docs/llm/56_tiktok_repost.md"]
verify: ["GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./internal/bot/..."]
---

Basis: FR-09, NFR-01..NFR-03 (owner claim after production deploy master-c860252: short TikTok comment link downloaded video only without comment, and video downloads fail intermittently — findings T1..T7).

## Outcome

Восстановлена и усилена надёжность парсинга комментариев TikTok и загрузки видео: пошаговый резолв коротких ссылок по заголовку `Location` без загрузки `www.tiktok.com` (с логированием ошибок, поддержкой `tiktok.com/t/...`, `*.tiktok.com`, `http://`→`https://`, `/v/<id>.html`, `/photo/<id>`), SSRF-безопасный `net.Dialer.Control` с полноценным RFC 6555 Happy Eyeballs, раздельные таймауты на заголовки и потоковую загрузку 50 MiB видео, ретраи на транзиентные сбои `tikwm`/CDN (`code=-1`, HTTP 429/5xx, сетевые обрывы) и независимые бюджеты фаз `processTikTokComment`.

## Subtasks

- Bad path: при короткой ссылке `vt.tiktok.com` / `vm.tiktok.com` / `tiktok.com/t/...`, когда финальный хост `www.tiktok.com` рвёт TLS/недоступен по SNI, либо отдаёт `Location` на `/v/<id>.html?share_comment_id=...` или `/photo/<id>?share_comment_id=...`, then `resolveTikTokURL` возвращает целевой `Location` без обращения к `www.tiktok.com`, а при редиректе на не-TikTok хост или приватный IP — отклоняет с ошибкой и логирует сбой; invariant: короткая ссылка на комментарий не откатывается тихо в загрузку только видео, а SSRF-защита на все хопы сохраняется.
- Bad path: при транзиентных сбоях `tikwm` (`code=-1 Free Api Limit`, HTTP 429/5xx, обрыв CDN) или при скачивании видео дольше 30с (но в пределах `mirrorDownloadTimeout=120s`), либо при долгом сканировании комментариев перед `postTikTokVideo`, then `fetchTikTokMedia`/`tikwmGet`/CDN выполняют ограниченные ретраи с backoff и уважением `ctx`, потоковая загрузка не обрывается на 30с `Client.Timeout`, а `postTikTokVideo` получает собственный таймаут; invariant: постоянные ошибки (>50 MiB, 4xx кроме 429, отмена `ctx`) не ретраятся, `safeDialContext` блокирует все приватные/loopback/CGNAT IP через `net.Dialer.Control` без потери Happy Eyeballs.
- Happy path: короткая и полная ссылки на комментарий TikTok (включая `/t/` и `/v/`) скачивают видео, постят его, цитируют комментарий реплаем на видео и проходят `go test -p 1 -race ./...` + независимое ревью.

## Exit gate

Регрессионные тесты T1..T7 сначала красные на старом коде, затем зелёные под `-race`; `gofmt`, `go vet`, `go test -p 1 -race -count=1 ./...`, `go build ./...`, `docs/llm/validate.sh`, `todo.py validate` и `todo.py audit-links` == 0; 2 чистых прохода и принятое независимое ревью.

## Verification evidence


- Pending
- gofmt -l cmd/ internal/ && go vet ./... && go test -p 1 -race -count=1 ./... && go build ./... && bash docs/llm/validate.sh | PASS across 2 distinct post-review clean passes (16.368s + clean rerun), Step 8 ACCEPT | live k3s cluster not reachable from this host

