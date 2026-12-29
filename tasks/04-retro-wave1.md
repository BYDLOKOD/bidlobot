---
id: "04"
title: "RETRO Wave 1 business and technical audit"
priority: "P0"
status: done
depends_on: ["G3"]
gate_out: "G4"
tz: ["FR-18", "NFR-01", "NFR-02", "NFR-04"]
scenarios: ["scenarios/01-rdd-foundation.feature"]
contracts: ["docs/contracts/judge_manifest.md", "docs/contracts/audit_findings.md"]
files: ["TODO.md", "TZ.md", "questions.md", "ledger.jsonl", "docs/contracts/audit_findings.md", "docs/contracts/function_map.md", "docs/contracts/judge_manifest.md", "scenarios/04-domain-games.feature", "scenarios/05-bot-core-auth.feature", "tasks/05-domain-games-fixes.md", "tasks/06-bot-core-auth-fixes.md", "tasks/08-retro-wave2.md", "tasks/09-ci-deploy-docs-sync.md"]
verify: ["python3 /home/veschin/.gemini/config/skills/rdd/scripts/todo.py --root . validate", "GOMAXPROCS=1 nice -n 19 go vet ./...", "GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./..."]
---

Basis: FR-18, NFR-01, NFR-02, NFR-04 (BP-08 blocking Wave 1 RETRO).

## Outcome

Проведён блокирующий аудит Wave 1 по бизнес-курсу и технической целостности: проверены все 25 пакетов под `-race`, валидность RDD и ссылок, отсутствие сиротских файлов и регрессий перед переходом к Wave 2.

## Subtasks

- Bad path: если после Wave 1 осталась хотя бы одна гонка `-race`, ошибка `todo.py validate`/`audit-links` или несинхронизированный статус задач, then переход к Wave 2 блокируется и дефектная задача переоткрывается; invariant: Wave 2 стартует только с полностью зелёной базой Wave 1.
- Happy path: прогнать `go vet`, `go test -race -cover ./...`, `todo.py validate`, `audit-links`, сверить бизнес-курс с `card.json` и `TZ.md`, зафиксировать результаты и открыть G4.

## Exit gate

`go vet ./...`, `go test -race ./...`, `todo.py validate`, `todo.py audit-links` == 0; нулевые открытые замечания по Wave 1.

## Verification evidence


- gofmt + go vet + go test -p 1 -race -cover -count=1 ./... + todo.py validate + audit-links | 25/25 packages pass, 0 races, validate=0, missing_files_on_done=0, RDD aligned to dead-code purge | Wave 2 fixes pending in 05..07
