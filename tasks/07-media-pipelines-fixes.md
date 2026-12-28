---
id: "07"
title: "Fix media pipelines SSRF, flush, concurrency, thread IDs and limits"
priority: "P0"
status: done
depends_on: ["G6"]
gate_out: "G7"
tz: ["FR-08", "FR-09", "FR-10", "FR-11", "FR-12", "FR-15", "NFR-01", "NFR-02", "NFR-03"]
scenarios: ["scenarios/06-media-pipelines.feature"]
contracts: ["docs/contracts/audit_findings.md"]
files: ["internal/bot/app.go", "internal/bot/cooldown.go", "internal/bot/routes.go", "internal/bot/repost_common.go", "internal/bot/tiktok_repost.go", "internal/bot/tiktok_source.go", "internal/bot/tiktok_comment.go", "internal/bot/tiktok_audio.go", "internal/bot/tiktok_photos.go", "internal/bot/instagram_repost.go", "internal/bot/xpost.go", "internal/bot/youtube_sanitizer.go", "internal/bot/youtube_entities.go", "internal/bot/summarize.go", "internal/bot/deferred.go"]
verify: ["GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./internal/bot/..."]
---

Basis: FR-08..FR-12, FR-15, NFR-01..NFR-03 (audit findings M1..M11).

## Outcome

Закрыты все дефекты медиа-пайплайнов и отложенной очереди: защита от SSRF/редиректов и приватных IP во всех медиа-загрузках, пер-пользовательская блокировка и проверки прав/лимитов в `/flush`, ограничение параллелизма TikTok, закрытие FD в `xpost`, тайм-аут `ffprobe`, сохранение `MessageThreadID`, соблюдение лимитов UTF-16 и классификация постоянных ошибок (>50 MiB, `ErrNoMessages`, 4xx).

## Subtasks

- Bad path: при редиректе на loopback/приватный IP или чужой хост, конкурентном `/flush`, снятом админе на `DeferredSummarize`, флуде TikTok-ссылок или зависающем `ffprobe`, then запрос отклоняется до приватного IP, повторный `/flush` не дублирует задачи, права/лимиты проверяются, слот ограничивает процессы и `ffprobe` завершается по тайм-ауту; invariant: медиа-загрузчики не подвержены SSRF/OOM/FD-утечкам, а `/flush` не обходит авторизацию и лимиты.
- Bad path: при длинной подписи >1024 UTF-16, >10 фото в комментарии, ссылке внутри `code`-блока, >50 MiB видео в `/flush` или сообщении в форумном топике, then текст корректно режется по UTF-16, `code`-блоки не портятся, постоянные ошибки удаляют задачу из очереди, а репост попадает в исходный `MessageThreadID`; invariant: оригинал удаляется только после подтверждённого репоста, сторонние `@` не пингуются.
- Happy path: исправить M1..M11, покрыть регрессионными тестами (red -> green) и подтвердить `go test -race ./internal/bot/...`.

## Exit gate

Регрессионные тесты на M1..M11 зелёные под `-race`; `go test -race ./internal/bot/...` == 0.

## Verification evidence


- GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./internal/bot/... && go vet ./... && go build ./... | all tests PASS under -race across 2 clean passes (16.123s, 16.096s), all M1..M11 fixed and verified, Step 8 ACCEPT | pre-existing Task 09 docs/deploy edits untouched
