package bot

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
	th "github.com/mymmrac/telego/telegohandler"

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
	if got := spotifyTrack(nil); got != "" {
		t.Fatalf("nil message track = %q, want empty", got)
	}
	audio := ytTestMessage("")
	audio.Audio = &telego.Audio{FileID: "audio"}
	audio.Caption = testTrackURL
	if got := spotifyTrack(audio); got != "" {
		t.Fatalf("audio upload must not be treated as a request, got %q", got)
	}
}

func TestSpotifyEntityLinks(t *testing.T) {
	const (
		note   = "\U0001F3B6"
		nested = "https://example.org/?next=" + testTrackURL
	)
	for _, tc := range []struct {
		name    string
		text    string
		caption bool
		entity  telego.MessageEntity
		want    string
	}{
		{
			name:   "URL immediately after a surrogate pair",
			text:   note + testTrackURL,
			entity: telego.MessageEntity{Type: "url", Offset: 2, Length: len(testTrackURL)},
			want:   testTrackID,
		},
		{
			name:    "caption URL between punctuation and prose",
			text:    "Play:" + testTrackURL + ",please",
			caption: true,
			entity:  telego.MessageEntity{Type: "url", Offset: len("Play:"), Length: len(testTrackURL)},
			want:    testTrackID,
		},
		{
			name:   "hidden track target",
			text:   "Try this song",
			entity: telego.MessageEntity{Type: "text_link", Offset: 4, Length: len("this song"), URL: testTrackURL},
			want:   testTrackID,
		},
		{
			name:   "track label points elsewhere",
			text:   testTrackURL,
			entity: telego.MessageEntity{Type: "text_link", Length: len(testTrackURL), URL: "https://example.org"},
		},
		{
			name:   "scheme-less track outside unrelated link",
			text:   "More at open.spotify.com/track/" + testTrackID,
			entity: telego.MessageEntity{Type: "text_link", Length: len("More"), URL: "https://example.org"},
			want:   testTrackID,
		},
		{
			name:   "URL starts inside surrogate pair",
			text:   note + testTrackURL,
			entity: telego.MessageEntity{Type: "url", Offset: 1, Length: 1 + len(testTrackURL)},
		},
		{
			name:   "hidden link starts inside surrogate pair",
			text:   note,
			entity: telego.MessageEntity{Type: "text_link", Offset: 1, Length: 1, URL: testTrackURL},
		},
		{
			name:   "track nested in another URL",
			text:   nested,
			entity: telego.MessageEntity{Type: "url", Length: len(nested)},
		},
		{
			name:   "inline code",
			text:   testTrackURL,
			entity: telego.MessageEntity{Type: "code", Length: len(testTrackURL)},
		},
		{
			name:   "preformatted block",
			text:   testTrackURL,
			entity: telego.MessageEntity{Type: "pre", Length: len(testTrackURL)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := ytTestMessage("")
			if tc.caption {
				msg.Caption = tc.text
				msg.CaptionEntities = []telego.MessageEntity{tc.entity}
			} else {
				msg.Text = tc.text
				msg.Entities = []telego.MessageEntity{tc.entity}
			}
			if got := spotifyTrack(msg); got != tc.want {
				t.Errorf("track = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSpotifyDecision(t *testing.T) {
	tests := []struct {
		name string
		msg  *telego.Message
		want bool
	}{
		{name: "valid link", msg: ytTestMessage(testTrackURL), want: true},
		{name: "link in photo caption", msg: func() *telego.Message {
			m := ytTestMessage("")
			m.Photo = []telego.PhotoSize{{Width: 1, Height: 1}}
			m.Caption = testTrackURL
			return m
		}(), want: true},
		{name: "caption link", msg: func() *telego.Message {
			m := ytTestMessage("")
			m.Caption = "🎶"
			m.CaptionEntities = []telego.MessageEntity{{Type: "text_link", Offset: 0, Length: 2, URL: testTrackURL}}
			return m
		}(), want: true},
		{name: "video attachment", msg: func() *telego.Message {
			m := ytTestMessage(testTrackURL)
			m.Video = &telego.Video{}
			return m
		}(), want: false},
		{name: "document attachment", msg: func() *telego.Message {
			m := ytTestMessage(testTrackURL)
			m.Document = &telego.Document{}
			return m
		}(), want: false},
		{name: "audio message", msg: func() *telego.Message {
			m := ytTestMessage("")
			m.Audio = &telego.Audio{FileID: "audio"}
			m.Caption = testTrackURL
			return m
		}(), want: false},
		{name: "voice message", msg: func() *telego.Message {
			m := ytTestMessage("")
			m.Voice = &telego.Voice{FileID: "voice"}
			m.Caption = testTrackURL
			return m
		}(), want: false},
		{name: "bot sender", msg: func() *telego.Message {
			m := ytTestMessage(testTrackURL)
			m.From = &telego.User{ID: 100, IsBot: true}
			return m
		}(), want: false},
		{name: "anonymous admin", msg: func() *telego.Message {
			m := ytTestMessage(testTrackURL)
			m.From = &telego.User{ID: 1087968824}
			return m
		}(), want: false},
		{name: "channel sender", msg: func() *telego.Message {
			m := ytTestMessage(testTrackURL)
			m.SenderChat = &telego.Chat{ID: -100456}
			return m
		}(), want: false},
		{name: "paid media", msg: func() *telego.Message {
			m := ytTestMessage(testTrackURL)
			m.PaidMedia = &telego.PaidMediaInfo{}
			return m
		}(), want: false},
		{name: "paid post", msg: func() *telego.Message {
			m := ytTestMessage(testTrackURL)
			m.IsPaidPost = true
			return m
		}(), want: false},
		{name: "zero message id", msg: func() *telego.Message {
			m := ytTestMessage(testTrackURL)
			m.MessageID = 0
			return m
		}(), want: false},
		{name: "nil message", msg: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			act, id := spotifyDecision(tt.msg)
			if act != tt.want {
				t.Fatalf("act = %v, want %v", act, tt.want)
			}
			if tt.want && id != testTrackID {
				t.Errorf("id = %q, want %q", id, testTrackID)
			}
			if !tt.want && id != "" {
				t.Errorf("unexpected id %q", id)
			}
		})
	}
}

func spotifyTestHTTPClient(t *testing.T, handler http.Handler) *http.Client {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	transport := srv.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	return &http.Client{Transport: transport}
}

func TestFetchSpotifyMetaParsesOEmbed(t *testing.T) {
	client := spotifyTestHTTPClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oembed" {
			t.Errorf("path = %q, want /oembed", r.URL.Path)
		}
		if got := r.URL.Query().Get("url"); got != testTrackURL {
			t.Errorf("oembed url = %q, want %q", got, testTrackURL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"  Never\n Gonna & Give\tYou Up  ","author_name":"Rick Astley"}`))
	}))
	meta, err := fetchSpotifyMeta(context.Background(), client, testTrackID)
	if err != nil {
		t.Fatalf("fetchSpotifyMeta: %v", err)
	}
	if meta.Title != "Never Gonna & Give You Up" || meta.Artist != "Rick Astley" {
		t.Fatalf("meta = %+v", meta)
	}
	if got := meta.query(); got != "Rick Astley - Never Gonna & Give You Up" {
		t.Errorf("query = %q", got)
	}
	if got := spotifyCleanText(strings.Repeat("a", 300), 120); len([]rune(got)) != 120 {
		t.Errorf("long metadata cleaned to %d runes, want 120", len([]rune(got)))
	}
}

func TestFetchSpotifyMetaFallsBackToEmbedArtist(t *testing.T) {
	const title = `Операция "Преемник"`
	const artist = "Валентин Дядька"
	client := spotifyTestHTTPClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oembed":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"title":"Операция \"Преемник\""}`))
		case "/embed/track/" + testTrackID:
			_, _ = w.Write([]byte(`<html><script id="__NEXT_DATA__" type="application/json">` +
				`{"props":{"pageProps":{"state":{"data":{"entity":{"name":"Операция \"Преемник\"","title":"Операция \"Преемник\"",` +
				`"artists":[{"name":"Валентин Дядька"}]}}}}}}</script></html>`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	meta, err := fetchSpotifyMeta(context.Background(), client, testTrackID)
	if err != nil {
		t.Fatalf("fetchSpotifyMeta: %v", err)
	}
	if meta.Title != title || meta.Artist != artist {
		t.Fatalf("meta = %+v, want title %q artist %q", meta, title, artist)
	}
	if got := meta.query(); got != artist+" - "+title {
		t.Errorf("query = %q", got)
	}
}

func TestFetchSpotifyMetaEmbedErrors(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantNoTrack bool
	}{
		{name: "embed not found is permanent", status: http.StatusNotFound, body: `{}`, wantNoTrack: true},
		{name: "embed server error is transient", status: http.StatusInternalServerError, body: `{}`, wantNoTrack: false},
		{name: "embed missing next data is transient", status: http.StatusOK, body: `<html></html>`, wantNoTrack: false},
		{name: "embed malformed json is transient", status: http.StatusOK, body: `<script id="__NEXT_DATA__">{bad</script>`, wantNoTrack: false},
		{name: "embed title without artists is permanent", status: http.StatusOK, wantNoTrack: true,
			body: `<script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"state":{"data":{"entity":{"name":"Song","title":"Song","artists":[]}}}}}}</script>`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := spotifyTestHTTPClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oembed" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"title":"Song"}`))
					return
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			_, err := fetchSpotifyMeta(context.Background(), client, testTrackID)
			if err == nil {
				t.Fatal("expected error")
			}
			if got := errors.Is(err, errNoTrack); got != tt.wantNoTrack {
				t.Fatalf("errors.Is(errNoTrack) = %v, want %v (err=%v)", got, tt.wantNoTrack, err)
			}
		})
	}
}

func TestFetchSpotifyMetaErrors(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantNoTrack bool
	}{
		{name: "not found is permanent", status: http.StatusNotFound, body: `{"error":"not found"}`, wantNoTrack: true},
		{name: "bad request is permanent", status: http.StatusBadRequest, body: `{}`, wantNoTrack: true},
		{name: "server error is transient", status: http.StatusInternalServerError, body: `{}`, wantNoTrack: false},
		{name: "rate limit is transient", status: http.StatusTooManyRequests, body: `{}`, wantNoTrack: false},
		{name: "malformed json is transient", status: http.StatusOK, body: `not-json`, wantNoTrack: false},
		{name: "empty title is permanent", status: http.StatusOK, body: `{"title":"  ","author_name":"X"}`, wantNoTrack: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := spotifyTestHTTPClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			_, err := fetchSpotifyMeta(context.Background(), client, testTrackID)
			if err == nil {
				t.Fatal("expected error")
			}
			if got := errors.Is(err, errNoTrack); got != tt.wantNoTrack {
				t.Fatalf("errors.Is(errNoTrack) = %v, want %v (err=%v)", got, tt.wantNoTrack, err)
			}
		})
	}
}

func TestSpotifyMetadataRejectsInvalidTrackID(t *testing.T) {
	if _, err := fetchSpotifyMeta(context.Background(), spotifyHTTPClient, "short"); !errors.Is(err, errNoTrack) {
		t.Fatalf("invalid id error = %v, want errNoTrack", err)
	}
}

func TestDownloadSpotifyAudioSuccess(t *testing.T) {
	workDir := t.TempDir()
	argsFile := filepath.Join(workDir, "args")
	bin, counter := writeStubYtDlp(t, 0,
		`printf '%s\n' "$@" > "`+argsFile+`"`,
		`printf 'audio' > "`+workDir+`/video.mp3"`,
	)
	useStubYtDlp(t, bin)

	path, err := downloadSpotifyAudio(context.Background(), spotifyMeta{
		Title: "Never Gonna Give You Up", Artist: "Rick Astley",
	}, workDir)
	if err != nil {
		t.Fatalf("downloadSpotifyAudio: %v", err)
	}
	if path != filepath.Join(workDir, "video.mp3") {
		t.Errorf("path = %q", path)
	}
	if n := countCalls(t, counter); n != 1 {
		t.Errorf("attempts = %d, want 1", n)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	got := string(args)
	for _, want := range []string{
		"-f\nba/b\n",
		"-x\n",
		"--audio-format\nmp3\n",
		"--audio-quality\n0\n",
		"--no-playlist\n",
		"--\nytsearch1:Rick Astley - Never Gonna Give You Up\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("argv missing %q; got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "https://ytsearch1") {
		t.Errorf("ytsearch target must not be scheme-prefixed; got:\n%s", got)
	}
}

func TestDownloadSpotifyAudioPermanentStopsAfterFirstAttempt(t *testing.T) {
	workDir := t.TempDir()
	bin, counter := writeStubYtDlp(t, 1, `echo "ERROR: [youtube:search] No results" >&2`)
	useStubYtDlp(t, bin)

	_, err := downloadSpotifyAudio(context.Background(), spotifyMeta{Title: "Nope", Artist: "Nobody"}, workDir)
	if !errors.Is(err, errNoTrack) {
		t.Fatalf("err = %v, want errNoTrack", err)
	}
	if n := countCalls(t, counter); n != 1 {
		t.Errorf("attempts = %d, want 1", n)
	}
}

func TestDownloadSpotifyAudioRetriesTransient(t *testing.T) {
	workDir := t.TempDir()
	bin, counter := writeStubYtDlp(t, 1, `echo "ERROR: Unable to download webpage: Could not resolve host" >&2`)
	useStubYtDlp(t, bin)

	_, err := downloadSpotifyAudio(context.Background(), spotifyMeta{Title: "Song", Artist: "Artist"}, workDir)
	if err == nil {
		t.Fatal("expected error")
	}
	if errors.Is(err, errNoTrack) {
		t.Fatalf("network failure classified permanent: %v", err)
	}
	if n := countCalls(t, counter); n != downloadAttempts {
		t.Errorf("attempts = %d, want %d", n, downloadAttempts)
	}
}

func TestDownloadSpotifyAudioEmptySearchExitZeroIsPermanent(t *testing.T) {
	workDir := t.TempDir()
	bin, counter := writeStubYtDlp(t, 0) // exits 0 without writing any file
	useStubYtDlp(t, bin)

	_, err := downloadSpotifyAudio(context.Background(), spotifyMeta{Title: "Song", Artist: "Artist"}, workDir)
	if !errors.Is(err, errNoTrack) {
		t.Fatalf("err = %v, want errNoTrack", err)
	}
	if n := countCalls(t, counter); n != 1 {
		t.Errorf("attempts = %d, want 1", n)
	}
}

func TestDownloadSpotifyAudioRejectsIncompleteMeta(t *testing.T) {
	workDir := t.TempDir()
	bin, counter := writeStubYtDlp(t, 0)
	useStubYtDlp(t, bin)

	_, err := downloadSpotifyAudio(context.Background(), spotifyMeta{Title: "Song"}, workDir)
	if !errors.Is(err, errNoTrack) {
		t.Fatalf("err = %v, want errNoTrack", err)
	}
	if n := countCalls(t, counter); n != 0 {
		t.Errorf("attempts = %d, want 0 (no title-only search)", n)
	}
}

func stubSpotifySeams(t *testing.T, meta spotifyMeta, lookupErr, downloadErr error, audio []byte) {
	t.Helper()
	origLookup, origDownload := spotifyLookup, spotifyDownload
	t.Cleanup(func() { spotifyLookup, spotifyDownload = origLookup, origDownload })
	spotifyLookup = func(context.Context, string) (spotifyMeta, error) {
		return meta, lookupErr
	}
	spotifyDownload = func(_ context.Context, _ spotifyMeta, workDir string) (string, error) {
		if downloadErr != nil {
			return "", downloadErr
		}
		p := filepath.Join(workDir, "audio.mp3")
		if err := os.WriteFile(p, audio, 0o600); err != nil {
			return "", err
		}
		return p, nil
	}
}

func TestProcessSpotifyDownloadsAndRepostsAudio(t *testing.T) {
	stubSpotifySeams(t, spotifyMeta{Title: "Never Gonna Give You Up", Artist: "Rick Astley"}, nil, nil, []byte("fake mp3"))
	snd := &recYTSender{}
	owners := &recOwners{}
	q := &fakeDeferredQueue{}
	msg := ytTestMessage(testTrackURL)
	msg.MessageID = 55
	msg.MessageThreadID = 7
	msg.Text = "слушай " + testTrackURL

	processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), q, owners, msg, testTrackURL, "")

	if len(snd.Audios) != 1 {
		t.Fatalf("expected 1 SendAudio, got %d", len(snd.Audios))
	}
	a := snd.Audios[0]
	if a.ChatID.ID != msg.Chat.ID || a.MessageThreadID != 7 {
		t.Errorf("chat/thread = %d/%d, want %d/7", a.ChatID.ID, a.MessageThreadID, msg.Chat.ID)
	}
	if a.ParseMode != telego.ModeHTML {
		t.Errorf("ParseMode = %s, want %s", a.ParseMode, telego.ModeHTML)
	}
	if !strings.Contains(a.Caption, "alice") || !strings.Contains(a.Caption, testTrackURL) ||
		!strings.Contains(a.Caption, spotifyAudioNote) {
		t.Errorf("caption = %q, want attribution, original text and source note", a.Caption)
	}
	if utf16Len(a.Caption) > telegoCaptionLimit {
		t.Errorf("caption length = %d, exceeds %d", utf16Len(a.Caption), telegoCaptionLimit)
	}
	if a.Title != "Never Gonna Give You Up" || a.Performer != "Rick Astley" {
		t.Errorf("title/performer = %q/%q", a.Title, a.Performer)
	}
	if a.Audio.File == nil {
		t.Error("audio upload missing file body")
	}
	if len(snd.Deletes) != 0 {
		t.Fatalf("Spotify must never delete the original (edit-unsafe), got deletes %+v", snd.Deletes)
	}
	if calls := owners.recorded(); len(calls) != 1 || calls[0] != "-1001234567890:1008:200" {
		t.Fatalf("owner calls = %v", calls)
	}
	if len(q.jobs) != 0 || len(snd.Messages) != 0 {
		t.Fatalf("unexpected queue/decline: jobs=%d messages=%d", len(q.jobs), len(snd.Messages))
	}
}

func TestProcessSpotifyNeverDeletesOriginal(t *testing.T) {
	tests := []struct {
		name string
		msg  func() *telego.Message
	}{
		{
			name: "plain link",
			msg:  func() *telego.Message { return ytTestMessage(testTrackURL) },
		},
		{
			name: "ordinary url entity with empty URL field (real Telegram shape)",
			msg: func() *telego.Message {
				text := "listen " + testTrackURL
				m := ytTestMessage(text)
				// Telegram supplies MessageEntity.URL only for text_link; for
				// url the target is the visible span itself.
				m.Entities = []telego.MessageEntity{{
					Type: "url", Offset: utf16Len("listen "), Length: utf16Len(testTrackURL),
				}}
				return m
			},
		},
		{
			name: "photo caption keeps photo",
			msg: func() *telego.Message {
				m := ytTestMessage("")
				m.Photo = []telego.PhotoSize{{Width: 1, Height: 1}}
				m.Caption = testTrackURL
				return m
			},
		},
		{
			name: "album item keeps original",
			msg: func() *telego.Message {
				m := ytTestMessage(testTrackURL)
				m.MediaGroupID = "album-1"
				return m
			},
		},
		{
			name: "truncated long caption keeps original",
			msg: func() *telego.Message {
				return ytTestMessage("listen " + testTrackURL + " " + strings.Repeat("я", 2000))
			},
		},
		{
			name: "hidden text_link target keeps original",
			msg: func() *telego.Message {
				m := ytTestMessage("слушай")
				m.Entities = []telego.MessageEntity{{Type: "text_link", Offset: 0, Length: utf16Len("слушай"), URL: testTrackURL}}
				return m
			},
		},
		{
			name: "formatting entity keeps original",
			msg: func() *telego.Message {
				m := ytTestMessage(testTrackURL)
				m.Entities = []telego.MessageEntity{{Type: "bold", Offset: 0, Length: utf16Len(testTrackURL)}}
				return m
			},
		},
		{
			name: "defused mention keeps original",
			msg: func() *telego.Message {
				return ytTestMessage("@alice " + testTrackURL)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			audioPath := filepath.Join(t.TempDir(), "track.mp3")
			if err := os.WriteFile(audioPath, []byte("fake mp3"), 0o600); err != nil {
				t.Fatal(err)
			}
			snd := &recYTSender{}
			processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), nil, nil, tt.msg(), testTrackURL, audioPath)
			if len(snd.Audios) != 1 {
				t.Fatalf("expected 1 SendAudio, got %d", len(snd.Audios))
			}
			if !strings.Contains(snd.Audios[0].Caption, spotifyAudioNote) {
				t.Errorf("caption missing source note: %q", snd.Audios[0].Caption)
			}
			if utf16Len(snd.Audios[0].Caption) > telegoCaptionLimit {
				t.Errorf("caption length = %d, exceeds %d", utf16Len(snd.Audios[0].Caption), telegoCaptionLimit)
			}
			if len(snd.Deletes) != 0 {
				t.Fatalf("Spotify must never delete the original, got deletes %+v", snd.Deletes)
			}
		})
	}
}

type blockingAudioSender struct {
	recYTSender
	entered chan struct{}
	release chan struct{}
}

func (b *blockingAudioSender) SendAudio(ctx context.Context, p *telego.SendAudioParams) (*telego.Message, error) {
	b.mu.Lock()
	b.Audios = append(b.Audios, p)
	b.mu.Unlock()
	close(b.entered)
	<-b.release
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &telego.Message{MessageID: 1008, MessageThreadID: p.MessageThreadID}, nil
}

func TestProcessSpotifyLiveEditDuringUploadKeepsOriginal(t *testing.T) {
	audioPath := filepath.Join(t.TempDir(), "track.mp3")
	if err := os.WriteFile(audioPath, []byte("fake mp3"), 0o600); err != nil {
		t.Fatal(err)
	}
	msg := ytTestMessage("old text " + testTrackURL)
	snd := &blockingAudioSender{entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), nil, nil, msg, testTrackURL, audioPath)
	}()
	select {
	case <-snd.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("upload did not start")
	}
	// The user edits the message while the audio upload is still pending.
	msg.Text = "completely new unrelated text"
	close(snd.release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("processSpotify did not finish")
	}
	if len(snd.Audios) != 1 {
		t.Fatalf("expected 1 SendAudio, got %d", len(snd.Audios))
	}
	if len(snd.Deletes) != 0 {
		t.Fatalf("edited live message must not be deleted, got deletes %+v", snd.Deletes)
	}
}

func TestProcessSpotifyTempDirFailureQueuesOrDeclines(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", blocker)
	t.Setenv("TMP", blocker)
	t.Setenv("TEMP", blocker)
	stubSpotifySeams(t, spotifyMeta{Title: "Song", Artist: "Artist"}, nil, nil, []byte("fake mp3"))

	q := &fakeDeferredQueue{}
	snd := &recYTSender{}
	processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), q, nil, ytTestMessage(testTrackURL), testTrackURL, "")
	if len(q.jobs) != 1 || q.jobs[0].Type != storage.DeferredSpotify {
		t.Fatalf("temp dir failure must queue a retry, got %+v", q.jobs)
	}
	if len(snd.Messages) != 0 || len(snd.Deletes) != 0 || len(snd.Audios) != 0 {
		t.Fatalf("temp dir failure with queue must stay silent: %+v", snd)
	}

	snd2 := &recYTSender{}
	processSpotify(context.Background(), snd2, slog.New(slog.DiscardHandler), nil, nil, ytTestMessage(testTrackURL), testTrackURL, "")
	if len(snd2.Messages) != 1 || !failureCatalogContains(snd2.Messages[0].Text) {
		t.Fatalf("temp dir failure without queue must decline, got %+v", snd2.Messages)
	}
}

func TestProcessSpotifyDownloadFailureQueues(t *testing.T) {
	stubSpotifySeams(t, spotifyMeta{Title: "Song", Artist: "Artist"}, nil, errors.New("dial tcp: connection refused"), nil)
	q := &fakeDeferredQueue{}
	snd := &recYTSender{}
	msg := ytTestMessage(testTrackURL)
	msg.MessageID = 42
	msg.MessageThreadID = 7
	msg.Text = "подпись"

	processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), q, nil, msg, testTrackURL, "")

	if len(q.jobs) != 1 {
		t.Fatalf("expected 1 queued job, got %d", len(q.jobs))
	}
	job := q.jobs[0]
	if job.Type != storage.DeferredSpotify || job.UserID != 200 || job.MessageID != 42 {
		t.Errorf("job = %+v", job)
	}
	var p storage.RepostPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if p.URL != testTrackURL || p.Username != "alice" || p.FirstName != "Alice" ||
		p.Caption != "подпись" || p.MessageThreadID != 7 {
		t.Errorf("payload = %+v", p)
	}
	if len(snd.Messages) != 0 || len(snd.Deletes) != 0 || len(snd.Audios) != 0 {
		t.Fatalf("failed download must stay silent and keep original: %+v", snd)
	}
}

func TestProcessSpotifyLookupNoTrackDeclines(t *testing.T) {
	stubSpotifySeams(t, spotifyMeta{}, errNoTrack, nil, nil)
	q := &fakeDeferredQueue{}
	snd := &recYTSender{}
	msg := ytTestMessage(testTrackURL)

	processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), q, nil, msg, testTrackURL, "")

	if len(q.jobs) != 0 {
		t.Errorf("permanent metadata failure must not queue, got %d", len(q.jobs))
	}
	if len(snd.Messages) != 1 || !failureCatalogContains(snd.Messages[0].Text) {
		t.Fatalf("expected catalogue decline, got %+v", snd.Messages)
	}
	if len(snd.Deletes) != 0 {
		t.Error("original must be kept")
	}
}

func TestProcessSpotifyDownloadPermanentDeclines(t *testing.T) {
	stubSpotifySeams(t, spotifyMeta{Title: "Song", Artist: "Artist"}, nil, errNoTrack, nil)
	q := &fakeDeferredQueue{}
	snd := &recYTSender{}
	msg := ytTestMessage(testTrackURL)

	processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), q, nil, msg, testTrackURL, "")

	if len(q.jobs) != 0 {
		t.Errorf("permanent download failure must not queue, got %d", len(q.jobs))
	}
	if len(snd.Messages) != 1 || !failureCatalogContains(snd.Messages[0].Text) {
		t.Fatalf("expected catalogue decline, got %+v", snd.Messages)
	}
}

func TestProcessSpotifyDownloadFailureNoQueueDeclines(t *testing.T) {
	stubSpotifySeams(t, spotifyMeta{Title: "Song", Artist: "Artist"}, nil, errors.New("timeout"), nil)
	snd := &recYTSender{}
	processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), nil, nil, ytTestMessage(testTrackURL), testTrackURL, "")
	if len(snd.Messages) != 1 || !failureCatalogContains(snd.Messages[0].Text) {
		t.Fatalf("expected catalogue decline, got %+v", snd.Messages)
	}
}

func TestProcessSpotifyTooLargeDeclines(t *testing.T) {
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "big.mp3")
	f, err := os.Create(audioPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxAudioSize + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	q := &fakeDeferredQueue{}
	snd := &recYTSender{}
	processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), q, nil, ytTestMessage(testTrackURL), testTrackURL, audioPath)

	if len(snd.Audios) != 0 {
		t.Errorf("oversized audio uploaded: %d", len(snd.Audios))
	}
	if len(q.jobs) != 0 {
		t.Errorf("oversized audio queued: %d", len(q.jobs))
	}
	if len(snd.Messages) != 1 || !failureCatalogContains(snd.Messages[0].Text) {
		t.Fatalf("expected catalogue decline, got %+v", snd.Messages)
	}
	if len(snd.Deletes) != 0 {
		t.Error("original must be kept")
	}
}

func TestProcessSpotifySendOutcomes(t *testing.T) {
	newAudioFile := func(t *testing.T) string {
		t.Helper()
		audioPath := filepath.Join(t.TempDir(), "track.mp3")
		if err := os.WriteFile(audioPath, []byte("fake mp3"), 0o600); err != nil {
			t.Fatal(err)
		}
		return audioPath
	}

	t.Run("permanent rejection declines", func(t *testing.T) {
		audioPath := newAudioFile(t)
		q := &fakeDeferredQueue{}
		snd := &recYTSender{AudioErr: &telegoapi.Error{ErrorCode: 400, Description: "Bad Request: file is too big"}}
		processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), q, nil, ytTestMessage(testTrackURL), testTrackURL, audioPath)
		if len(q.jobs) != 0 || len(snd.Deletes) != 0 {
			t.Fatalf("permanent rejection must not queue/delete: jobs=%d deletes=%d", len(q.jobs), len(snd.Deletes))
		}
		if len(snd.Messages) != 1 || !failureCatalogContains(snd.Messages[0].Text) {
			t.Fatalf("expected catalogue decline, got %+v", snd.Messages)
		}
	})

	t.Run("transport failure queues", func(t *testing.T) {
		audioPath := newAudioFile(t)
		q := &fakeDeferredQueue{}
		snd := &recYTSender{AudioErr: errors.New("fasthttp do request: timeout")}
		processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), q, nil, ytTestMessage(testTrackURL), testTrackURL, audioPath)
		if len(q.jobs) != 1 || q.jobs[0].Type != storage.DeferredSpotify {
			t.Fatalf("expected queued spotify job, got %+v", q.jobs)
		}
		if len(snd.Messages) != 0 || len(snd.Deletes) != 0 {
			t.Fatalf("transient failure must stay silent and keep original: messages=%d deletes=%d", len(snd.Messages), len(snd.Deletes))
		}
	})

	t.Run("successful send keeps original", func(t *testing.T) {
		audioPath := newAudioFile(t)
		snd := &recYTSender{}
		processSpotify(context.Background(), snd, slog.New(slog.DiscardHandler), nil, nil, ytTestMessage(testTrackURL), testTrackURL, audioPath)
		if len(snd.Audios) != 1 || len(snd.Deletes) != 0 || len(snd.Messages) != 0 {
			t.Fatalf("audios=%d deletes=%d messages=%d", len(snd.Audios), len(snd.Deletes), len(snd.Messages))
		}
	})
}

type zeroIDAudioSender struct {
	recYTSender
}

func (z *zeroIDAudioSender) SendAudio(_ context.Context, p *telego.SendAudioParams) (*telego.Message, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.Audios = append(z.Audios, p)
	return &telego.Message{MessageID: 0}, nil
}

func TestProcessSpotifyZeroMessageIDKeepsOriginal(t *testing.T) {
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "track.mp3")
	if err := os.WriteFile(audioPath, []byte("fake mp3"), 0o600); err != nil {
		t.Fatal(err)
	}
	zs := &zeroIDAudioSender{}
	q := &fakeDeferredQueue{}
	processSpotify(context.Background(), zs, slog.New(slog.DiscardHandler), q, nil, ytTestMessage(testTrackURL), testTrackURL, audioPath)
	if len(zs.Deletes) != 0 {
		t.Fatalf("original deleted after zero message ID")
	}
	if len(q.jobs) != 1 || q.jobs[0].Type != storage.DeferredSpotify {
		t.Fatalf("zero message ID must be queued, got %+v", q.jobs)
	}
}

func TestSpotifySlotOverflowQueues(t *testing.T) {
	spSlot <- struct{}{}
	defer func() { <-spSlot }()

	q := newSigQueue()
	rec := &recYTSender{}
	a := &App{sender: multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec}, log: testLogger(), deferredQ: q}
	group := &th.HandlerGroup{}
	group.Use(contentClaimMiddleware())
	group.Use(spotifyReposter(a))

	msg := ytTestMessage(testTrackURL)
	if err := group.HandleUpdate(context.Background(), nil, telego.Update{UpdateID: 1, Message: msg}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-q.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("busy spotify slot must enqueue the link")
	}
	jobs := q.queued()
	if len(jobs) != 1 || jobs[0].Type != storage.DeferredSpotify {
		t.Fatalf("expected one deferred spotify job, got %+v", jobs)
	}
	var p storage.RepostPayload
	if err := json.Unmarshal(jobs[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p.URL != testTrackURL {
		t.Errorf("queued URL = %q, want %q", p.URL, testTrackURL)
	}
}

func waitSpotifyIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		select {
		case spSlot <- struct{}{}:
			<-spSlot
			return
		default:
			if time.Now().After(deadline) {
				t.Fatal("spotify slot was never released")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestSpotifyMiddlewareDispatchesAndIgnoresUploads(t *testing.T) {
	stubSpotifySeams(t, spotifyMeta{}, errNoTrack, nil, nil)
	rec := &recYTSender{}
	q := newSigQueue()
	a := &App{sender: multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec}, log: testLogger(), deferredQ: q}
	group := &th.HandlerGroup{}
	group.Use(contentClaimMiddleware())
	group.Use(spotifyReposter(a))

	upload := ytTestMessage("")
	upload.Caption = testTrackURL
	upload.Audio = &telego.Audio{FileID: "audio"}
	if err := group.HandleUpdate(context.Background(), nil, telego.Update{Message: upload}); err != nil {
		t.Fatal(err)
	}
	request := ytTestMessage(testTrackURL)
	request.MessageID = 55
	request.MessageThreadID = 7
	if err := group.HandleUpdate(context.Background(), nil, telego.Update{Message: request}); err != nil {
		t.Fatal(err)
	}
	waitSpotifyIdle(t)
	if len(rec.Messages) != 1 || !failureCatalogContains(rec.Messages[0].Text) {
		t.Fatalf("expected one catalogue decline, got %+v", rec.Messages)
	}
	if rec.Messages[0].MessageThreadID != 7 || rec.Messages[0].ReplyParameters == nil || rec.Messages[0].ReplyParameters.MessageID != 55 {
		t.Errorf("decline must reply in topic 7 to message 55: %+v", rec.Messages[0])
	}
	if len(rec.Deletes) != 0 || len(q.queued()) != 0 {
		t.Fatalf("declined link must stay intact and unqueued: deletes=%d jobs=%d", len(rec.Deletes), len(q.queued()))
	}
}

func TestSpotifyMixedMessageClaimedByYouTube(t *testing.T) {
	lookupCalled := false
	origLookup, origDownload := spotifyLookup, spotifyDownload
	spotifyLookup = func(context.Context, string) (spotifyMeta, error) {
		lookupCalled = true
		return spotifyMeta{}, errNoTrack
	}
	spotifyDownload = func(context.Context, spotifyMeta, string) (string, error) {
		t.Error("spotify download must not run on a claimed message")
		return "", errors.New("unexpected")
	}
	defer func() { spotifyLookup, spotifyDownload = origLookup, origDownload }()

	rec := &recYTSender{}
	a := &App{sender: multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec}, log: testLogger(), deferredQ: newSigQueue()}
	group := &th.HandlerGroup{}
	group.Use(contentClaimMiddleware())
	group.Use(youtubeSanitizer(a))
	group.Use(spotifyReposter(a))
	msg := ytTestMessage("https://youtu.be/dQw4w9WgXcQ?si=abc " + testTrackURL)
	if err := group.HandleUpdate(context.Background(), nil, telego.Update{UpdateID: 1, Message: msg}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if lookupCalled {
		t.Fatal("spotify middleware ran on a message already claimed by YouTube")
	}
	if len(rec.Messages) != 1 || len(rec.Audios) != 0 {
		t.Fatalf("messages=%d audios=%d, want one cleaned YouTube text and no Spotify audio", len(rec.Messages), len(rec.Audios))
	}
	if !strings.Contains(rec.Messages[0].Text, "https://youtu.be/dQw4w9WgXcQ") {
		t.Errorf("sanitized text = %q", rec.Messages[0].Text)
	}
}

func TestTrySpotifyExportPolicies(t *testing.T) {
	t.Run("no track drops job after decline", func(t *testing.T) {
		stubSpotifySeams(t, spotifyMeta{}, errNoTrack, nil, nil)
		snd := &recYTSender{}
		err := trySpotifyExport(context.Background(), snd, slog.New(slog.DiscardHandler), nil,
			-100123, 42, 7, 200, testTrackURL, "alice", "Alice", "caption")
		if !errors.Is(err, errDeferredPermanent) {
			t.Fatalf("err = %v, want errDeferredPermanent so the job is dropped and counted as dropped", err)
		}
		if len(snd.Messages) != 1 || !failureCatalogContains(snd.Messages[0].Text) {
			t.Fatalf("expected catalogue decline, got %+v", snd.Messages)
		}
		if len(snd.Deletes) != 0 {
			t.Error("failed export must not delete original")
		}
	})

	t.Run("4xx send drops job", func(t *testing.T) {
		stubSpotifySeams(t, spotifyMeta{Title: "Song", Artist: "Artist"}, nil, nil, []byte("fake mp3"))
		snd := &recYTSender{AudioErr: &telegoapi.Error{ErrorCode: 400, Description: "Bad Request: file is too big"}}
		err := trySpotifyExport(context.Background(), snd, slog.New(slog.DiscardHandler), nil,
			-100123, 42, 7, 200, testTrackURL, "alice", "Alice", "caption")
		if !errors.Is(err, errDeferredPermanent) {
			t.Fatalf("err = %v, want errDeferredPermanent", err)
		}
		if len(snd.Messages) != 1 || !failureCatalogContains(snd.Messages[0].Text) {
			t.Fatalf("expected catalogue decline, got %+v", snd.Messages)
		}
	})

	t.Run("transport send keeps job", func(t *testing.T) {
		stubSpotifySeams(t, spotifyMeta{Title: "Song", Artist: "Artist"}, nil, nil, []byte("fake mp3"))
		snd := &recYTSender{AudioErr: errors.New("fasthttp do request: timeout")}
		err := trySpotifyExport(context.Background(), snd, slog.New(slog.DiscardHandler), nil,
			-100123, 42, 7, 200, testTrackURL, "alice", "Alice", "caption")
		if err == nil {
			t.Fatal("transport failure must keep job")
		}
		if errors.Is(err, errDeferredPermanent) {
			t.Fatalf("transport failure must stay retryable: %v", err)
		}
		if len(snd.Messages) != 0 {
			t.Fatalf("replayable failure must stay silent: %+v", snd.Messages)
		}
	})

	t.Run("success keeps original on deferred replay", func(t *testing.T) {
		stubSpotifySeams(t, spotifyMeta{Title: "Song", Artist: "Artist"}, nil, nil, []byte("fake mp3"))
		snd := &recYTSender{}
		err := trySpotifyExport(context.Background(), snd, slog.New(slog.DiscardHandler), nil,
			-100123, 42, 7, 200, testTrackURL, "alice", "Alice", "caption")
		if err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		if len(snd.Audios) != 1 {
			t.Fatalf("expected 1 SendAudio, got %d", len(snd.Audios))
		}
		if len(snd.Deletes) != 0 {
			t.Fatalf("deferred replay must not delete the original, got %+v", snd.Deletes)
		}
		if !strings.Contains(snd.Audios[0].Caption, spotifyAudioNote) {
			t.Errorf("caption missing source note: %q", snd.Audios[0].Caption)
		}
	})
}

func TestFlushSpotifyCountsSuccessAndDropped(t *testing.T) {
	calls := 0
	origLookup, origDownload := spotifyLookup, spotifyDownload
	t.Cleanup(func() { spotifyLookup, spotifyDownload = origLookup, origDownload })
	spotifyLookup = func(context.Context, string) (spotifyMeta, error) {
		calls++
		if calls == 1 {
			return spotifyMeta{Title: "Song", Artist: "Artist"}, nil
		}
		return spotifyMeta{}, errNoTrack
	}
	spotifyDownload = func(_ context.Context, _ spotifyMeta, workDir string) (string, error) {
		p := filepath.Join(workDir, "audio.mp3")
		if err := os.WriteFile(p, []byte("fake mp3"), 0o600); err != nil {
			return "", err
		}
		return p, nil
	}

	store, err := storage.NewBoltStore(filepath.Join(t.TempDir(), "flush.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	q := storage.NewDeferredRepo(store.DB())
	ctx := context.Background()
	payload, _ := json.Marshal(storage.RepostPayload{
		URL: testTrackURL, Username: "alice", FirstName: "Alice", Caption: "cap", MessageThreadID: 7,
	})
	now := time.Now().UTC()
	for i, createdAt := range []time.Time{now, now.Add(time.Second)} {
		if err := q.Enqueue(ctx, storage.DeferredJob{
			UserID: 200, Type: storage.DeferredSpotify, ChatID: -1001234567890, MessageID: 40 + i,
			Payload: payload, CreatedAt: createdAt,
		}); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := q.ListByUser(ctx, 200)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("jobs = %d, err=%v", len(jobs), err)
	}
	rec := &recYTSender{}
	a := &App{sender: multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec}, log: discardLogger(), deferredQ: q}
	a.flushDeferredJobs(200, -1001234567890, 7, jobs)

	if len(rec.Audios) != 1 || len(rec.Deletes) != 0 {
		t.Fatalf("audios=%d deletes=%d, want 1 audio and no deletes on deferred replay", len(rec.Audios), len(rec.Deletes))
	}
	if len(rec.Messages) == 0 {
		t.Fatal("flush report missing")
	}
	report := rec.Messages[len(rec.Messages)-1].Text
	if !strings.Contains(report, "успешно 1") || !strings.Contains(report, "отброшено 1") {
		t.Fatalf("flush report = %q, want 1 success and 1 dropped", report)
	}
	rem, err := q.ListByUser(ctx, 200)
	if err != nil || len(rem) != 0 {
		t.Fatalf("completed/dropped spotify jobs remained: %d, err=%v", len(rem), err)
	}
}

func TestFlushSpotifyJob(t *testing.T) {
	stubSpotifySeams(t, spotifyMeta{Title: "Song", Artist: "Artist"}, nil, nil, []byte("fake mp3"))
	store, err := storage.NewBoltStore(filepath.Join(t.TempDir(), "flush.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	q := storage.NewDeferredRepo(store.DB())
	ctx := context.Background()
	payload, _ := json.Marshal(storage.RepostPayload{
		URL: testTrackURL, Username: "alice", FirstName: "Alice", Caption: "cap", MessageThreadID: 7,
	})
	if err := q.Enqueue(ctx, storage.DeferredJob{
		UserID: 200, Type: storage.DeferredSpotify, ChatID: -1001234567890, MessageID: 42,
		Payload: payload, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	jobs, err := q.ListByUser(ctx, 200)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %d, err=%v", len(jobs), err)
	}
	rec := &recYTSender{}
	a := &App{sender: multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec}, log: discardLogger(), deferredQ: q}
	a.flushDeferredJobs(200, -1001234567890, 7, jobs)
	if len(rec.Audios) != 1 || rec.Audios[0].MessageThreadID != 7 {
		t.Fatalf("expected audio in thread 7, got %+v", rec.Audios)
	}
	if len(rec.Deletes) != 0 {
		t.Fatalf("deferred replay must keep the original, got deletes %+v", rec.Deletes)
	}
	rem, err := q.ListByUser(ctx, 200)
	if err != nil || len(rem) != 0 {
		t.Fatalf("completed spotify job remained: %d, err=%v", len(rem), err)
	}
	if len(rec.Messages) == 0 || !strings.Contains(rec.Messages[len(rec.Messages)-1].Text, "успешно 1") {
		t.Fatalf("flush report missing success count: %+v", rec.Messages)
	}
}

func TestWithSpotifySlotReleasesOnPanic(t *testing.T) {
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		_ = withSpotifySlot(context.Background(), func() error { panic("boom") })
	}()
	select {
	case spSlot <- struct{}{}:
		<-spSlot
	default:
		t.Fatal("spotify slot leaked after panic")
	}
}

func TestSpotifyLiveWorkerTrackedCanceledAndDrainedOnStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	origLookup, origDownload := spotifyLookup, spotifyDownload
	spotifyLookup = func(lctx context.Context, _ string) (spotifyMeta, error) {
		close(started)
		<-lctx.Done()
		return spotifyMeta{}, lctx.Err()
	}
	spotifyDownload = func(context.Context, spotifyMeta, string) (string, error) {
		t.Error("download must not run after cancellation")
		return "", errors.New("unexpected")
	}
	defer func() { spotifyLookup, spotifyDownload = origLookup, origDownload }()

	q := newSigQueue()
	rec := &recYTSender{}
	a := &App{
		sender:       multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec},
		log:          testLogger(),
		cooldown:     newCooldown(),
		deferredQ:    q,
		workerCtx:    ctx,
		workerCancel: cancel,
	}
	group := &th.HandlerGroup{}
	group.Use(contentClaimMiddleware())
	group.Use(spotifyReposter(a))
	if err := group.HandleUpdate(context.Background(), nil, telego.Update{Message: ytTestMessage(testTrackURL)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("spotify worker did not start")
	}
	done := make(chan struct{})
	go func() {
		a.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not drain the canceled spotify worker and its queue write")
	}
	jobs := q.queued()
	if len(jobs) != 1 || jobs[0].Type != storage.DeferredSpotify {
		t.Fatalf("canceled live worker must persist a deferred retry before Stop returns, got %+v", jobs)
	}
	if len(rec.Deletes) != 0 {
		t.Fatalf("canceled worker must keep the original, got %+v", rec.Deletes)
	}
	select {
	case spSlot <- struct{}{}:
		<-spSlot
	default:
		t.Fatal("spotify slot leaked after cancellation")
	}
}

type blockingDeleteQueue struct {
	*storage.DeferredRepo
	deleteEntered chan struct{}
	releaseDelete chan struct{}
}

func (q *blockingDeleteQueue) Delete(ctx context.Context, key string) error {
	close(q.deleteEntered)
	<-q.releaseDelete
	return q.DeferredRepo.Delete(ctx, key)
}

func TestFlushShutdownCancelsSpotifySlotWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := storage.NewBoltStore(filepath.Join(t.TempDir(), "flush.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	q := storage.NewDeferredRepo(store.DB())
	payload, _ := json.Marshal(storage.RepostPayload{
		URL: testTrackURL, Username: "alice", FirstName: "Alice", Caption: "cap", MessageThreadID: 7,
	})
	if err := q.Enqueue(ctx, storage.DeferredJob{
		UserID: 200, Type: storage.DeferredSpotify, ChatID: -1001234567890, MessageID: 42,
		Payload: payload, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	spSlot <- struct{}{}
	defer func() { <-spSlot }()

	rec := &recYTSender{}
	a := &App{
		sender:       multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec},
		log:          discardLogger(),
		cooldown:     newCooldown(),
		deferredQ:    q,
		workerCtx:    ctx,
		workerCancel: cancel,
	}
	msg := telego.Message{
		MessageID: 1,
		Chat:      telego.Chat{ID: -1001234567890, Type: telego.ChatTypeSupergroup},
		From:      &telego.User{ID: 200},
	}
	if err := a.handleFlush(nil, msg); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // let the flush worker block on spSlot
	done := make(chan struct{})
	go func() {
		a.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not cancel a /flush waiting for the Spotify slot")
	}
	if len(rec.Audios) != 0 || len(rec.Deletes) != 0 {
		t.Fatalf("canceled slot wait must not export/delete: audios=%d deletes=%d", len(rec.Audios), len(rec.Deletes))
	}
	rem, err := q.ListByUser(context.Background(), 200)
	if err != nil || len(rem) != 1 {
		t.Fatalf("job waiting for slot must remain queued after shutdown: %d, err=%v", len(rem), err)
	}
}

func TestFlushShutdownCancelsSpotifyExport(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	origLookup, origDownload := spotifyLookup, spotifyDownload
	spotifyLookup = func(lctx context.Context, _ string) (spotifyMeta, error) {
		close(started)
		<-lctx.Done()
		return spotifyMeta{}, lctx.Err()
	}
	spotifyDownload = func(context.Context, spotifyMeta, string) (string, error) {
		t.Error("download must not run after shutdown cancellation")
		return "", errors.New("unexpected")
	}
	defer func() { spotifyLookup, spotifyDownload = origLookup, origDownload }()

	store, err := storage.NewBoltStore(filepath.Join(t.TempDir(), "flush.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	q := storage.NewDeferredRepo(store.DB())
	payload, _ := json.Marshal(storage.RepostPayload{
		URL: testTrackURL, Username: "alice", FirstName: "Alice", Caption: "cap", MessageThreadID: 7,
	})
	if err := q.Enqueue(ctx, storage.DeferredJob{
		UserID: 200, Type: storage.DeferredSpotify, ChatID: -1001234567890, MessageID: 42,
		Payload: payload, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	rec := &recYTSender{}
	a := &App{
		sender:       multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec},
		log:          discardLogger(),
		cooldown:     newCooldown(),
		deferredQ:    q,
		workerCtx:    ctx,
		workerCancel: cancel,
	}
	msg := telego.Message{
		MessageID: 1,
		Chat:      telego.Chat{ID: -1001234567890, Type: telego.ChatTypeSupergroup},
		From:      &telego.User{ID: 200},
	}
	if err := a.handleFlush(nil, msg); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("flush export did not start")
	}
	done := make(chan struct{})
	go func() {
		a.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not cancel the running Spotify export")
	}
	if len(rec.Audios) != 0 || len(rec.Deletes) != 0 {
		t.Fatalf("canceled export must not send/delete: audios=%d deletes=%d", len(rec.Audios), len(rec.Deletes))
	}
	rem, err := q.ListByUser(context.Background(), 200)
	if err != nil || len(rem) != 1 {
		t.Fatalf("canceled export job must remain queued: %d, err=%v", len(rem), err)
	}
}

func TestFlushCompletedJobBookkeepingFinishesBeforeStop(t *testing.T) {
	stubSpotifySeams(t, spotifyMeta{Title: "Song", Artist: "Artist"}, nil, nil, []byte("fake mp3"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := storage.NewBoltStore(filepath.Join(t.TempDir(), "flush.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	repo := storage.NewDeferredRepo(store.DB())
	payload, _ := json.Marshal(storage.RepostPayload{
		URL: testTrackURL, Username: "alice", FirstName: "Alice", Caption: "cap", MessageThreadID: 7,
	})
	if err := repo.Enqueue(ctx, storage.DeferredJob{
		UserID: 200, Type: storage.DeferredSpotify, ChatID: -1001234567890, MessageID: 42,
		Payload: payload, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	q := &blockingDeleteQueue{
		DeferredRepo:  repo,
		deleteEntered: make(chan struct{}),
		releaseDelete: make(chan struct{}),
	}
	rec := &recYTSender{}
	a := &App{
		sender:       multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: rec},
		log:          discardLogger(),
		cooldown:     newCooldown(),
		deferredQ:    q,
		workerCtx:    ctx,
		workerCancel: cancel,
	}
	msg := telego.Message{
		MessageID: 1,
		Chat:      telego.Chat{ID: -1001234567890, Type: telego.ChatTypeSupergroup},
		From:      &telego.User{ID: 200},
	}
	if err := a.handleFlush(nil, msg); err != nil {
		t.Fatal(err)
	}
	select {
	case <-q.deleteEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("flush did not reach queue delete after successful upload")
	}
	done := make(chan struct{})
	go func() {
		a.Stop()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("Stop returned before completed job queue bookkeeping finished")
	case <-time.After(100 * time.Millisecond):
	}
	close(q.releaseDelete)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not finish after queue bookkeeping completed")
	}
	rem, err := repo.ListByUser(context.Background(), 200)
	if err != nil || len(rem) != 0 {
		t.Fatalf("completed job must be removed before storage closes: %d, err=%v", len(rem), err)
	}
	if len(rec.Audios) != 1 || len(rec.Deletes) != 0 {
		t.Fatalf("audios=%d deletes=%d, want 1 audio and no source deletion", len(rec.Audios), len(rec.Deletes))
	}
}
