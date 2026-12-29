---
id: devlog-18
kind: log
written: 2026-12-29
---

# Spotify track links

The [Telegram handler](../50_telegram.md#spotify-track-links) now uses the
same repost pipeline as TikTok and Instagram. The validated track ID is
turned into canonical `open.spotify.com/oembed` and, when oEmbed omits the
artist, `open.spotify.com/embed/track/<id>` requests over the SSRF-safe
client; the embed page's `__NEXT_DATA__` entity supplies the artist list so
the search query is not just the title. A missing artist is rejected
rather than running a title-only search. The audio is downloaded as mp3
through the shared `yt-dlp` retry ladder (`ytsearch1:<artist> - <title>`,
`-x --audio-format mp3`) and uploaded with `sendAudio` plus sender
attribution and an explicit caption note that it is an unverified YouTube
search result, not a Spotify recording. The original link is deleted only
after a confirmed send and only when the bot copied the whole original
(no photo/album, no caption truncation/defusing, only lossless plain-url
entities); deferred `/flush` replays never delete the original because its
current contents cannot be verified.

The temporary group audio library (`spotify_tracks` bucket,
`SpotifyRepo`, admin audio uploads) was removed: there is no library
lookup or `copyMessage` path anymore. Spotify streams are DRM-protected,
so no Spotify credentials or raw Spotify audio are used.

A single `spSlot` bounds downloads (released via `defer`, so panics do not
leak it); overflow and transient failures go to the per-user deferred queue
(`DeferredSpotify`) and `/flush`; permanent failures (missing track/artist,
empty search including exit 0 with no file, over 50 MiB, 4xx upload
refusal) get one decline note, return `errDeferredPermanent` so the summary
counts them as dropped, and leave the queue. Spotify live and overflow
workers are tracked in `App.inFlight`, use the cancellable worker context,
and drain on shutdown before storage closes; temp dir failures queue or
decline. Tests cover link parsing, sender/media gates, oEmbed/embed errors,
artist validation, yt-dlp arguments and retry/empty-search classification,
upload outcomes, original-preservation rules, deferred replay, flush counts,
slot panic release, shutdown drain, slot overflow, mixed-message claims,
owner attribution, audio upload rewind, and `/flush`.
