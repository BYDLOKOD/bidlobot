Feature: TikTok comment shortlink resolution and video download reliability

  @bad @P0
  Scenario: Short comment link redirects to unreachable www.tiktok.com or off-host target
    Given a TikTok short link (vt/vm/tiktok.com/t) redirecting to a comment permalink on an SNI-filtered www.tiktok.com host or to a non-TikTok host
    When resolveTikTokURL inspects the redirect hops
    Then valid TikTok comment targets are extracted from Location without fetching the final www.tiktok.com HTML page, and non-TikTok or private-IP targets are rejected with SSRF error
    And invariant: SNI blocking on www.tiktok.com never degrades a comment share into video-only download, and SSRF allowlist and private-IP blocks stay enforced on every hop

  @bad @P0
  Scenario: Transient tikwm rate limit, 5xx, slow CDN stream, or long comment scan disrupts downloads
    Given tikwm returning code -1 rate limit or HTTP 429/5xx before succeeding, a video stream slower than 30s, or a comment scan taking most of its budget before postTikTokVideo
    When downloadFromMirror, fetchTikTokComment, and processTikTokComment execute
    Then transient tikwm and CDN failures retry with ctx-aware backoff while permanent >50 MiB and 4xx errors fail fast, video streaming is not cut off by a 30s Client.Timeout, and postTikTokVideo runs under its own bounded budget
    And invariant: permanent errors never waste retries, safeDialContext blocks disallowed IPs via net.Dialer.Control while preserving RFC 6555 Happy Eyeballs, and originals are deleted only after confirmed sends

  @happy @P0
  Scenario: Short and canonical TikTok comment links post video first and reply with quoted comment
    Given a supergroup message with a TikTok comment link (vt/vm/t/canonical/m.tiktok.com/v) for a video not yet in chat
    When tiktokReposter processes the message
    Then the video is downloaded and posted first, recorded in tiktok_videos, the comment quote replies to the fresh video post, and the original text message is deleted
