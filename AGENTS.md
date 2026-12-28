# AGENTS.md — BidloBot RDD Operating Rules

Этот репозиторий работает по процессу **RDD** (`/home/veschin/.gemini/config/skills/rdd/SKILL.md`).

## Старт пустой сессии

1. Прочитать `00_index.md` и `TZ.md`.
2. Выполнить:
   ```sh
   tracker=/home/veschin/.gemini/config/skills/rdd/scripts/todo.py
   python3 "$tracker" --root . validate
   python3 "$tracker" --root . status
   python3 "$tracker" --root . next
   ```
3. Взять ровно одну задачу с открытыми воротами (`start`), вести правки в отдельной ветке, закрывать только через `pass` x2 (разные чистые проходы) -> независимое ревью (`review ID "accept: ..."`) -> `done` с реальным выводом проверок.

## Инварианты и дисциплина хоста

- Все локальные сборки и тесты выполнять строго последовательно и с минимальным приоритетом:
  ```sh
  gofmt -l cmd/ internal/
  GOMAXPROCS=1 nice -n 19 go vet ./...
  GOMAXPROCS=1 nice -n 19 go test -p 1 -race -count=1 ./...
  GOMAXPROCS=1 nice -n 19 go build ./...
  bash docs/llm/validate.sh
  ```
- **Запрет возврата удалённого скоупа:** никогда не возвращать DM-модерацию (`/warn /mute /ban /cleanup /import`), GLM, био-профили, `xshot`.
- **Правило живой связи (Zero Trust):** никаких мёртвых файлов, сиротских директорий, `compat/`-обёрток или ослабленных тестов.
- **Правило исправления класса целиком:** любой найденный дефект вычищается по всему репозиторию.
- **TDD (bad paths first):** для каждого бага сначала пишется тест, падающий на старом коде, затем минимальный фикс.
- **Секреты:** никогда не коммитить `.env`, `/env`, `deploy/env`, `.omp/jev/`, токены или ключи.
- **Git:** автор `Oleg Veschin <veschindev@gmail.com>`, слияние в `master` через `--no-ff` после полного прохождения всех гейтов.
