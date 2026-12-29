package bot

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/shared"
	"github.com/veschin/bidlobot/internal/storage"
	"github.com/veschin/bidlobot/internal/testutil"
)

const (
	testTrackID  = "0123456789AbCdEfGhIjKl"
	testTrackURL = "https://open.spotify.com/track/" + testTrackID
)

func TestSpotifyLinks(t *testing.T) {
	for _, s := range []string{
		"https://evil.example/?next=" + testTrackURL,
		"https://evil.example/open.spotify.com/track/" + testTrackID,
		"https://user@open.spotify.com/track/" + testTrackID,
		"open.spotify.com.evil/track/" + testTrackID,
		"open.spotify.com/playlist/" + testTrackID,
		"open.spotify.com/album/" + testTrackID,
		testTrackURL + "/more", testTrackURL + "x", testTrackURL[:len(testTrackURL)-1],
	} {
		if got := spotifyTrack(ytTestMessage(s)); got != "" {
			t.Errorf("unexpected track %q for %q", got, s)
		}
	}
	for _, s := range []string{
		"слушай (" + testTrackURL + "?si=abc).",
		"OPEN.SPOTIFY.COM/intl-de/track/" + testTrackID + "/#test",
		testTrackURL + ",",
	} {
		if got := spotifyTrack(ytTestMessage(s)); got != testTrackID {
			t.Errorf("track = %q for %q", got, s)
		}
	}
	msg := ytTestMessage("")
	msg.Caption = "🎶"
	msg.CaptionEntities = []telego.MessageEntity{{Type: "text_link", Length: 2, URL: testTrackURL}}
	if got := spotifyTrack(msg); got != testTrackID {
		t.Fatalf("caption link = %q", got)
	}
}

type spotifyFailingCopy struct {
	multiClaimAPI
	err error
}

func (s *spotifyFailingCopy) CopyMessage(context.Context, *telego.CopyMessageParams) (*telego.MessageID, error) {
	return nil, s.err
}

func TestSpotifyDeletedAudio(t *testing.T) {
	store, err := storage.NewBoltStore(filepath.Join(t.TempDir(), "music.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	lib := storage.NewSpotifyRepo(store.DB())
	request := ytTestMessage(testTrackURL)
	if err := lib.SaveTrack(request.Chat.ID, testTrackID, 10); err != nil {
		t.Fatal(err)
	}
	rec := &recYTSender{}
	sender := &spotifyFailingCopy{multiClaimAPI: multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec}}
	a := &App{sender: sender, log: testLogger(), cooldown: newCooldown(), spotify: lib}
	sender.err = context.DeadlineExceeded
	a.handleSpotify(context.Background(), request, testTrackID)
	if got, err := lib.FindTrack(request.Chat.ID, testTrackID); got != 10 || err != nil || len(rec.Messages) != 0 {
		t.Fatalf("timeout invalidated source: %d, %v", got, err)
	}
	sender.err = &telegoapi.Error{ErrorCode: 400, Description: "Bad Request: message to copy not found"}
	a.handleSpotify(context.Background(), request, testTrackID)
	if got, err := lib.FindTrack(request.Chat.ID, testTrackID); got != 0 || err != nil || len(rec.Messages) != 1 {
		t.Fatalf("stale source: %d, %v, hints %d", got, err, len(rec.Messages))
	}
}

func TestSpotifyGroupLibrary(t *testing.T) {
	store, err := storage.NewBoltStore(filepath.Join(t.TempDir(), "music.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rec := &recYTSender{}
	api := multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec}
	a := &App{sender: api, log: testLogger(), cooldown: newCooldown(), adminCache: shared.NewAdminCache(api, 999, testLogger())}
	a.AttachSpotifyLibrary(storage.NewSpotifyRepo(store.DB()))
	group := &th.HandlerGroup{}
	group.Use(contentClaimMiddleware())
	group.Use(youtubeSanitizer(a))
	group.Use(spotifyReposter(a))
	send := func(msg *telego.Message) {
		t.Helper()
		if err := group.HandleUpdate(context.Background(), nil, telego.Update{Message: msg}); err != nil {
			t.Fatal(err)
		}
	}
	upload := ytTestMessage("")
	upload.Caption = testTrackURL + "?si=private"
	upload.Audio = &telego.Audio{FileID: "audio"}
	api.AdminIDs[-upload.Chat.ID] = []int64{123}
	send(upload) // regular member
	upload.From.ID = 123
	upload.HasProtectedContent = true
	send(upload)
	upload.HasProtectedContent = false
	upload.Caption = "unrelated " + testTrackURL
	send(upload)
	request := ytTestMessage(testTrackURL)
	request.MessageID = 55
	request.MessageThreadID = 7
	send(request)
	send(request)
	if len(rec.Copies) != 0 || len(rec.Messages) != 1 {
		t.Fatal("invalid binding or repeated missing-track hint")
	}
	upload.Caption = testTrackURL
	send(upload)
	other := *request
	other.Chat.ID--
	send(&other)
	bot := *request
	bot.From = &telego.User{ID: 1, IsBot: true}
	send(&bot)
	if len(rec.Copies) != 0 {
		t.Fatal("echoed upload, copied across chats or answered a bot")
	}
	send(request)
	send(ytTestMessage("https://youtu.be/abc?si=123 " + testTrackURL))
	if len(rec.Copies) != 1 {
		t.Fatalf("got %d copies, want one", len(rec.Copies))
	}
	p := rec.Copies[0]
	if p.FromChatID.ID != request.Chat.ID || p.ChatID.ID != request.Chat.ID ||
		p.MessageID != upload.MessageID || p.Caption != testTrackURL || p.MessageThreadID != 7 ||
		p.ReplyParameters == nil || p.ReplyParameters.MessageID != request.MessageID {
		t.Fatalf("unexpected audio reply: %+v", p)
	}
}
