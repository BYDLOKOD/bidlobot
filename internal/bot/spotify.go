package bot

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/storage"
)

type spotifyLibrary interface {
	SaveTrack(chatID int64, trackID string, messageID int) error
	FindTrack(chatID int64, trackID string) (int, error)
	ForgetTrack(chatID int64, trackID string, messageID int) error
}

// Only the ID is used. Never follow a URL supplied by a chat member.
var spotifyURL = regexp.MustCompile(`^(?i:(?:https?://)?open\.spotify\.com)/(?:intl-[a-zA-Z]{2}/)?track/([A-Za-z0-9]{22})/?(?:[?#][^\s]*)?$`)

func spotifyTrackID(raw string) string {
	if m := spotifyURL.FindStringSubmatch(raw); m != nil {
		return m[1]
	}
	return ""
}

func spotifyTrack(msg *telego.Message) string {
	if msg.Audio != nil {
		// Adding a track requires a single visible URL as the entire caption.
		return spotifyTrackID(strings.TrimSpace(msg.Caption))
	}
	for _, entities := range [][]telego.MessageEntity{msg.Entities, msg.CaptionEntities} {
		for _, e := range entities {
			if e.Type == "url" || e.Type == "text_link" {
				if id := spotifyTrackID(e.URL); id != "" {
					return id
				}
			}
		}
	}
	for _, s := range []string{msg.Text, msg.Caption} {
		if !strings.Contains(strings.ToLower(s), "open.spotify.com/") {
			continue
		}
		for _, word := range strings.Fields(s) {
			word = strings.TrimLeft(word, "([{<«\"'")
			if id := spotifyTrackID(strings.TrimRight(word, ")]}>»\"'"+trailingPunct)); id != "" {
				return id
			}
		}
	}
	return ""
}

func spotifyReposter(a *App) th.Handler {
	return func(ctx *th.Context, update telego.Update) error {
		msg := update.Message
		if a.spotify != nil && repostableSender(msg) && !hasAttachedMedia(msg) &&
			msg.GetMessageID() > 0 && msg.PaidMedia == nil && !msg.IsPaidPost {
			if id := spotifyTrack(msg); id != "" && claimContent(ctx) {
				a.handleSpotify(ctx.Context(), msg, id)
			}
		}
		return ctx.Next(update)
	}
}

func (a *App) handleSpotify(ctx context.Context, msg *telego.Message, id string) {
	chat := msg.Chat.ID
	if msg.Audio != nil {
		if msg.HasProtectedContent || msg.ForwardOrigin != nil || msg.MediaGroupID != "" || a.adminCache == nil {
			return
		}
		admin, err := a.adminCache.IsAdmin(storage.AbsChatID(chat), msg.From.ID)
		if err != nil || !admin {
			return
		}
		if err := a.spotify.SaveTrack(chat, id, msg.GetMessageID()); err != nil {
			a.log.Warn("spotify: cannot index audio", "chat", chat, "error", err)
		}
		return
	}

	source, err := a.spotify.FindTrack(chat, id)
	if err != nil {
		a.log.Warn("spotify: lookup failed", "chat", chat, "error", err)
		return
	}
	reply := &telego.ReplyParameters{MessageID: msg.GetMessageID()}
	if source != 0 {
		snd := a.youtubeCopySender()
		if snd == nil {
			return
		}
		_, err = snd.CopyMessage(ctx, &telego.CopyMessageParams{
			ChatID: telego.ChatID{ID: chat}, FromChatID: telego.ChatID{ID: chat},
			MessageID: source, MessageThreadID: msg.MessageThreadID,
			ReplyParameters: reply, ProtectContent: msg.HasProtectedContent,
			Caption: "https://open.spotify.com/track/" + id,
		})
		if err == nil {
			return
		}
		var apiErr *telegoapi.Error
		if !errors.As(err, &apiErr) || apiErr.ErrorCode != 400 ||
			(apiErr.Description != "Bad Request: message to copy not found" &&
				apiErr.Description != "Bad Request: message to forward not found") {
			a.log.Warn("spotify: copy failed", "chat", chat, "error", err)
			return
		}
		if err := a.spotify.ForgetTrack(chat, id, source); err != nil {
			a.log.Warn("spotify: cannot remove deleted audio", "chat", chat, "error", err)
		}
	}
	// Keep an empty library from answering every link in a busy group.
	if ok, _ := a.cooldown.gate(chat, "spotify-missing", 5*time.Minute); ok {
		_, err = a.sender.SendMessage(ctx, &telego.SendMessageParams{
			ChatID: telego.ChatID{ID: chat}, MessageThreadID: msg.MessageThreadID,
			ReplyParameters: reply,
			Text:            "В библиотеке чата нет этого трека. Админ может добавить его, отправив аудио со ссылкой Spotify в подписи.",
		})
		if err != nil {
			a.log.Warn("spotify: hint failed", "chat", chat, "error", err)
		}
	}
}
