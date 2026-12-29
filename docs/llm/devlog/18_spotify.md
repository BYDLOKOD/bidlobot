---
id: devlog-18
kind: log
written: 2026-12-29
---

# Spotify track links

The [Telegram handler](../50_telegram.md#spotify-track-links) uses the
existing content claim and sender checks. The group library maps track
IDs to admin-provided audio messages. Telegram copies the source into
the requesting topic. No media bytes or Spotify credentials enter the bot.

Tests cover sender permissions, malformed links, mixed messages, chat
isolation, deleted sources, replacement, restart and migration.
