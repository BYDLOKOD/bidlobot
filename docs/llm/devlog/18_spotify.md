---
id: devlog-18
kind: log
written: 2026-12-29
---

# Spotify track links

The [Telegram handler](../50_telegram.md#spotify-track-links) now uses the
same repost pipeline as TikTok and Instagram. The validated track ID is
turned into a canonical `open.spotify.com/oembed` request over the
SSRF-safe client to read title and artist. The audio is downloaded as mp3
through the shared `yt-dlp` retry ladder (`ytsearch1:<artist> - <title>`,
`-x --audio-format mp3`) and uploaded with `sendAudio` plus sender
attribution. The original link is deleted only after a confirmed send.

The temporary group audio library (`spotify_tracks` bucket,
`SpotifyRepo`, admin audio uploads) was removed: there is no library
lookup or `copyMessage` path anymore. Spotify streams are DRM-protected,
so no Spotify credentials or raw Spotify audio are used.

A single `spSlot` bounds downloads; overflow and transient failures go to
the per-user deferred queue (`DeferredSpotify`) and `/flush`; permanent
failures (missing track, no search result, over 50 MiB, 4xx upload
refusal) get one decline note and are dropped from the queue. Tests cover
link parsing, sender/media gates, oEmbed errors, yt-dlp arguments and
retry classification, upload outcomes, slot overflow, mixed-message
claims, owner attribution, audio upload rewind, and `/flush`.
