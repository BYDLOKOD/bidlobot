# BidloBot — RDD Index

Точка входа для автономной и сессионной работы по RDD.

## Порядок чтения при пустой сессии

1. [TZ.md](TZ.md) — канонические требования (FR-01..FR-18, NFR-01..NFR-05), границы скоупа и контракты.
2. [TODO.md](TODO.md) — индекс этапов, задач, зависимостей и ворот (`G1..GN`).
3. [card.json](card.json) и [ledger.jsonl](ledger.jsonl) — закреплённая карточка результата и append-only журнал переходов.
4. [questions.md](questions.md) — реестр решений и допущений (0 открытых вопросов).
5. [docs/contracts/](docs/contracts/) — замороженные контракты:
   - [docs/contracts/judge_manifest.md](docs/contracts/judge_manifest.md) — замороженный судья и базовые контрольные команды.
   - [docs/contracts/function_map.md](docs/contracts/function_map.md) — матрица сходимости пакетов/функций к требованиям TZ.
   - [docs/contracts/audit_findings.md](docs/contracts/audit_findings.md) — реестр подтверждённых багов полного аудита и whole-class исправлений.
6. [docs/llm/00_index.md](docs/llm/00_index.md) — доменные спецификации v3 и история devlog.

## Быстрые команды трекера

```sh
tracker=/home/veschin/.gemini/config/skills/rdd/scripts/todo.py
python3 "$tracker" --root . validate
python3 "$tracker" --root . status
python3 "$tracker" --root . next
python3 "$tracker" --root . audit-links
```

## Базовые проверки проекта

```sh
gofmt -l cmd/ internal/
GOMAXPROCS=1 nice -n 19 go vet ./...
GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./...
bash docs/llm/validate.sh
```
