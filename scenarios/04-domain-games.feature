Feature: Domain services and mini-games concurrency, security and invariants

  @bad @P0
  Scenario: Concurrent games, stats reads, and quizzes trigger data races or cross-chat collisions
    Given concurrent /guess, /hangman, /dice, /stats, /quiz, /trivia, and /battle calls across multiple chats sharing message IDs
    When executed under go test -race
    Then zero data races occur, active quizzes cannot be solved from another chat, and abandoned games are evicted
    And invariant: shared RNG, buffers, and active game registries are race-free, chat-isolated, and memory-bounded

  @bad @P0
  Scenario: Unvalidated /stats month argument injects HTML or pollutes bbolt
    Given a malicious member sending /stats month with HTML tags or arbitrary non-YYYY-MM strings
    When HandleStats and MonthReport process the request
    Then invalid month formats are rejected without writing to stats_month_summary or emitting unescaped HTML
    And invariant: only valid YYYY-MM strings with non-empty data are persisted in stats_month_summary

  @bad @P0
  Scenario: Summarize pi_runner leaks secret env vars or hangs on grandchild holding stdout
    Given TG_BOT_TOKEN in the parent environment and a stalled subprocess spawning a child holding stdout
    When PiRunner.Complete hits the context timeout
    Then the entire process group is terminated promptly, ErrTimeout is returned, and TG_BOT_TOKEN is absent from subprocess env
    And invariant: external LLM subprocesses never inherit bot secrets and never hang past WaitDelay

  @bad @P0
  Scenario: Member message downgrades admin status or captcha kick failure allows answer retry
    Given a chat administrator recorded via chat_member sending a message, or a user submitting a wrong captcha answer when BanChatMember fails
    When RecordMessage or captcha.OnAnswer executes
    Then administrator status is preserved and the failed captcha challenge is invalidated so it cannot be retried
    And invariant: message activity never downgrades privileged statuses and failed captcha kicks never grant extra attempts

  @happy @P0
  Scenario: Domain services and mini-games execute cleanly with deterministic tests
    Given valid inputs across stats, monthstats, summarize, birthday, captcha, referral, reputation, and all mini-games
    When unit and race tests run across internal/domain/... and internal/games/...
    Then all domain invariants hold including reputation unit tests, MSK timestamps, and 4096-char safe reports
