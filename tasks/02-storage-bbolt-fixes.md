---
id: "02"
title: "Fix bbolt MigrateChatID and storage repo atomicity"
priority: "P0"
status: done
depends_on: ["G1"]
gate_out: "G2"
tz: ["FR-02", "FR-03", "FR-04", "FR-06", "FR-07", "FR-13", "FR-14", "FR-15", "FR-16", "FR-18", "NFR-02"]
scenarios: ["scenarios/02-storage-migration.feature"]
contracts: ["docs/contracts/audit_findings.md", "docs/contracts/function_map.md"]
files: ["internal/storage/bolt.go", "internal/storage/migrate.go", "internal/storage/migrate_test.go", "internal/storage/captcha_repo.go", "internal/storage/captcha_repo_test.go", "internal/storage/deferred_repo.go", "internal/storage/deferred_repo_test.go", "internal/storage/referral_repo.go"]
verify: ["GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./internal/storage/..."]
---

Basis: FR-02, FR-03, FR-04, FR-06, FR-07, FR-13, FR-14, FR-15, FR-16, FR-18, NFR-02 (audit findings S1..S6).

## Outcome

`MigrateChatID` безопасно переносит все chat-scoped бакеты `bbolt` без мутации курсора во время итерации и с аддитивным слиянием существующих записей назначения; `CaptchaRepo.Delete` атомарен и не затирает чужой индекс; `DeferredRepo` устойчив к битой JSON-записи.

## Subtasks

- Bad path: при миграции чата с >=2 месяцами статистики или предсуществующими данными в `newAbs`, then без снапшота ключей и слияния строки пропускаются или затираются; invariant: 100% ключей `oldAbs` переносятся и данные `newAbs` сливаются без потерь.
- Bad path: при конкурентном `CaptchaRepo.Delete(oldID)` после создания новой капчи `newID` или при битой записи в `deferred_jobs`, then индекс новой капчи не должен удаляться, а `/flush` других пользователей не должен падать; invariant: одна старая или битая запись никогда не ломает актуальное состояние.
- Happy path: исправить S1..S6 в `bolt.go`, `migrate.go`, `captcha_repo.go`, `deferred_repo.go`, написать регрессионные тесты (red -> green) и пройти `go test -race ./internal/storage/...`.

## Exit gate

Регрессионные тесты на S1..S6 красные до фикса и зелёные после; `go test -race ./internal/storage/...` == 0.

## Verification evidence


- GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./internal/storage/... | ok github.com/veschin/bidlobot/internal/storage 1.132s, 0 races, all S1..S6 regression tests PASS | unit/integration on temp bbolt DB
