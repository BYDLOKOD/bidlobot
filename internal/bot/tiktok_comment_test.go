package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/testutil"
)

// --- tiktokCommentDecision ------------------------------------------------

func TestTikTokCommentDecision(t *testing.T) {
	tests := []struct {
		name      string
		msg       *telego.Message
		want      bool
		commentID string
	}{
		{
			name:      "comment permalink",
			msg:       ttTestMessage("https://www.tiktok.com/@user/video/123456789?comment_id=9876543210&is_copy_url=1&is_from_webapp=v1"),
			want:      true,
			commentID: "9876543210",
		},
		{
			name:      "app share param",
			msg:       ttTestMessage("https://www.tiktok.com/@user/video/123456789?share_comment_id=777&share_app_id=1233"),
			want:      true,
			commentID: "777",
		},
		{
			name:      "comment id first param",
			msg:       ttTestMessage("https://www.tiktok.com/@user/video/123456789?comment_id=555&foo=bar"),
			want:      true,
			commentID: "555",
		},
		{
			name: "plain video url falls through to replayer",
			msg:  ttTestMessage("https://www.tiktok.com/@user/video/123456789"),
			want: false,
		},
		{
			name: "short link with comment id ignored",
			msg:  ttTestMessage("https://vm.tiktok.com/ABCDEF/?comment_id=1"),
			want: false,
		},
		{
			name: "empty comment id ignored",
			msg:  ttTestMessage("https://www.tiktok.com/@user/video/123456789?comment_id="),
			want: false,
		},
		{
			name: "non-tiktok host with comment id",
			msg:  ttTestMessage("https://tiktok.com.ru/fake?comment_id=9"),
			want: false,
		},
		{
			name: "bot sender",
			msg: &telego.Message{
				MessageID: 1,
				Chat:      telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup},
				From:      &telego.User{ID: 100, IsBot: true},
				Text:      "https://www.tiktok.com/@user/video/123?comment_id=9",
			},
			want: false,
		},
		{
			name: "attached video with comment link",
			msg: &telego.Message{
				MessageID: 1,
				Chat:      telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup},
				From:      &telego.User{ID: 200},
				Video:     &telego.Video{},
				Caption:   "https://www.tiktok.com/@user/video/123456789?comment_id=9876543210",
			},
			want:      true,
			commentID: "9876543210",
		},
		{
			name: "nil message",
			msg:  nil,
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			act, _, cid := tiktokCommentDecision(tc.msg)
			if act != tc.want {
				t.Fatalf("act = %v, want %v", act, tc.want)
			}
			if act && cid != tc.commentID {
				t.Fatalf("commentID = %q, want %q", cid, tc.commentID)
			}
		})
	}
}

func TestTikTokCommentDecisionCaptionEntity(t *testing.T) {
	msg := ttTestMessage("")
	msg.Caption = "look at this"
	msg.CaptionEntities = []telego.MessageEntity{
		{Type: "url", Offset: 0, Length: 5, URL: "https://www.tiktok.com/@u/video/777?comment_id=42&is_copy_url=1"},
	}
	act, videoURL, cid := tiktokCommentDecision(msg)
	if !act || cid != "42" {
		t.Fatalf("act=%v cid=%q", act, cid)
	}
	// The video URL is canonicalized: tracking query stripped (tikwm form).
	if videoURL != "https://www.tiktok.com/@u/video/777" {
		t.Fatalf("url = %q", videoURL)
	}
}

// --- caption --------------------------------------------------------------

func TestTikTokCommentCaption(t *testing.T) {
	const url = "https://www.tiktok.com/@u/video/777"
	if got := tiktokCommentCaption("bayan", "привет <b>жиза</b>", 1234, url); got !=
		"👤 <b>bayan</b> поделился(ась) комментарием к <a href=\""+url+"\">видео</a>:\nпривет &lt;b&gt;жиза&lt;/b&gt;\n❤️ 1,234" {
		t.Fatalf("caption = %q", got)
	}
	if got := tiktokCommentCaption("bayan", "", 7, url); got !=
		"👤 <b>bayan</b> поделился(ась) комментарием к <a href=\""+url+"\">видео</a>:\n❤️ 7" {
		t.Fatalf("image-only caption = %q", got)
	}
	// Zero likes are shown honestly, formatted count stays plain.
	if got := tiktokCommentCaption("bayan", "", 0, url); !strings.Contains(got, "\n❤️ 0") {
		t.Fatalf("zero-likes caption = %q", got)
	}
	// Sharer display name is HTML-escaped.
	if got := tiktokCommentCaption("<script>", "x", 1, url); !strings.Contains(got, "<b>&lt;script&gt;</b>") {
		t.Fatalf("escaping caption = %q", got)
	}
}

// --- fetch ----------------------------------------------------------------

// tikwmStub serves scripted comment pages. listPages maps top-level
// cursor -> body; replyPages maps "<parentID>:<cursor>" -> body. Every
// request path+query is recorded for assertions.
type tikwmStub struct {
	mu         sync.Mutex
	requests   []string
	listPages  map[string]string
	replyPages map[string]string
}

func (s *tikwmStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	s.requests = append(s.requests, r.URL.Path+"?"+r.URL.RawQuery)
	var body string
	var ok bool
	switch r.URL.Path {
	case tikwmPathList:
		body, ok = s.listPages[q.Get("cursor")]
	case tikwmPathReply:
		body, ok = s.replyPages[q.Get("comment_id")+":"+q.Get("cursor")]
	}
	s.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, body)
}

func (s *tikwmStub) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func tikwmPage(comments []tikwmComment, cursor int, hasMore bool) string {
	var page tikwmCommentPage
	page.Code = 0
	page.Data.Comments = comments
	page.Data.Cursor = cursor
	page.Data.HasMore = hasMore
	b, _ := json.Marshal(page)
	return string(b)
}

func ttComment(id, handle, text string, images ...string) tikwmComment {
	return tikwmComment{ID: id, Text: text, User: tikwmCommentUser{UniqueID: handle}, Images: images}
}

func withTikwmStub(t *testing.T, listPages, replyPages map[string]string) (*tikwmStub, *httptest.Server) {
	t.Helper()
	if replyPages == nil {
		replyPages = map[string]string{}
	}
	stub := &tikwmStub{listPages: listPages, replyPages: replyPages}
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	prevHost, prevInterval, prevClient := tikwmAPIHost, tikwmMinInterval, tiktokCommentHTTPClient
	tikwmAPIHost, tikwmMinInterval, tiktokCommentHTTPClient = srv.URL, 0, srv.Client()
	t.Cleanup(func() { tikwmAPIHost, tikwmMinInterval, tiktokCommentHTTPClient = prevHost, prevInterval, prevClient })
	return stub, srv
}

func TestFetchTikTokCommentPaginatesByCursor(t *testing.T) {
	stub, _ := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("a", "u1", "one")}, 2, true),
		"2": tikwmPage([]tikwmComment{ttComment("b", "u2", "two"), ttComment("target", "u3", "three", "https://cdn/x.jpeg")}, 4, false),
	}, nil)
	got, err := fetchTikTokComment(context.Background(), srv0(), "https://www.tiktok.com/@u/video/1", "target")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got.ID != "target" || got.User.UniqueID != "u3" || got.Text != "three" || len(got.Images) != 1 {
		t.Fatalf("comment = %+v", got)
	}
	if stub.requestCount() != 2 {
		t.Fatalf("requests = %d, want 2", stub.requestCount())
	}
	if !strings.Contains(stub.requests[1], "cursor=2") {
		t.Fatalf("second page = %q, want cursor=2 (returned cursor drives pagination)", stub.requests[1])
	}
	if !strings.Contains(stub.requests[0], "url=https%3A%2F%2Fwww.tiktok.com%2F%40u%2Fvideo%2F1") {
		t.Fatalf("list request = %q", stub.requests[0])
	}
}

func TestFetchTikTokCommentNotFound(t *testing.T) {
	_, _ = withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("a", "u1", "one")}, 1, false),
	}, nil)
	if _, err := fetchTikTokComment(context.Background(), srv0(), "https://www.tiktok.com/@u/video/1", "nope"); err != errTikTokCommentNotFound {
		t.Fatalf("err = %v, want errTikTokCommentNotFound", err)
	}
}

func TestFetchTikTokCommentAPIError(t *testing.T) {
	_, _ = withTikwmStub(t, map[string]string{
		"0": `{"code":1001,"msg":"url invalid"}`,
	}, nil)
	if _, err := fetchTikTokComment(context.Background(), srv0(), "https://www.tiktok.com/@u/video/1", "x"); err == nil || !strings.Contains(err.Error(), "1001") {
		t.Fatalf("err = %v, want code 1001 error", err)
	}
}

// --- pipeline -------------------------------------------------------------

// recCommentSender records sends and returns configurable message IDs.
// failSends makes the next N SendMessage calls fail (fallback-path tests).
type recCommentSender struct {
	mu            sync.Mutex
	Messages      []*telego.SendMessageParams
	Photos        []*telego.SendPhotoParams
	Animations    []*telego.SendAnimationParams
	Videos        []*telego.SendVideoParams
	Groups        []*telego.SendMediaGroupParams
	Deletes       []*telego.DeleteMessageParams
	nextID        int
	failSends     int
	sendFailures  int
	failVideos    int
	videoFailures int
}

func newRecCommentSender() *recCommentSender { return &recCommentSender{nextID: 500} }

func (s *recCommentSender) send() *telego.Message {
	s.nextID++
	return &telego.Message{MessageID: s.nextID}
}

func (s *recCommentSender) SendMessage(_ context.Context, p *telego.SendMessageParams) (*telego.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSends > 0 {
		s.failSends--
		s.sendFailures++
		return nil, errors.New("send failed")
	}
	s.Messages = append(s.Messages, p)
	return s.send(), nil
}

func (s *recCommentSender) SendPhoto(_ context.Context, p *telego.SendPhotoParams) (*telego.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Photos = append(s.Photos, p)
	return s.send(), nil
}

func (s *recCommentSender) SendAnimation(_ context.Context, p *telego.SendAnimationParams) (*telego.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Animations = append(s.Animations, p)
	return s.send(), nil
}

func (s *recCommentSender) SendAudio(_ context.Context, _ *telego.SendAudioParams) (*telego.Message, error) {
	return nil, errNoMediaSend
}
func (s *recCommentSender) SendVideo(_ context.Context, p *telego.SendVideoParams) (*telego.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failVideos > 0 {
		s.failVideos--
		s.videoFailures++
		return nil, errors.New("video send failed")
	}
	s.Videos = append(s.Videos, p)
	return s.send(), nil
}

func (s *recCommentSender) SendDocument(_ context.Context, _ *telego.SendDocumentParams) (*telego.Message, error) {
	return s.send(), nil
}

func (s *recCommentSender) SendMediaGroup(_ context.Context, p *telego.SendMediaGroupParams) ([]telego.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Groups = append(s.Groups, p)
	out := make([]telego.Message, 0, len(p.Media))
	for range p.Media {
		out = append(out, *s.send())
	}
	return out, nil
}

func (s *recCommentSender) DeleteMessage(_ context.Context, p *telego.DeleteMessageParams) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Deletes = append(s.Deletes, p)
	return nil
}

// recOwners records RecordOwner calls.
type recOwners struct {
	mu    sync.Mutex
	calls []string // "chatID:msgID:userID"
	full  []ownerRecord
}

func (r *recOwners) RecordOwner(rec ownerRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fmt.Sprintf("%d:%d:%d", rec.ChatID, rec.MsgID, rec.Owner.ID))
	r.full = append(r.full, rec)
}

func (r *recOwners) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

// records returns the whole ownerRecord list, for the assertions that
// care about the quote and the topic and not only about the ids.
func (r *recOwners) records() []ownerRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ownerRecord(nil), r.full...)
}

func ttCommentMsg() *telego.Message {
	msg := ttTestMessage("https://www.tiktok.com/@u/video/777?comment_id=42")
	msg.From = &telego.User{ID: 7, Username: "sender", FirstName: "Sender"}
	return msg
}

func srv0() *http.Client { return &http.Client{} }

func TestProcessTikTokCommentTextOnly(t *testing.T) {
	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "жиза <вот это> да")}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	owners := &recOwners{}
	msg := ttCommentMsg()

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), owners, nil, msg,
		"https://www.tiktok.com/@u/video/777", "42")

	if len(snd.Messages) != 1 {
		t.Fatalf("messages = %+v", snd.Messages)
	}
	if snd.Messages[0].ParseMode != telego.ModeHTML ||
		snd.Messages[0].Text != "👤 <b>sender</b> поделился(ась) комментарием к <a href=\"https://www.tiktok.com/@u/video/777\">видео</a>:\nжиза &lt;вот это&gt; да\n❤️ 0" {
		t.Fatalf("quote = %+v", snd.Messages[0])
	}
	if snd.Messages[0].LinkPreviewOptions == nil || !snd.Messages[0].LinkPreviewOptions.IsDisabled {
		t.Fatalf("link preview must be disabled, params = %+v", snd.Messages[0])
	}
	if calls := owners.recorded(); len(calls) != 1 || calls[0] != "-1001234567890:501:7" {
		t.Fatalf("owner calls = %v", calls)
	}
	if len(snd.Deletes) != 1 || snd.Deletes[0].MessageID != 42 {
		t.Fatalf("deletes = %+v", snd.Deletes)
	}
}

func TestProcessTikTokCommentKeepsAttachedMediaOriginal(t *testing.T) {
	origDownload := downloadTikTokVideo
	downloadTikTokVideo = func(context.Context, string, string) (string, error) {
		t.Error("attached-media original must not trigger a video download")
		return "", errors.New("unexpected download")
	}
	t.Cleanup(func() { downloadTikTokVideo = origDownload })

	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "hi")}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	msg := ttCommentMsg()
	msg.Video = &telego.Video{}
	videos := &recVideoIndex{} // index miss would duplicate the embedded clip

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), nil, videos, msg,
		"https://www.tiktok.com/@u/video/777", "42")

	if len(snd.Messages) != 1 {
		t.Fatalf("messages = %+v, want the quote", snd.Messages)
	}
	if len(snd.Videos) != 0 {
		t.Fatalf("media original must not be reposted again, videos = %+v", snd.Videos)
	}
	if len(snd.Deletes) != 0 {
		t.Fatalf("original with attached media must be kept, deletes = %+v", snd.Deletes)
	}
	if recs := videos.recorded(); len(recs) != 0 {
		t.Fatalf("media original must not be recorded again, records = %v", recs)
	}
}

func TestProcessTikTokCommentKeepsOtherMediaOriginals(t *testing.T) {
	cases := []struct {
		name string
		set  func(*telego.Message)
	}{
		{"photo", func(m *telego.Message) { m.Photo = []telego.PhotoSize{{FileID: "p", Width: 1, Height: 1}} }},
		{"audio", func(m *telego.Message) { m.Audio = &telego.Audio{} }},
		{"voice", func(m *telego.Message) { m.Voice = &telego.Voice{} }},
		{"sticker", func(m *telego.Message) { m.Sticker = &telego.Sticker{} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, srv := withTikwmStub(t, map[string]string{
				"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "hi")}, 1, false),
			}, nil)
			snd := newRecCommentSender()
			msg := ttCommentMsg()
			tc.set(msg)

			processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), nil, nil, msg,
				"https://www.tiktok.com/@u/video/777", "42")

			if len(snd.Messages) != 1 {
				t.Fatalf("messages = %+v, want the quote", snd.Messages)
			}
			if len(snd.Deletes) != 0 {
				t.Fatalf("original with %s must be kept, deletes = %+v", tc.name, snd.Deletes)
			}
		})
	}
}

func TestProcessTikTokCommentSinglePhoto(t *testing.T) {
	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "", "https://cdn.example/x.jpeg")}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	msg := ttCommentMsg()

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), nil, nil, msg,
		"https://www.tiktok.com/@u/video/777", "42")

	if len(snd.Photos) != 1 || snd.Photos[0].Photo.URL != "https://cdn.example/x.jpeg" {
		t.Fatalf("photos = %+v", snd.Photos)
	}
	if snd.Photos[0].Caption != "👤 <b>sender</b> поделился(ась) комментарием к <a href=\"https://www.tiktok.com/@u/video/777\">видео</a>:\n❤️ 0" {
		t.Fatalf("caption = %q", snd.Photos[0].Caption)
	}
	if len(snd.Deletes) != 1 {
		t.Fatalf("original must be deleted after quote, deletes = %+v", snd.Deletes)
	}
}

func TestProcessTikTokCommentGIF(t *testing.T) {
	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "lo", "https://cdn.example/x.gif")}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	msg := ttCommentMsg()

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), nil, nil, msg,
		"https://www.tiktok.com/@u/video/777", "42")

	if len(snd.Animations) != 1 || snd.Animations[0].Animation.URL != "https://cdn.example/x.gif" {
		t.Fatalf("animations = %+v", snd.Animations)
	}
	if len(snd.Photos) != 0 {
		t.Fatalf("gif must go as animation, photos = %+v", snd.Photos)
	}
}

func TestProcessTikTokCommentAlbum(t *testing.T) {
	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "two imgs",
			"https://cdn.example/1.jpeg", "https://cdn.example/2.jpeg")}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	owners := &recOwners{}
	msg := ttCommentMsg()

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), owners, nil, msg,
		"https://www.tiktok.com/@u/video/777", "42")

	if len(snd.Groups) != 1 || len(snd.Groups[0].Media) != 2 {
		t.Fatalf("groups = %+v", snd.Groups)
	}
	first := snd.Groups[0].Media[0].(*telego.InputMediaPhoto)
	if first.Caption != "👤 <b>sender</b> поделился(ась) комментарием к <a href=\"https://www.tiktok.com/@u/video/777\">видео</a>:\ntwo imgs\n❤️ 0" {
		t.Fatalf("album caption = %q", first.Caption)
	}
	// Both album messages carry the owner.
	if calls := owners.recorded(); len(calls) != 2 {
		t.Fatalf("owner calls = %v", calls)
	}
}

func TestProcessTikTokCommentNotFoundDeclines(t *testing.T) {
	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("a", "u1", "one")}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	owners := &recOwners{}
	msg := ttCommentMsg()

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), owners, nil, msg,
		"https://www.tiktok.com/@u/video/777", "nope")

	if len(snd.Deletes) != 0 {
		t.Fatalf("original must stay on failure, deletes = %+v", snd.Deletes)
	}
	if len(owners.recorded()) != 0 {
		t.Fatalf("no owner on failure, calls = %v", owners.recorded())
	}
	if len(snd.Messages) != 1 {
		t.Fatalf("expected one decline message, got %+v", snd.Messages)
	}
}

// recVideoIndex scripts the repost index for pipeline tests. find=0 is a
// miss; records collects RecordVideo calls as "chatID:videoID:msgID".
type recVideoIndex struct {
	mu      sync.Mutex
	records []string
	find    int
}

func (r *recVideoIndex) RecordVideo(_ context.Context, chatID int64, videoID string, msgID int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, fmt.Sprintf("%d:%s:%d", chatID, videoID, msgID))
	return nil
}

func (r *recVideoIndex) FindVideo(_ context.Context, _ int64, _ string) (int, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.find == 0 {
		return 0, false, nil
	}
	return r.find, true, nil
}

func (r *recVideoIndex) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.records...)
}

func TestProcessTikTokCommentLikesAndReply(t *testing.T) {
	c := ttComment("42", "commenter", "жиза")
	c.DiggCount = 1234
	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{c}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	videos := &recVideoIndex{find: 501}
	msg := ttCommentMsg()

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), nil, videos, msg,
		"https://www.tiktok.com/@u/video/777", "42")

	if len(snd.Messages) != 1 {
		t.Fatalf("messages = %+v", snd.Messages)
	}
	if !strings.Contains(snd.Messages[0].Text, "\n❤️ 1,234") {
		t.Fatalf("likes line missing: %q", snd.Messages[0].Text)
	}
	if snd.Messages[0].ReplyParameters == nil || snd.Messages[0].ReplyParameters.MessageID != 501 {
		t.Fatalf("reply = %+v, want reply to video repost 501", snd.Messages[0].ReplyParameters)
	}
	if len(snd.Deletes) != 1 {
		t.Fatalf("original must be deleted after quote, deletes = %+v", snd.Deletes)
	}
}

func TestProcessTikTokCommentReplyFallbackToStandalone(t *testing.T) {
	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "hi")}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	snd.failSends = 1 // reply attempt fails (repost deleted)
	videos := &recVideoIndex{find: 501}
	msg := ttCommentMsg()

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), nil, videos, msg,
		"https://www.tiktok.com/@u/video/777", "42")

	if snd.sendFailures != 1 {
		t.Fatalf("reply attempt must fail once, failures = %d", snd.sendFailures)
	}
	if len(snd.Messages) != 1 {
		t.Fatalf("messages = %+v, want the standalone resend only", snd.Messages)
	}
	if snd.Messages[0].ReplyParameters != nil {
		t.Fatalf("fallback must be standalone, got %+v", snd.Messages[0].ReplyParameters)
	}
	if len(snd.Deletes) != 1 {
		t.Fatalf("original must be deleted after successful fallback, deletes = %+v", snd.Deletes)
	}
}

func TestProcessTikTokCommentPostsVideoWhenNotInChat(t *testing.T) {
	origDownload := downloadTikTokVideo
	downloadTikTokVideo = func(_ context.Context, _, workDir string) (string, error) {
		p := filepath.Join(workDir, "video.mp4")
		if err := os.WriteFile(p, []byte("fake mp4"), 0644); err != nil {
			return "", err
		}
		return p, nil
	}
	defer func() { downloadTikTokVideo = origDownload }()

	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "жиза")}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	videos := &recVideoIndex{} // find=0: index miss -> video must be posted
	owners := &recOwners{}
	msg := ttCommentMsg()

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), owners, videos, msg,
		"https://www.tiktok.com/@u/video/777", "42")

	if len(snd.Videos) != 1 {
		t.Fatalf("video must be posted on index miss, videos = %+v", snd.Videos)
	}
	if snd.Videos[0].Caption != "" {
		t.Fatalf("context video must be bare (no caption), got %q", snd.Videos[0].Caption)
	}
	// Video send is the first send (id 501); the comment replies to it.
	if len(snd.Messages) != 1 ||
		snd.Messages[0].ReplyParameters == nil || snd.Messages[0].ReplyParameters.MessageID != 501 {
		t.Fatalf("comment must reply to the fresh video post, messages = %+v", snd.Messages)
	}
	if len(snd.Deletes) != 1 {
		t.Fatalf("original must be deleted after quote, deletes = %+v", snd.Deletes)
	}
	// The fresh post is recorded in the index and credited to the sharer.
	if recs := videos.recorded(); len(recs) != 1 || recs[0] != "-1001234567890:777:501" {
		t.Fatalf("index records = %v, want [-1001234567890:777:501]", recs)
	}
	if calls := owners.recorded(); len(calls) != 2 || calls[0] != "-1001234567890:501:7" {
		t.Fatalf("owner calls = %v, want video 501 and comment 502 credited to sharer 7", calls)
	}
}

func TestProcessTikTokCommentVideoDownloadFailsStandalone(t *testing.T) {
	origDownload := downloadTikTokVideo
	downloadTikTokVideo = func(context.Context, string, string) (string, error) {
		return "", errors.New("download failed")
	}
	defer func() { downloadTikTokVideo = origDownload }()

	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "hi")}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	videos := &recVideoIndex{} // miss -> download -> fails
	msg := ttCommentMsg()

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), nil, videos, msg,
		"https://www.tiktok.com/@u/video/777", "42")

	if len(snd.Videos) != 0 {
		t.Fatalf("no video expected on download failure, videos = %+v", snd.Videos)
	}
	if len(snd.Messages) != 1 || snd.Messages[0].ReplyParameters != nil {
		t.Fatalf("quote must fall back to standalone, messages = %+v", snd.Messages)
	}
	if len(snd.Deletes) != 1 {
		t.Fatalf("original must still be deleted after standalone quote, deletes = %+v", snd.Deletes)
	}
	if recs := videos.recorded(); len(recs) != 0 {
		t.Fatalf("no index record on failed download, records = %v", recs)
	}
}

func TestProcessTikTokCommentVideoSendFailsStandalone(t *testing.T) {
	origDownload := downloadTikTokVideo
	downloadTikTokVideo = func(_ context.Context, _, workDir string) (string, error) {
		p := filepath.Join(workDir, "video.mp4")
		if err := os.WriteFile(p, []byte("fake mp4"), 0644); err != nil {
			return "", err
		}
		return p, nil
	}
	defer func() { downloadTikTokVideo = origDownload }()

	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "hi")}, 1, false),
	}, nil)
	snd := newRecCommentSender()
	snd.failVideos = 1
	videos := &recVideoIndex{} // miss -> video post -> send fails
	owners := &recOwners{}
	msg := ttCommentMsg()

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), owners, videos, msg,
		"https://www.tiktok.com/@u/video/777", "42")

	if snd.videoFailures != 1 {
		t.Fatalf("video send must fail once, failures = %d", snd.videoFailures)
	}
	if len(snd.Messages) != 1 || snd.Messages[0].ReplyParameters != nil {
		t.Fatalf("quote must fall back to standalone, messages = %+v", snd.Messages)
	}
	if recs := videos.recorded(); len(recs) != 0 {
		t.Fatalf("no index record when the video send failed, records = %v", recs)
	}
	if calls := owners.recorded(); len(calls) != 1 || calls[0] != "-1001234567890:501:7" {
		t.Fatalf("only the comment must be credited to the sharer, calls = %v", calls)
	}
	if len(snd.Deletes) != 1 {
		t.Fatalf("original must be deleted after standalone quote, deletes = %+v", snd.Deletes)
	}
}

func TestValidateTikTokVideo(t *testing.T) {
	dir := t.TempDir()

	// Normal file passes.
	okPath := filepath.Join(dir, "ok.mp4")
	if err := os.WriteFile(okPath, []byte("fake mp4"), 0644); err != nil {
		t.Fatal(err)
	}
	origFFprobe := ffprobeHasAudio
	ffprobeHasAudio = func(string) bool { return true }
	defer func() { ffprobeHasAudio = origFFprobe }()
	if err := validateTikTokVideo(okPath); err != nil {
		t.Fatalf("valid video rejected: %v", err)
	}

	// Oversized video rejected.
	bigPath := filepath.Join(dir, "big.mp4")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxVideoSize + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if err := validateTikTokVideo(bigPath); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized video must be rejected, err = %v", err)
	}

	// Muted video rejected.
	ffprobeHasAudio = func(string) bool { return false }
	if err := validateTikTokVideo(okPath); err == nil || !strings.Contains(err.Error(), "no audio") {
		t.Fatalf("muted video must be rejected, err = %v", err)
	}

	// Missing file rejected.
	if err := validateTikTokVideo(filepath.Join(dir, "nope.mp4")); err == nil {
		t.Fatal("missing file must be rejected")
	}
}

func TestTikTokReposterRoutesCommentPermalinkToQuote(t *testing.T) {
	_, _ = withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "commenter", "hi")}, 1, false),
	}, nil)
	api := testutil.NewMockAPI()
	a := &App{sender: api, log: discardLogger()}
	msg := ttCommentMsg()
	group := &th.HandlerGroup{}
	group.Use(tiktokReposter(a))
	if err := group.HandleUpdate(context.Background(), nil, telego.Update{
		UpdateID: 1,
		Message:  msg,
	}); err != nil {
		t.Fatalf("dispatch: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && api.CallCount("SendMessage") == 0 {
		time.Sleep(time.Millisecond)
	}
	var got string
	for _, c := range api.Calls {
		if c.Method == "SendMessage" {
			if p, ok := c.Params.(*telego.SendMessageParams); ok {
				got = p.Text
			}
		}
	}
	if got != "👤 <b>sender</b> поделился(ась) комментарием к <a href=\"https://www.tiktok.com/@u/video/777\">видео</a>:\nhi\n❤️ 0" {
		t.Fatalf("quote = %q", got)
	}
}

// --- short links and reply threads ------------------------------------------

func TestTikTokCommentIDFromURL(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		wantOK    bool
		wantVideo string
		wantCID   string
	}{
		{
			name:      "web permalink",
			raw:       "https://www.tiktok.com/@u/video/111?comment_id=22&is_copy_url=1",
			wantOK:    true,
			wantVideo: "https://www.tiktok.com/@u/video/111",
			wantCID:   "22",
		},
		{
			name:      "app share permalink",
			raw:       "https://www.tiktok.com/@u/video/111?share_comment_id=33&share_app_id=1233",
			wantOK:    true,
			wantVideo: "https://www.tiktok.com/@u/video/111",
			wantCID:   "33",
		},
		{name: "plain video", raw: "https://www.tiktok.com/@u/video/111"},
		{name: "short link", raw: "https://vt.tiktok.com/ZSabc/"},
		{name: "non-video path", raw: "https://www.tiktok.com/@u?comment_id=9"},
		{name: "foreign host", raw: "https://tiktok.com.ru/x/video/1?comment_id=9"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			video, cid, ok := tiktokCommentIDFromURL(tc.raw)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if ok && (video != tc.wantVideo || cid != tc.wantCID) {
				t.Fatalf("video=%q cid=%q", video, cid)
			}
		})
	}
}

func TestIsTikTokShortLink(t *testing.T) {
	if !isTikTokShortLink("https://vt.tiktok.com/ZS9B6twKLCemh-cIAnX") {
		t.Fatal("vt link must be short")
	}
	if !isTikTokShortLink("https://vm.tiktok.com/ABCDEF/") {
		t.Fatal("vm link must be short")
	}
	if isTikTokShortLink("https://www.tiktok.com/@u/video/111?comment_id=1") {
		t.Fatal("canonical link is not short")
	}
}

func TestTikTokVideoID(t *testing.T) {
	if got := tiktokVideoID("https://www.tiktok.com/@romasrdk/video/7677856345864834325?x=1"); got != "7677856345864834325" {
		t.Fatalf("id = %q", got)
	}
	if got := tiktokVideoID("https://vt.tiktok.com/abc/"); got != "" {
		t.Fatalf("short link id = %q, want empty", got)
	}
}

func TestResolveTikTokURLFollowsRedirects(t *testing.T) {
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "video page")
	}))
	defer final.Close()
	hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, final.URL+"/@u/video/111?share_comment_id=42", http.StatusFound)
	}))
	defer hop.Close()

	got := resolveTikTokURL(context.Background(), &http.Client{}, hop.URL+"/ZSabc/")
	if got != final.URL+"/@u/video/111?share_comment_id=42" {
		t.Fatalf("resolved = %q", got)
	}
}

func TestFetchTikTokCommentScansReplyThreads(t *testing.T) {
	parent := ttComment("parent1", "author", "top comment")
	parent.ReplyTotal = 2
	stub, _ := withTikwmStub(t,
		map[string]string{
			"0": tikwmPage([]tikwmComment{parent}, 1, false),
		},
		map[string]string{
			"parent1:0": tikwmPage([]tikwmComment{ttComment("r1", "u1", "wrong"), ttComment("reply-target", "u2", "right one")}, 2, false),
		})
	got, err := fetchTikTokComment(context.Background(), srv0(), "https://www.tiktok.com/@u/video/111", "reply-target")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got.ID != "reply-target" || got.Text != "right one" {
		t.Fatalf("comment = %+v", got)
	}
	if stub.requestCount() != 2 {
		t.Fatalf("requests = %d, want 2 (list + one reply page)", stub.requestCount())
	}
	if !strings.Contains(stub.requests[1], "video_id=111") || !strings.Contains(stub.requests[1], "comment_id=parent1") {
		t.Fatalf("reply request = %q", stub.requests[1])
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestT1ResolveTikTokURLStopsAtCommentLocationWithoutFetchingFinalPage(t *testing.T) {
	// Simulate an SNI-filtered ISP: vt.tiktok.com returns 302 Location to
	// www.tiktok.com/@u/video/123?share_comment_id=999, and any attempt to
	// connect to www.tiktok.com fails with TLS EOF.
	var touchedFinal int
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "vt.tiktok.com":
				return &http.Response{
					StatusCode: http.StatusFound,
					Header: http.Header{
						"Location": {"https://www.tiktok.com/@user/video/7684162107142720800?share_comment_id=999&share_app_id=1233"},
					},
					Body:    http.NoBody,
					Request: r,
				}, nil
			case "www.tiktok.com":
				touchedFinal++
				return nil, errors.New("tls: unexpected EOF (SNI filtered)")
			default:
				return nil, fmt.Errorf("unexpected host %s", r.URL.Host)
			}
		}),
	}

	got := resolveTikTokURL(context.Background(), client, "https://vt.tiktok.com/ZSabc/")
	want := "https://www.tiktok.com/@user/video/7684162107142720800?share_comment_id=999&share_app_id=1233"
	if got != want {
		t.Fatalf("resolveTikTokURL = %q, want %q", got, want)
	}
	if touchedFinal != 0 {
		t.Fatalf("resolveTikTokURL contacted final www.tiktok.com page %d times, want 0", touchedFinal)
	}

	// Off-allowlist redirect Location must be rejected when using an allowlisted client.
	offHostClient := &http.Client{
		Transport: &safeRoundTripper{
			hostAllowed: isTikTokHost,
			base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header: http.Header{
						"Location": {"https://evil.example/@user/video/123?share_comment_id=999"},
					},
					Body:    http.NoBody,
					Request: r,
				}, nil
			}),
		},
	}
	if got := resolveTikTokURL(context.Background(), offHostClient, "https://vt.tiktok.com/ZSabc/"); got != "" {
		t.Fatalf("off-host redirect must be rejected, got %q", got)
	}

	// Multi-hop redirect through t.tiktok.com must succeed and stop at comment Location.
	multiHopClient := &http.Client{
		Transport: &safeRoundTripper{
			hostAllowed: isTikTokHost,
			base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Host {
				case "vt.tiktok.com":
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://t.tiktok.com/i18n/share/video/7684162107142720800"}},
						Body:       http.NoBody,
						Request:    r,
					}, nil
				case "t.tiktok.com":
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://www.tiktok.com/@u/video/7684162107142720800?share_comment_id=555"}},
						Body:       http.NoBody,
						Request:    r,
					}, nil
				default:
					return nil, fmt.Errorf("unexpected host %s", r.URL.Host)
				}
			}),
		},
	}
	if got := resolveTikTokURL(context.Background(), multiHopClient, "http://vt.tiktok.com/ZSabc/"); got != "https://www.tiktok.com/@u/video/7684162107142720800?share_comment_id=555" {
		t.Fatalf("multi-hop http->https resolve = %q", got)
	}
}

func TestT2ShortLinksSlashTAndMobileVAndPhotoComments(t *testing.T) {
	// /t/ short links must be detected as short links so comment redirects resolve.
	for _, u := range []string{
		"https://www.tiktok.com/t/ZT8abcdef/",
		"https://tiktok.com/t/ZT8abcdef",
		"https://m.tiktok.com/t/ZT8abcdef/",
	} {
		if !isTikTokShortLink(u) {
			t.Errorf("isTikTokShortLink(%q) = false, want true", u)
		}
	}

	// Single-label *.tiktok.com subdomains allowed, lookalike domains rejected.
	for _, h := range []string{"tiktok.com", "www.tiktok.com", "t.tiktok.com", "us.tiktok.com", "vt.tiktok.com"} {
		if !isTikTokHost(h) {
			t.Errorf("isTikTokHost(%q) = false, want true", h)
		}
	}
	for _, h := range []string{"eviltiktok.com", "tiktok.com.ru", "a.b.tiktok.com", "-bad.tiktok.com", ".tiktok.com"} {
		if isTikTokHost(h) {
			t.Errorf("isTikTokHost(%q) = true, want false", h)
		}
	}

	// Mobile /v/<id>.html and /photo/<id> comment links must extract videoURL + commentID + videoID.
	videoURL, cid, ok := tiktokCommentIDFromURL("https://m.tiktok.com/v/7684162107142720800.html?share_comment_id=42")
	if !ok || cid != "42" || tiktokVideoID(videoURL) != "7684162107142720800" {
		t.Fatalf("mobile /v/ comment = (%q, %q, %v), videoID=%q", videoURL, cid, ok, tiktokVideoID(videoURL))
	}

	photoURL, pcid, pok := tiktokCommentIDFromURL("https://www.tiktok.com/@u/photo/7684162107142720800?comment_id=99")
	if !pok || pcid != "99" || tiktokVideoID(photoURL) != "7684162107142720800" {
		t.Fatalf("photo comment = (%q, %q, %v), videoID=%q", photoURL, pcid, pok, tiktokVideoID(photoURL))
	}
}

func TestT4TikwmGetRetriesTransientRateLimit(t *testing.T) {
	var attempts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		switch attempts {
		case 1:
			_, _ = w.Write([]byte(`{"code":-1,"msg":"Free Api Limit: 1 request/second."}`))
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			_, _ = w.Write([]byte(tikwmPage([]tikwmComment{ttComment("42", "u", "ok")}, 1, false)))
		}
	}))
	defer srv.Close()
	prevHost, prevInterval, prevClient := tikwmAPIHost, tikwmMinInterval, tiktokCommentHTTPClient
	tikwmAPIHost, tikwmMinInterval, tiktokCommentHTTPClient = srv.URL, 0, srv.Client()
	t.Cleanup(func() { tikwmAPIHost, tikwmMinInterval, tiktokCommentHTTPClient = prevHost, prevInterval, prevClient })

	got, err := fetchTikTokComment(context.Background(), srv.Client(), "https://www.tiktok.com/@u/video/1", "42")
	if err != nil {
		t.Fatalf("fetchTikTokComment should retry transient -1/503, got err = %v", err)
	}
	if got.ID != "42" || attempts != 3 {
		t.Fatalf("got=%+v attempts=%d, want id=42 attempts=3", got, attempts)
	}
}

func TestT6ProcessTikTokCommentGivesVideoPostOwnBudget(t *testing.T) {
	// Simulate comment scan finishing right before fetch deadline expires:
	// postTikTokVideo must still receive an active context with sufficient remaining budget.
	origDownload := downloadTikTokVideo
	var dlDeadline time.Time
	var dlHasDeadline bool
	var dlErr error
	downloadTikTokVideo = func(ctx context.Context, _, workDir string) (string, error) {
		dlDeadline, dlHasDeadline = ctx.Deadline()
		dlErr = ctx.Err()
		p := filepath.Join(workDir, "video.mp4")
		if err := os.WriteFile(p, []byte("fake mp4"), 0o644); err != nil {
			return "", err
		}
		return p, nil
	}
	t.Cleanup(func() { downloadTikTokVideo = origDownload })

	prevFetchTO := tiktokCommentFetchTimeout
	tiktokCommentFetchTimeout = 150 * time.Millisecond
	t.Cleanup(func() { tiktokCommentFetchTimeout = prevFetchTO })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(110 * time.Millisecond)
		_, _ = w.Write([]byte(tikwmPage([]tikwmComment{ttComment("42", "u", "hi")}, 1, false)))
	}))
	defer srv.Close()
	prevHost, prevInterval, prevClient := tikwmAPIHost, tikwmMinInterval, tiktokCommentHTTPClient
	tikwmAPIHost, tikwmMinInterval, tiktokCommentHTTPClient = srv.URL, 0, srv.Client()
	t.Cleanup(func() { tikwmAPIHost, tikwmMinInterval, tiktokCommentHTTPClient = prevHost, prevInterval, prevClient })

	snd := newRecCommentSender()
	videos := &recVideoIndex{}
	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), nil, videos,
		ttCommentMsg(), "https://www.tiktok.com/@u/video/777", "42")

	if dlErr != nil {
		t.Fatalf("postTikTokVideo received cancelled/expired ctx: %v", dlErr)
	}
	if !dlHasDeadline || time.Until(dlDeadline) < 5*time.Second {
		t.Fatalf("postTikTokVideo must get its own generous deadline, has=%v remaining=%v", dlHasDeadline, time.Until(dlDeadline))
	}
	if len(snd.Videos) != 1 || len(snd.Messages) != 1 || snd.Messages[0].ReplyParameters == nil || snd.Messages[0].ReplyParameters.MessageID != 501 {
		t.Fatalf("expected video + reply, videos=%d messages=%+v", len(snd.Videos), snd.Messages)
	}
}
