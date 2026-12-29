Feature: Media repost pipelines, SSRF defenses, deferred flush and forum topics

  @bad @P0
  Scenario: Media downloader follows redirect to private IP or unvalidated host
    Given a mirror or FixTweet response returning a private/loopback IP URL or 302 redirect off the allowlist
    When TikTok or XPost downloads media or resolves a shortlink
    Then the request is rejected before connecting to private/loopback addresses or non-allowlisted hosts
    And invariant: outbound media HTTP requests never reach loopback, RFC1918, link-local, or non-allowlisted hosts

  @bad @P0
  Scenario: Concurrent /flush duplicates jobs or demoted admin retries summarize
    Given a user invoking /flush twice concurrently, or a demoted admin with a queued summarize job or >50 MiB video
    When handleFlush and flushDeferredJobs execute
    Then concurrent /flush for the same user is rejected, demoted admins cannot trigger summarize, and permanent >50 MiB / ErrNoMessages errors drop the job
    And invariant: /flush never double-executes per user, never bypasses admin/global/slot limits, and never loops on permanent errors

  @bad @P0
  Scenario: Oversized caption, missing thread ID, leaked FD, or hung ffprobe breaks reposts
    Given a forum topic message with a >1024 caption, a TikTok flood, a fallback XPost photo download, or a hanging ffprobe
    When the content middlewares process the message
    Then captions are truncated within Telegram UTF-16 limits, MessageThreadID is preserved, fallback files are closed, ffprobe times out, and TikTok uses a bounded concurrency slot
    And invariant: repost failures leave the original intact and never leak file descriptors, goroutines, or third-party mentions

  @happy @P0
  Scenario: YouTube, TikTok, Instagram, XPost, Summarize and /flush preserve attribution and topics
    Given valid supergroup messages in general and forum topics across all content handlers
    When processed by the media pipelines
    Then originals are deleted only after confirmed reposts, mentions are defused, and tests pass under -race
