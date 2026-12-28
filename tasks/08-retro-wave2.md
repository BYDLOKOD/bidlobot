---
id: "08"
title: "RETRO Wave 2 security, race and profiling audit"
priority: "P0"
status: done
depends_on: ["G7"]
gate_out: "G8"
tz: ["FR-18", "NFR-01", "NFR-02", "NFR-03", "NFR-04"]
scenarios: ["scenarios/05-bot-core-auth.feature"]
contracts: ["docs/contracts/judge_manifest.md", "docs/contracts/audit_findings.md", "docs/contracts/function_map.md"]
files: ["TODO.md", "docs/contracts/audit_findings.md", "docs/contracts/function_map.md", "ledger.jsonl", "internal/domain/stats/buffer_test.go", "internal/shared/ratelimit/ratelimit_test.go", "internal/shared/admin_test.go"]
verify: ["python3 /home/veschin/.gemini/config/skills/rdd/scripts/todo.py --root . validate", "GOMAXPROCS=1 nice -n 19 go vet ./...", "GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./..."]
---

Basis: FR-18, NFR-01..NFR-04 (BP-08 blocking Wave 2 RETRO).

## Outcome

Проведён блокирующий аудит Wave 2: полный прогон `-race` и покрытия по всем активным пакетам (23 после удаления мёртвых `cleanup`/`gracekick`), проверка производительности горячих путей (`stats.Buffer.Increment` без `LoadLocation`, `ratelimit`, `AdminCache`), сверка отсутствия регрессий и соблюдения всех инвариантов безопасности перед Wave 3.

## Subtasks

- Bad path: если обнаружена гонка `-race`, регрессия тестов, неоправданное падение производительности или незакрытый дефект из Wave 2, then переход к Wave 3 блокируется и затронутая задача переоткрывается; invariant: все кодовые дефекты закрыты и подтверждены замерами до синхронизации CI/документации.
- Happy path: выполнить `go vet`, `go test -race -cover ./...`, замерить горячий путь `stats`/`ratelimit`, проверить `todo.py validate` и `audit-links`, закрыть G8.

## Exit gate

Все активные пакеты (`go list ./...`, 23 пакета) зелёные под `go test -race`, `go vet` == 0, `gofmt` чист, `todo.py validate` == 0.

## Verification evidence


- GOMAXPROCS=1 nice -n 19 go test -p 1 -race -cover -count=1 ./... && go test -bench=. -benchmem ./internal/domain/stats ./internal/shared/ratelimit ./internal/shared | 23/23 active packages green under -race, StatsBufferIncrement 80.62ns/16B, RateLimiterWaitFastPath 767.8ns/160B, AdminCacheIsAdminHit 31.55ns/0B, audit_findings.md & function_map.md synced, Step 8 ACCEPT | Wave 3 CI/docs pending in Task 09
