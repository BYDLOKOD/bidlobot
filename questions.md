# Questions & Resolved Decisions

Все открытые вопросы закрыты на основании явного указания владельца на полностью автономное выполнение (`полностью автономная работа`, `просто разберись и сам все сделай`).

- [x] Основная ветка для слияния и пуша: `master` (`origin/master`), так как в репозитории `origin/HEAD -> origin/master`.
- [x] Вычистка мёртвого кода (директива владельца): полностью удалить `internal/domain/cleanup`, `internal/domain/gracekick`, `internal/storage/gracekick_repo*`, `CLEANUP_*`, `App.AttachDailyCleanup`, `summarize.Service.maxOutput`, `ErrSummarize*`, дубль `scripts/backup.sh` и устаревшие VM100-скрипты `.omp/skills/bidlobot-deploy/scripts/{deploy,status}.sh` (уже помеченные удалёнными в `SKILL.md` и `70_deployment.md`); локальную правку `deepseek.com/default/key` сохранить в `docs/llm/70_deployment.md`; временный кэш `.omp/jev/` не коммитить и держать в `.gitignore`.
- [x] Продуктовый скоуп при аудите: не возвращать удалённую модерацию, GLM, био-профили и xshot; чинить баги в активной поверхности, хранилище, инфраструктуре и документации.
- [x] Деплой-гейт при `git push origin master`: подтверждён владельцем явно (`с вливанием в мейн и пушом в апстрим`), пуш выполнять только после полного зелёного прогона `go vet`, `go test -race`, `go build`, `gofmt`, `docs/llm/validate.sh`, `todo.py validate` и `audit-links`.
