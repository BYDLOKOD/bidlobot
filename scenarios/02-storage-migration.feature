Feature: Storage bbolt chat migration and repository atomicity

  @bad @P0
  Scenario: Multi-month and multi-bucket chat migration skips or overwrites rows
    Given a basic group with multi-month stats, daily stats, reputation, games, professions, and pre-existing destination records at newAbs
    When MigrateChatID rekeys oldAbs to newAbs inside bbolt
    Then zero rows are skipped by cursor mutation and destination counters are merged additively without loss
    And invariant: every chat-scoped bucket migrates atomically with zero orphaned oldAbs keys and zero lost newAbs data

  @bad @P0
  Scenario: Concurrent captcha delete or corrupt deferred job corrupts unrelated records
    Given a newer captcha challenge for the same user or a single malformed JSON row in deferred_jobs
    When CaptchaRepo.Delete runs for the old challenge ID or DeferredRepo.ListByUser and GarbageCollect run
    Then the newer user index is untouched and other users can still flush while GC removes the corrupt entry
    And invariant: one stale ID or corrupt row never corrupts active state or bricks unrelated users

  @happy @P0
  Scenario: Full chat migration rekeys all active chat-scoped buckets cleanly
    Given populated records across all active bbolt buckets for oldAbs
    When MigrateChatID runs from oldAbs to newAbs
    Then all records are readable under newAbs, MigrationReport counters match moved rows, and oldAbs keys are cleaned up
