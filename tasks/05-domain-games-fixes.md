---
id: "05"
title: "Fix domain and games concurrency, injection, subprocess and logic bugs"
priority: "P0"
status: done
depends_on: ["G4"]
gate_out: "G5"
tz: ["FR-02", "FR-03", "FR-04", "FR-05", "FR-06", "FR-07", "FR-12", "FR-13", "FR-14", "NFR-01", "NFR-02", "NFR-03"]
scenarios: ["scenarios/04-domain-games.feature"]
contracts: ["docs/contracts/audit_findings.md"]
files: ["internal/domain/stats/buffer.go", "internal/domain/stats/handler.go", "internal/domain/stats/service.go", "internal/domain/monthstats/buffer.go", "internal/domain/monthstats/service.go", "internal/domain/summarize/pi_runner.go", "internal/domain/summarize/prompt.go", "internal/domain/summarize/buffer.go", "internal/domain/summarize/service.go", "internal/storage/membership_repo.go", "internal/domain/captcha/challenge.go", "internal/domain/captcha/service.go", "internal/domain/referral/match.go", "internal/domain/birthday/service.go", "internal/domain/reputation/domain_test.go", "internal/games/guess/service.go", "internal/games/hangman/service.go", "internal/games/dice/service.go", "internal/games/quiz/store.go", "internal/games/battle/battle.go", "internal/bot/games_quiz.go", "internal/bot/games_battle.go", "internal/bot/games_trivia.go"]
verify: ["GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./internal/domain/... ./internal/games/... ./internal/storage/... ./internal/bot/..."]
---

Basis: FR-02..FR-07, FR-12..FR-14, NFR-01..NFR-03 (audit findings D1..D14).

## Outcome

Исправлены все гонки, инъекции, утечки и логические ошибки в `internal/domain/` и `internal/games/`: синхронизация RNG и RMW игр, потокобезопасные буферы `stats`/`monthstats`, строгая валидация `/stats month`, изоляция процессной группы и фильтрация `Env` в `pi_runner`, удаление мёртвого `maxOutput`, защита статуса админа в `membership`, атомарность `captcha`, `battle`/`quiz` по составному ключу чата и юнит-тесты `reputation`. Мёртвые пакеты `cleanup`/`gracekick` (D9/D10) удаляются целиком в задаче 06 вместе с их wiring.

## Subtasks

- Bad path: при конкурентных `/guess`, `/hangman`, `/stats`, `/quiz` или кросс-чат коллизии `message_id`, then не должно возникать гонок `-race`, чужой чат не может решить викторину, а память нерешённых игр ограничена; invariant: все игровые и буферные структуры race-free, chat-isolated и memory-bounded.
- Bad path: при `/stats month <b>x</b>` или зависшем `omp` с секретами в `Env` или сообщении от админа в `RecordMessage` или сбое кика в `captcha.OnAnswer`, then невалидный месяц отклоняется без записи в БД, процессная группа `omp` убивается без утечки `TG_BOT_TOKEN`, статус админа не понижается, повторная попытка капчи блокируется; invariant: недоверенный ввод и сбои подпроцессов не приводят к инъекциям, утечкам секретов, обходу капчи или порче данных.
- Happy path: исправить D1..D8 и D11..D14 (включая `domain/reputation/domain_test.go`, `MSK` в `stats`/`summarize`, `birthday`, `referral`, `captcha`), проверить регрессионными тестами (red -> green) и прогнать `go test -race ./internal/domain/... ./internal/games/...`.

## Exit gate

Регрессионные тесты на D1..D8 и D11..D14 зелёные под `-race`; все пакеты `internal/domain/...` и `internal/games/...` проходят `go test -race`.

## Verification evidence


- gofmt + go vet + go build + go test -p 1 -race -count=1 ./internal/domain/... ./internal/games/... ./internal/storage/... ./internal/bot/... | all packages pass, 0 races, D1..D8+D11..D14 fixed and verified | dead cleanup/gracekick removal deferred to 06
