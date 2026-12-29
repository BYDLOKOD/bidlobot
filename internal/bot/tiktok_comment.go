package bot

// TikTok comment quote ("Парсинг ссылки на коммент", issue #1).
//
// Two link shapes carry a comment reference:
//
//	https://www.tiktok.com/@user/video/123?comment_id=456        (web timestamp permalink)
//	https://vt.tiktok.com/ZSxxxx/  ->  .../video/123?share_comment_id=456  (app share button)
//
// The app's share button on a comment produces a SHORT link whose
// redirect target carries share_comment_id; the middleware resolves
// short links before dispatching, so both shapes reach the quote
// pipeline. App share links often point at a REPLY, so the scan covers
// reply threads too (comments with reply_total > 0, newest-first).
//
// When a supergroup message carries such a link, the bot fetches the
// comment (text, attached images, like count) and posts a quote credited
// to the person who shared the link. It then deletes the original message
// (repost-first contract, same as the video replayer) unless the original
// still carries attached media, which the quote does not reproduce; such a
// media-bearing original is kept.
//
//	👤 <b>sender</b> поделился(ась) комментарием к <a href="...">видео</a>:
//	текст комментария
//	❤️ 123
//
// The TikTok link is an inline "видео" label with link preview disabled;
// the comment author is not part of the quote (the point is who shared
// it and the comment content). When the bot has already reposted that
// video into the chat (tiktok_videos index), the quote replies to the
// repost; otherwise the bot downloads and posts the video first and the
// quote replies to the fresh post. Only when the video post fails (or
// the index is unwired) does the quote stand alone - the link line stays
// in every case.
//
// Source. TikTok exposes no unsigned API for comments (verified live):
// www.tiktok.com/api/comment/list answers HTTP 200 with an empty body
// without a browser-generated msToken/X-Bogus signature, the mobile app
// API answers 2146 "Please upgrade your TikTok app", and yt-dlp has no
// TikTok comment extractor. The fetch therefore goes through the public
// tikwm.com mirror API - the same cookie-free fallback the maintained
// TikTokDownloader project uses. tikwm's free tier is rate-limited to
// roughly one request per second, so every call goes through a global
// pacer.
//
// v1 gaps (documented deliberately):
//   - the scan is capped (tiktokCommentMaxRequests overall, newest
// first): on heavily commented videos a buried or old comment may fall
// outside the window and decline.
//   - fetch failures are NOT queued for /flush (unlike video downloads):
//     the public decline reply is the whole retry story.
//   - animated images (GIF stickers) in a MULTI-image comment are sent as
//     static photos (Telegram albums cannot carry animations); a
//     single-image comment keeps the animation.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mymmrac/telego"

	"github.com/veschin/bidlobot/internal/shared"
)

const (
	// msgTikTokCommentSharer is the quote header: the in-chat sharer
	// (plain display name, UserDisplay) credited with sharing the
	// comment, with the TikTok itself as an inline "видео" link (no
	// link preview). %s = sharer display name, %s = canonical video URL.
	msgTikTokCommentSharer = "\U0001F464 <b>%s</b> \u043F\u043E\u0434\u0435\u043B\u0438\u043B\u0441\u044F(\u0430\u0441\u044C) \u043A\u043E\u043C\u043C\u0435\u043D\u0442\u0430\u0440\u0438\u0435\u043C \u043A <a href=\"%s\">\u0432\u0438\u0434\u0435\u043E</a>:"

	// msgTikTokCommentLikes is the like-count line. %s = formatted count.
	msgTikTokCommentLikes = "\u2764\uFE0F %s"
)

const (
	// tiktokCommentMaxPages caps the newest-first top-level scan while
	// locating the comment (20 comments per page).
	tiktokCommentMaxPages = 10

	// tiktokCommentMaxRequests is the overall request budget for one
	// comment scan (top-level pages + reply threads); 40 x 1.5s bounds
	// the worst case at one minute.
	tiktokCommentMaxRequests = 40

	// tiktokCommentMaxReplyPages caps reply pagination per thread.
	tiktokCommentMaxReplyPages = 3

	// tiktokCommentPageCount is the tikwm page size.
	tiktokCommentPageCount = 20

	// tiktokCommentMediaCap bounds one comment image download; comment
	// stickers are small, and Telegram's photo limit is 10 MB.
	tiktokCommentMediaCap = 10 * 1024 * 1024
)

// tikwmAPIHost is the tikwm API root; a variable so tests can point the
// fetcher at a stub server. tikwmPathList serves the top-level comments
// of a video (url param), tikwmPathReply serves one comment's replies
// (video_id + comment_id params).
var tikwmAPIHost = "https://www.tikwm.com"

const (
	tikwmPathList  = "/api/comment/list"
	tikwmPathReply = "/api/comment/reply"
)

// tikwmMinInterval keeps the bot inside tikwm's 1 req/s free-tier rate
// limit (1.5s margin). A variable so tests can shrink it.
var tikwmMinInterval = 1500 * time.Millisecond

const (
	// tikwmMaxAttempts bounds retries on transient tikwm/CDN faults
	// (rate-limit code -1, HTTP 429/5xx, transport resets).
	tikwmMaxAttempts = 3

	// tikwmRequestTimeout caps one tikwm JSON metadata/comment API call.
	tikwmRequestTimeout = 30 * time.Second
)

// Per-phase deadlines inside processTikTokComment so a deep comment scan
// cannot starve video downloading/uploading or quote delivery. Package-level
// variables so tests can shrink them.
var (
	tiktokCommentFetchTimeout = 90 * time.Second
	tiktokCommentVideoTimeout = 150 * time.Second
	tiktokCommentSendTimeout  = 60 * time.Second
)

// tiktokCommentHTTPClient is the shared SSRF-hardened client for tikwm
// and image/video-CDN requests. Timeout is 0 so streaming 50 MiB videos
// uses the caller's ctx deadline (mirrorDownloadTimeout = 120s) instead of
// aborting at 30s, while ResponseHeaderTimeout (30s) bounds stalled headers.
var tiktokCommentHTTPClient = newSafeHTTPClient(0, nil)

// tiktokShortlinkHTTPClient resolves TikTok short links (vm./vt./t/) while
// restricting every hop (initial + redirects) to allowlisted TikTok hosts
// and public unicast IPs so a redirect cannot reach off-TikTok hosts.
var tiktokShortlinkHTTPClient = newSafeHTTPClient(30*time.Second, isTikTokHost)

// errTikTokCommentNotFound reports that the comment_id was not present in
// the scanned pages (deep-buried comment or a reply permalink).
var errTikTokCommentNotFound = errors.New("tiktok: comment not found in scanned pages")

// errTikTokImageTooLarge marks a downloaded image that cannot be sent as a
// Telegram photo. It is permanent: the same URL will always exceed the cap, so
// callers must drop the job instead of retrying it through /flush.
var errTikTokImageTooLarge = errors.New("tiktok: image exceeds Telegram's photo upload limit")

// --- tikwm pacer ---------------------------------------------------------

var (
	tikwmMu   sync.Mutex
	tikwmLast time.Time
)

// tikwmPace serializes and spaces tikwm requests so the bot stays inside
// the free-tier rate limit even with concurrent comment quotes, while
// honoring ctx cancellation without holding the lock across sleeps.
func tikwmPace(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tikwmMu.Lock()
	now := time.Now()
	slot := now
	if next := tikwmLast.Add(tikwmMinInterval); next.After(slot) {
		slot = next
	}
	tikwmLast = slot
	wait := slot.Sub(now)
	tikwmMu.Unlock()

	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// tikwmNotifyRateLimit pushes the shared pacer window forward after a
// tikwm rate-limit answer (code -1 or HTTP 429) so the next attempt or
// concurrent caller waits a full interval before hitting tikwm again.
func tikwmNotifyRateLimit() {
	if tikwmMinInterval <= 0 {
		return
	}
	tikwmMu.Lock()
	next := time.Now().Add(tikwmMinInterval)
	if next.After(tikwmLast) {
		tikwmLast = next
	}
	tikwmMu.Unlock()
}

// isTikwmRateLimit reports whether a tikwm error message signals a free-tier
// rate-limit rejection that should push the shared pacer window forward.
func isTikwmRateLimit(msg string) bool {
	low := strings.ToLower(msg)
	return strings.Contains(low, "limit") || strings.Contains(low, "too many") || strings.Contains(low, "frequent")
}

// isTransientTikwmError reports whether a tikwm API response code/message
// represents a transient rate-limit or upstream hiccup worth retrying.
// tikwm also returns code == -1 for permanent errors ("Url parsing is failed",
// "Video is not found or private"), so permanent messages must fail fast.
func isTransientTikwmError(code int, msg string) bool {
	if isTikwmRateLimit(msg) {
		return true
	}
	trimmed := strings.TrimSpace(msg)
	if code == -1 && trimmed == "" {
		return true
	}
	low := strings.ToLower(trimmed)
	return strings.Contains(low, "busy") || strings.Contains(low, "try again") || strings.Contains(low, "timeout")
}

// isTransientHTTPStatus reports HTTP statuses worth retrying (429 and 5xx).
func isTransientHTTPStatus(status int) bool {
	return status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

// --- Decision gate (unit-testable) ---------------------------------------

// tiktokCommentDecision is the pure gate: applies the sender exclusions
// and returns the first TikTok video permalink that carries a comment
// reference. Canonical links from the web carry comment_id; app share
// links carry share_comment_id. Short links (vm./vt.) hide both behind a
// redirect - the middleware resolves them before dispatching, this gate
// only sees raw text. Unlike tiktokDecision, a media-bearing message is
// still eligible: a comment link in a media caption is quoted, and the
// pipeline keeps that original instead of deleting it. act=false when
// the message must fall through to the video replayer or pass untouched.
func tiktokCommentDecision(msg *telego.Message) (act bool, videoURL, commentID string) {
	if msg == nil {
		return false, "", ""
	}
	if msg.From == nil || msg.From.IsBot ||
		shared.IsAnonymousAdmin(msg.From.ID) || msg.SenderChat != nil {
		return false, "", ""
	}

	var candidates []string
	for _, e := range msg.Entities {
		if (e.Type == "url" || e.Type == "text_link") && e.URL != "" {
			candidates = append(candidates, e.URL)
		}
	}
	for _, e := range msg.CaptionEntities {
		if (e.Type == "url" || e.Type == "text_link") && e.URL != "" {
			candidates = append(candidates, e.URL)
		}
	}
	for _, m := range []string{msg.Text, msg.Caption} {
		for _, sub := range tiktokURLRe.FindAllStringSubmatch(m, -1) {
			if len(sub) < 2 {
				continue
			}
			candidates = append(candidates, strings.TrimRight(sub[1], trailingPunct))
		}
	}

	for _, raw := range candidates {
		if vid, cid, ok := tiktokCommentIDFromURL(raw); ok {
			return true, vid, cid
		}
	}
	return false, "", ""
}

// hasAnyMedia reports whether the message carries any attachment the
// comment quote does not reproduce. hasAttachedMedia covers the video-
// replayer set; photos, audio, voice and stickers must also protect the
// original from deletion by the quote pipeline.
func hasAnyMedia(msg *telego.Message) bool {
	if msg == nil {
		return false
	}
	return hasAttachedMedia(msg) || len(msg.Photo) > 0 ||
		msg.Audio != nil || msg.Voice != nil || msg.Sticker != nil
}

// tiktokCommentIDFromURL extracts the comment reference from one TikTok
// URL. Both param spellings are accepted: comment_id (web timestamp
// permalink) and share_comment_id (app share button). Supports /video/,
// /photo/, and mobile /v/<id>.html paths. Returns the canonical video URL
// (tracking query stripped - what tikwm expects) and the comment id.
func tiktokCommentIDFromURL(raw string) (videoURL, commentID string, ok bool) {
	u, err := url.Parse(ensureScheme(raw))
	if err != nil || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) || u.User != nil || !isTikTokHost(u.Host) {
		return "", "", false
	}
	vid := tiktokVideoID(raw)
	if vid == "" {
		return "", "", false
	}
	cid := u.Query().Get("comment_id")
	if cid == "" {
		cid = u.Query().Get("share_comment_id")
	}
	if cid == "" {
		return "", "", false
	}
	if strings.Contains(u.Path, "/video/") || strings.Contains(u.Path, "/photo/") {
		return "https://" + u.Host + u.Path, cid, true
	}
	// Mobile /v/<id>.html links canonicalize to the standard video URL form
	// so tikwm's comment and media endpoints handle them uniformly.
	return "https://www.tiktok.com/@/video/" + vid, cid, true
}

// isTikTokShortLink reports a redirect link (vm./vt./t. or /t/ or
// /i18n/share/) that may hide a comment permalink behind its Location header.
func isTikTokShortLink(raw string) bool {
	u, err := url.Parse(ensureScheme(raw))
	if err != nil || !isTikTokHost(u.Host) {
		return false
	}
	host := strings.ToLower(u.Host)
	if h, _, ok := strings.Cut(host, ":"); ok {
		host = h
	}
	if host == "vm.tiktok.com" || host == "vt.tiktok.com" || host == "t.tiktok.com" {
		return true
	}
	if rest, ok := strings.CutPrefix(u.Path, "/t/"); ok && strings.Trim(rest, "/") != "" {
		return true
	}
	if strings.HasPrefix(u.Path, "/i18n/share/") {
		return true
	}
	return false
}

// normalizeTikTokHTTPS ensures a scheme and upgrades http:// to https://
// on allowlisted TikTok hosts without mutating non-TikTok URLs (e.g.
// local httptest stubs).
func normalizeTikTokHTTPS(raw string) string {
	s := ensureScheme(raw)
	u, err := url.Parse(s)
	if err != nil {
		return s
	}
	if strings.EqualFold(u.Scheme, "http") && isTikTokHost(u.Host) {
		u.Scheme = "https"
		return u.String()
	}
	return s
}

// resolveTikTokURL follows redirect hops of a TikTok link and returns
// the resolved URL ("" on error).
func resolveTikTokURL(ctx context.Context, client *http.Client, raw string) string {
	resolved, _ := resolveTikTokURLWithErr(ctx, client, raw)
	return resolved
}

// resolveTikTokURLWithErr walks redirect Location headers step-by-step
// without downloading the final www.tiktok.com HTML page. Stopping on the
// first Location that carries a comment or canonical video/photo ID avoids
// TLS-SNI EOF failures on www.tiktok.com while keeping SSRF allowlist
// enforcement active on every hop.
func resolveTikTokURLWithErr(ctx context.Context, client *http.Client, raw string) (string, error) {
	if client == nil {
		return "", errors.New("nil http client")
	}
	var hostAllowed func(string) bool
	requireHTTPS := false
	if srt, ok := client.Transport.(*safeRoundTripper); ok {
		hostAllowed = srt.hostAllowed
		requireHTTPS = true
	}
	hopClient := *client
	hopClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	cur := normalizeTikTokHTTPS(raw)
	for hop := range 10 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cur, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36")
		resp, err := hopClient.Do(req)
		if err != nil {
			if hop > 0 && validTikTokURL(cur) {
				return cur, nil
			}
			return "", err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()

		loc := resp.Header.Get("Location")
		if resp.StatusCode < 300 || resp.StatusCode >= 400 || loc == "" {
			return resp.Request.URL.String(), nil
		}

		nextURL, err := req.URL.Parse(loc)
		if err != nil {
			return "", fmt.Errorf("invalid redirect location: %w", err)
		}
		if nextURL.User != nil {
			return "", errors.New("ssrf: redirect with userinfo rejected")
		}
		if !strings.EqualFold(nextURL.Scheme, "http") && !strings.EqualFold(nextURL.Scheme, "https") {
			return "", fmt.Errorf("ssrf: redirect scheme %q rejected", nextURL.Scheme)
		}
		if strings.EqualFold(nextURL.Scheme, "http") && isTikTokHost(nextURL.Host) {
			nextURL.Scheme = "https"
		}
		if requireHTTPS && !strings.EqualFold(nextURL.Scheme, "https") {
			return "", fmt.Errorf("ssrf: non-https redirect %q rejected", nextURL.Scheme)
		}
		if hostAllowed != nil && !hostAllowed(strings.ToLower(nextURL.Hostname())) {
			return "", fmt.Errorf("ssrf: redirect host %q not in allowlist", nextURL.Hostname())
		}

		nextStr := nextURL.String()
		// Stop before fetching the final page once the Location already
		// yields the comment reference or canonical video/photo URL.
		if _, _, ok := tiktokCommentIDFromURL(nextStr); ok {
			return nextStr, nil
		}
		if !isTikTokShortLink(nextStr) && tiktokVideoID(nextStr) != "" {
			return nextStr, nil
		}
		cur = nextStr
	}
	return "", errors.New("ssrf: stopped after 10 redirects")
}

// tiktokVideoID extracts the numeric item id from a TikTok /video/,
// /photo/, or mobile /v/<id>.html URL path ("" when absent).
func tiktokVideoID(videoURL string) string {
	u, err := url.Parse(ensureScheme(videoURL))
	if err != nil {
		return ""
	}
	for _, marker := range []string{"/video/", "/photo/", "/v/"} {
		_, id, ok := strings.Cut(u.Path, marker)
		if !ok {
			continue
		}
		if rest, _, ok := strings.Cut(id, "/"); ok {
			id = rest
		}
		id = strings.TrimSuffix(id, ".html")
		if id != "" {
			return id
		}
	}
	return ""
}

// --- Fetch ----------------------------------------------------------------

// tikwmCommentUser is the author subset the quote needs.
type tikwmCommentUser struct {
	UniqueID string `json:"unique_id"`
	Nickname string `json:"nickname"`
}

// tikwmComment is one tikwm comment row. Images is a plain list of signed
// CDN URLs (comment stickers/photos, including GIFs).
type tikwmComment struct {
	ID         string           `json:"id"`
	Text       string           `json:"text"`
	User       tikwmCommentUser `json:"user"`
	Images     []string         `json:"images"`
	ReplyTotal int              `json:"reply_total"`
	DiggCount  int64            `json:"digg_count"`
}

// tikwmCommentPage is one comment-list response. code 0 = success.
type tikwmCommentPage struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		Comments []tikwmComment `json:"comments"`
		Cursor   int            `json:"cursor"`
		HasMore  bool           `json:"hasMore"`
	} `json:"data"`
}

// tikwmGet performs one paced tikwm GET and decodes the page, retrying
// transient rate-limit (-1), HTTP 429/5xx, and transport faults within the
// scan budget.
func tikwmGet(ctx context.Context, client *http.Client, budget *int, path string, q url.Values) (tikwmCommentPage, error) {
	var lastErr error
	for attempt := 1; attempt <= tikwmMaxAttempts; attempt++ {
		if *budget <= 0 {
			if lastErr != nil {
				return tikwmCommentPage{}, lastErr
			}
			return tikwmCommentPage{}, errTikTokCommentNotFound
		}
		if err := tikwmPace(ctx); err != nil {
			return tikwmCommentPage{}, err
		}
		*budget--

		reqCtx, cancel := context.WithTimeout(ctx, tikwmRequestTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, tikwmAPIHost+path+"?"+q.Encode(), nil)
		if err != nil {
			cancel()
			return tikwmCommentPage{}, fmt.Errorf("building tikwm request: %w", err)
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36")

		resp, err := client.Do(req)
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return tikwmCommentPage{}, ctx.Err()
			}
			lastErr = fmt.Errorf("tikwm request: %w", err)
			if attempt < tikwmMaxAttempts && *budget > 0 && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tikwmCommentPage{}, lastErr
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		cancel()

		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("tikwm status %d", resp.StatusCode)
			if resp.StatusCode == http.StatusTooManyRequests {
				tikwmNotifyRateLimit()
			}
			if isTransientHTTPStatus(resp.StatusCode) && attempt < tikwmMaxAttempts && *budget > 0 && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tikwmCommentPage{}, lastErr
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return tikwmCommentPage{}, ctx.Err()
			}
			lastErr = fmt.Errorf("reading tikwm body: %w", readErr)
			if attempt < tikwmMaxAttempts && *budget > 0 && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tikwmCommentPage{}, lastErr
		}

		var parsed tikwmCommentPage
		if err := json.Unmarshal(body, &parsed); err != nil {
			return tikwmCommentPage{}, fmt.Errorf("decoding tikwm response: %w", err)
		}
		if parsed.Code != 0 {
			lastErr = fmt.Errorf("tikwm error %d: %s", parsed.Code, parsed.Msg)
			if isTikwmRateLimit(parsed.Msg) {
				tikwmNotifyRateLimit()
			}
			if isTransientTikwmError(parsed.Code, parsed.Msg) && attempt < tikwmMaxAttempts && *budget > 0 && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tikwmCommentPage{}, lastErr
		}
		return parsed, nil
	}
	return tikwmCommentPage{}, lastErr
}

// fetchTikTokComment locates one comment by id: first the top-level list
// (newest-first), then the reply threads of comments that have replies -
// app share links often point at a reply. The returned cursor (not page
// math) drives each loop: tikwm's cursor does not always advance by
// count, and a non-advancing cursor stops the scan. The overall request
// budget bounds the worst-case wall time (1.5s per request).
func fetchTikTokComment(ctx context.Context, client *http.Client, videoURL, commentID string) (tikwmComment, error) {
	budget := tiktokCommentMaxRequests

	// Phase 1: top-level pages.
	var threads []tikwmComment
	cursor := 0
	for range tiktokCommentMaxPages {
		if budget <= 0 {
			return tikwmComment{}, errTikTokCommentNotFound
		}
		parsed, err := tikwmGet(ctx, client, &budget, tikwmPathList, url.Values{
			"url":    {videoURL},
			"count":  {strconv.Itoa(tiktokCommentPageCount)},
			"cursor": {strconv.Itoa(cursor)},
		})
		if err != nil {
			return tikwmComment{}, err
		}
		for _, c := range parsed.Data.Comments {
			if c.ID == commentID {
				return c, nil
			}
			if c.ReplyTotal > 0 {
				threads = append(threads, c)
			}
		}
		if !parsed.Data.HasMore || parsed.Data.Cursor <= cursor {
			break
		}
		cursor = parsed.Data.Cursor
	}

	// Phase 2: reply threads, newest threads first.
	videoID := tiktokVideoID(videoURL)
	if videoID == "" {
		return tikwmComment{}, errTikTokCommentNotFound
	}
	for _, parent := range threads {
		cursor := 0
		for range tiktokCommentMaxReplyPages {
			if budget <= 0 {
				return tikwmComment{}, errTikTokCommentNotFound
			}
			parsed, err := tikwmGet(ctx, client, &budget, tikwmPathReply, url.Values{
				"video_id":   {videoID},
				"comment_id": {parent.ID},
				"count":      {strconv.Itoa(tiktokCommentPageCount)},
				"cursor":     {strconv.Itoa(cursor)},
			})
			if err != nil {
				return tikwmComment{}, err
			}
			for _, c := range parsed.Data.Comments {
				if c.ID == commentID {
					return c, nil
				}
			}
			if !parsed.Data.HasMore || parsed.Data.Cursor <= cursor {
				break
			}
			cursor = parsed.Data.Cursor
		}
	}
	return tikwmComment{}, errTikTokCommentNotFound
}

// tiktokCommentCaption builds the HTML caption within Telegram's 4096
// UTF-16 text limit. Use tiktokCommentCaptionLimit with telegoCaptionLimit
// for photo/animation/album sends.
func tiktokCommentCaption(sharer, text string, likes int64, videoURL string) string {
	return tiktokCommentCaptionLimit(sharer, text, likes, videoURL, telegoTextLimit)
}

// tiktokCommentCaptionLimit builds the HTML caption: the in-chat sharer
// credited with the comment, the comment text (if any), and the like
// count, defusing @mentions and truncating comment text to fit limit
// UTF-16 code units without breaking HTML tags or entities.
func tiktokCommentCaptionLimit(sharer, text string, likes int64, videoURL string, limit int) string {
	header := fmt.Sprintf(msgTikTokCommentSharer,
		html.EscapeString(shared.DefuseMentions(sharer)), html.EscapeString(videoURL))
	likesLine := fmt.Sprintf(msgTikTokCommentLikes, shared.FormatNumber(likes))
	if text == "" {
		return header + "\n" + likesLine
	}
	rem := limit - utf16Len(header) - utf16Len(likesLine) - 2
	defused := shared.DefuseMentions(text)
	trimmed := truncateHTMLPlain(defused, rem)
	if trimmed == "" {
		return header + "\n" + likesLine
	}
	return header + "\n" + html.EscapeString(trimmed) + "\n" + likesLine
}

// --- Delivery -------------------------------------------------------------

// replyParams returns the Telegram reply parameters for replyTo (0 = no
// reply).
func replyParams(replyTo int) *telego.ReplyParameters {
	if replyTo == 0 {
		return nil
	}
	return &telego.ReplyParameters{MessageID: replyTo}
}

// sendTikTokComment delivers the quote as exactly one message: text, a
// single image (URL first, download fallback), or a photo album. replyTo
// makes the message a reply (0 = standalone). threadID preserves forum
// topic placement.
func sendTikTokComment(
	ctx context.Context,
	snd youtubeMediaSender,
	client *http.Client,
	workDir string,
	chatID int64,
	threadID int,
	caption string,
	images []string,
	replyTo int,
) ([]sentMessage, error) {
	switch {
	case len(images) == 0:
		m, err := snd.SendMessage(ctx, &telego.SendMessageParams{
			ChatID:             telego.ChatID{ID: chatID},
			MessageThreadID:    threadID,
			Text:               caption,
			ParseMode:          telego.ModeHTML,
			LinkPreviewOptions: &telego.LinkPreviewOptions{IsDisabled: true},
			ReplyParameters:    replyParams(replyTo),
		})
		if err != nil {
			return nil, err
		}
		return confirmSentMessage(m)

	case len(images) == 1:
		ids, err := sendCommentSingleImage(ctx, snd, chatID, threadID, caption, images[0], replyTo)
		if err == nil {
			return ids, nil
		}
		ids, ferr := sendCommentLocalImage(ctx, snd, client, workDir, chatID, threadID, caption, images[0], replyTo)
		if ferr != nil {
			return nil, err
		}
		return ids, nil

	default:
		if len(images) > xpostMaxAlbumItems {
			images = images[:xpostMaxAlbumItems]
		}
		ids, err := sendCommentAlbum(ctx, snd, chatID, threadID, caption, images, replyTo)
		if err == nil {
			return ids, nil
		}
		ids, ferr := sendCommentLocalAlbum(ctx, snd, client, workDir, chatID, threadID, caption, images, replyTo)
		if ferr != nil {
			return nil, err
		}
		return ids, nil
	}
}

// isGIFMedia reports an animated image by URL extension.
func isGIFMedia(u string) bool {
	return strings.HasSuffix(strings.ToLower(u), ".gif")
}

// sendCommentSingleImage sends one image by URL: animation for GIFs,
// photo otherwise. replyTo makes the message a reply (0 = standalone).
func sendCommentSingleImage(ctx context.Context, snd youtubeMediaSender, chatID int64, threadID int, caption, imageURL string, replyTo int) ([]sentMessage, error) {
	if isGIFMedia(imageURL) {
		m, err := snd.SendAnimation(ctx, &telego.SendAnimationParams{
			ChatID:          telego.ChatID{ID: chatID},
			MessageThreadID: threadID,
			Animation:       telego.InputFile{URL: imageURL},
			Caption:         caption,
			ParseMode:       telego.ModeHTML,
			ReplyParameters: replyParams(replyTo),
		})
		if err != nil {
			return nil, err
		}
		return confirmSentMessage(m)
	}
	m, err := snd.SendPhoto(ctx, &telego.SendPhotoParams{
		ChatID:          telego.ChatID{ID: chatID},
		MessageThreadID: threadID,
		Photo:           telego.InputFile{URL: imageURL},
		Caption:         caption,
		ParseMode:       telego.ModeHTML,
		ReplyParameters: replyParams(replyTo),
	})
	if err != nil {
		return nil, err
	}
	return confirmSentMessage(m)
}

// downloadCommentImage fetches one comment image into workDir with a
// per-image timeout matching slideshowDownloadPerAttachment.
func downloadCommentImage(ctx context.Context, client *http.Client, imageURL, path string) error {
	parsed, err := url.Parse(imageURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return fmt.Errorf("invalid image URL")
	}
	imgCtx, cancel := context.WithTimeout(ctx, tikwmRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(imgCtx, http.MethodGet, imageURL, nil)
	if err != nil {
		return fmt.Errorf("building image request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("image request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("image status %d", resp.StatusCode)
	}
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("creating image file: %w", err)
	}
	written, copyErr := io.Copy(file, io.LimitReader(resp.Body, tiktokCommentMediaCap+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || written > tiktokCommentMediaCap {
		os.Remove(path)
		if copyErr != nil {
			return fmt.Errorf("downloading image: %w", copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("closing image: %w", closeErr)
		}
		return fmt.Errorf("%w (%d bytes)", errTikTokImageTooLarge, tiktokCommentMediaCap)
	}
	return nil
}

// sendCommentLocalImage is the download fallback for one image: sniffs the
// bytes so a GIF keeps its animation even when the URL lied.
func sendCommentLocalImage(ctx context.Context, snd youtubeMediaSender, client *http.Client, workDir string, chatID int64, threadID int, caption, imageURL string, replyTo int) ([]sentMessage, error) {
	path := filepath.Join(workDir, "comment-img")
	if err := downloadCommentImage(ctx, client, imageURL, path); err != nil {
		return nil, err
	}
	head := make([]byte, 512)
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	n, _ := f.Read(head)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if http.DetectContentType(head[:n]) == "image/gif" {
		m, err := snd.SendAnimation(ctx, &telego.SendAnimationParams{
			ChatID:          telego.ChatID{ID: chatID},
			MessageThreadID: threadID,
			Animation:       telego.InputFile{File: f},
			Caption:         caption,
			ParseMode:       telego.ModeHTML,
			ReplyParameters: replyParams(replyTo),
		})
		if err != nil {
			return nil, err
		}
		return confirmSentMessage(m)
	}
	m, err := snd.SendPhoto(ctx, &telego.SendPhotoParams{
		ChatID:          telego.ChatID{ID: chatID},
		MessageThreadID: threadID,
		Photo:           telego.InputFile{File: f},
		Caption:         caption,
		ParseMode:       telego.ModeHTML,
		ReplyParameters: replyParams(replyTo),
	})
	if err != nil {
		return nil, err
	}
	return confirmSentMessage(m)
}

// sendCommentAlbum sends 2+ images as one album by URL, caption on the
// first item. replyTo makes the album a reply (0 = standalone).
func sendCommentAlbum(ctx context.Context, snd youtubeMediaSender, chatID int64, threadID int, caption string, images []string, replyTo int) ([]sentMessage, error) {
	if len(images) > xpostMaxAlbumItems {
		images = images[:xpostMaxAlbumItems]
	}
	media := make([]telego.InputMedia, 0, len(images))
	for i, imageURL := range images {
		item := &telego.InputMediaPhoto{Media: telego.InputFile{URL: imageURL}}
		if i == 0 {
			item.Caption = caption
			item.ParseMode = telego.ModeHTML
		}
		media = append(media, item)
	}
	sent, err := snd.SendMediaGroup(ctx, &telego.SendMediaGroupParams{
		ChatID:          telego.ChatID{ID: chatID},
		MessageThreadID: threadID,
		Media:           media,
		ReplyParameters: replyParams(replyTo),
	})
	if err != nil {
		return nil, err
	}
	return confirmSentMessages(sent)
}

// sendCommentLocalAlbum is the download fallback for albums. GIF items
// degrade to static photos (Telegram albums cannot carry animations).
func sendCommentLocalAlbum(ctx context.Context, snd youtubeMediaSender, client *http.Client, workDir string, chatID int64, threadID int, caption string, images []string, replyTo int) ([]sentMessage, error) {
	if len(images) > xpostMaxAlbumItems {
		images = images[:xpostMaxAlbumItems]
	}
	media := make([]telego.InputMedia, 0, len(images))
	for i, imageURL := range images {
		path := filepath.Join(workDir, "comment-img-"+strconv.Itoa(i))
		if err := downloadCommentImage(ctx, client, imageURL, path); err != nil {
			return nil, err
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		item := &telego.InputMediaPhoto{Media: telego.InputFile{File: f}}
		if i == 0 {
			item.Caption = caption
			item.ParseMode = telego.ModeHTML
		}
		media = append(media, item)
	}
	sent, err := snd.SendMediaGroup(ctx, &telego.SendMediaGroupParams{
		ChatID:          telego.ChatID{ID: chatID},
		MessageThreadID: threadID,
		Media:           media,
		ReplyParameters: replyParams(replyTo),
	})
	if err != nil {
		return nil, err
	}
	return confirmSentMessages(sent)
}

// --- Pipeline -------------------------------------------------------------

// downloadTikTokVideo downloads and validates (size, audio) a TikTok
// video into workDir, mirroring the repost pipeline's checks. A variable
// so tests can stub it. The returned path must be os.Remove'd by the
// caller.
var downloadTikTokVideo = defaultDownloadTikTokVideo

func defaultDownloadTikTokVideo(ctx context.Context, tiktokURL, workDir string) (string, error) {
	post, err := downloadTikTok(ctx, tiktokURL, workDir)
	if err != nil {
		return "", err
	}
	// This consumer specifically needs a video to accompany a comment quote.
	if len(post.Images) > 0 {
		return "", errNoVideo
	}
	videoPath := post.VideoPath
	if err := validateTikTokVideo(videoPath); err != nil {
		return "", err
	}
	return videoPath, nil
}

// validateTikTokVideo applies the repost gate to a downloaded video:
// size cap and audio presence (TikTok serves muted variants to
// non-browser clients - never post a silent video).
func validateTikTokVideo(videoPath string) error {
	fi, err := os.Stat(videoPath)
	if err != nil {
		return err
	}
	if fi.Size() > maxVideoSize {
		return fmt.Errorf("tiktok: %w (%d bytes)", errVideoTooLarge, fi.Size())
	}
	if !ffprobeHasAudio(videoPath) {
		return errors.New("tiktok: no audio stream")
	}
	return nil
}

// postTikTokVideo downloads and posts tiktokURL as a bare repost (no
// caption: the quoting comment carries the attribution), records the
// owner and the repost index, and returns the new message id. Returns 0
// on any failure - the caller then quotes the comment standalone.
func postTikTokVideo(
	ctx context.Context,
	snd youtubeMediaSender,
	log *slog.Logger,
	workDir string,
	chatID int64,
	threadID int,
	videoURL string,
	sharer *telego.User,
	owners ownerRecorder,
	videos tiktokVideoIndex,
) int {
	videoPath, err := downloadTikTokVideo(ctx, videoURL, workDir)
	if err != nil {
		log.Warn("tiktok comment: video download failed, quoting standalone",
			"chat_id", chatID, "url", videoURL, "error", err)
		return 0
	}
	defer os.Remove(videoPath)

	file, err := os.Open(videoPath)
	if err != nil {
		log.Warn("tiktok comment: opening video failed, quoting standalone",
			"chat_id", chatID, "error", err)
		return 0
	}
	defer file.Close()

	sent, err := snd.SendVideo(ctx, &telego.SendVideoParams{
		ChatID:          telego.ChatID{ID: chatID},
		MessageThreadID: threadID,
		Video:           telego.InputFile{File: file},
	})
	if err != nil || sent == nil || sent.MessageID <= 0 {
		log.Warn("tiktok comment: video send failed, quoting standalone",
			"chat_id", chatID, "error", err)
		return 0
	}

	if owners != nil {
		owners.RecordOwner(ownerRecord{
			ChatID:   chatID,
			MsgID:    sent.GetMessageID(),
			ThreadID: sent.MessageThreadID,
			Owner:    sharer,
			Text:     repMessageText(sent),
		})
	}
	if videos != nil {
		if vid := tiktokVideoID(videoURL); vid != "" {
			if rerr := videos.RecordVideo(ctx, chatID, vid, sent.GetMessageID()); rerr != nil {
				log.Warn("tiktok comment: recording video index failed",
					"chat_id", chatID, "video_id", vid, "error", rerr)
			}
		}
	}
	return sent.GetMessageID()
}

// processTikTokComment runs the full comment pipeline: fetch, quote, owner
// attribution, delete-original. When videos records a bot repost of the
// video in this chat, the quote replies to it; on an index miss the bot
// posts the video first (postTikTokVideo) and replies to the fresh post.
// If the reply send fails (repost deleted) the quote falls back to
// standalone. Runs on its own goroutine (started by the tiktokReposter
// middleware) so the sequential update loop never stalls.
func processTikTokComment(
	ctx context.Context,
	snd youtubeMediaSender,
	log *slog.Logger,
	client *http.Client,
	owners ownerRecorder,
	videos tiktokVideoIndex,
	msg *telego.Message,
	videoURL, commentID string,
) {
	chatID := msg.Chat.ID
	msgID := msg.GetMessageID()
	threadID := msg.MessageThreadID

	fetchCtx, fetchCancel := context.WithTimeout(ctx, tiktokCommentFetchTimeout)
	comment, err := fetchTikTokComment(fetchCtx, client, videoURL, commentID)
	fetchCancel()
	if err != nil {
		log.Warn("tiktok comment: fetch failed",
			"chat_id", chatID, "message_id", msgID, "comment_id", commentID, "error", err)
		sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "tiktok comment: decline note send failed")
		return
	}

	workDir, err := os.MkdirTemp("", "bidlobot-ttcomment-")
	if err != nil {
		log.Error("tiktok comment: temp dir failed", "chat_id", chatID, "error", err)
		sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "tiktok comment: decline note send failed")
		return
	}
	defer os.RemoveAll(workDir)

	captionLimit := telegoTextLimit
	if len(comment.Images) > 0 {
		captionLimit = telegoCaptionLimit
	}
	caption := tiktokCommentCaptionLimit(plainUserDisplay(msg.From.Username, msg.From.FirstName),
		comment.Text, comment.DiggCount, videoURL, captionLimit)

	replyTo := 0
	if videos != nil {
		videoCtx, videoCancel := context.WithTimeout(ctx, tiktokCommentVideoTimeout)
		if id, ok, ferr := videos.FindVideo(videoCtx, chatID, tiktokVideoID(videoURL)); ferr != nil {
			log.Warn("tiktok comment: video index lookup failed",
				"chat_id", chatID, "error", ferr)
		} else if ok {
			// The bot already reposted this video: reply to it.
			replyTo = id
		} else if !hasAttachedMedia(msg) {
			// The video is not in the chat and the original does not
			// carry it: post it first, then reply the comment to the
			// fresh post. A media-bearing original is kept instead of
			// being duplicated.
			replyTo = postTikTokVideo(videoCtx, snd, log, workDir, chatID, threadID, videoURL, msg.From, owners, videos)
		}
		videoCancel()
	}

	sendCtx, sendCancel := context.WithTimeout(ctx, tiktokCommentSendTimeout)
	sent, sendErr := sendTikTokComment(sendCtx, snd, client, workDir, chatID, threadID, caption, comment.Images, replyTo)
	if sendErr != nil && replyTo != 0 && sendCtx.Err() == nil {
		// Reply target gone (the repost was deleted): resend standalone.
		log.Info("tiktok comment: reply send failed, resending standalone",
			"chat_id", chatID, "message_id", msgID, "reply_to", replyTo, "error", sendErr)
		sent, sendErr = sendTikTokComment(sendCtx, snd, client, workDir, chatID, threadID, caption, comment.Images, 0)
	}
	sendCancel()
	if sendErr != nil {
		log.Warn("tiktok comment: quote send failed; leaving original intact",
			"chat_id", chatID, "message_id", msgID, "error", sendErr)
		sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "tiktok comment: decline note send failed")
		return
	}

	// Reactions on the bot's quote credit whoever posted the link.
	if owners != nil {
		for _, m := range sent {
			owners.RecordOwner(ownerRecord{
				ChatID:   chatID,
				MsgID:    m.ID,
				ThreadID: m.ThreadID,
				Owner:    msg.From,
				// The comment's own words: the caption around them is
				// the bot's markup and the video is the reply target.
				Text: comment.Text,
			})
		}
	}

	if hasAnyMedia(msg) {
		log.Info("tiktok comment: quote sent; media original kept",
			"chat_id", chatID, "message_id", msgID, "comment_id", commentID)
	} else if delErr := snd.DeleteMessage(ctx, &telego.DeleteMessageParams{
		ChatID:    telego.ChatID{ID: chatID},
		MessageID: msgID,
	}); delErr != nil {
		log.Info("tiktok comment: quote sent but delete failed; original kept",
			"chat_id", chatID, "message_id", msgID, "error", delErr)
	}

	log.Info("tiktok comment: quoted",
		"chat_id", chatID, "message_id", msgID, "comment_id", commentID, "images", len(comment.Images))
}
