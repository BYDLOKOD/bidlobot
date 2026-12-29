package bot

// TikTok video source through the public tikwm mirror.
//
// The ISP that carries the bot filters TikTok web by TLS SNI: the
// production log holds 24 DNS failures and 7 TLS-EOF failures from the
// yt-dlp path, which fetches TikTok pages. tikwm does the page fetch on
// its own side and hands back a signed, watermark-free MP4 on a
// *.tiktokcdn-us.com host, which the same egress reaches without
// trouble. So the mirror is tried first and yt-dlp remains the fallback.
//
// Measured from the production egress on 2026-09-12: 6/6 fetches of the
// queued https://vt.tiktok.com/ZSq5d4Rxh video returned 200/1067861
// bytes in 1.1-1.5s.
//
// Responses use the same envelope as the comment endpoints
// (code/msg/data); the comment fetcher and this one share the tikwm
// pacer, so the free-tier rate limit sees one client.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// tikwmPathVideo is the tikwm media endpoint. Same host and envelope as
// the comment endpoints.
const tikwmPathVideo = "/api/"

// mirrorDownloadTimeout bounds one metadata call plus the CDN transfer.
const mirrorDownloadTimeout = 120 * time.Second

// tiktokPost distinguishes photo posts from videos before touching Play:
// for photo posts Play may be an audio track, not an MP4.
type tiktokPost struct {
	ID             string
	VideoPath      string
	Images         []string
	AudioURL       string
	AudioTitle     string
	AudioPerformer string
}

// tiktokMediaResponse is one tikwm media row. Images is the photo-post
// signal: a video row carries no images key at all (measured on the
// production egress 2026-09-12), while a /photo/ post carries one entry
// per slide.
type tiktokMediaResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		ID        string   `json:"id"`
		Play      string   `json:"play"`
		Size      int64    `json:"size"`
		Images    []string `json:"images"`
		Music     string   `json:"music"`
		MusicInfo struct {
			Play   string `json:"play"`
			Title  string `json:"title"`
			Author string `json:"author"`
		} `json:"music_info"`
	} `json:"data"`
}

// fetchTikTokMedia asks tikwm to resolve rawURL and returns the media
// row, retrying transient rate-limit (-1), HTTP 429/5xx, and transport
// errors up to tikwmMaxAttempts times. The pacer spaces calls against the
// comment fetcher so the shared free-tier budget is respected.
func fetchTikTokMedia(ctx context.Context, client *http.Client, rawURL string) (tiktokMediaResponse, error) {
	var lastErr error
	for attempt := 1; attempt <= tikwmMaxAttempts; attempt++ {
		if err := tikwmPace(ctx); err != nil {
			return tiktokMediaResponse{}, err
		}

		reqCtx, cancel := context.WithTimeout(ctx, tikwmRequestTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet,
			tikwmAPIHost+tikwmPathVideo+"?url="+url.QueryEscape(ensureScheme(rawURL)), nil)
		if err != nil {
			cancel()
			return tiktokMediaResponse{}, fmt.Errorf("building tikwm request: %w", err)
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36")

		resp, err := client.Do(req)
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return tiktokMediaResponse{}, ctx.Err()
			}
			lastErr = fmt.Errorf("tikwm request: %w", err)
			if attempt < tikwmMaxAttempts && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tiktokMediaResponse{}, lastErr
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		cancel()

		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("tikwm status %d", resp.StatusCode)
			if resp.StatusCode == http.StatusTooManyRequests {
				tikwmNotifyRateLimit()
			}
			if isTransientHTTPStatus(resp.StatusCode) && attempt < tikwmMaxAttempts && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tiktokMediaResponse{}, lastErr
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return tiktokMediaResponse{}, ctx.Err()
			}
			lastErr = fmt.Errorf("reading tikwm body: %w", readErr)
			if attempt < tikwmMaxAttempts && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tiktokMediaResponse{}, lastErr
		}

		var parsed tiktokMediaResponse
		if err := json.Unmarshal(body, &parsed); err != nil {
			return tiktokMediaResponse{}, fmt.Errorf("decoding tikwm response: %w", err)
		}
		if parsed.Code != 0 {
			lastErr = fmt.Errorf("tikwm error %d: %s", parsed.Code, parsed.Msg)
			if isTikwmRateLimit(parsed.Msg) {
				tikwmNotifyRateLimit()
			}
			if isTransientTikwmError(parsed.Code, parsed.Msg) && attempt < tikwmMaxAttempts && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tiktokMediaResponse{}, lastErr
		}
		return parsed, nil
	}
	return tiktokMediaResponse{}, lastErr
}

// downloadFromMirror resolves a post. Images take precedence over Play,
// even when the music URL is reachable and the mirror reports a size.
// Video byte limits use the streamed size, not the metadata/header.
// Transient CDN faults (HTTP 429/5xx or stream resets) retry up to
// tikwmMaxAttempts times; permanent errors (>50 MiB, non-429 4xx) fail fast.
func downloadFromMirror(ctx context.Context, client *http.Client, rawURL, workDir string) (tiktokPost, error) {
	media, err := fetchTikTokMedia(ctx, client, rawURL)
	if err != nil {
		return tiktokPost{}, err
	}
	post := tiktokPost{ID: media.Data.ID, Images: media.Data.Images}
	if len(post.Images) > 0 {
		post.AudioURL = media.Data.MusicInfo.Play
		if post.AudioURL == "" {
			post.AudioURL = media.Data.Music
		}
		if post.AudioURL == "" {
			post.AudioURL = media.Data.Play
		}
		post.AudioTitle = media.Data.MusicInfo.Title
		post.AudioPerformer = media.Data.MusicInfo.Author
		return post, nil
	}
	if media.Data.Play == "" {
		return tiktokPost{}, errors.New("tikwm: no play url")
	}
	playURL, err := url.Parse(media.Data.Play)
	if err != nil || (playURL.Scheme != "http" && playURL.Scheme != "https") || playURL.Host == "" || playURL.User != nil {
		return tiktokPost{}, errors.New("tikwm: invalid play url")
	}
	if media.Data.Size > maxVideoSize {
		return tiktokPost{}, fmt.Errorf("tikwm: %w (reported %d bytes)", errVideoTooLarge, media.Data.Size)
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, mirrorDownloadTimeout)
		defer cancel()
	}

	path := filepath.Join(workDir, "video.mp4")
	var lastErr error
	for attempt := 1; attempt <= tikwmMaxAttempts; attempt++ {
		if ctx.Err() != nil {
			return tiktokPost{}, ctx.Err()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, media.Data.Play, nil)
		if err != nil {
			return tiktokPost{}, fmt.Errorf("building cdn request: %w", err)
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36")
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return tiktokPost{}, ctx.Err()
			}
			lastErr = fmt.Errorf("cdn request: %w", err)
			if attempt < tikwmMaxAttempts && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tiktokPost{}, lastErr
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			lastErr = fmt.Errorf("cdn status %d", resp.StatusCode)
			if isTransientHTTPStatus(resp.StatusCode) && attempt < tikwmMaxAttempts && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tiktokPost{}, lastErr
		}

		f, err := os.Create(path)
		if err != nil {
			resp.Body.Close()
			return tiktokPost{}, fmt.Errorf("create %s: %w", path, err)
		}
		written, copyErr := io.Copy(f, io.LimitReader(resp.Body, maxVideoSize+1))
		resp.Body.Close()
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil || written > maxVideoSize {
			os.Remove(path)
			if written > maxVideoSize {
				return tiktokPost{}, fmt.Errorf("tiktok: %w (%d bytes)", errVideoTooLarge, written)
			}
			if closeErr != nil {
				return tiktokPost{}, fmt.Errorf("closing %s: %w", path, closeErr)
			}
			if ctx.Err() != nil {
				return tiktokPost{}, ctx.Err()
			}
			lastErr = fmt.Errorf("reading cdn body: %w", copyErr)
			if attempt < tikwmMaxAttempts && waitContext(ctx, tikwmMinInterval) {
				continue
			}
			return tiktokPost{}, lastErr
		}
		post.VideoPath = path
		return post, nil
	}
	return tiktokPost{}, lastErr
}
