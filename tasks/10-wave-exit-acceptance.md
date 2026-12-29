---
id: "10"
title: "WAVE-EXIT Final RDD acceptance audit, merge to master and push origin"
priority: "P0"
status: done
depends_on: ["G9"]
gate_out: "G10"
tz: ["FR-01", "FR-02", "FR-03", "FR-04", "FR-05", "FR-06", "FR-07", "FR-08", "FR-09", "FR-10", "FR-11", "FR-12", "FR-13", "FR-14", "FR-15", "FR-16", "FR-17", "FR-18", "NFR-01", "NFR-02", "NFR-03", "NFR-04", "NFR-05"]
scenarios: ["scenarios/01-rdd-foundation.feature"]
contracts: ["docs/contracts/judge_manifest.md", "docs/contracts/function_map.md", "docs/contracts/audit_findings.md"]
files: ["00_index.md", "TZ.md", "TODO.md", "card.json", "ledger.jsonl", "questions.md", "docs/contracts/audit_findings.md", "docs/contracts/function_map.md"]
verify: ["python3 /home/veschin/.gemini/config/skills/rdd/scripts/todo.py --root . validate", "python3 /home/veschin/.gemini/config/skills/rdd/scripts/todo.py --root . audit-links", "bash docs/llm/validate.sh", "GOMAXPROCS=1 nice -n 19 go vet ./...", "GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./..."]
---

Basis: FR-01..FR-18, NFR-01..NFR-05 (BP-08 final WAVE-EXIT & BP-01 final card audit).

## Outcome

Все требования `TZ.md`, сценарии `scenarios/*.feature`, критерии `card.json` и находки `audit_findings.md` сверены с реальным результатом; пройдено финальное независимое ревью; ветка `audit/rdd-migration-and-full-audit` влита `--no-ff` в `master`, повторно верифицирована на `master` и отправлена в `origin/master`.

## Subtasks

- Bad path: если любой замороженный гейт, проверка `git status` или сверка с `card.json` выявляет расхождение, then релиз блокируется до устранения; invariant: в `origin/master` попадает только полностью проверенное и чистое состояние.
- Happy path: провести финальный аудит по `card.json`/`TZ.md`/`audit_findings.md`, пройти независимое ревью, закрыть задачу 10, влить `audit/rdd-migration-and-full-audit` в `master` через `--no-ff`, перепроверить все гейты на `master` и выполнить `git push origin master`.

## Exit gate

Все 10 задач `done`, `todo.py validate == 0`, `audit-links == 0`, `go vet`, `go test -race`, `go build`, `docs/llm/validate.sh` и `shellcheck` == 0 на `master`, `origin/master` обновлён.

## Verification evidence


- gofmt && go vet ./... && go test -p 1 -race -count=1 ./... && go build ./... && bash docs/llm/validate.sh && shellcheck deploy/backup.sh docs/llm/validate.sh && todo.py validate && todo.py audit-links | 10/10 tasks done, 23/23 active packages PASS under -race across 2 clean passes, validate.sh 0/0/0, shellcheck 0, todo.py validate/audit-links 0, Step 8 ACCEPT | ready for --no-ff merge to master and push origin master
