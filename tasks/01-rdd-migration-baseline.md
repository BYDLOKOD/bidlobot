---
id: "01"
title: "RDD migration baseline and repo hygiene"
priority: "P0"
status: done
depends_on: []
gate_out: "G1"
tz: ["FR-18", "NFR-04"]
scenarios: ["scenarios/01-rdd-foundation.feature"]
contracts: ["docs/contracts/judge_manifest.md", "docs/contracts/function_map.md", "docs/contracts/audit_findings.md"]
files: ["00_index.md", "TZ.md", "TODO.md", "AGENTS.md", "card.json", "ledger.jsonl", "questions.md", ".gitignore", ".dockerignore"]
verify: ["python3 /home/veschin/.gemini/config/skills/rdd/scripts/todo.py --root . validate", "test ! -d internal/farmweb && test ! -d internal/gameengine", "grep -qx '/env' .gitignore && grep -qx '/env' .dockerignore"]
---

Basis: FR-18, NFR-04.

## Outcome

Репозиторий BidloBot переведён на RDD (`00_index.md`, `TZ.md`, `TODO.md`, `AGENTS.md`, `card.json`, `ledger.jsonl`, `questions.md`, `tasks/`, `scenarios/`, `docs/contracts/`), удалены пустые сиротские директории `internal/farmweb` и `internal/gameengine`, а `.gitignore` и `.dockerignore` закрывают утечку `/env` и `.omp/jev/`.

## Subtasks

- Bad path: если локально создан файл `/env` или кэш `.omp/jev/`, then `git status` и Docker-контекст не должны их включать; invariant: секреты `/env` и локальные кэши `.omp/` никогда не попадают в git или образ.
- Bad path: если в `internal/` остались пустые директории после откатов или в RDD есть сироты, then проверка директорий и `todo.py validate` падают; invariant: 0 сиротских директорий и 0 ошибок валидатора.
- Happy path: добавить `/env` и `.omp/jev/` в `.gitignore`, добавить `/env` и `.omp/` в `.dockerignore`, удалить пустые директории `internal/farmweb` и `internal/gameengine`, проверить `todo.py validate` и `audit-links`.

## Exit gate

`todo.py validate` == 0, `todo.py audit-links` == 0, `internal/farmweb` и `internal/gameengine` удалены, `/env` и `.omp/jev/` игнорируются git и Docker.

## Verification evidence


- todo.py validate && audit-links && git check-ignore env .omp/jev/context | exit 0, 10 tasks valid, 0 missing_files_on_done, /env and .omp/jev/ ignored, internal/farmweb and internal/gameengine removed | local repo checks only
