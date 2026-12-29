package bot

// TikTok video and photo reposts with deferred-export queue.
//
// Photo posts are sent as native Telegram slideshows; their Play URL is
// often music and must never enter the video pipeline. Video posts retain
// the audio gate. Both paths attribute the sender and delete the original
// only after a confirmed send.
//
// If the download fails (TikTok anti-bot block) or the video has no audio,
// the job is persisted to the per-user deferred queue (BoltDB) instead of
// being abandoned. The original message is NOT deleted - it stays as a
// fallback. The user can flush their queue with /flush (supergroup command)
// to retry all pending exports. Entries expire after 48 hours.
//
// Privacy gate: same as the YouTube sanitizer - privacy must be OFF.
//
// Design notes / documented v1 gaps (mirroring youtube_sanitizer.go):
//   - edited_message: OUT OF SCOPE for v1. The router only feeds
//     update.Message here; an edit that introduces a TikTok link is not
//     re-processed. Explicit gap.
//   - media groups / albums: only the caption-bearing item is processed.
//   - reply / forward context: lost on repost.
//   - text_link entities: detected but the URL is in entity.URL, not text.
//     We use the entity URL for the download but do not attempt to rewrite
//     inline text (same UTF-16 offset problem as YT sanitizer).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/shared"
	"github.com/veschin/bidlobot/internal/storage"
)

// --- TikTok link detection -----------------------------------------------

// --- Video repost index interface ----------------------------------------

// tiktokVideoIndex records which TikTok videos the bot has reposted into
// which chat and where. The comment-quote pipeline consults it to reply
// to a video already in the chat. nil (not wired) means quotes always
// stand alone and reposts are not recorded.
type tiktokVideoIndex interface {
	RecordVideo(ctx context.Context, chatID int64, videoID string, msgID int) error
	FindVideo(ctx context.Context, chatID int64, videoID string) (int, bool, error)
}

// ffprobeHasAudio reports whether a video file has an audio stream.
// Package-level so tests can substitute a stub.
var ffprobeHasAudio = defaultFFprobeHasAudio

// ffprobeTimeout bounds one ffprobe invocation; package-level so tests
// can verify timeout handling quickly with a hanging stub binary.
var ffprobeTimeout = 10 * time.Second

// defaultFFprobeHasAudio runs ffprobe with a bounded timeout to check for
// an audio stream. If ffprobe is not installed, times out, or fails on a
// file, it degrades to "assume audio present" so a broken ffprobe never
// blocks all TikTok reposts.
func defaultFFprobeHasAudio(path string) bool {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), ffprobeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "a",
		"-show_entries", "stream=codec_type", "-of", "csv=p=0", "--", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond
	output, err := cmd.Output()
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(output)) == "audio"
}

// --- Host detection ------------------------------------------------------

// tiktokURLRe finds TikTok video URLs in text, anchored on text delimiters
// so domains embedded inside another URL's path or query are not matched.
var tiktokURLRe = regexp.MustCompile(`(?i)(?:^|[\s<>"'(\[])((?:https?://)?(?:[a-z0-9-]+\.)?tiktok\.com[/\S]*[^\s<>"')\]]*)`)

// isTikTokHost normalizes host and allows tiktok.com or any valid
// single-label subdomain (*.tiktok.com, e.g. www/m/vm/vt/t/us).
func isTikTokHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if h, _, ok := strings.Cut(host, ":"); ok {
		host = h
	}
	if host == "tiktok.com" {
		return true
	}
	label, ok := strings.CutSuffix(host, ".tiktok.com")
	if !ok || label == "" || len(label) > 63 || strings.Contains(label, ".") {
		return false
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// validTikTokURL verifies scheme (http/https), absence of userinfo,
// allowlisted TikTok host, and a non-empty path (rejecting bare homepages).
func validTikTokURL(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(ensureScheme(raw))
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	if u.User != nil || !isTikTokHost(u.Host) {
		return false
	}
	return strings.Trim(u.Path, "/") != ""
}

// --- Decision gate (unit-testable) --------------------------------------

// tiktokDecision is the pure gate: applies the exclusion set and returns
// the first TikTok URL found in the message text/caption. Returns
// act=false when the message must be passed through untouched.
func tiktokDecision(msg *telego.Message) (act bool, tiktokURL string) {
	if !repostableSender(msg) {
		return false, ""
	}
	if hasAttachedMedia(msg) {
		return false, ""
	}

	// Check text entities first (url/text_link types pointing at TikTok hosts).
	for _, e := range msg.Entities {
		if (e.Type == "url" || e.Type == "text_link") && e.URL != "" {
			if validTikTokURL(e.URL) {
				return true, e.URL
			}
		}
	}
	for _, e := range msg.CaptionEntities {
		if (e.Type == "url" || e.Type == "text_link") && e.URL != "" {
			if validTikTokURL(e.URL) {
				return true, e.URL
			}
		}
	}

	// Scan bare URLs in text and caption.
	for _, m := range []string{msg.Text, msg.Caption} {
		for _, sub := range tiktokURLRe.FindAllStringSubmatch(m, -1) {
			if len(sub) < 2 {
				continue
			}
			core := strings.TrimRight(sub[1], trailingPunct)
			if validTikTokURL(core) {
				return true, core
			}
		}
	}

	return false, ""
}

// --- Video download ------------------------------------------------------

// ytdlpDownload is the yt-dlp fallback path; a variable so tests can
// substitute a stub.
var ytdlpDownload = downloadTikTokViaYtDlp

// downloadTikTok resolves photo posts or downloads videos, mirror first.
// A successful photo resolution or a permanent size rejection never reaches
// the yt-dlp video fallback.
func downloadTikTok(ctx context.Context, rawURL, workDir string) (tiktokPost, error) {
	mctx, cancel := context.WithTimeout(ctx, mirrorDownloadTimeout)
	defer cancel()
	post, mirrorErr := downloadFromMirror(mctx, tiktokCommentHTTPClient, rawURL, workDir)
	if mirrorErr == nil {
		return post, nil
	}
	if errors.Is(mirrorErr, errVideoTooLarge) {
		return tiktokPost{}, mirrorErr
	}
	path, dlpErr := ytdlpDownload(ctx, rawURL, workDir)
	if dlpErr == nil {
		return tiktokPost{VideoPath: path}, nil
	}
	return tiktokPost{}, fmt.Errorf("mirror: %w; yt-dlp: %w", mirrorErr, dlpErr)
}

// downloadTikTokViaYtDlp runs the yt-dlp fallback for a TikTok link.
func downloadTikTokViaYtDlp(ctx context.Context, rawURL, workDir string) (string, error) {
	return ytDlpRetry(ctx, rawURL, workDir, ytDlpRun{
		// Prefer an h264 single-file variant: TikTok serves the bytevc1
		// (h265) variant muted to non-browser clients, and the ffprobe
		// audio gate would reject it. h264 variants carry aac audio.
		args: []string{"-f", "b[vcodec=h264]/b"},
	})
}

// --- Middleware ----------------------------------------------------------

// ttSlot bounds concurrent TikTok downloads in the 256 MiB container so a
// burst of TikTok links cannot spawn unbounded yt-dlp processes; overflow
// links are queued for /flush.
var ttSlot = make(chan struct{}, 2)

// tiktokCommentTimeout is the outer safety cap for one comment pipeline
// (comment scan + optional video post + quote delivery). Individual phases
// inside processTikTokComment enforce their own bounded sub-deadlines so a
// long comment scan cannot starve postTikTokVideo.
const tiktokCommentTimeout = 5 * time.Minute

// tiktokReposter is the supergroup middleware. It mirrors youtubeSanitizer
// structurally but runs the heavy download+upload asynchronously so it
// never stalls the sequential update loop (same lesson as welcome GIF).
func tiktokReposter(a *App) th.Handler {
	return func(thctx *th.Context, update telego.Update) error {
		msg := update.Message
		if msg == nil {
			return thctx.Next(update)
		}
		// Comment permalinks are also video URLs: quote the comment instead
		// of replaying the video.
		if act, videoURL, commentID := tiktokCommentDecision(msg); act {
			if !claimContent(thctx) {
				return thctx.Next(update)
			}
			shared.Go(a.log, "tiktok-comment", func() {
				ctx, cancel := context.WithTimeout(context.Background(), tiktokCommentTimeout)
				defer cancel()
				processTikTokComment(ctx, a.sanitizerSender(), a.log,
					tiktokCommentHTTPClient, a.repReactor, a.tiktokVideos, msg, videoURL, commentID)
			})
			return thctx.Next(update)
		}
		act, tiktokURL := tiktokDecision(msg)
		if !act {
			return thctx.Next(update)
		}
		if !claimContent(thctx) {
			return thctx.Next(update)
		}
		snd := a.sanitizerSender()
		select {
		case ttSlot <- struct{}{}:
			// Short links (vm./vt./tiktok.com/t/) may hide a comment permalink
			// behind their redirect (the app's share button on a comment
			// produces exactly that). Resolve first via Location headers, then
			// dispatch: comment quote or video replay. Fire-and-forget either
			// way - context.Background() is mandatory, the per-update ctx is
			// cancelled when the handler returns.
			if isTikTokShortLink(tiktokURL) {
				shared.Go(a.log, "tiktok-shortlink", func() {
					defer func() { <-ttSlot }()
					ctx := context.Background()
					final, rerr := resolveTikTokURLWithErr(ctx, tiktokShortlinkHTTPClient, tiktokURL)
					if rerr != nil {
						a.log.Warn("tiktok: shortlink resolve failed, falling back to video repost",
							"chat_id", msg.Chat.ID, "url", tiktokURL, "error", rerr)
					}
					if final != "" && validTikTokURL(final) {
						if videoURL, commentID, ok := tiktokCommentIDFromURL(final); ok {
							cctx, cancel := context.WithTimeout(ctx, tiktokCommentTimeout)
							defer cancel()
							processTikTokComment(cctx, snd, a.log, tiktokCommentHTTPClient, a.repReactor, a.tiktokVideos, msg, videoURL, commentID)
							return
						}
						// Pass the resolved long URL so the video id can be
						// extracted for the repost index.
						processTikTok(ctx, snd, a.log, a.deferredQ, a.tiktokVideos, a.repReactor, msg, final, "")
						return
					}
					processTikTok(ctx, snd, a.log, a.deferredQ, a.tiktokVideos, a.repReactor, msg, tiktokURL, "")
				})
				return thctx.Next(update)
			}
			shared.Go(a.log, "tiktok", func() {
				defer func() { <-ttSlot }()
				processTikTok(context.Background(), snd, a.log,
					a.deferredQ, a.tiktokVideos, a.repReactor, msg, tiktokURL, "")
			})
		default:
			shared.Go(a.log, "tiktok-defer", func() {
				enqueueRepostOrFail(context.Background(), snd, a.log, a.deferredQ, msg,
					storage.DeferredTikTok, tiktokURL)
			})
		}
		return thctx.Next(update)
	}
}

// --- Pipeline ------------------------------------------------------------

// processTikTok runs the full pipeline: download (if videoPath is ""),
// size-check, audio-check, upload, delete-original.
//
// On download failure or no-audio: the job is enqueued for later flush
// (if a queue is wired) instead of being abandoned. The original message
// is always left intact until a successful repost.
//
// videoPath is "" in production (download via yt-dlp), or a pre-created
// temp file path in tests (bypasses yt-dlp).
//
// Package-level (not a method) so tests can call it without an App.
// The goroutine is NOT tracked in App.inFlight: TikTok repost is best-effort;
// a shutdown mid-pipeline loses one video repost, which is acceptable.
func processTikTok(
	ctx context.Context,
	snd youtubeMediaSender,
	log *slog.Logger,
	queue DeferredQueuer,
	videos tiktokVideoIndex,
	owners ownerRecorder,
	msg *telego.Message,
	tiktokURL string,
	videoPath string,
) {
	chatID := msg.Chat.ID
	msgID := msg.GetMessageID()

	// Temp directory for this download.
	workDir, err := os.MkdirTemp("", "bidlobot-tiktok-")
	if err != nil {
		log.Error("tiktok: creating temp dir", "chat_id", chatID, "error", err)
		return
	}
	defer os.RemoveAll(workDir)

	post := tiktokPost{VideoPath: videoPath}
	if videoPath == "" {
		post, err = downloadTikTok(ctx, tiktokURL, workDir)
		if err != nil {
			if errors.Is(err, errVideoTooLarge) {
				log.Info("tiktok: video too large, declining", "chat_id", chatID, "url", tiktokURL, "error", err)
				sendDecline(ctx, snd, log, chatID, msgID, msg.MessageThreadID, publicPureFailure(), "tiktok: decline note send failed")
				return
			}
			log.Warn("tiktok: download failed, queuing", "chat_id", chatID, "url", tiktokURL, "error", err)
			enqueueRepostOrFail(ctx, snd, log, queue, msg, storage.DeferredTikTok, tiktokURL)
			return
		}
	}
	var sent *telego.Message
	var out repostOutcome
	if len(post.Images) > 0 {
		sent, out, err = repostTikTokPhotos(ctx, snd, log, owners, msg, post, workDir)
	} else {
		defer os.Remove(post.VideoPath)
		if !ffprobeHasAudio(post.VideoPath) {
			log.Warn("tiktok: no audio stream, queuing", "chat_id", chatID, "url", tiktokURL)
			enqueueRepostOrFail(ctx, snd, log, queue, msg, storage.DeferredTikTok, tiktokURL)
			return
		}
		rawCaption := msg.Caption
		if rawCaption == "" {
			rawCaption = msg.Text
		}
		sent, out, err = repostVideoTail(ctx, snd, log, owners, msg.From, chatID, msgID, msg.MessageThreadID, post.VideoPath,
			repostCaption(msg.From.Username, msg.From.FirstName, rawCaption), "tiktok")
	}
	switch out {
	case repostPermanent:
		log.Warn("tiktok: post rejected; leaving original intact", "chat_id", chatID, "error", err)
		sendDecline(ctx, snd, log, chatID, msgID, msg.MessageThreadID, publicPureFailure(), "tiktok: decline note send failed")
		return
	case repostTransient:
		log.Warn("tiktok: post failed transiently, queuing", "chat_id", chatID, "error", err)
		enqueueRepostOrFail(ctx, snd, log, queue, msg, storage.DeferredTikTok, tiktokURL)
		return
	}

	// Record the repost so a later comment quote can reply to this
	// message. Best-effort: a failed record only costs the reply link.
	if videos != nil {
		vid := post.ID
		if vid == "" {
			vid = tiktokVideoID(tiktokURL)
		}
		if vid != "" {
			if rerr := videos.RecordVideo(ctx, chatID, vid, sent.GetMessageID()); rerr != nil {
				log.Warn("tiktok: recording repost index failed",
					"chat_id", chatID, "video_id", vid, "error", rerr)
			}
		}
	}
}

// tryTikTokExport attempts the full download->validate->upload->delete
// cycle. Returns nil on success (caller removes from queue), error on
// any failure (caller keeps in queue for next flush).
func tryTikTokExport(
	ctx context.Context,
	snd youtubeMediaSender,
	log *slog.Logger,
	owners ownerRecorder,
	videos tiktokVideoIndex,
	chatID int64,
	msgID, threadID int,
	userID int64,
	url, username, firstName, caption string,
) error {
	workDir, err := os.MkdirTemp("", "bidlobot-tiktok-")
	if err != nil {
		return fmt.Errorf("temp dir: %w", err)
	}
	defer os.RemoveAll(workDir)

	post, err := downloadTikTok(ctx, url, workDir)
	if err != nil {
		if errors.Is(err, errVideoTooLarge) {
			log.Info("tiktok flush: video too large, dropping job",
				"chat_id", chatID, "url", url, "error", err)
			sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "tiktok: decline note send failed")
			return nil
		}
		return fmt.Errorf("download: %w", err)
	}
	owner := &telego.User{ID: userID, Username: username, FirstName: firstName}
	var sent *telego.Message
	var out repostOutcome
	var tailErr error
	if len(post.Images) > 0 {
		sent, out, tailErr = repostTikTokPhotos(ctx, snd, log, owners, &telego.Message{
			MessageID: msgID, MessageThreadID: threadID,
			Chat: telego.Chat{ID: chatID}, From: owner, Caption: caption,
		}, post, workDir)
	} else {
		defer os.Remove(post.VideoPath)
		if !ffprobeHasAudio(post.VideoPath) {
			return fmt.Errorf("no audio stream")
		}
		sent, out, tailErr = repostVideoTail(ctx, snd, log, owners, owner, chatID, msgID, threadID,
			post.VideoPath, repostCaption(username, firstName, caption), "tiktok flush")
	}
	if out == repostPermanent {
		// Unsupported posts, oversized files, and 4xx API refusals cannot succeed on another flush.
		log.Info("tiktok flush: post permanently rejected, dropping job",
			"chat_id", chatID, "url", url, "error", tailErr)
		sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "tiktok: decline note send failed")
		return nil
	}
	if tailErr != nil {
		return fmt.Errorf("send: %w", tailErr)
	}

	if videos != nil {
		// A queued short link (resolve failed at share time) yields no
		// video id from the path; resolve it now so the repost still
		// lands in the index.
		vid := post.ID
		if vid == "" {
			vid = tiktokVideoID(url)
		}
		if vid == "" {
			if final := resolveTikTokURL(ctx, tiktokShortlinkHTTPClient, url); final != "" && validTikTokURL(final) {
				vid = tiktokVideoID(final)
			}
		}
		if vid != "" {
			if rerr := videos.RecordVideo(ctx, chatID, vid, sent.GetMessageID()); rerr != nil {
				log.Warn("tiktok flush: recording repost index failed",
					"chat_id", chatID, "video_id", vid, "error", rerr)
			}
		}
	}

	return nil
}

// --- End of TikTok-specific code -----------------------------------------
