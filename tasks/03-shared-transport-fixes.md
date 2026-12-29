---
id: "03"
title: "Harden ratelimit, retry, tgclient, AdminCache and format"
priority: "P0"
status: done
depends_on: ["G2"]
gate_out: "G3"
tz: ["FR-01", "FR-02", "FR-03", "FR-08", "FR-09", "FR-10", "FR-11", "FR-13", "FR-14", "NFR-01", "NFR-02", "NFR-03"]
scenarios: ["scenarios/03-shared-transport.feature"]
contracts: ["docs/contracts/audit_findings.md"]
files: ["internal/shared/ratelimit/ratelimit.go", "internal/shared/ratelimit/ratelimit_test.go", "internal/shared/admin.go", "internal/shared/admin_test.go", "internal/shared/retry/retry.go", "internal/shared/retry/retry_test.go", "internal/shared/tgclient/client.go", "internal/shared/tgclient/client_test.go", "internal/shared/tgclient/slideshow.go", "internal/shared/tgclient/slideshow_test.go", "internal/shared/format.go", "internal/shared/format_test.go"]
verify: ["GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./internal/shared/..."]
---

Basis: FR-01, FR-02, FR-03, FR-08..FR-11, FR-13, FR-14, NFR-01..NFR-03 (audit findings R1..R8).

## Outcome

Устранены гонка idle-выхода в `ratelimit`, глобальная блокировка `AdminCache`, неверная классификация HTTP 5xx и повторная отправка слайдшоу после `Ok` в `retry`/`tgclient`, небезопасная кросс-чат миграция и `ReplyParameters` в `tgclient`, утечка `@` через `FirstName` и переполнение `FormatNumber(math.MinInt64)`.

## Subtasks

- Bad path: при одновременном истечении `idleTimeout` и вызове `Wait` в `ratelimit`, then активный бакет не должен удаляться с запуском второго воркера; invariant: на каждый чат работает не более одного воркера и соблюдается лимит 15/мин.
- Bad path: при зависшем `GetChatAdministrators` для чата A, HTTP 502 от `telegoapi`, ошибке декодирования после `Ok: true` в `SendSlideshow`, `@victim` в `FirstName` или `FormatNumber(math.MinInt64)`, then чат B не блокируется, 5xx идёт по 4-попыточной лестнице, слайдшоу не дублируется, `@` деактивируется, и `FormatNumber` не падает со stack overflow; invariant: один сбойный вызов или вредоносное имя не блокируют другие чаты, не дублируют отправку и не пингуют третьих лиц.
- Happy path: исправить R1..R8, покрыть каждый баг регрессионными тестами (red -> green) и подтвердить `go test -race ./internal/shared/...`.

## Exit gate

Регрессионные тесты на R1..R8 красные до фикса и зелёные после; `go test -race ./internal/shared/...` == 0.

## Verification evidence


- GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./internal/shared/... | all 4 shared packages PASS (0 races), R1..R8 verified | unit tests with mock callers
