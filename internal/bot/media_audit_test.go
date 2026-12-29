package bot

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/domain/summarize"
	"github.com/veschin/bidlobot/internal/shared"
	"github.com/veschin/bidlobot/internal/storage"
	"github.com/veschin/bidlobot/internal/testutil"
)

func TestM1ProductionClientsBlockLoopbackAndHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("secret-internal"))
	}))
	defer srv.Close()

	for name, client := range map[string]*http.Client{
		"tiktokCommentHTTPClient": tiktokCommentHTTPClient,
		"xpostHTTPClient":         xpostHTTPClient,
		"spotifyHTTPClient":       spotifyHTTPClient,
	} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("%s reached loopback HTTP server %s without SSRF rejection", name, srv.URL)
		}
	}
}

func TestM5TruncateUTF16SmallLimits(t *testing.T) {
	for _, limit := range []int{1, 2, 3} {
		got := truncateUTF16("hello world", limit)
		if utf16Len(got) > limit {
			t.Fatalf("truncateUTF16(%q, %d) = %q (%d UTF-16 units) exceeds limit", "hello world", limit, got, utf16Len(got))
		}
	}
}

func TestM8ComposeSummaryMessageStaysWithin4096UTF16AfterDefuse(t *testing.T) {
	// 3400 '@' runes would double to 6800 UTF-16 units if defused after truncation.
	body := strings.Repeat("@", 3400)
	meta := summarize.Meta{
		Included: 10,
		From:     time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC),
		To:       time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC),
	}
	got := composeSummaryMessage(body, meta, "admin", nil)
	if u := utf16Len(got); u > telegoTextLimit {
		t.Fatalf("composeSummaryMessage length = %d UTF-16 units, exceeds %d", u, telegoTextLimit)
	}
	if strings.Contains(got, "@admin") {
		t.Fatalf("composeSummaryMessage leaked raw @mention")
	}
}

func TestM8RepostCaptionCappedAt1024UTF16AndDefusesMentions(t *testing.T) {
	raw := "@everyone " + strings.Repeat("Привет & <мир>! ", 120)
	got := repostCaption("alice", "Alice", raw)
	if u := utf16Len(got); u > telegoCaptionLimit {
		t.Fatalf("repostCaption length = %d UTF-16 units, exceeds %d", u, telegoCaptionLimit)
	}
	if strings.Contains(got, "@everyone") {
		t.Fatalf("repostCaption leaked raw @everyone mention: %q", got)
	}
}

func TestM9TikTokDecisionRejectsEmbeddedHostUserinfoAndEmptyPath(t *testing.T) {
	bad := []string{
		"https://evil.com/tiktok.com/@user/video/123",
		"https://evil.com?next=tiktok.com/@user/video/123",
		"https://user:pass@www.tiktok.com/@user/video/123",
		"https://www.tiktok.com/",
		"tiktok.com",
	}
	for _, text := range bad {
		if act, u := tiktokDecision(ttTestMessage(text)); act {
			t.Errorf("tiktokDecision(%q) unexpectedly matched %q", text, u)
		}
	}
}

func TestM9YouTubeSanitizerSkipsCodeAndPreAndEmbeddedURL(t *testing.T) {
	// Embedded YouTube domain inside another URL's path must NOT be rewritten.
	embedded := "https://evil.example/youtu.be/dQw4w9WgXcQ?si=abc"
	got, _, changed, err := SanitizeMessageText(embedded, nil)
	if err != nil {
		t.Fatal(err)
	}
	if changed || got != embedded {
		t.Fatalf("embedded URL mutated: got=%q changed=%v", got, changed)
	}

	// YouTube URL inside a `code` or `pre` entity must NOT be mutated.
	codeText := "run: https://youtu.be/dQw4w9WgXcQ?si=abc"
	ents := []telego.MessageEntity{{Type: "code", Offset: 5, Length: len(codeText) - 5}}
	got, _, changed, err = SanitizeMessageText(codeText, ents)
	if err != nil {
		t.Fatal(err)
	}
	if changed || got != codeText {
		t.Fatalf("code-span URL mutated: got=%q changed=%v", got, changed)
	}

	preEnts := []telego.MessageEntity{{Type: "pre", Offset: 0, Length: len(codeText)}}
	got, _, changed, err = SanitizeMessageText(codeText, preEnts)
	if err != nil {
		t.Fatal(err)
	}
	if changed || got != codeText {
		t.Fatalf("pre-span URL mutated: got=%q changed=%v", got, changed)
	}
}

func TestM1DisallowedIPsAndAllowlistEnforcement(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1",
		"::1", "::", "fc00::1", "fe80::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
	}
	for _, s := range blocked {
		if !isDisallowedIP(netip.MustParseAddr(s)) {
			t.Errorf("isDisallowedIP(%s) = false, want true", s)
		}
	}
	allowed := []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"}
	for _, s := range allowed {
		if isDisallowedIP(netip.MustParseAddr(s)) {
			t.Errorf("isDisallowedIP(%s) = true, want false", s)
		}
	}

	// xpostHTTPClient must reject off-allowlist host, userinfo, and literal loopback before dialing.
	for _, raw := range []string{
		"https://evil.example/status/1",
		"https://127.0.0.1/status/1",
		"https://user:pass@api.fxtwitter.com/u/status/1",
		"http://api.fxtwitter.com/u/status/1",
	} {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, raw, nil)
		if resp, err := xpostHTTPClient.Do(req); err == nil {
			resp.Body.Close()
			t.Errorf("xpostHTTPClient allowed %q", raw)
		}
	}
}

func TestM2FlushConcurrencyDemotedAdminAndPermanentDrop(t *testing.T) {
	store, err := storage.NewBoltStore(filepath.Join(t.TempDir(), "flush.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	q := storage.NewDeferredRepo(store.DB())
	api := testutil.NewMockAPI()
	// User 500 is NOT in AdminIDs -> demoted admin!
	admins := shared.NewAdminCache(api, 999, testLogger())
	sumBuf := summarize.NewBuffer(summarize.BufferConfig{MaxPerChat: 100})
	sumSvc := summarize.NewService(sumBuf, nil, summarize.Config{}, testLogger())

	a := &App{
		sender:          api,
		log:             testLogger(),
		deferredQ:       q,
		adminCache:      admins,
		summarize:       sumSvc,
		summarizeSender: api,
	}

	// Concurrent flush for same user must be rejected.
	if !a.tryStartFlush(500) {
		t.Fatal("first tryStartFlush must succeed")
	}
	msg := telego.Message{
		MessageID:       10,
		MessageThreadID: 17,
		Chat:            telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup},
		From:            &telego.User{ID: 500, Username: "alice"},
		Text:            "/flush",
	}
	if err := a.handleFlush(nil, msg); err != nil {
		t.Fatal(err)
	}
	last := api.LastMessage()
	if last == nil || !strings.Contains(last.Text, "уже запущена") {
		t.Fatalf("concurrent /flush did not return busy reply: %+v", last)
	}
	a.finishFlush(500)

	// Enqueue 3 permanent-drop jobs: demoted summarize, corrupt tiktok JSON, unknown type.
	sumPayload, _ := json.Marshal(storage.SummarizePayload{N: 10, PlaceholderID: 5, Requester: "alice"})
	for _, job := range []storage.DeferredJob{
		{UserID: 500, Type: storage.DeferredSummarize, ChatID: -100123, MessageID: 1, Payload: sumPayload, CreatedAt: time.Now().UTC()},
		{UserID: 500, Type: storage.DeferredTikTok, ChatID: -100123, MessageID: 2, Payload: []byte(`"not-an-object"`), CreatedAt: time.Now().UTC()},
		{UserID: 500, Type: "unknown_future_type", ChatID: -100123, MessageID: 3, Payload: []byte("{}"), CreatedAt: time.Now().UTC()},
	} {
		if err := q.Enqueue(context.Background(), job); err != nil {
			t.Fatal(err)
		}
	}

	jobs, err := q.ListByUser(context.Background(), 500)
	if err != nil || len(jobs) != 3 {
		t.Fatalf("ListByUser = %d, err=%v", len(jobs), err)
	}
	a.flushDeferredJobs(500, -100123, 17, jobs)

	rem, err := q.ListByUser(context.Background(), 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(rem) != 0 {
		t.Fatalf("expected all 3 permanent jobs dropped, %d remain", len(rem))
	}
	if got := api.LastMessage(); got == nil || !strings.Contains(got.Text, "отброшено 3") {
		t.Fatalf("flush report missing dropped count: %+v", got)
	}
}

func TestM3TikTokSlotOverflowQueuesToDeferred(t *testing.T) {
	// Fill both TikTok concurrency slots.
	ttSlot <- struct{}{}
	ttSlot <- struct{}{}
	defer func() {
		<-ttSlot
		<-ttSlot
	}()

	q := newSigQueue()
	a := &App{sender: &recordMessageSender{}, log: testLogger(), deferredQ: q}
	group := &th.HandlerGroup{}
	group.Use(tiktokReposter(a))

	msg := ttTestMessage("https://www.tiktok.com/@user/video/123456789")
	if err := group.HandleUpdate(context.Background(), nil, telego.Update{UpdateID: 1, Message: msg}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-q.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("busy ttSlot must enqueue overflow link to deferred queue")
	}
	jobs := q.queued()
	if len(jobs) != 1 || jobs[0].Type != storage.DeferredTikTok {
		t.Fatalf("expected 1 deferred tiktok job, got %+v", jobs)
	}
}

func TestM4TikTokCommentNoDoubleEscapeAndPlainXPostDisplay(t *testing.T) {
	_, srv := withTikwmStub(t, map[string]string{
		"0": tikwmPage([]tikwmComment{ttComment("42", "author", "ping @boss & <tag>")}, 1, false),
	}, nil)
	snd := &recYTSender{}
	msg := ttCommentMsg()
	msg.From = &telego.User{ID: 200, FirstName: "Tom & Jerry"}
	msg.MessageThreadID = 17

	processTikTokComment(context.Background(), snd, discardLogger(), srv.Client(), nil, nil,
		msg, "https://www.tiktok.com/@u/video/777", "42")

	if len(snd.Messages) != 1 {
		t.Fatalf("expected 1 quote message, got %d", len(snd.Messages))
	}
	got := snd.Messages[0]
	if got.MessageThreadID != 17 {
		t.Fatalf("comment quote thread = %d, want 17", got.MessageThreadID)
	}
	if strings.Contains(got.Text, "&amp;amp;") {
		t.Fatalf("comment quote double-escaped sharer: %q", got.Text)
	}
	if !strings.Contains(got.Text, "<b>Tom &amp; Jerry</b>") {
		t.Fatalf("comment quote missing single-escaped sharer: %q", got.Text)
	}
	if strings.Contains(got.Text, "@boss") {
		t.Fatalf("comment quote leaked raw @boss mention: %q", got.Text)
	}

	if gotPlain := plainUserDisplay("", "Tom & @Jerry"); gotPlain != "Tom & @\u2060Jerry" {
		t.Fatalf("plainUserDisplay = %q, want %q", gotPlain, "Tom & @\u2060Jerry")
	}
}

func TestM5BuildXPostItemsSkipsVideosWhenAlbumFull(t *testing.T) {
	media, requested := xpostMediaServer(t)
	client := xpostInsecureClient()
	photos := make([]string, xpostMaxAlbumItems)
	for i := range photos {
		photos[i] = media.URL + "/p.jpg"
	}
	tweet := &xpostResolvedTweet{
		PhotoURLs: photos,
		Videos: []xpostVideo{{
			URL:      media.URL + "/should-not-download.mp4",
			Duration: 5,
			Formats:  []xpostFormat{{URL: media.URL + "/should-not-download.mp4", Bitrate: 1000, Container: "mp4"}},
		}},
	}
	items, closers := buildXPostItems(context.Background(), client, discardLogger(), t.TempDir(), ytTestMessage(""), tweet)
	for _, f := range closers {
		f.Close()
	}
	if len(items) != xpostMaxAlbumItems {
		t.Fatalf("items = %d, want %d", len(items), xpostMaxAlbumItems)
	}
	if len(*requested) != 0 {
		t.Fatalf("video was downloaded even though album was already full: %v", *requested)
	}
}

func TestM7ThreadIDAndM8CommentAlbumAndCaptionCaps(t *testing.T) {
	// Caption limit for media comment (1024 UTF-16).
	longText := strings.Repeat("@user Привет & <мир> ", 120)
	cap1024 := tiktokCommentCaptionLimit("alice", longText, 42, "https://www.tiktok.com/@u/video/1", telegoCaptionLimit)
	if u := utf16Len(cap1024); u > telegoCaptionLimit {
		t.Fatalf("tiktokCommentCaptionLimit(1024) = %d UTF-16 units", u)
	}
	if strings.Contains(cap1024, "@user") {
		t.Fatalf("tiktokCommentCaptionLimit leaked @user")
	}

	// Album >10 images capped at 10 and preserves MessageThreadID.
	snd := &recYTSender{}
	imgs := make([]string, 12)
	for i := range imgs {
		imgs[i] = "https://cdn.example/img.jpg"
	}
	if _, err := sendCommentAlbum(context.Background(), snd, -100123, 17, "cap", imgs, 0); err != nil {
		t.Fatal(err)
	}
	if len(snd.MediaGroups) != 1 || len(snd.MediaGroups[0].Media) != xpostMaxAlbumItems {
		t.Fatalf("expected album capped to %d items, got %+v", xpostMaxAlbumItems, snd.MediaGroups)
	}
	if snd.MediaGroups[0].MessageThreadID != 17 {
		t.Fatalf("album MessageThreadID = %d, want 17", snd.MediaGroups[0].MessageThreadID)
	}
}

func TestM10OversizedVideoDropsWithoutYtDlpAndZeroIDKeepsOriginal(t *testing.T) {
	withTikwmMediaServer(t, func(w http.ResponseWriter, r *http.Request, base string) {
		if r.URL.Path == tikwmPathVideo {
			_, _ = w.Write([]byte(ttMediaJSON(base+"/v.mp4", maxVideoSize+1)))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	dlp := stubYtDlp(t, func(string, string) (string, error) {
		return "", errors.New("yt-dlp must not run after mirror reports >50MiB")
	})

	snd := &recYTSender{}
	err := tryTikTokExport(context.Background(), snd, discardLogger(), nil, nil,
		-100123, 42, 17, 200, "https://www.tiktok.com/@u/video/1", "alice", "Alice", "cap")
	if err != nil {
		t.Fatalf("tryTikTokExport on >50MiB must drop job (return nil), got %v", err)
	}
	if dlp.Load() != 0 {
		t.Fatalf("yt-dlp called %d times on >50MiB mirror rejection, want 0", dlp.Load())
	}
	if len(snd.Messages) != 1 || snd.Messages[0].MessageThreadID != 17 {
		t.Fatalf("expected decline in thread 17, got %+v", snd.Messages)
	}

	// Oversized file in tryInstagramExport must also drop (return nil).
	origIG := igDownload
	igDownload = func(_ context.Context, _ InstagramDownloadOptions, _, workDir string) (string, error) {
		p := filepath.Join(workDir, "big.mp4")
		f, err := os.Create(p)
		if err != nil {
			return "", err
		}
		if err := f.Truncate(maxVideoSize + 1); err != nil {
			f.Close()
			return "", err
		}
		f.Close()
		return p, nil
	}
	defer func() { igDownload = origIG }()
	sndIG := &recYTSender{}
	if err := tryInstagramExport(context.Background(), sndIG, discardLogger(), nil,
		InstagramDownloadOptions{}, -100123, 42, 17, 200, "https://www.instagram.com/reel/abc/", "alice", "Alice", "cap"); err != nil {
		t.Fatalf("tryInstagramExport on >50MiB must drop job (return nil), got %v", err)
	}
	if len(sndIG.Messages) != 1 || sndIG.Messages[0].MessageThreadID != 17 {
		t.Fatalf("expected IG decline in thread 17, got %+v", sndIG.Messages)
	}
}

type zeroIDSender struct {
	recYTSender
}

func (z *zeroIDSender) SendVideo(_ context.Context, p *telego.SendVideoParams) (*telego.Message, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.Videos = append(z.Videos, p)
	return &telego.Message{MessageID: 0}, nil
}

type multiClaimAPI struct {
	*testutil.MockAPI
	rec *recYTSender
}

func (m multiClaimAPI) SendMessage(ctx context.Context, p *telego.SendMessageParams) (*telego.Message, error) {
	return m.rec.SendMessage(ctx, p)
}
func (m multiClaimAPI) CopyMessage(ctx context.Context, p *telego.CopyMessageParams) (*telego.MessageID, error) {
	return m.rec.CopyMessage(ctx, p)
}
func (m multiClaimAPI) CopyMessages(ctx context.Context, p *telego.CopyMessagesParams) ([]telego.MessageID, error) {
	return m.rec.CopyMessages(ctx, p)
}
func (m multiClaimAPI) DeleteMessage(ctx context.Context, p *telego.DeleteMessageParams) error {
	return m.rec.DeleteMessage(ctx, p)
}
func (m multiClaimAPI) SendPhoto(ctx context.Context, p *telego.SendPhotoParams) (*telego.Message, error) {
	return m.rec.SendPhoto(ctx, p)
}
func (m multiClaimAPI) SendVideo(ctx context.Context, p *telego.SendVideoParams) (*telego.Message, error) {
	return m.rec.SendVideo(ctx, p)
}
func (m multiClaimAPI) SendAudio(ctx context.Context, p *telego.SendAudioParams) (*telego.Message, error) {
	return m.rec.SendAudio(ctx, p)
}
func (m multiClaimAPI) SendAnimation(ctx context.Context, p *telego.SendAnimationParams) (*telego.Message, error) {
	return m.rec.SendAnimation(ctx, p)
}
func (m multiClaimAPI) SendDocument(ctx context.Context, p *telego.SendDocumentParams) (*telego.Message, error) {
	return m.rec.SendDocument(ctx, p)
}
func (m multiClaimAPI) SendMediaGroup(ctx context.Context, p *telego.SendMediaGroupParams) ([]telego.Message, error) {
	return m.rec.SendMediaGroup(ctx, p)
}

func TestM11MultiPlatformClaimGuardAndZeroIDAndTikwmPaceCancel(t *testing.T) {
	// Zero message ID from SendVideo must NOT delete the original.
	p := filepath.Join(t.TempDir(), "ok.mp4")
	if err := os.WriteFile(p, []byte("mp4"), 0o600); err != nil {
		t.Fatal(err)
	}
	zs := &zeroIDSender{}
	_, out, err := repostVideoTail(context.Background(), zs, discardLogger(), nil,
		&telego.User{ID: 1}, -100123, 42, 17, p, "cap", "test")
	if err == nil || out != repostTransient {
		t.Fatalf("zero message ID must return transient error, got out=%v err=%v", out, err)
	}
	if len(zs.Deletes) != 0 {
		t.Fatalf("original deleted despite zero message ID")
	}

	// tikwmPace must exit promptly when ctx is cancelled.
	prevInt := tikwmMinInterval
	tikwmMinInterval = 10 * time.Second
	tikwmMu.Lock()
	tikwmLast = time.Now()
	tikwmMu.Unlock()
	t.Cleanup(func() { tikwmMinInterval = prevInt })
	cctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := tikwmPace(cctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("tikwmPace ignored cancelled context: %v", err)
	}

	// Multi-platform message (YouTube ?si= + TikTok) must be claimed only once.
	snd := &recYTSender{}
	q := newSigQueue()
	ttSlot <- struct{}{}
	ttSlot <- struct{}{}
	defer func() {
		<-ttSlot
		<-ttSlot
	}()
	a := &App{sender: multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: snd}, log: discardLogger(), deferredQ: q}
	group := &th.HandlerGroup{}
	group.Use(contentClaimMiddleware())
	group.Use(youtubeSanitizer(a))
	group.Use(tiktokReposter(a))
	msg := ytTestMessage("https://youtu.be/dQw4w9WgXcQ?si=abc https://www.tiktok.com/@u/video/123")
	if err := group.HandleUpdate(context.Background(), nil, telego.Update{UpdateID: 1, Message: msg}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if len(snd.Messages) != 1 {
		t.Fatalf("expected YouTube sanitizer to claim and send 1 copy, got %d", len(snd.Messages))
	}
	if len(q.queued()) != 0 {
		t.Fatalf("TikTok middleware must NOT also claim a message already claimed by YouTube; queued=%d", len(q.queued()))
	}
}

func TestM1SafeDialContextAndCheckRedirect(t *testing.T) {
	// Exercise safeDialContext directly (loopback literal + localhost DNS).
	for _, addr := range []string{"127.0.0.1:80", "[::1]:443", "10.0.0.1:80", "169.254.169.254:80", "localhost:80"} {
		conn, err := safeDialContext(context.Background(), "tcp", addr)
		if err == nil {
			conn.Close()
			t.Fatalf("safeDialContext(%q) succeeded, want SSRF rejection", addr)
		}
		if !strings.Contains(err.Error(), "ssrf:") {
			t.Fatalf("safeDialContext(%q) error = %v, want ssrf rejection", addr, err)
		}
	}

	// Exercise CheckRedirect directly on tiktokShortlinkHTTPClient.
	allowedReq, _ := http.NewRequest(http.MethodGet, "https://www.tiktok.com/@u/video/123", nil)
	if err := tiktokShortlinkHTTPClient.CheckRedirect(allowedReq, []*http.Request{allowedReq}); err != nil {
		t.Fatalf("valid TikTok redirect rejected: %v", err)
	}
	offHostReq, _ := http.NewRequest(http.MethodGet, "https://evil.example/@u/video/123", nil)
	if err := tiktokShortlinkHTTPClient.CheckRedirect(offHostReq, []*http.Request{allowedReq}); err == nil {
		t.Fatal("off-allowlist redirect to evil.example must be rejected")
	}
	httpDowngradeReq, _ := http.NewRequest(http.MethodGet, "http://www.tiktok.com/@u/video/123", nil)
	if err := tiktokShortlinkHTTPClient.CheckRedirect(httpDowngradeReq, []*http.Request{allowedReq}); err == nil {
		t.Fatal("HTTP downgrade redirect must be rejected")
	}
	via10 := make([]*http.Request, 10)
	if err := tiktokShortlinkHTTPClient.CheckRedirect(allowedReq, via10); err == nil {
		t.Fatal("redirect depth >= 10 must be rejected")
	}
}

func TestM5MaterializeXPostFDClosure(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.jpg":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("jpeg-bytes"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Route allowed twimg host to the local TLS server via transport.
	client := srv.Client()
	tr := client.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	client.Transport = tr

	workDir := t.TempDir()
	// Single-item materialization returns a closable *os.File.
	item := &telego.InputMediaPhoto{Type: telego.MediaTypePhoto, Media: telego.InputFile{URL: "https://pbs.twimg.com/ok.jpg"}}
	_, closer, ok := materializeXPostItem(context.Background(), client, workDir, item)
	if !ok || closer == nil {
		t.Fatal("materializeXPostItem expected ok=true and non-nil closer")
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("closer.Close: %v", err)
	}
	if _, err := closer.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("expected closed file after Close, got err=%v", err)
	}

	// Partial album failure must close already-opened item 0 FD (zero FD leak).
	fdCount := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			return -1
		}
		return len(entries)
	}
	before := fdCount()
	items := []telego.InputMedia{
		&telego.InputMediaPhoto{Type: telego.MediaTypePhoto, Media: telego.InputFile{URL: "https://pbs.twimg.com/ok.jpg"}},
		&telego.InputMediaPhoto{Type: telego.MediaTypePhoto, Media: telego.InputFile{URL: "https://pbs.twimg.com/missing.jpg"}},
	}
	local, closers, ok := materializeXPostItems(context.Background(), client, workDir, items)
	if ok || local != nil || closers != nil {
		t.Fatalf("expected partial failure to return nil/false, got ok=%v len=%d closers=%d", ok, len(local), len(closers))
	}
	if before >= 0 {
		if after := fdCount(); after > before {
			t.Fatalf("FD leak on partial materializeXPostItems failure: before=%d after=%d", before, after)
		}
	}
}

func TestM6FFprobeTimeoutOnHangingBinary(t *testing.T) {
	binDir := t.TempDir()
	stub := filepath.Join(binDir, "ffprobe")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	prevTO := ffprobeTimeout
	ffprobeTimeout = 120 * time.Millisecond
	t.Cleanup(func() { ffprobeTimeout = prevTO })

	start := time.Now()
	got := defaultFFprobeHasAudio("-weird-leading-dash.mp4")
	elapsed := time.Since(start)
	if !got {
		t.Fatal("timed-out ffprobe should degrade open (true)")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("ffprobe did not time out within budget: elapsed=%v", elapsed)
	}
}

type evictingPlaceholderAPI struct {
	*testutil.MockAPI
	onSend func()
}

func (e *evictingPlaceholderAPI) SendMessage(ctx context.Context, p *telego.SendMessageParams) (*telego.Message, error) {
	if e.onSend != nil {
		e.onSend()
	}
	return e.MockAPI.SendMessage(ctx, p)
}

func TestM10HandleSummarizeDoesNotEnqueueNoMessagesOrCanceled(t *testing.T) {
	if shouldEnqueueSummarizeRetry(summarize.ErrNoMessages) {
		t.Fatal("ErrNoMessages must not be enqueued")
	}
	if shouldEnqueueSummarizeRetry(context.Canceled) {
		t.Fatal("context.Canceled must not be enqueued")
	}
	if !shouldEnqueueSummarizeRetry(summarize.ErrProviderFailure) {
		t.Fatal("transient ErrProviderFailure should be enqueued")
	}

	// End-to-end handleSummarize: chat's window is LRU-evicted while the
	// placeholder is being sent, so Available()>0 passes and Summarize
	// returns real summarize.ErrNoMessages without queuing a deferred job.
	baseAPI := testutil.NewMockAPI()
	const chatID int64 = -100777
	baseAPI.AdminIDs[storage.AbsChatID(chatID)] = []int64{42}
	admins := shared.NewAdminCache(baseAPI, 999, testLogger())
	buf := summarize.NewBuffer(summarize.BufferConfig{MaxPerChat: 10, MaxChats: 1})
	buf.Record(storage.AbsChatID(chatID), summarize.Entry{
		MsgID: 1, UserID: 10, Name: "u", TS: time.Now().UTC(),
		Text: "short message",
	})
	svc := summarize.NewService(buf, nil, summarize.Config{}, testLogger())
	var wg sync.WaitGroup
	svc.AttachWaitGroup(&wg)
	q := newSigQueue()
	evictAPI := &evictingPlaceholderAPI{
		MockAPI: baseAPI,
		onSend: func() {
			buf.Record(storage.AbsChatID(chatID)+1, summarize.Entry{
				MsgID: 2, UserID: 11, Name: "other", TS: time.Now().UTC(), Text: "evict",
			})
		},
	}
	a := &App{
		sender:          baseAPI,
		log:             testLogger(),
		adminCache:      admins,
		summarize:       svc,
		summarizeSender: evictAPI,
		deferredQ:       q,
	}
	msg := telego.Message{
		MessageID:       5,
		MessageThreadID: 17,
		Chat:            telego.Chat{ID: chatID, Type: telego.ChatTypeSupergroup},
		From:            &telego.User{ID: 42, Username: "admin"},
		Text:            "/summarize 10",
	}
	if err := a.handleSummarize(nil, msg); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if got := q.queued(); len(got) != 0 {
		t.Fatalf("ErrNoMessages inside handleSummarize enqueued %d deferred job(s), want 0", len(got))
	}
	// Verify placeholder was edited with the empty-window message (not a panic).
	edited := false
	for _, c := range baseAPI.Calls {
		if c.Method == "EditMessageText" {
			edited = true
		}
	}
	if !edited {
		t.Fatal("expected handleSummarize to edit placeholder cleanly on ErrNoMessages")
	}
}

type zeroCommentAndXPostSender struct {
	recYTSender
}

func (z *zeroCommentAndXPostSender) SendMessage(_ context.Context, p *telego.SendMessageParams) (*telego.Message, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.Messages = append(z.Messages, p)
	return &telego.Message{MessageID: 0}, nil
}
func (z *zeroCommentAndXPostSender) SendPhoto(_ context.Context, p *telego.SendPhotoParams) (*telego.Message, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.Photos = append(z.Photos, p)
	return nil, nil
}
func (z *zeroCommentAndXPostSender) SendMediaGroup(_ context.Context, p *telego.SendMediaGroupParams) ([]telego.Message, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.MediaGroups = append(z.MediaGroups, p)
	return nil, nil
}

func TestM11ZeroMessageIDGuardsInCommentAndXPostAndCooldownThreadID(t *testing.T) {
	zs := &zeroCommentAndXPostSender{}
	if _, err := sendTikTokComment(context.Background(), zs, nil, t.TempDir(), -100123, 17, "cap", nil, 0); err == nil {
		t.Fatal("sendTikTokComment text with MessageID=0 must return error")
	}
	if _, err := sendCommentAlbum(context.Background(), zs, -100123, 17, "cap", []string{"https://a/1.jpg", "https://a/2.jpg"}, 0); err == nil {
		t.Fatal("sendCommentAlbum empty slice must return error")
	}
	if _, err := sendXPostMessage(context.Background(), zs, nil, t.TempDir(), -100123, 17, "cap", nil); err == nil {
		t.Fatal("sendXPostMessage text with MessageID=0 must return error")
	}
	if _, err := sendXPostSingle(context.Background(), zs, -100123, 17, "cap", &telego.InputMediaPhoto{Media: telego.InputFile{URL: "https://a/1.jpg"}}); err == nil {
		t.Fatal("sendXPostSingle nil response must return error")
	}

	// Whole-class M7: gateMsg cooldown notice preserves MessageThreadID.
	snd := &recYTSender{}
	a := &App{
		sender:   multiClaimAPI{MockAPI: testutil.NewMockAPI(), rec: snd},
		cooldown: newCooldown(),
		log:      testLogger(),
	}
	wrapped := a.gateMsg("flush", time.Minute, func(_ *th.Context, _ telego.Message) error { return nil })
	msg := telego.Message{
		MessageID:       10,
		MessageThreadID: 17,
		Chat:            telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup},
		From:            &telego.User{ID: 7},
	}
	_ = wrapped(&th.Context{}, msg)
	_ = wrapped(&th.Context{}, msg)
	if len(snd.Messages) != 1 || snd.Messages[0].MessageThreadID != 17 {
		t.Fatalf("cooldown notice did not preserve MessageThreadID 17: %+v", snd.Messages)
	}
}

func TestT5SafeDialControlBlocksPrivateAllowsPublic(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:443", "[::1]:443", "10.0.0.5:443", "192.168.0.1:443", "100.64.0.1:443", "169.254.169.254:80"} {
		err := safeDialControl("tcp4", addr, nil)
		if err == nil || !strings.Contains(err.Error(), "ssrf:") {
			t.Fatalf("safeDialControl(%q) = %v, want ssrf error", addr, err)
		}
	}
	for _, addr := range []string{"8.8.8.8:443", "1.1.1.1:443", "[2606:4700:4700::1111]:443"} {
		if err := safeDialControl("tcp", addr, nil); err != nil {
			t.Fatalf("safeDialControl(%q) = %v, want nil", addr, err)
		}
	}
}
