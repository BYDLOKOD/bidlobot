---
id: "09"
title: "Harden CI/CD, Docker, backup scripts and synchronize all docs"
priority: "P0"
status: done
depends_on: ["G8"]
gate_out: "G9"
tz: ["FR-17", "FR-18", "NFR-03", "NFR-04", "NFR-05"]
scenarios: ["scenarios/07-ci-deploy-docs.feature"]
contracts: ["docs/contracts/audit_findings.md", "docs/contracts/judge_manifest.md"]
files: [".github/workflows/ci.yml", ".github/workflows/publish.yml", "Dockerfile", "deploy/backup.sh", "deploy/env.example", ".env.example", "docs/contracts/judge_manifest.md", "docs/llm/validate.sh", "docs/llm/00_index.md", "docs/llm/25_games.md", "docs/llm/30_stats.md", "docs/llm/45_summarize.md", "docs/llm/50_telegram.md", "docs/llm/55_youtube_sanitizer.md", "docs/llm/56_tiktok_repost.md", "docs/llm/57_xpost.md", "docs/llm/58_referral.md", "docs/llm/59_reputation.md", "docs/llm/60_architecture.md", "docs/llm/61_instagram_repost.md", "docs/llm/65_admission.md", "docs/llm/66_birthdays.md", "docs/llm/70_deployment.md", "README.md", "CLAUDE.md"]
verify: ["bash docs/llm/validate.sh", "shellcheck deploy/backup.sh docs/llm/validate.sh"]
---

Basis: FR-17, FR-18, NFR-03..NFR-05 (audit findings O1..O4).

## Outcome

Закреплены все SHA в CI, добавлена сериализация и `-race` в `publish.yml`, укреплён `Dockerfile`, добавлен `trap` и безопасная ротация в `deploy/backup.sh`, удалены мёртвые скрипты (`scripts/backup.sh`, VM100 `deploy.sh`/`status.sh`), исправлен `docs/llm/validate.sh` и синхронизированы `README.md`, `CLAUDE.md`, `env.example` и все спецификации `docs/llm/*` (с сохранением правки `deepseek.com/default/key` в `70_deployment.md`) до 0 ошибок и 0 stale.

## Subtasks

- Bad path: если `deploy/backup.sh` падает после остановки контейнера или в `docs/llm/*.md` отсутствует закрывающий `---` или в `ci.yml` есть непиненный action, then `trap` должен гарантировать перезапуск бота, `validate.sh` должен вернуть ошибку на битый frontmatter, а CI-файлы должны быть полностью пиннены; invariant: ни сбой бэкапа, ни гонка CI, ни битый frontmatter не проходят незамеченными.
- Happy path: исправить O1..O4, синхронизировать все устаревшие спецификации `docs/llm/*`, `README.md`, `CLAUDE.md`, `env.example` и подтвердить `docs/llm/validate.sh` (0 errors, 0 stale) и чистый `shellcheck`.

## Exit gate

`bash docs/llm/validate.sh` == 0 (0 errors, 0 warnings, 0 stale), `shellcheck` == 0, `go vet`/`go test -race` == 0.

## Verification evidence


- bash docs/llm/validate.sh && shellcheck deploy/backup.sh docs/llm/validate.sh && todo.py validate | 0 errors/0 warns/0 stale specs across 2 clean passes, shellcheck clean, backup.sh trap+rotation oracle PASS, 3 dead scripts purged, SHA-256 synced in judge_manifest.md, Step 8 ACCEPT | final WAVE-EXIT audit in Task 10
