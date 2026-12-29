---
id: "12"
title: "WAVE-EXIT Wave 4 TikTok reliability acceptance, merge to master and verification"
priority: "P0"
status: done
depends_on: ["G11"]
gate_out: "G12"
tz: ["FR-09", "NFR-01", "NFR-02", "NFR-03", "NFR-04"]
scenarios: ["scenarios/08-tiktok-reliability.feature"]
contracts: ["docs/contracts/audit_findings.md", "docs/contracts/judge_manifest.md"]
files: ["TODO.md", "docs/contracts/audit_findings.md", "docs/llm/56_tiktok_repost.md"]
verify: ["GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./...", "bash docs/llm/validate.sh"]
---

Basis: FR-09, NFR-01..NFR-04 (Wave 4 acceptance gate after Task 11).

## Outcome

Полная сквозная верификация всех исправлений Wave 4 (`T1..T7`) на чистой ветке и после `--no-ff` слияния в `master`: `gofmt`, `go vet`, `go test -p 1 -race -count=1 ./...`, `go build ./...`, `docs/llm/validate.sh`, `todo.py validate` и `todo.py audit-links`.

## Subtasks

- Bad path: любой падающий тест под `-race`, предупреждение `go vet`/`gofmt`, сломанная ссылка в `docs/llm/validate.sh` или ошибка `todo.py validate`/`audit-links`, then выпуск блокируется до полного исправления; invariant: в `master` не попадает ни одной регрессии или рассинхронизированного артефакта.
- Happy path: выполнить финальный прогон всех проверок на ветке и после `--no-ff` слияния в `master`, закрыть ворота `G12`.

## Exit gate

Все проверки (`gofmt`, `go vet`, `go test -p 1 -race -count=1 ./...`, `go build ./...`, `docs/llm/validate.sh`, `todo.py validate`, `todo.py audit-links`) == 0 на `master`.

## Verification evidence


- Pending
- gofmt + go vet + go test -p 1 -race -count=1 ./... + go build + docs/llm/validate.sh + todo.py validate/audit-links | 100% PASS across 2 distinct clean passes and Step 8 ACCEPT | live k3s cluster unreachable from this host

