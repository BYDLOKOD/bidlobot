---
id: "06"
title: "Fix bot core routing, shutdown, auth, menus and config validation"
priority: "P0"
status: done
depends_on: ["G5"]
gate_out: "G6"
tz: ["FR-01", "FR-02", "FR-05", "FR-06", "FR-07", "FR-13", "FR-16", "FR-17", "FR-18", "NFR-01", "NFR-02", "NFR-03", "NFR-04"]
scenarios: ["scenarios/05-bot-core-auth.feature"]
contracts: ["docs/contracts/audit_findings.md"]
files: ["cmd/bidlobot/main.go", "cmd/bidlobot/config.go", "cmd/bidlobot/games.go", "internal/bot/app.go", "internal/bot/health.go", "internal/bot/routes.go", "internal/bot/membership.go", "internal/bot/captcha.go", "internal/domain/captcha/service.go", "internal/bot/rep_reaction.go", "internal/bot/reputation.go", "internal/bot/referral.go", "internal/bot/inline.go", "internal/bot/inactivity.go", "internal/bot/professions.go", "internal/bot/predicates.go", "internal/bot/cooldown.go", "internal/bot/setup.go", "internal/bot/games.go", "internal/bot/games_battle.go", "internal/bot/games_dice.go", "internal/bot/games_duel.go", "internal/bot/owner_chats.go", "internal/bot/replay_test.go", "internal/storage/bolt.go", "internal/storage/keys.go", "internal/storage/migrate.go", "internal/text/messages.go"]
verify: ["GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./cmd/bidlobot/... ./internal/bot/... ./internal/storage/..."]
---

Basis: FR-01, FR-02, FR-05..FR-07, FR-13, FR-16..FR-18, NFR-01..NFR-04 (audit findings B1..B13, D9, D10).

## Outcome

Исправлены критичные баги жизненного цикла, маршрутизации, авторизации и конфигурации, а также полностью вычищен мёртвый код (`internal/domain/cleanup`, `internal/domain/gracekick`, `internal/storage/gracekick_repo*`, `CLEANUP_*`, `AttachDailyCleanup`, `ErrSummarize*`): синхронизированный shutdown без гонок с `store.Close()`, подключение `tgClient` к капче, отсутствие deadlock `HealthServer.Stop()`, корректный порядок `sgGroup.Use` перед `registerGameRoutes`, запрет обхода owner-gate через апгрейд группы, дифф `NewReaction \ OldReaction`, race-free `ReferralHandler`, чистый `inline.go` без `ModeHTML`, строгий `Config.Validate()` и удаление текста про модерацию/GLM.

## Subtasks

- Bad path: при SIGTERM до `HealthServer.Start()` или во время работы фоновых писателей `bbolt`, then не возникает deadlock, гонки на `a.handler` или обращения к закрытой БД; invariant: остановка `App.Stop()` гарантированно завершает всех писателей до `store.Close()`.
- Bad path: при не-владельческом добавлении в обычную группу, `/help` с `msg.From == nil`, повторной реакции Premium-пользователя, конкурентных `ReferralHandler`-колбэках, `/praise @bot`, невалидном `CAPTCHA_ENABLED=nope` или inline-запросе с `<`/`>`, then каждый bad path блокируется безопасно без паники, обхода авторизации или дублирования; invariant: все инварианты авторизации, отсутствия мёртвого кода/модерации и race-safety выполняются.
- Happy path: удалить мёртвые пакеты `cleanup`/`gracekick`/`gracekick_repo` и мёртвые константы, исправить B1..B13 и закрыть D9/D10 удалением, добавить регрессионные тесты (red -> green) и подтвердить `go test -race ./cmd/bidlobot/... ./internal/bot/... ./internal/storage/...`.

## Exit gate

Регрессионные тесты на B1..B13 зелёные под `-race`, мёртвый код D9/D10 удалён; `go test -race ./cmd/bidlobot/... ./internal/bot/... ./internal/storage/...` == 0.

## Verification evidence


- GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./cmd/bidlobot/... ./internal/bot/... ./internal/storage/... ./internal/domain/captcha/... && go vet ./... && go build ./... | all 4 packages PASS under -race across 2 clean passes, dead packages cleanup/gracekick/gracekick_repo removed, Step 8 ACCEPT | pre-existing Task 09 docs/deploy edits untouched
