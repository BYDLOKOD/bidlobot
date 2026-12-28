---
id: "09"
title: "Harden CI/CD, Docker, backup scripts and synchronize all docs"
priority: "P0"
status: "pending"
depends_on: ["G8"]
gate_out: "G9"
tz: ["FR-17", "FR-18", "NFR-03", "NFR-04", "NFR-05"]
scenarios: ["scenarios/07-ci-deploy-docs.feature"]
contracts: ["docs/contracts/audit_findings.md", "docs/contracts/judge_manifest.md"]
files: [".github/workflows/ci.yml", ".github/workflows/publish.yml", "Dockerfile", "deploy/backup.sh", "scripts/backup.sh", "deploy/env.example", ".env.example", ".omp/skills/bidlobot-deploy/scripts/deploy.sh", ".omp/skills/bidlobot-deploy/scripts/status.sh", "docs/llm/validate.sh", "docs/llm/56_tiktok_repost.md", "README.md", "CLAUDE.md"]
verify: ["bash docs/llm/validate.sh", "shellcheck deploy/backup.sh scripts/backup.sh docs/llm/validate.sh .omp/skills/bidlobot-deploy/scripts/deploy.sh .omp/skills/bidlobot-deploy/scripts/status.sh"]
---

Basis: FR-17, FR-18, NFR-03..NFR-05 (audit findings O1..O4).

## Outcome

Закреплены все SHA в CI, добавлена сериализация и `-race` в `publish.yml`, укреплён `Dockerfile`, добавлен `trap` и безопасная ротация в `backup.sh`, исправлен `shellcheck` во всех скриптах (с сохранением локальной правки владельца `deepseek.com/default/key`), исправлен `docs/llm/validate.sh` и синхронизированы `README.md`, `CLAUDE.md`, `env.example` и все спецификации `docs/llm/*` до 0 ошибок и 0 stale.

## Subtasks

- Bad path: если `deploy/backup.sh` падает после остановки контейнера или в `docs/llm/*.md` отсутствует закрывающий `---` или в `ci.yml` есть непиненный action, then `trap` должен гарантировать перезапуск бота, `validate.sh` должен вернуть ошибку на битый frontmatter, а CI-файлы должны быть полностью пиннены; invariant: ни сбой бэкапа, ни гонка CI, ни битый frontmatter не проходят незамеченными.
- Happy path: исправить O1..O4, синхронизировать все устаревшие спецификации `docs/llm/*`, `README.md`, `CLAUDE.md`, `env.example` и подтвердить `docs/llm/validate.sh` (0 errors, 0 stale) и чистый `shellcheck`.

## Exit gate

`bash docs/llm/validate.sh` == 0 (0 errors, 0 warnings, 0 stale), `shellcheck` == 0, `go vet`/`go test -race` == 0.

## Verification evidence

Pending
