Feature: Shared rate limiter, retry, tgclient, AdminCache and formatting

  @bad @P0
  Scenario: Idle bucket eviction races with Wait and spawns duplicate chat workers
    Given a per-chat ratelimit bucket whose idle timer fires concurrently with a new Wait call
    When the exiting worker attempts bucket removal while Wait enqueues a new request
    Then the live bucket is never removed from the map and at most one worker serves the chat
    And invariant: per-chat outgoing rate never exceeds 15 messages per minute under concurrent idle expiry

  @bad @P0
  Scenario: AdminCache stalls globally or retry misclassifies HTTP 5xx and post-Ok decode errors
    Given a slow GetChatAdministrators call for chat A or an HTTP 502 / post-Ok decode error in tgclient
    When chat B queries AdminCache or SendSlideshow encounters a post-Ok decode error or non-seekable upload retry
    Then chat B is never blocked by chat A, HTTP 5xx uses the 4-attempt server ladder, and post-Ok decode never double-sends
    And invariant: one slow chat never blocks other chats and an already-sent rich message is never duplicated on retry

  @bad @P0
  Scenario: FirstName with @handle pings third parties or FormatNumber overflows MinInt64
    Given a member with FirstName containing "@victim" or a call to FormatNumber(math.MinInt64)
    When UserDisplay, UserDisplayFull, or FormatNumber renders the output
    Then every "@" is defused so Telegram creates no mention and FormatNumber returns "-9,223,372,036,854,775,808" without stack overflow
    And invariant: display formatting never notifies third parties and never panics on extreme integers

  @happy @P0
  Scenario: Wrapped tgclient enforces rate limit, seekable media rewind, and safe migration replay
    Given a valid tgclient with seekable media uploads and per-chat rate limiting
    When transient transport errors, HTTP 5xx, or same-chat migrate_to_chat_id responses occur
    Then media bodies rewind before every attempt, requests replay cleanly, and AdminCache invalidates the old chat
