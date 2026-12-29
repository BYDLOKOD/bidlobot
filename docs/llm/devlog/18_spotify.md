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
search result, not a Spotify recording. The original message is never
deleted (live or `/flush` replay): a user can edit it while download/upload
is pending and the Bot API cannot verify its current contents; this also
keeps photos, albums, truncation/defusing and hidden link targets intact.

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
and drain on shutdown before storage closes; `/flush` derives its context
from the same worker context, cancels slot waits/exports on Stop, and
finishes completed-job queue deletes under a short non-canceled bookkeeping
deadline before storage closes; temp dir failures queue or decline. Tests
cover link parsing, sender/media gates, oEmbed/embed errors, artist
validation, yt-dlp arguments and retry/empty-search classification, upload
outcomes, live-edit and replay preservation, flush counts, slot panic
release, shutdown during live/flush/slot/export and bookkeeping drain, slot
overflow, mixed-message claims, owner attribution, audio upload rewind, and
`/flush`.
