package tgclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
	"github.com/mymmrac/telego/telegoutil"

	"github.com/veschin/bidlobot/internal/shared/ratelimit"
	"github.com/veschin/bidlobot/internal/shared/retry"
)

// fakeMigrator records invocations.
type fakeMigrator struct {
	mu    sync.Mutex
	calls []migrationCall
	err   error
}

type migrationCall struct {
	OldAbs, NewAbs int64
}

func (f *fakeMigrator) MigrateChatID(_ context.Context, oldAbs, newAbs int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, migrationCall{oldAbs, newAbs})
	return f.err
}

type fakeAdmin struct {
	mu          sync.Mutex
	invalidated []int64
}

func (f *fakeAdmin) Invalidate(absChatID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidated = append(f.invalidated, absChatID)
}

func newClientForRunWrite(t *testing.T) (*Client, *fakeMigrator, *fakeAdmin, *ratelimit.Limiter) {
	t.Helper()
	limiter := ratelimit.New(ratelimit.Config{
		Rate:           1 * time.Millisecond,
		QueueCapacity:  16,
		IdleTimeout:    100 * time.Millisecond,
		ReaperInterval: 50 * time.Millisecond,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(func() { limiter.Close() })
	mig := &fakeMigrator{}
	adm := &fakeAdmin{}
	c := &Client{
		bot:         nil, // unused in runWrite tests
		limiter:     limiter,
		retryPolicy: retry.Policy{Sleep: func(ctx context.Context, d time.Duration) error { return nil }, Jitter: func(d time.Duration) time.Duration { return d }},
		migrator:    mig,
		admin:       adm,
		log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return c, mig, adm, limiter
}

// newClientWithCaller builds a Client whose bot talks to caller instead
// of the Bot API, so a test drives the real telego upload path.
func newClientWithCaller(t *testing.T, caller telegoapi.Caller) *Client {
	t.Helper()
	// 35 characters after the colon: telego validates the token shape.
	bot, err := telego.NewBot("123456:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsawX", telego.WithAPICaller(caller))
	if err != nil {
		t.Fatalf("new bot: %v", err)
	}

	limiter := ratelimit.New(ratelimit.Config{
		Rate:           1 * time.Millisecond,
		QueueCapacity:  16,
		IdleTimeout:    100 * time.Millisecond,
		ReaperInterval: 50 * time.Millisecond,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(limiter.Close)

	c, err := New(Config{
		Bot:     bot,
		Limiter: limiter,
		RetryPolicy: retry.Policy{
			Sleep:  func(context.Context, time.Duration) error { return nil },
			Jitter: func(d time.Duration) time.Duration { return d },
		},
		Migrator: &fakeMigrator{},
		Admin:    &fakeAdmin{},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return c
}

func apiErr(code int, ra int) error {
	e := &telegoapi.Error{Description: "x", ErrorCode: code}
	if ra > 0 {
		e.Parameters = &telegoapi.ResponseParameters{RetryAfter: ra}
	}
	return fmt.Errorf("api: %w", e)
}

func migrateErr(newSigned int64) error {
	e := &telegoapi.Error{
		Description: "Bad Request: group chat was upgraded to a supergroup",
		ErrorCode:   400,
		Parameters:  &telegoapi.ResponseParameters{MigrateToChatID: newSigned},
	}
	return fmt.Errorf("api: %w", e)
}

// TestRunWrite_NoMigrationSimplePass verifies the happy path with no
// migration needed.
func TestRunWrite_NoMigrationSimplePass(t *testing.T) {
	c, mig, adm, _ := newClientForRunWrite(t)

	calls := 0
	err := c.runWrite(context.Background(), -1001, "test",
		func(ctx context.Context) error {
			calls++
			return nil
		},
		func(newSigned int64) { t.Fatalf("migrate not expected, got new=%d", newSigned) },
	)
	if err != nil {
		t.Fatalf("got %v", err)
	}
	if calls != 1 {
		t.Errorf("expected 1 call, got %d", calls)
	}
	if len(mig.calls) != 0 {
		t.Errorf("expected no migrate calls, got %v", mig.calls)
	}
	if len(adm.invalidated) != 0 {
		t.Errorf("expected no admin invalidations, got %v", adm.invalidated)
	}
}

// TestRunWrite_MigrationRetriesWithNewID confirms the full flow:
// 1. first send returns 400 with migrate_to_chat_id
// 2. migrator runs with abs(old) -> abs(new)
// 3. admin cache invalidated for abs(old)
// 4. send retries with new chat id and succeeds
func TestRunWrite_MigrationRetriesWithNewID(t *testing.T) {
	c, mig, adm, _ := newClientForRunWrite(t)

	const oldSigned = int64(-1001234567890)
	const newSigned = int64(-1009876543210)
	currentChatID := oldSigned
	calls := 0

	err := c.runWrite(context.Background(), currentChatID, "sendMessage",
		func(ctx context.Context) error {
			calls++
			if currentChatID == oldSigned {
				return migrateErr(newSigned)
			}
			return nil
		},
		func(updated int64) { currentChatID = updated },
	)
	if err != nil {
		t.Fatalf("expected success after migration, got %v", err)
	}
	if calls != 2 {
		t.Errorf("expected 2 send calls, got %d", calls)
	}
	if len(mig.calls) != 1 {
		t.Fatalf("expected 1 migration call, got %d", len(mig.calls))
	}
	wantOldAbs := int64(1001234567890)
	wantNewAbs := int64(1009876543210)
	if mig.calls[0] != (migrationCall{wantOldAbs, wantNewAbs}) {
		t.Errorf("migration call: %+v", mig.calls[0])
	}
	if len(adm.invalidated) != 1 || adm.invalidated[0] != wantOldAbs {
		t.Errorf("admin invalidation expected oldAbs %d, got %v", wantOldAbs, adm.invalidated)
	}
	if currentChatID != newSigned {
		t.Errorf("expected migrateApply to set new id %d, got %d", newSigned, currentChatID)
	}
}

// TestRunWrite_MigrationFailureSurfaces: if the migrator returns error,
// the entire call fails and no second send happens.
func TestRunWrite_MigrationFailureSurfaces(t *testing.T) {
	c, mig, _, _ := newClientForRunWrite(t)
	mig.err = errors.New("disk full")

	calls := 0
	err := c.runWrite(context.Background(), -111, "x",
		func(ctx context.Context) error {
			calls++
			return migrateErr(-222)
		},
		func(newSigned int64) {},
	)
	if err == nil {
		t.Fatal("expected error")
	}
	if calls != 1 {
		t.Errorf("expected 1 call before migration failure, got %d", calls)
	}
}

// TestRunWrite_NonMigrationErrorPassesThrough: a plain 400 (not migration)
// is returned to the caller without invoking migrator.
func TestRunWrite_NonMigrationErrorPassesThrough(t *testing.T) {
	c, mig, adm, _ := newClientForRunWrite(t)

	err := c.runWrite(context.Background(), -1, "x",
		func(ctx context.Context) error { return apiErr(400, 0) },
		func(newSigned int64) {},
	)
	if err == nil {
		t.Fatal("expected error")
	}
	var apiE *telegoapi.Error
	if !errors.As(err, &apiE) || apiE.ErrorCode != 400 {
		t.Errorf("expected wrapped 400, got %v", err)
	}
	if len(mig.calls) != 0 {
		t.Errorf("migrator should not run, got %v", mig.calls)
	}
	if len(adm.invalidated) != 0 {
		t.Errorf("admin should not invalidate, got %v", adm.invalidated)
	}
}

// TestRunWrite_RetryThenMigrate: 5xx -> retry -> 400+migrate -> migrate +
// retry succeeds. Confirms retry runs inside the migration loop.
func TestRunWrite_RetryThenMigrate(t *testing.T) {
	c, mig, _, _ := newClientForRunWrite(t)

	const newSigned = int64(-2000)
	currentChatID := int64(-1000)
	calls := 0
	err := c.runWrite(context.Background(), currentChatID, "x",
		func(ctx context.Context) error {
			calls++
			switch calls {
			case 1:
				return apiErr(503, 0) // retried
			case 2:
				return migrateErr(newSigned)
			default:
				return nil
			}
		},
		func(updated int64) { currentChatID = updated },
	)
	if err != nil {
		t.Fatalf("got %v", err)
	}
	if calls != 3 {
		t.Errorf("expected 3 calls (5xx, migrate, success), got %d", calls)
	}
	if len(mig.calls) != 1 {
		t.Errorf("expected 1 migration, got %v", mig.calls)
	}
}

// TestRunWrite_MigrationLoopBounded: a misbehaving server keeps redirecting;
// the wrapper should bail out after maxMigrations attempts.
func TestRunWrite_MigrationLoopBounded(t *testing.T) {
	c, _, _, _ := newClientForRunWrite(t)

	calls := 0
	err := c.runWrite(context.Background(), -1, "x",
		func(ctx context.Context) error {
			calls++
			return migrateErr(-1 - int64(calls)) // each call returns a different new id
		},
		func(newSigned int64) {},
	)
	if err == nil {
		t.Fatal("expected error")
	}
	// We cap at 2 migration iterations; each iteration calls send once.
	if calls > 4 {
		t.Errorf("expected bounded calls, got %d", calls)
	}
}

// TestRunWrite_ContextCancelDuringRateLimit: ctx cancel returns ctx.Err.
func TestRunWrite_ContextCancelDuringRateLimit(t *testing.T) {
	c, _, _, lim := newClientForRunWrite(t)
	// Saturate the bucket.
	if err := lim.Wait(context.Background(), 7); err != nil {
		t.Fatal(err)
	}
	// Now use a tight ctx.
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	err := c.runWrite(ctx, 7, "x",
		func(ctx context.Context) error {
			t.Fatal("send must not be called")
			return nil
		},
		func(newSigned int64) {},
	)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Errorf("expected ctx error, got %v", err)
	}
}

// countingTransportCaller fails every call the way a transport fault
// reaches the wrapper: DNS resolution timing out.
type countingTransportCaller struct {
	mu    sync.Mutex
	calls int
}

func (c *countingTransportCaller) Call(_ context.Context, _ string, _ *telegoapi.RequestData) (*telegoapi.Response, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return nil, errors.New("fasthttp do request: lookup api.telegram.org: i/o timeout")
}

func (c *countingTransportCaller) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// TestTransportRetryBudgetPerMethodClass pins the two transport budgets:
// a control call spends the whole control ladder, while a media send gets
// the shorter one so a stalled upload cannot retry three times through a
// 240s attempt deadline.
func TestTransportRetryBudgetPerMethodClass(t *testing.T) {
	caller := &countingTransportCaller{}
	// 35 characters after the colon: telego validates the token shape.
	bot, err := telego.NewBot("123456:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsawX", telego.WithAPICaller(caller))
	if err != nil {
		t.Fatalf("new bot: %v", err)
	}

	limiter := ratelimit.New(ratelimit.Config{
		Rate:           1 * time.Millisecond,
		QueueCapacity:  16,
		IdleTimeout:    100 * time.Millisecond,
		ReaperInterval: 50 * time.Millisecond,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(limiter.Close)

	c, err := New(Config{
		Bot:     bot,
		Limiter: limiter,
		RetryPolicy: retry.Policy{
			Sleep:  func(context.Context, time.Duration) error { return nil },
			Jitter: func(d time.Duration) time.Duration { return d },
		},
		Migrator: &fakeMigrator{},
		Admin:    &fakeAdmin{},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	ctx := context.Background()

	if _, err := c.SendMessage(ctx, &telego.SendMessageParams{
		ChatID: telego.ChatID{ID: -100}, Text: "hi",
	}); err == nil {
		t.Fatal("expected sendMessage to fail")
	}
	if got := caller.count(); got != retry.MaxTransportAttempts {
		t.Errorf("sendMessage attempts = %d, want %d", got, retry.MaxTransportAttempts)
	}

	caller.mu.Lock()
	caller.calls = 0
	caller.mu.Unlock()

	if _, err := c.SendVideo(ctx, &telego.SendVideoParams{
		ChatID: telego.ChatID{ID: -100},
		Video:  telego.InputFile{URL: "https://example.com/v.mp4"},
	}); err == nil {
		t.Fatal("expected sendVideo to fail")
	}
	if got := caller.count(); got != mediaMaxTransportAttempts {
		t.Errorf("sendVideo attempts = %d, want %d", got, mediaMaxTransportAttempts)
	}
}

// readingTransportCaller behaves like a stalled upload: it streams the
// request body (so the reader ends at EOF, exactly as telego's multipart
// writer leaves it) and fails the first attempt with a transport fault,
// then records what each later attempt actually uploaded.
type readingTransportCaller struct {
	mu       sync.Mutex
	attempts int
	bodies   [][]byte

	// result is the Bot API result handed back on the second attempt;
	// nil means a single Message (sendVideo), an array is for albums.
	result json.RawMessage
}

func (c *readingTransportCaller) Call(_ context.Context, _ string, data *telegoapi.RequestData) (*telegoapi.Response, error) {
	var body []byte
	if data.BodyStream != nil {
		b, err := io.ReadAll(data.BodyStream)
		if err != nil {
			return nil, err
		}
		body = b
	}

	c.mu.Lock()
	c.attempts++
	c.bodies = append(c.bodies, body)
	first := c.attempts == 1
	c.mu.Unlock()

	if first {
		return nil, errors.New("fasthttp do request: timeout")
	}
	result := c.result
	if result == nil {
		result = json.RawMessage(`{"message_id":7,"date":1,"chat":{"id":-100,"type":"supergroup"}}`)
	}
	return &telegoapi.Response{Ok: true, Result: result}, nil
}

func (c *readingTransportCaller) uploads() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][]byte(nil), c.bodies...)
}

// tempFile writes payload into a fresh file in dir and returns it open
// at offset 0, exactly as an upload caller would hand the file over.
func tempFile(t *testing.T, dir, pattern string, payload []byte) *os.File {
	t.Helper()
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if _, err := f.Write(payload); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestSendVideoRewindsBodyOnTransportRetry pins the fix for the
// production failure of 2026-09-16: sendVideo timed out mid-upload, the
// transport retry reused the same *os.File, telego streamed it from EOF
// and Telegram answered 400 "file must be non-empty", turning a
// transient fault into a lost repost. The retried attempt must carry the
// video bytes again.
func TestSendVideoRewindsBodyOnTransportRetry(t *testing.T) {
	dir := t.TempDir()
	videoPayload := bytes.Repeat([]byte("video-bytes-"), 256)
	thumbPayload := bytes.Repeat([]byte("thumb-bytes-"), 32)
	coverPayload := bytes.Repeat([]byte("cover-bytes-"), 32)

	caller := &readingTransportCaller{}
	c := newClientWithCaller(t, caller)

	if _, err := c.SendVideo(context.Background(), &telego.SendVideoParams{
		ChatID:    telego.ChatID{ID: -100},
		Video:     telego.InputFile{File: tempFile(t, dir, "video-*.mp4", videoPayload)},
		Thumbnail: &telego.InputFile{File: tempFile(t, dir, "thumb-*.jpg", thumbPayload)},
		Cover:     &telego.InputFile{File: tempFile(t, dir, "cover-*.jpg", coverPayload)},
	}); err != nil {
		t.Fatalf("retried send must succeed, got %v", err)
	}

	bodies := caller.uploads()
	if len(bodies) != mediaMaxTransportAttempts {
		t.Fatalf("attempts = %d, want %d", len(bodies), mediaMaxTransportAttempts)
	}
	if len(bodies[0]) == 0 {
		t.Fatal("first attempt uploaded an empty body")
	}
	for _, payload := range [][]byte{videoPayload, thumbPayload, coverPayload} {
		if !bytes.Contains(bodies[1], payload) {
			t.Errorf("retried attempt uploaded %d bytes without payload %q", len(bodies[1]), payload[:11])
		}
	}
}

// TestSendAudioRewindsBodyOnTransportRetry pins the same rewind contract
// for audio uploads: a retried sendAudio must carry both the audio bytes
// and the optional thumbnail again.
func TestSendAudioRewindsBodyOnTransportRetry(t *testing.T) {
	dir := t.TempDir()
	audioPayload := bytes.Repeat([]byte("audio-bytes-"), 256)
	thumbPayload := bytes.Repeat([]byte("thumb-bytes-"), 32)

	caller := &readingTransportCaller{}
	c := newClientWithCaller(t, caller)

	if _, err := c.SendAudio(context.Background(), &telego.SendAudioParams{
		ChatID:    telego.ChatID{ID: -100},
		Audio:     telego.InputFile{File: tempFile(t, dir, "audio-*.mp3", audioPayload)},
		Thumbnail: &telego.InputFile{File: tempFile(t, dir, "thumb-*.jpg", thumbPayload)},
	}); err != nil {
		t.Fatalf("retried send must succeed, got %v", err)
	}

	bodies := caller.uploads()
	if len(bodies) != mediaMaxTransportAttempts {
		t.Fatalf("attempts = %d, want %d", len(bodies), mediaMaxTransportAttempts)
	}
	for _, payload := range [][]byte{audioPayload, thumbPayload} {
		if !bytes.Contains(bodies[1], payload) {
			t.Errorf("retried attempt uploaded %d bytes without payload %q", len(bodies[1]), payload[:12])
		}
	}
}

// TestSendMediaGroupRewindsBodiesOnTransportRetry covers the album path
// the X-post reposter uses: every item body must be rewound, not just
// the first.
func TestSendMediaGroupRewindsBodiesOnTransportRetry(t *testing.T) {
	firstPayload := bytes.Repeat([]byte("first-photo-"), 128)
	secondPayload := bytes.Repeat([]byte("second-photo-"), 128)
	audioPayload := bytes.Repeat([]byte("audio-bytes-"), 128)
	audioThumbPayload := bytes.Repeat([]byte("audio-thumb-"), 32)
	dir := t.TempDir()

	caller := &readingTransportCaller{
		result: json.RawMessage(`[{"message_id":7,"date":1,"chat":{"id":-100,"type":"supergroup"}}]`),
	}
	c := newClientWithCaller(t, caller)

	if _, err := c.SendMediaGroup(context.Background(), &telego.SendMediaGroupParams{
		ChatID: telego.ChatID{ID: -100},
		Media: []telego.InputMedia{
			&telego.InputMediaPhoto{Media: telego.InputFile{File: tempFile(t, dir, "photo-1-*.jpg", firstPayload)}},
			&telego.InputMediaPhoto{Media: telego.InputFile{File: tempFile(t, dir, "photo-2-*.jpg", secondPayload)}},
			&telego.InputMediaAudio{
				Media:     telego.InputFile{File: tempFile(t, dir, "audio-*.mp3", audioPayload)},
				Thumbnail: &telego.InputFile{File: tempFile(t, dir, "audio-thumb-*.jpg", audioThumbPayload)},
			},
		},
	}); err != nil {
		t.Fatalf("retried album send must succeed, got %v", err)
	}

	bodies := caller.uploads()
	if len(bodies) != mediaMaxTransportAttempts {
		t.Fatalf("attempts = %d, want %d", len(bodies), mediaMaxTransportAttempts)
	}
	for _, payload := range [][]byte{firstPayload, secondPayload, audioPayload, audioThumbPayload} {
		if !bytes.Contains(bodies[1], payload) {
			t.Errorf("retried album attempt uploaded %d bytes without payload %q", len(bodies[1]), payload[:11])
		}
	}
}

// Compile-time interface assertion is verified at package level; this
// test ensures the New constructor catches missing deps.
func TestNewRejectsMissingDeps(t *testing.T) {
	bot := &telego.Bot{}
	limiter := ratelimit.New(ratelimit.Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	defer limiter.Close()

	tests := []struct {
		name string
		cfg  Config
	}{
		{"nil bot", Config{Limiter: limiter, Migrator: &fakeMigrator{}, Admin: &fakeAdmin{}}},
		{"nil limiter", Config{Bot: bot, Migrator: &fakeMigrator{}, Admin: &fakeAdmin{}}},
		{"nil migrator", Config{Bot: bot, Limiter: limiter, Admin: &fakeAdmin{}}},
		{"nil admin", Config{Bot: bot, Limiter: limiter, Migrator: &fakeMigrator{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := New(tt.cfg); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

type migrateInspectCaller struct {
	mu       sync.Mutex
	calls    int
	bodies   []string
	failCode int
	newID    int64
}

func (c *migrateInspectCaller) Call(_ context.Context, _ string, data *telegoapi.RequestData) (*telegoapi.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	c.bodies = append(c.bodies, string(data.BodyRaw))
	if c.calls == 1 {
		return &telegoapi.Response{
			Ok: false,
			Error: &telegoapi.Error{
				ErrorCode:   400,
				Description: "Bad Request: group chat was upgraded to a supergroup",
				Parameters:  &telegoapi.ResponseParameters{MigrateToChatID: c.newID},
			},
		}, nil
	}
	return &telegoapi.Response{Ok: true, Result: json.RawMessage(`{"message_id":99,"date":1,"chat":{"id":-100999,"type":"supergroup"}}`)}, nil
}

func TestSendMessageMigrationClearsStaleReplyParameters(t *testing.T) {
	caller := &migrateInspectCaller{newID: -100999}
	c := newClientWithCaller(t, caller)
	params := &telego.SendMessageParams{
		ChatID:          telego.ChatID{ID: -42},
		Text:            "hello",
		ReplyParameters: &telego.ReplyParameters{MessageID: 5},
	}
	if _, err := c.SendMessage(context.Background(), params); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if params.ReplyParameters != nil {
		t.Fatalf("ReplyParameters was not cleared after migration replay: %+v", params.ReplyParameters)
	}
}

func TestCopyMessageCrossChatDoesNotMigrateTargetChat(t *testing.T) {
	caller := &migrateInspectCaller{newID: -100999}
	c := newClientWithCaller(t, caller)
	mig := c.migrator.(*fakeMigrator)
	_, err := c.CopyMessage(context.Background(), &telego.CopyMessageParams{
		ChatID:     telego.ChatID{ID: -10},
		FromChatID: telego.ChatID{ID: -42},
		MessageID:  5,
	})
	if err == nil {
		t.Fatal("expected error for ambiguous cross-chat migrate_to_chat_id")
	}
	if len(mig.calls) != 0 {
		t.Fatalf("cross-chat CopyMessage must not migrate target chat: %+v", mig.calls)
	}
}

func TestSendAnimationSeekableBytesRewindsAndRejectsNonSeekable(t *testing.T) {
	payload := bytes.Repeat([]byte("welcome-mp4-"), 64)
	caller := &readingTransportCaller{}
	c := newClientWithCaller(t, caller)

	// Non-seekable telegoutil.FileFromBytes must fail permanently without calling API.
	if _, err := c.SendAnimation(context.Background(), &telego.SendAnimationParams{
		ChatID:    telego.ChatID{ID: -100},
		Animation: telegoutil.FileFromBytes(payload, "welcome.mp4"),
	}); err == nil {
		t.Fatal("expected error for non-seekable upload reader")
	}
	if len(caller.uploads()) != 0 {
		t.Fatalf("non-seekable upload should not reach API, got %d calls", len(caller.uploads()))
	}

	// SeekableBytesFile must rewind cleanly across transport retry.
	if _, err := c.SendAnimation(context.Background(), &telego.SendAnimationParams{
		ChatID:    telego.ChatID{ID: -100},
		Animation: SeekableBytesFile("welcome.mp4", payload),
	}); err != nil {
		t.Fatalf("SeekableBytesFile retry failed: %v", err)
	}
	bodies := caller.uploads()
	if len(bodies) != mediaMaxTransportAttempts {
		t.Fatalf("attempts = %d, want %d", len(bodies), mediaMaxTransportAttempts)
	}
	if !bytes.Contains(bodies[1], payload) {
		t.Fatalf("retried SeekableBytesFile attempt lost payload")
	}
}
