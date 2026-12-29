package bot

// Shared parts of the video reposters. The TikTok reposter
// (tiktok_repost.go) and the Instagram reposter (instagram_repost.go) are
// one pipeline around different link detectors and downloaders: find a
// permalink, download the video with yt-dlp under a retry ladder, repost
// it attributed to the sender, delete the original, and queue the job for
// /flush when the failure is replayable. Everything in this file is
// service-agnostic. The per-service facts - hosts, path shapes, format
// selectors, egress options, permanent-failure strings, the audio gate -
// stay in the service files.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/shared"
	"github.com/veschin/bidlobot/internal/storage"
)

// --- Constants -----------------------------------------------------------

const (
	// msgRepostHeader is the attribution header of a reposted video.
	// %s = sender display name (UserDisplay, no @, no tg://user?id=).
	msgRepostHeader = "\U0001F464 <b>%s</b> \u043F\u0438\u0441\u0430\u043B(\u0430):"

	// maxVideoSize is Telegram's bot upload limit for video (50 MB).
	maxVideoSize = 50 * 1024 * 1024

	// downloadAttempts is how many yt-dlp invocations one repost gets.
	downloadAttempts = 3

	// downloadAttemptTimeout caps one yt-dlp invocation. The attempts get
	// separate deadlines: one shared deadline leaves the last attempt
	// with whatever the first ones did not spend, usually nothing.
	downloadAttemptTimeout = 45 * time.Second
)

// --- Interfaces ----------------------------------------------------------

// DeferredQueuer is the persistence surface for per-user deferred jobs
// (TikTok and Instagram exports, summarize retries). nil (not wired)
// means failures fall back to a public decline reply instead of being
// queued.
type DeferredQueuer interface {
	Enqueue(ctx context.Context, job storage.DeferredJob) error
	ListByUser(ctx context.Context, userID int64) ([]storage.DeferredJob, error)
	Delete(ctx context.Context, key string) error
	GarbageCollect(ctx context.Context, before time.Time) (int, error)
}

// errNoVideo marks a post that will never yield a video: a photo post, an
// image carousel, or an answer the extractor cannot describe to an
// anonymous client. Both reposters decline it instead of queueing a job
// no retry can complete.
var errNoVideo = errors.New("no video stream in this post")

// errVideoTooLarge marks a video whose size exceeds Telegram's 50 MiB bot
// upload limit. No retry can shrink the file, so callers drop/decline it.
var errVideoTooLarge = errors.New("video too large (exceeds Telegram upload limit)")

// --- SSRF-safe outbound HTTP client --------------------------------------

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// isDisallowedIP reports whether addr must never be contacted by outbound
// media fetchers (loopback, RFC1918/ULA private, link-local/metadata,
// CGNAT, multicast, unspecified, or non-global-unicast).
func isDisallowedIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() || addr.IsInterfaceLocalMulticast() {
		return true
	}
	if cgnatPrefix.Contains(addr) {
		return true
	}
	return false
}

// safeDialControl inspects the resolved IP literal immediately before
// connect(2) inside net.Dialer so SSRF protection has zero DNS-rebinding
// TOCTOU while keeping Go's full RFC 6555 Happy Eyeballs and multi-IP
// deadline splitting intact.
func safeDialControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("ssrf: invalid dial address %q: %w", address, err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("ssrf: non-IP dial address %q: %w", address, err)
	}
	if isDisallowedIP(ip) {
		return fmt.Errorf("ssrf: disallowed IP %s", ip)
	}
	return nil
}

// safeDialContext connects only to public unicast IPs using net.Dialer's
// native Happy Eyeballs (RFC 6555) and per-socket Control validation.
func safeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("ssrf: invalid dial address %q: %w", addr, err)
	}
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil && isDisallowedIP(ip) {
		return nil, fmt.Errorf("ssrf: disallowed IP %s", ip)
	}
	d := &net.Dialer{
		Timeout:       15 * time.Second,
		KeepAlive:     30 * time.Second,
		FallbackDelay: 300 * time.Millisecond,
		Control:       safeDialControl,
	}
	return d.DialContext(ctx, network, addr)
}

type safeRoundTripper struct {
	base        http.RoundTripper
	hostAllowed func(host string) bool
}

func (s *safeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("ssrf: nil request URL")
	}
	if !strings.EqualFold(req.URL.Scheme, "https") {
		return nil, fmt.Errorf("ssrf: non-https scheme %q rejected", req.URL.Scheme)
	}
	if req.URL.User != nil {
		return nil, errors.New("ssrf: userinfo in URL rejected")
	}
	host := strings.ToLower(req.URL.Hostname())
	if host == "" {
		return nil, errors.New("ssrf: empty host rejected")
	}
	if ip, err := netip.ParseAddr(host); err == nil && isDisallowedIP(ip) {
		return nil, fmt.Errorf("ssrf: disallowed literal IP %s", ip)
	}
	if s.hostAllowed != nil && !s.hostAllowed(host) {
		return nil, fmt.Errorf("ssrf: host %q not in allowlist", host)
	}
	return s.base.RoundTrip(req)
}

// newSafeHTTPClient builds an outbound HTTP client that enforces HTTPS-only,
// rejects URL userinfo, blocks private/loopback/link-local/CGNAT IPs at dial
// time, optionally enforces a host allowlist on initial and redirected hops,
// and caps redirect depth at 10.
func newSafeHTTPClient(timeout time.Duration, hostAllowed func(host string) bool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = safeDialContext
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{
		Timeout: timeout,
		Transport: &safeRoundTripper{
			base:        tr,
			hostAllowed: hostAllowed,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("ssrf: stopped after 10 redirects")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") || req.URL.User != nil {
				return errors.New("ssrf: unsafe redirect target")
			}
			if hostAllowed != nil && !hostAllowed(strings.ToLower(req.URL.Hostname())) {
				return fmt.Errorf("ssrf: redirect host %q not in allowlist", req.URL.Hostname())
			}
			return nil
		},
	}
}

// --- Multi-platform content-claim guard ----------------------------------

type contentClaimKey struct{}

// contentClaimMiddleware attaches a per-update atomic claim flag so that
// when a single message contains links from multiple platforms (e.g. YouTube
// + TikTok + X), only the first matching content middleware claims and
// deletes+reposts it.
func contentClaimMiddleware() th.Handler {
	return func(ctx *th.Context, update telego.Update) error {
		return ctx.WithValue(contentClaimKey{}, &atomic.Bool{}).Next(update)
	}
}

// claimContent atomically claims the current update for delete+repost.
// Returns true if this middleware won the claim (or when no claim flag was
// installed, e.g. in standalone middleware unit tests).
func claimContent(ctx *th.Context) bool {
	if ctx == nil {
		return true
	}
	flag, ok := ctx.Value(contentClaimKey{}).(*atomic.Bool)
	if !ok || flag == nil {
		return true
	}
	return flag.CompareAndSwap(false, true)
}

// --- Sender gate ---------------------------------------------------------

// repostableSender reports whether the message may be acted on at all:
// a real human sender, no bots, no anonymous admins, no channel-as-sender
// (linked channel) and no missing sender. Shared by the link detectors.
func repostableSender(msg *telego.Message) bool {
	return msg != nil && msg.From != nil && !msg.From.IsBot &&
		!shared.IsAnonymousAdmin(msg.From.ID) && msg.SenderChat == nil
}

// hasAttachedMedia reports whether the message already carries the media
// itself: a video, an animation, a video note or a document. A forwarded
// channel post that embeds the clip natively and credits the source with a
// link in the caption must not be re-downloaded and re-sent - the link is
// metadata, not content to expand. Photos are deliberately excluded: a
// photo next to a permalink usually asks for the linked video, and a photo
// post never yields one anyway (errNoVideo decline).
func hasAttachedMedia(msg *telego.Message) bool {
	return msg.Video != nil || msg.Animation != nil ||
		msg.VideoNote != nil || msg.Document != nil
}

// --- Small helpers -------------------------------------------------------

// ensureScheme prepends https:// to a URL if it has no scheme.
// url.Parse on a scheme-less host/path pair (e.g. tiktok.com/@user/video/123)
// treats the whole string as opaque data with an empty Host.
func ensureScheme(raw string) string {
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}
	return "https://" + raw
}

// previewOutput trims captured subprocess output so one failure does not
// dump kilobytes of yt-dlp noise into a structured log record.
func previewOutput(b []byte, maxRunes int) string {
	s := strings.TrimSpace(string(b))
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "...(truncated)"
}

// hostAllowed lower-cases host, drops any port, strips a single leading
// label from strip, and checks the exact allowlist. strip is empty when a
// service's links carry no subdomain.
func hostAllowed(host string, strip []string, allow map[string]struct{}) bool {
	host = strings.ToLower(host)
	if h, _, ok := strings.Cut(host, ":"); ok {
		host = h
	}
	for _, pfx := range strip {
		if rest, ok := strings.CutPrefix(host, pfx); ok {
			host = rest
			break
		}
	}
	_, ok := allow[host]
	return ok
}

// fileFromWorkDir returns the media file a successful yt-dlp run wrote
// into workDir, preferring video.* over auxiliary files. Callers clean up
// anything left behind with os.Remove.
func fileFromWorkDir(workDir string) (string, error) {
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return "", fmt.Errorf("reading work dir: %w", err)
	}
	fallback := ""
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, "video.") && !strings.HasSuffix(name, ".part") && !strings.HasSuffix(name, ".ytdl") {
			return filepath.Join(workDir, name), nil
		}
		if fallback == "" {
			fallback = filepath.Join(workDir, name)
		}
	}
	if fallback != "" {
		return fallback, nil
	}
	return "", fmt.Errorf("yt-dlp succeeded but no file found in %s", workDir)
}

// cleanAttemptArtifacts removes partial download artifacts left by a failed
// yt-dlp attempt before the next retry runs.
func cleanAttemptArtifacts(workDir string) {
	entries, err := os.ReadDir(workDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, "video.") || strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".ytdl") {
			_ = os.Remove(filepath.Join(workDir, name))
		}
	}
}

// plainUserDisplay formats an inert, unescaped display name (no HTML
// escaping, no leading '@', embedded '@' defused). Used by plain-text
// senders (XPost) and callers that pass the name into an HTML-escaping
// formatter so '&' / '<' / '>' are never double-escaped.
func plainUserDisplay(username, firstName string) string {
	if u := strings.TrimPrefix(strings.TrimSpace(username), "@"); u != "" {
		return shared.DefuseMentions(u)
	}
	if fn := strings.TrimSpace(firstName); fn != "" {
		return shared.DefuseMentions(fn)
	}
	return "участник"
}

// truncateHTMLPlain truncates plain text on a rune boundary so that
// html.EscapeString(result) fits within maxUTF16 UTF-16 code units, never
// splitting an HTML entity or tag. Appends "..." when truncated.
func truncateHTMLPlain(plain string, maxUTF16 int) string {
	if maxUTF16 <= 0 || plain == "" {
		return ""
	}
	if utf16Len(html.EscapeString(plain)) <= maxUTF16 {
		return plain
	}
	if maxUTF16 <= 3 {
		return strings.Repeat(".", maxUTF16)
	}
	budget := maxUTF16 - 3
	used := 0
	for i, r := range plain {
		w := utf16Len(html.EscapeString(string(r)))
		if used+w > budget {
			return strings.TrimRight(plain[:i], " \t\n\r") + "..."
		}
		used += w
	}
	return plain
}

// repostCaption builds the HTML caption of a reposted video: attribution
// header (display name only, never an @ or a user link) plus the original
// caption if any, defused against @mentions and capped at Telegram's 1024
// UTF-16 caption limit without breaking HTML tags or entities.
func repostCaption(username, firstName, rawCaption string) string {
	return repostCaptionWithNote(username, firstName, rawCaption, "")
}

// repostCaptionWithNote is repostCaption with an optional trailing plain
// note (escaped here). The note shares the 1024 UTF-16 budget with the
// header and original caption.
func repostCaptionWithNote(username, firstName, rawCaption, note string) string {
	display := shared.UserDisplay(username, firstName)
	header := strings.Replace(msgRepostHeader, "%s", display, 1)
	escapedNote := html.EscapeString(note)
	if rawCaption == "" {
		return header + escapedNote
	}
	rem := telegoCaptionLimit - utf16Len(header) - 1 - utf16Len(escapedNote)
	if rem <= 0 {
		return header + escapedNote
	}
	defused := shared.DefuseMentions(rawCaption)
	trimmed := truncateHTMLPlain(defused, rem)
	if trimmed == "" {
		return header + escapedNote
	}
	return header + "\n" + html.EscapeString(trimmed) + escapedNote
}

// repostCaptionWouldLoseText reports whether repostCaptionWithNote would
// truncate or alter rawCaption (defusing an @mention counts as altering:
// the original text would no longer be reproduced verbatim).
func repostCaptionWouldLoseText(username, firstName, rawCaption, note string) bool {
	if rawCaption == "" {
		return false
	}
	defused := shared.DefuseMentions(rawCaption)
	if defused != rawCaption {
		return true
	}
	display := shared.UserDisplay(username, firstName)
	header := strings.Replace(msgRepostHeader, "%s", display, 1)
	rem := telegoCaptionLimit - utf16Len(header) - 1 - utf16Len(html.EscapeString(note))
	if rem <= 0 {
		return true
	}
	return truncateHTMLPlain(defused, rem) != rawCaption
}

// limitedBuffer captures at most max bytes of subprocess output so a noisy
// yt-dlp run can never cause unbounded memory growth.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			l.buf.Write(p[:rem])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil
}

// --- yt-dlp --------------------------------------------------------------

// ytDlpBinary is the downloader executable. A variable so tests can point
// the download at a stub script.
var ytDlpBinary = "yt-dlp"

// ytDlpRun is one service's yt-dlp invocation: its format selector and
// egress flags, plus an optional classifier that turns the captured
// output into a permanent error (errNoVideo) instead of a retryable one.
type ytDlpRun struct {
	args     []string
	classify func(output []byte) error
	// literalTarget keeps rawURL verbatim instead of prepending https://,
	// for yt-dlp pseudo-URLs such as ytsearch1:<query>.
	literalTarget bool
	// noFileErr is returned when yt-dlp exits 0 but writes no file (for
	// example an empty ytsearch result). Nil keeps that outcome retryable.
	noFileErr error
}

// ytDlpRetry runs yt-dlp up to downloadAttempts times, each attempt under
// its own deadline, cleaning partial download artifacts between failed
// attempts. A permanent "no video" / "no track" answer (errNoVideo,
// errNoTrack) or context cancellation stops the ladder.
func ytDlpRetry(ctx context.Context, rawURL, workDir string, run ytDlpRun) (string, error) {
	dlURL := rawURL
	if !run.literalTarget {
		dlURL = ensureScheme(rawURL)
	}

	var lastErr error
	for attempt := 1; attempt <= downloadAttempts; attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		path, err := ytDlpAttempt(ctx, dlURL, workDir, run)
		if err == nil {
			return path, nil
		}
		cleanAttemptArtifacts(workDir)
		if errors.Is(err, errNoVideo) || errors.Is(err, errNoTrack) {
			return "", err
		}
		lastErr = fmt.Errorf("yt-dlp attempt %d: %w", attempt, err)
		if attempt < downloadAttempts {
			if !waitContext(ctx, 2*time.Second) {
				return "", ctx.Err()
			}
		}
	}
	return "", lastErr
}

// ytDlpAttempt runs one yt-dlp invocation and returns the file it wrote
// into workDir.
func ytDlpAttempt(ctx context.Context, dlURL, workDir string, run ytDlpRun) (string, error) {
	dlCtx, cancel := context.WithTimeout(ctx, downloadAttemptTimeout)
	defer cancel()

	args := append(append([]string{}, run.args...),
		"--no-playlist",
		"-o", filepath.Join(workDir, "video.%(ext)s"),
		"--",
		dlURL,
	)
	cmd := exec.CommandContext(dlCtx, ytDlpBinary, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = time.Second
	out := &limitedBuffer{max: 64 << 10}
	cmd.Stdout = out
	cmd.Stderr = out

	err := cmd.Run()
	output := out.buf.Bytes()
	if err == nil {
		path, findErr := fileFromWorkDir(workDir)
		if findErr == nil {
			return path, nil
		}
		// A successful exit with no file (e.g. an empty search playlist)
		// must still pass through the permanent-error classifier.
		if run.classify != nil {
			if cerr := run.classify(output); cerr != nil {
				return "", cerr
			}
		}
		if run.noFileErr != nil {
			return "", run.noFileErr
		}
		return "", findErr
	}
	if run.classify != nil {
		if cerr := run.classify(output); cerr != nil {
			return "", cerr
		}
	}
	return "", fmt.Errorf("%w\n%s", err, previewOutput(output, 400))
}

// isAPIPermanent reports whether err is a Telegram rejection no retry can
// fix: any 4xx except 429. A transport fault never reached Telegram, and a
// 429 or 5xx outlived the sender's own retry ladder - both are replayable.
func isAPIPermanent(err error) bool {
	var apiErr *telegoapi.Error
	return errors.As(err, &apiErr) && apiErr.ErrorCode < 500 && apiErr.ErrorCode != 429
}

// confirmSentMessage verifies Telegram returned a real message with a
// positive MessageID before callers delete the user's original message.
func confirmSentMessage(m *telego.Message) ([]sentMessage, error) {
	if m == nil || m.MessageID <= 0 {
		return nil, errors.New("repost returned no confirmed message ID")
	}
	return []sentMessage{sentMessageOf(m)}, nil
}

// confirmSentMessages verifies Telegram returned at least one album item
// and every item carries a positive MessageID before deleting the original.
func confirmSentMessages(ms []telego.Message) ([]sentMessage, error) {
	if len(ms) == 0 {
		return nil, errors.New("repost album returned no confirmed messages")
	}
	out := make([]sentMessage, 0, len(ms))
	for i := range ms {
		if ms[i].MessageID <= 0 {
			return nil, errors.New("repost album returned non-positive message ID")
		}
		out = append(out, sentMessageOf(&ms[i]))
	}
	return out, nil
}

// --- Repost tail ---------------------------------------------------------

// repostOutcome is how an upload attempt ended: sent (the caller may
// finish its bookkeeping), permanent (Telegram refused - a decline note
// stands, no retry can help) or transient (replayable, the caller queues
// it for /flush).
type repostOutcome int

const (
	repostSent repostOutcome = iota
	repostPermanent
	repostTransient
)

// repostVideoTail uploads an already-downloaded video attributed to the
// sender and, on success, deletes the original message. tag is the log
// prefix ("tiktok", "instagram", "tiktok flush", ...). The caller owns the
// decline note, the deferred queue and its own bookkeeping (the TikTok
// repost index).
func repostVideoTail(
	ctx context.Context,
	snd youtubeMediaSender,
	log *slog.Logger,
	owners ownerRecorder,
	owner *telego.User,
	chatID int64,
	msgID, threadID int,
	videoPath, caption, tag string,
) (*telego.Message, repostOutcome, error) {
	fi, err := os.Stat(videoPath)
	if err != nil {
		log.Error(tag+": stat video", "chat_id", chatID, "path", videoPath, "error", err)
		return nil, repostPermanent, err
	}
	if fi.Size() > maxVideoSize {
		log.Info(tag+": video too large", "chat_id", chatID, "size", fi.Size())
		return nil, repostPermanent, fmt.Errorf("%w (%d bytes)", errVideoTooLarge, fi.Size())
	}

	file, err := os.Open(videoPath)
	if err != nil {
		log.Error(tag+": opening video for upload", "chat_id", chatID, "error", err)
		return nil, repostPermanent, err
	}
	defer file.Close()

	// Repost first, delete after: a failed upload leaves the original.
	sent, sendErr := snd.SendVideo(ctx, &telego.SendVideoParams{
		ChatID:          telego.ChatID{ID: chatID},
		MessageThreadID: threadID,
		Video:           telego.InputFile{File: file},
		Caption:         caption,
		ParseMode:       telego.ModeHTML,
	})
	if sendErr != nil {
		// Permanent = Telegram answered 4xx (bad file, chat forbidden,
		// too large): a decline note stands. Everything else is
		// replayable - a transport fault never reached Telegram, 429 and
		// 5xx outlived the retry ladder - so the caller queues it.
		if isAPIPermanent(sendErr) {
			log.Warn(tag+": repost rejected by the API; leaving original intact",
				"chat_id", chatID, "error", sendErr)
			return nil, repostPermanent, sendErr
		}
		log.Warn(tag+": repost failed transiently, queuing",
			"chat_id", chatID, "error", sendErr)
		return nil, repostTransient, sendErr
	}
	if sent == nil || sent.MessageID <= 0 {
		log.Warn(tag+": repost returned no confirmed message ID; leaving original intact",
			"chat_id", chatID)
		return nil, repostTransient, errors.New("repost returned no confirmed message ID")
	}

	if owners != nil && owner != nil {
		owners.RecordOwner(ownerRecord{
			ChatID:   chatID,
			MsgID:    sent.GetMessageID(),
			ThreadID: sent.MessageThreadID,
			Owner:    owner,
			// What Telegram actually stored: the parsed text of the
			// repost (attribution header + the sender's caption), not
			// the HTML it was built from.
			Text: repMessageText(sent),
		})
	}

	// Delete the original only after a successful repost.
	if delErr := snd.DeleteMessage(ctx, &telego.DeleteMessageParams{
		ChatID:    telego.ChatID{ID: chatID},
		MessageID: msgID,
	}); delErr != nil {
		log.Info(tag+": reposted but delete failed; original kept",
			"chat_id", chatID, "message_id", msgID, "error", delErr)
	}

	log.Info(tag+": reposted", "chat_id", chatID, "message_id", msgID)
	return sent, repostSent, nil
}

// --- Deferred queue ------------------------------------------------------

// enqueueRepostOrFail enqueues a deferred video-repost job for the calling
// user if a queue is wired. If the queue is nil or the enqueue fails, it
// falls back to a public decline reply so the user is not left in silence.
// jobType doubles as the log prefix (storage.DeferredTikTok / ...Instagram).
func enqueueRepostOrFail(
	ctx context.Context,
	snd youtubeMediaSender,
	log *slog.Logger,
	queue DeferredQueuer,
	msg *telego.Message,
	jobType string,
	sourceURL string,
) {
	if queue != nil {
		caption := msg.Caption
		if caption == "" {
			caption = msg.Text
		}
		payload, _ := json.Marshal(storage.RepostPayload{
			URL:             sourceURL,
			Username:        msg.From.Username,
			FirstName:       msg.From.FirstName,
			Caption:         caption,
			MessageThreadID: msg.MessageThreadID,
		})
		job := storage.DeferredJob{
			UserID:    msg.From.ID,
			Type:      jobType,
			ChatID:    msg.Chat.ID,
			MessageID: msg.GetMessageID(),
			Payload:   payload,
			CreatedAt: time.Now().UTC(),
		}
		if err := queue.Enqueue(ctx, job); err != nil {
			log.Error(jobType+": enqueue failed, falling back to decline",
				"chat_id", msg.Chat.ID, "error", err)
		} else {
			log.Info(jobType+": queued for later export",
				"chat_id", msg.Chat.ID, "url", sourceURL)
			return
		}
	}
	sendDecline(ctx, snd, log, msg.Chat.ID, msg.GetMessageID(), msg.MessageThreadID,
		publicPureFailure(), jobType+": decline note send failed")
}

// sendDecline replies to the original message with a failure note.
// The original message is NOT deleted - the user can resend the link.
func sendDecline(
	ctx context.Context,
	snd youtubeMediaSender,
	log *slog.Logger,
	chatID int64,
	msgID, threadID int,
	note string,
	failureEvent string,
) {
	_, err := snd.SendMessage(ctx, &telego.SendMessageParams{
		ChatID:          telego.ChatID{ID: chatID},
		MessageThreadID: threadID,
		Text:            note,
		ReplyParameters: &telego.ReplyParameters{
			MessageID: msgID,
		},
	})
	if err != nil {
		log.Warn(failureEvent, "chat_id", chatID, "message_id", msgID, "error", err)
	}
}
