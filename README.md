# BidloBot

[![CI](https://github.com/BYDLOKOD/bidlobot/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/BYDLOKOD/bidlobot/actions/workflows/ci.yml)
[![Publish](https://github.com/BYDLOKOD/bidlobot/actions/workflows/publish.yml/badge.svg?branch=master)](https://github.com/BYDLOKOD/bidlobot/actions/workflows/publish.yml)
![Go 1.26](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)
![Storage bbolt](https://img.shields.io/badge/storage-bbolt-555555)
![GHCR](https://img.shields.io/badge/image-ghcr.io%2Fbydlokod%2Fbidlobot-2496ED?logo=docker&logoColor=white)

Telegram-бот для IT-сообществ в супергруппах: один Go-бинарник, встроенная БД `bbolt`, long-polling и один non-root контейнер (`tini` + `yt-dlp` + `ffmpeg` + `omp`).

> [!NOTE]
> В боте нет и не планируется DM-модерация (`/warn`, `/mute`, `/ban`, `/cleanup`, `/import`), провайдер GLM, анкеты/профили и сайдкар `xshot`. Реакции и сообщения пассивно учитываются в статистике и репутации.

---

## Возможности

| Раздел | Команды и поведение | Доступ |
|---|---|---|
| **Статистика** | `/stats`, `/stats top`, `/stats today`, `/stats month [YYYY-MM]`, `/stats months`, `/stats @user` — счётчики за всё время, день (МСК) и помесячные номинации | Все в супергруппе |
| **Репутация** | `/praise @user`, `/roast @user`, `/rep`, `/reptop` + реакции `👍` (`+rep`) и `👎`/`🤡` (`-rep`) с батчингом, цитатой и ссылкой на сообщение | Все в супергруппе |
| **Мини-игры** | `/dice`, `/battle X Y`, `/quiz`, `/trivia`, `/poll Q \| a \| b`, `/8ball`, `/guess`, `/hangman`, `/duel @user` | Все (пер-пользовательский кулдаун) |
| **Каталог рефок** | `/refs` (`/ref`), `/refreg` (`/ref-reg`), `/refreport ID` — чат-скоуп каталог реферальных ссылок с защитой от дублей | Все; `/refreport` — админы |
| **YouTube** | Очистка трекинг-параметров `si=` и `is=` (copy-then-delete с сохранением сущностей; блоки `code`/`pre` не трогает) | Пассивно в супергруппе |
| **TikTok** | Репост видео (`tikwm` → `yt-dlp`), фото-слайдшоу со звуком и цитирование комментариев по ссылке; ограничение слотов (`ttSlot`) и перенос сбоев в `/flush` | Пассивно в супергруппе |
| **Instagram** | Репост reels/постов через `yt-dlp` (опционально `INSTAGRAM_PROXY` / `INSTAGRAM_COOKIES`), ограничение слотов (`igSlot`) и очередь `/flush` | Пассивно в супергруппе |
| **X / Twitter** | Односообщенческий репост (текст + фото/видео + каноническая ссылка) через FixTweet API с автопереводом не-ru/en постов на русский | Пассивно в супергруппе |
| **Суммаризация** | `/summarize [N] [вопросы]` (алиас `/итог`) — сводка последних сообщений из RAM-буфера через `omp` (DeepSeek V4 Flash) с оценкой стоимости | Админы супергруппы |
| **Очередь повторов** | `/flush` — повтор своих отложенных задач TikTok / Instagram / `/summarize` (TTL 48 ч) | Все в супергруппе |
| **Инлайн-меню** | `@bidlobot ...` — лаунчер игр/статистики + нативные меню `inactive` (неактивные участники для админов) и `professions` (справочник профессий и стеков) | Инлайн |
| **Допуск и приветствие** | Owner-gate по `BOT_OWNER_ID` (чужие добавления вызывают `LeaveChat`), опциональная математическая капча (`CAPTCHA_ENABLED`) и поздравления с днём рождения (`BIRTHDAY_ENABLED`) | Системно / владелец (`/chats` в ЛС) |

---

## Архитектура

```mermaid
flowchart LR
    TG["Telegram Bot API"] <-->|"long-poll / GetUpdates"| APP["App (recover + inFlight)"]
    APP -->|"outgoing"| CLIENT["tgclient (migrate -> retry -> ratelimit)"]
    CLIENT --> TG

    APP --> OBS["Observers (membership -> stats -> rep-index -> professions -> summarize)"]
    OBS --> CLAIM["contentClaimMiddleware"]
    CLAIM --> MEDIA["YouTube -> TikTok -> Instagram -> XPost"]
    MEDIA --> ROUTES["Games & Commands (gateMsg cooldown)"]
    ROUTES --> DB[("bbolt (/var/lib/bidlobot/bidlobot.db)")]
    OBS --> DB
```

- **Принцип репоста:** сначала подтверждённая отправка (`MessageID > 0`), затем удаление оригинала; при сбое исходное сообщение остаётся на месте.
- **Защита от SSRF и утечек:** медиа-клиенты блокируют приватные/loopback/link-local/CGNAT IP на этапе `DialContext` и проверяют схему/allowlist на каждом редиректе; подпроцессы (`omp`, `yt-dlp`, `ffprobe`) работают в отдельных process-группах с жёстким таймаутом и очищенным окружением.
- **Темы форумов:** ответы, репосты, `/summarize`, `/flush` и уведомления кулдауна сохраняют `MessageThreadID`.

---

## Быстрый старт

> [!IMPORTANT]
> Для работы контентных пайплайнов (YouTube, TikTok, Instagram, X, `/summarize`) отключите режим приватности в `@BotFather`: `/setprivacy` → **Disable**, затем **удалите и заново добавьте бота** в чат (Telegram кэширует флаг при добавлении).

> [!WARNING]
> Telegram допускает только один активный `getUpdates` поллер на один токен. Остановите продакшен-инстанс перед локальным запуском с тем же `TG_BOT_TOKEN`.

### Локальный запуск

Требуются Go 1.26+, `yt-dlp`, `ffmpeg`/`ffprobe` и `omp` в `PATH`:

```bash
cp .env.example .env
# Заполните TG_BOT_TOKEN, BOT_OWNER_ID и DEEPSEEK_API_KEY
set -a && source .env && set +a

go run ./cmd/bidlobot --check-config
go run ./cmd/bidlobot
```

### Docker Compose

```bash
cp deploy/env.example ./env
# Заполните TG_BOT_TOKEN и BOT_OWNER_ID (DEEPSEEK_API_KEY передаётся из окружения хоста)

docker compose build
docker compose up -d
docker compose logs -f bot
```

Контейнер работает от пользователя `bidlobot` (`UID 65532`) с `tini` в роли PID 1, хранит `bbolt` в volume `bidlobot-data` и слушает `/health`, `/livez`, `/version` только внутри контейнера (порт `8080` наружу не пробрасывается).

---

## Конфигурация

<details>
<summary>Полный список переменных окружения (обязательные и опциональные)</summary>

| Переменная | Обязательна | По умолчанию | Описание |
|---|---|---|---|
| `TG_BOT_TOKEN` | Да | — | Токен бота от `@BotFather` (`\d+:[A-Za-z0-9_-]{35,}`) |
| `BOT_OWNER_ID` | Да | — | Положительный Telegram user ID владельца (допуск бота в чаты и `/chats`) |
| `DEEPSEEK_API_KEY` | Для `/summarize` | — | Ключ для CLI `omp` (Go-бинарник его не парсит и не логирует) |
| `DB_PATH` | Нет | `./data` (`/var/lib/bidlobot` в образе) | Директория базы `bbolt` |
| `LOG_LEVEL` | Нет | `info` | `debug` \| `info` \| `warn` \| `error` |
| `HEALTH_PORT` | Нет | `8080` | Порт `/health`, `/livez`, `/version` (`0` отключает сервер) |
| `PI_BINARY` | Нет | `omp` | Путь или имя бинарника Pi/OMP для `/summarize` |
| `PI_MODEL` | Нет | `deepseek/deepseek-v4-flash` | Селектор модели для `omp` |
| `CAPTCHA_ENABLED` | Нет | `false` | Включить математическую капчу для новых участников (`true`/`false`/`1`/`0`) |
| `CAPTCHA_TIMEOUT` | Нет | `1m` | Окно ответа на капчу (`1m..30m`) |
| `BIRTHDAY_ENABLED` | Нет | `false` | Ежедневные поздравления в 10:00 МСК по `ChatFullInfo.birthdate` |
| `INSTAGRAM_PROXY` | Нет | — | Прокси для `yt-dlp` (например, `socks5h://127.0.0.1:1080`) |
| `INSTAGRAM_COOKIES` | Нет | — | Путь к Netscape cookie jar для Instagram (должен существовать на старте) |

Полные шаблоны: [.env.example](.env.example) и [deploy/env.example](deploy/env.example).

</details>

---

## Деплой, CI/CD и бэкапы

- **CI ([ci.yml](.github/workflows/ci.yml)):** `gofmt`, `go vet`, `go test -race -cover`, `go build`, `docs/llm/validate.sh`, сборка Docker-образа + `--check-config` smoke и `gitleaks`. Все GitHub Actions закреплены по commit SHA.
- **Production GitOps ([publish.yml](.github/workflows/publish.yml)):** при пуше в `master` запускается сериализованная цепочка `test (-race)` → `image (ghcr.io/bydlokod/bidlobot:master-<sha>)` → `smoke + cosign (keyless OIDC)` → обновление `newTag` и `digest` в ветке `gitops` → Flux перекатывает pod в k3s.
- **Резервное копирование ([deploy/backup.sh](deploy/backup.sh)):** использует `flock`, `EXIT`-trap для гарантированного перезапуска `bot` при любом сбое, `sync` и безопасную ротацию файлов с NUL-разделителями.

---

## Разработка и структура

```bash
gofmt -l cmd/ internal/
go vet ./...
go test -race -count=1 ./...        # 23 активных пакета (21 с тестами)
bash docs/llm/validate.sh           # проверка ссылок, frontmatter и актуальности спецификаций
shellcheck deploy/backup.sh docs/llm/validate.sh
```

<details>
<summary>Структура репозитория</summary>

```text
cmd/
  bidlobot/          точка входа, строгая валидация конфига, wiring и shutdown
internal/
  bot/               роутинг, middleware, контент-пайплайны, игры, репутация, рефки, капча, /flush, inline
  domain/            birthday, captcha, membership, monthstats, referral, reputation, stats, summarize
  games/             battle, dice, duel, guess, hangman, quiz
  shared/            admin cache, format, safe goroutines, ratelimit, retry, tgclient
  storage/           bbolt-репозитории, ключи, аддитивная миграция MigrateChatID
  testutil/          MockAPI и фабрики обновлений
  text/              единый каталог русских сообщений
deploy/
  backup.sh          хостовый бэкап bbolt (flock + trap + ротация)
  env.example        шаблон env для деплоя
docs/
  contracts/         judge_manifest.md, function_map.md, audit_findings.md
  llm/               актуальные доменные спецификации и devlog (00_index.md)
```

</details>

### Документация

- [docs/llm/00_index.md](docs/llm/00_index.md) — оглавление доменных спецификаций и devlog
- [docs/llm/60_architecture.md](docs/llm/60_architecture.md) — слои, порядок middleware, схема `bbolt`, инварианты и матрица сбоев
- [docs/llm/70_deployment.md](docs/llm/70_deployment.md) — k3s/Flux GitOps, Docker Compose, env, healthcheck и откат
- [TZ.md](TZ.md) и [00_index.md](00_index.md) — требования и RDD-контур проекта
