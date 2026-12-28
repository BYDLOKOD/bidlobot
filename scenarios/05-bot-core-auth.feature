Feature: Bot core routing, lifecycle, authorization, menus and configuration

  @bad @P0
  Scenario: Shutdown races with untracked DB writers or deadlocks unstarted HealthServer
    Given a running or starting App receiving SIGTERM while background buffers or deferred workers exist
    When App.Stop and store.Close execute
    Then HealthServer.Stop never deadlocks, a.handler has no data race, and all DB writers stop before store.Close
    And invariant: graceful shutdown completes cleanly with zero data races and zero bbolt access after close

  @bad @P0
  Scenario: Non-owner upgrades a basic group or game commands bypass middleware observers
    Given a non-owner adding the bot to a regular group or a member running /dice, /praise, or /help without msg.From
    When updates pass through membership admission, routes, and handleHelpSupergroup
    Then non-owner group adds trigger immediate LeaveChat, game commands update membership/stats/rep-index, and nil msg.From never panics
    And invariant: owner-only admission holds across all chat types and no supergroup command bypasses observers or panics

  @bad @P0
  Scenario: Multi-reaction update duplicates reputation or referral interaction races
    Given a user adding a second emoji while keeping 👍, or concurrent referral callbacks and /praise @bot
    When repReactor, ReputationHandler, and ReferralHandler handle the updates
    Then only newly added tracked reactions award rep, bots are rejected, and referral state transitions are race-free and kind/ID-checked
    And invariant: reputation cannot be farmed via existing reactions and referral callbacks cannot mutate wrong states or services

  @bad @P0
  Scenario: Invalid config env vars silently fall back or inline HTML breaks queries
    Given invalid CAPTCHA_ENABLED=ture or BIRTHDAY_ENABLED=maybe, empty PI_MODEL, or inline query containing "<" and ">"
    When Config.Validate or InlineService.Handler runs
    Then Config.Validate rejects malformed env values and InlineService emits plain-text command results without HTML parse errors
    And invariant: --check-config fails closed on invalid inputs and inline menus enforce auth and safe formatting

  @happy @P0
  Scenario: Bot startup, tgclient-wired captcha, localized menus and shutdown work end to end
    Given valid configuration and wired services including tgclient-backed captcha
    When supergroup commands, inline menus, callbacks, and graceful shutdown execute
    Then help text contains no moderation claims, command scopes are localized, and all routes pass race tests
