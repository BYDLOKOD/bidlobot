# Frozen Judge Manifest

Замороженный базовый срез и контрольные проверки (BP-02 / BP-03).

## Базовая точка отката (Freeze)

- **Ветка источника:** `master`
- **Commit SHA:** `10b7581d4b8d77475af623acd54128ba1400832d`
- **Ветка аудита и миграции:** `audit/rdd-migration-and-full-audit`

## Контрольные суммы судей (SHA-256)

| Инструмент | Путь | SHA-256 |
|---|---|---|
| RDD Tracker / Validator | `/home/veschin/.gemini/config/skills/rdd/scripts/todo.py` | `ead0a7982c8b67c1fe8a7174fdfc7d0650e1c4c1d2d379e37d72773cffe3538d` |
| LLM Docs Validator | `docs/llm/validate.sh` | `5065cc6ca2d97a6900cadb0122fb5ece40d0ab4e988181031d24d493d2483bbc` |

## Калибровка и гейты (exit 0 обязателен)

1. `gofmt -l cmd/ internal/` — пустой вывод.
2. `GOMAXPROCS=1 nice -n 19 go vet ./...` — `exit 0`.
3. `GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./...` — `exit 0` (все пакеты с тестами зелёные, 0 гонок).
4. `GOMAXPROCS=1 nice -n 19 go build ./...` — `exit 0`.
5. `bash docs/llm/validate.sh` — `0 error(s)`.
6. `python3 /home/veschin/.gemini/config/skills/rdd/scripts/todo.py --root . validate` — `exit 0`.
7. `python3 /home/veschin/.gemini/config/skills/rdd/scripts/todo.py --root . audit-links` — `exit 0`.
8. `shellcheck deploy/backup.sh docs/llm/validate.sh` — 0 ошибок/предупреждений (после удаления мёртвых `scripts/backup.sh` и VM100 `deploy.sh`/`status.sh` в задаче 09).

## Правило разделения полномочий

- Существующие поведенческие тесты (`*_test.go`) являются контрактом поведения и не могут ослабляться или удаляться.
- Каждый исправленный баг подтверждается новым регрессионным тестом, который **падает до фикса** и **проходит после фикса**.
- Валидатор `todo.py` не модифицируется; `docs/llm/validate.sh` допускает только bugfix (`cd "$ROOT" || exit` и проверка закрывающего `---` frontmatter), с фиксацией нового SHA-256 при обновлении.
