package bot

// Spotify track repost. The shared pipeline lives in repost_common.go;
// this file holds what is Spotify-specific: link detection, metadata lookup
// (canonical track ID -> public Spotify oEmbed plus the embed page's artist
// list), the yt-dlp audio download (an UNVERIFIED YouTube search result
// matched by artist/title, not a Spotify recording; mp3 extraction), the
// audio upload tail and the two entry points (live message, /flush retry).
//
// Spotify streams are DRM-protected, so no raw audio is fetched from
// Spotify itself: only public metadata is read from open.spotify.com over
// the SSRF-safe HTTP client. The audio comes from the same yt-dlp + ffmpeg
// ladder the TikTok and Instagram reposters use. Egress is direct and
// anonymous; no Spotify credentials are stored or accepted. The audio
// caption explicitly labels the source as a YouTube search result.
//
// Failures follow the repost contract: a permanent failure (missing
// track, no artist metadata, empty search result, oversized file, 4xx
// upload refusal) gets one public decline note and is never queued; a
// transient failure (network, 429/5xx, timeout) is persisted in the
// per-user deferred queue for /flush.
//
// The original is deleted only after a confirmed audio send, and only when
// the bot reproduced the whole original (no photo/album, no lost text or
// link targets). A deferred replay never deletes the original because the
// message may have been edited since the snapshot; the Bot API cannot
// verify its current contents.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/shared"
	"github.com/veschin/bidlobot/internal/storage"
)

const (
	// maxAudioSize matches Telegram's 50 MiB bot upload limit for audio.
	maxAudioSize = 50 * 1024 * 1024
	// spotifyMetaTimeout bounds one oEmbed metadata request.
	spotifyMetaTimeout = 15 * time.Second
	// spotifyMetaRunes caps metadata before it becomes a yt-dlp query or
	// Telegram audio title/performer. Telegram itself caps title/performer
	// at 64 characters; the search query gets the cleaned full strings.
	spotifyMetaRunes = 120
	// spotifyAudioNote makes the repost honest about the audio source: the
	// file is a yt-dlp YouTube search match, not a Spotify recording.
	spotifyAudioNote = "\n\n🎵 Аудио: поиск YouTube по метаданным Spotify (не запись Spotify)"
)

var (
	errNoTrack       = errors.New("spotify: track not found or unavailable")
	errAudioTooLarge = errors.New("spotify: audio exceeds Telegram's upload limit")
)

type spotifyMeta struct {
	Title  string
	Artist string
}

func (m spotifyMeta) query() string {
	if m.Artist == "" || m.Title == "" {
		return ""
	}
	return m.Artist + " - " + m.Title
}

// Only the ID is used. Never follow a URL supplied by a chat member: the
// metadata request and yt-dlp target are built from the validated ID.
var spotifyURL = regexp.MustCompile(`^(?i:(?:https?://)?open\.spotify\.com)/(?:intl-[a-zA-Z]{2}/)?track/([A-Za-z0-9]{22})/?(?:[?#][^\s]*)?$`)

func spotifyTrackID(raw string) string {
	if m := spotifyURL.FindStringSubmatch(raw); m != nil {
		return m[1]
	}
	return ""
}

func spotifyTrack(msg *telego.Message) string {
	if msg == nil || msg.Audio != nil || msg.Voice != nil {
		// Uploaded audio is shared media, not a request to re-download it.
		return ""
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

// spotifyDecision is the pure gate mirroring the TikTok/Instagram one.
func spotifyDecision(msg *telego.Message) (bool, string) {
	if msg == nil || !repostableSender(msg) || hasAttachedMedia(msg) ||
		msg.Audio != nil || msg.Voice != nil || msg.GetMessageID() <= 0 ||
		msg.PaidMedia != nil || msg.IsPaidPost {
		return false, ""
	}
	if id := spotifyTrack(msg); id != "" {
		return true, id
	}
	return false, ""
}

// --- Metadata lookup ------------------------------------------------------

// spotifyHTTPClient is the SSRF-safe metadata client: HTTPS only, public
// unicast dials only, exact open.spotify.com allowlist on every hop.
var spotifyHTTPClient = newSafeHTTPClient(spotifyMetaTimeout, func(host string) bool {
	return host == "open.spotify.com"
})

// spotifyLookup is a variable so tests can substitute a stub.
var spotifyLookup = func(ctx context.Context, id string) (spotifyMeta, error) {
	return fetchSpotifyMeta(ctx, spotifyHTTPClient, id)
}

func spotifyCleanText(raw string, maxRunes int) string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})
	return truncateRunes(strings.Join(fields, " "), maxRunes)
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// fetchSpotifyMeta reads the public oEmbed metadata for a validated track
// ID. The request URL is always built from the canonical open.spotify.com
// track URL, never from member-supplied input.
func fetchSpotifyMeta(ctx context.Context, client *http.Client, id string) (spotifyMeta, error) {
	if client == nil || spotifyTrackID("https://open.spotify.com/track/"+id) != id {
		return spotifyMeta{}, fmt.Errorf("%w: invalid track id", errNoTrack)
	}
	trackURL := "https://open.spotify.com/track/" + id
	oembedURL := "https://open.spotify.com/oembed?url=" + url.QueryEscape(trackURL)
	reqCtx, cancel := context.WithTimeout(ctx, spotifyMetaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, oembedURL, nil)
	if err != nil {
		return spotifyMeta{}, fmt.Errorf("spotify oembed request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return spotifyMeta{}, fmt.Errorf("spotify oembed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return spotifyMeta{}, fmt.Errorf("%w: oembed status %d", errNoTrack, resp.StatusCode)
		}
		return spotifyMeta{}, fmt.Errorf("spotify oembed status %d", resp.StatusCode)
	}
	var payload struct {
		Title      string `json:"title"`
		AuthorName string `json:"author_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload); err != nil {
		return spotifyMeta{}, fmt.Errorf("spotify oembed decode: %w", err)
	}
	title := spotifyCleanText(payload.Title, spotifyMetaRunes)
	artist := spotifyCleanText(payload.AuthorName, spotifyMetaRunes)
	if title == "" {
		return spotifyMeta{}, fmt.Errorf("%w: empty oembed title", errNoTrack)
	}
	if artist == "" {
		// oEmbed currently omits author_name; the public embed page carries
		// the artists. Without them the search query is just the title and
		// can match an unrelated video.
		embed, err := fetchSpotifyEmbed(ctx, client, id)
		if err != nil {
			return spotifyMeta{}, err
		}
		artist = embed.Artist
	}
	if artist == "" {
		// A title-only query can return a completely different song; refuse
		// to guess rather than label the wrong audio with Spotify metadata.
		return spotifyMeta{}, fmt.Errorf("%w: no artist metadata", errNoTrack)
	}
	return spotifyMeta{Title: title, Artist: artist}, nil
}

var spotifyNextDataRe = regexp.MustCompile(`(?s)<script[^>]*id="__NEXT_DATA__"[^>]*>(.*?)</script>`)

// fetchSpotifyEmbed reads the public embed page's __NEXT_DATA__ payload to
// recover the artist list that oEmbed no longer returns. The page is only
// requested from the canonical open.spotify.com host built from the
// validated track ID.
func fetchSpotifyEmbed(ctx context.Context, client *http.Client, id string) (spotifyMeta, error) {
	if client == nil || spotifyTrackID("https://open.spotify.com/track/"+id) != id {
		return spotifyMeta{}, fmt.Errorf("%w: invalid track id", errNoTrack)
	}
	embedURL := "https://open.spotify.com/embed/track/" + id
	reqCtx, cancel := context.WithTimeout(ctx, spotifyMetaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, embedURL, nil)
	if err != nil {
		return spotifyMeta{}, fmt.Errorf("spotify embed request: %w", err)
	}
	req.Header.Set("Accept", "text/html")
	resp, err := client.Do(req)
	if err != nil {
		return spotifyMeta{}, fmt.Errorf("spotify embed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return spotifyMeta{}, fmt.Errorf("%w: embed status %d", errNoTrack, resp.StatusCode)
		}
		return spotifyMeta{}, fmt.Errorf("spotify embed status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return spotifyMeta{}, fmt.Errorf("spotify embed body: %w", err)
	}
	match := spotifyNextDataRe.FindSubmatch(body)
	if match == nil {
		return spotifyMeta{}, errors.New("spotify embed: metadata not found")
	}
	var next struct {
		Props struct {
			PageProps struct {
				State struct {
					Data struct {
						Entity struct {
							Name    string `json:"name"`
							Title   string `json:"title"`
							Artists []struct {
								Name string `json:"name"`
							} `json:"artists"`
						} `json:"entity"`
					} `json:"data"`
				} `json:"state"`
			} `json:"pageProps"`
		} `json:"props"`
	}
	if err := json.Unmarshal(match[1], &next); err != nil {
		return spotifyMeta{}, fmt.Errorf("spotify embed decode: %w", err)
	}
	entity := next.Props.PageProps.State.Data.Entity
	title := spotifyCleanText(entity.Title, spotifyMetaRunes)
	if title == "" {
		title = spotifyCleanText(entity.Name, spotifyMetaRunes)
	}
	names := make([]string, 0, len(entity.Artists))
	for _, a := range entity.Artists {
		if name := spotifyCleanText(a.Name, spotifyMetaRunes); name != "" {
			names = append(names, name)
		}
	}
	artist := spotifyCleanText(strings.Join(names, ", "), spotifyMetaRunes)
	if artist == "" {
		return spotifyMeta{}, fmt.Errorf("%w: no artist in embed metadata", errNoTrack)
	}
	return spotifyMeta{Title: title, Artist: artist}, nil
}

// --- Audio download -------------------------------------------------------

// spotifyDownload is the download path; a variable so tests can substitute
// a stub (same seam as igDownload for Instagram).
var spotifyDownload = downloadSpotifyAudio

var spotifyPermanentMarkers = []string{
	"No results",
	"Video unavailable",
	"This video is not available",
	"Private video",
}

func spotifyPermanentMarker(output []byte) string {
	for _, marker := range spotifyPermanentMarkers {
		if bytes.Contains(output, []byte(marker)) {
			return marker
		}
	}
	return ""
}

// downloadSpotifyAudio searches YouTube for the cleaned artist/title and
// extracts the best audio track to mp3 through the shared yt-dlp retry
// ladder. The result is an unverified search match, not a Spotify stream.
// literalTarget keeps the ytsearch1: pseudo-URL intact instead of letting
// ytDlpRetry prepend https://.
func downloadSpotifyAudio(ctx context.Context, meta spotifyMeta, workDir string) (string, error) {
	query := meta.query()
	if query == "" {
		return "", fmt.Errorf("%w: incomplete track metadata", errNoTrack)
	}
	return ytDlpRetry(ctx, "ytsearch1:"+query, workDir, ytDlpRun{
		literalTarget: true,
		args:          []string{"-f", "ba/b", "-x", "--audio-format", "mp3", "--audio-quality", "0"},
		noFileErr:     fmt.Errorf("%w: empty search result", errNoTrack),
		classify: func(output []byte) error {
			if marker := spotifyPermanentMarker(output); marker != "" {
				return fmt.Errorf("%w: %s", errNoTrack, marker)
			}
			return nil
		},
	})
}

// --- Middleware -----------------------------------------------------------

// spSlot bounds concurrent Spotify downloads in the 256 MiB container; a
// burst of links beyond the slot is queued for /flush instead of spawning
// unbounded yt-dlp/ffmpeg processes.
var spSlot = make(chan struct{}, 1)

func spotifyReposter(a *App) th.Handler {
	return func(thctx *th.Context, update telego.Update) error {
		msg := update.Message
		if act, id := spotifyDecision(msg); act {
			if !claimContent(thctx) {
				return thctx.Next(update)
			}
			trackURL := "https://open.spotify.com/track/" + id
			snd := a.sanitizerSender()
			workerCtx := a.workerContext()
			select {
			case spSlot <- struct{}{}:
				a.inFlight.Add(1)
				shared.Go(a.log, "spotify", func() {
					defer a.inFlight.Done()
					defer func() { <-spSlot }()
					processSpotify(workerCtx, snd, a.log, a.deferredQ, a.repReactor, msg, trackURL, "")
				})
			default:
				a.inFlight.Add(1)
				shared.Go(a.log, "spotify-defer", func() {
					defer a.inFlight.Done()
					enqueueRepostOrFail(workerCtx, snd, a.log, a.deferredQ, msg,
						storage.DeferredSpotify, trackURL)
				})
			}
		}
		return thctx.Next(update)
	}
}

// --- Caption and deletion safety -----------------------------------------

// spotifyAudioCaption is the shared attribution caption plus the explicit
// note that the audio is an unverified YouTube search result.
func spotifyAudioCaption(username, firstName, rawCaption string) string {
	return repostCaptionWithNote(username, firstName, rawCaption, spotifyAudioNote)
}

// spotifyCallEntitiesLossless reports whether every entity on the source
// text/caption is reproduced by the plain-text audio caption. Only plain
// url entities whose visible text already contains the URL survive; hidden
// text_link targets, mentions and formatting entities do not, so the
// original must be kept in those cases.
func spotifyEntitiesLossless(text string, entities []telego.MessageEntity) bool {
	for _, e := range entities {
		if e.Type != "url" {
			return false
		}
		offsets, err := resolveUTF16ToByte(text, []int{e.Offset, e.Offset + e.Length})
		if err != nil {
			return false
		}
		visible := text[offsets[e.Offset]:offsets[e.Offset+e.Length]]
		if visible == "" || visible != e.URL {
			return false
		}
	}
	return true
}

// spotifyCanDeleteOriginal reports whether deleting msg after a successful
// audio send cannot lose content the bot did not copy: photos, albums,
// truncated/defused captions, and any hidden/link-bearing/text entities keep
// the original alive.
func spotifyCanDeleteOriginal(msg *telego.Message, username, firstName, rawCaption string) bool {
	if msg == nil || msg.MediaGroupID != "" || len(msg.Photo) > 0 || hasAttachedMedia(msg) {
		return false
	}
	if repostCaptionWouldLoseText(username, firstName, rawCaption, spotifyAudioNote) {
		return false
	}
	text, entities := msg.Text, msg.Entities
	if msg.Caption != "" {
		text, entities = msg.Caption, msg.CaptionEntities
	}
	return spotifyEntitiesLossless(text, entities)
}

// --- Audio upload tail ----------------------------------------------------

// repostAudioTail uploads a downloaded track attributed to the sender and,
// on a confirmed send, deletes the original only when deleteOriginal is
// true. Outcomes and ownership bookkeeping match repostVideoTail: permanent
// = 4xx refusal or oversized file (decline, no retry), transient = replayable
// (queue for /flush).
func repostAudioTail(
	ctx context.Context,
	snd youtubeMediaSender,
	log *slog.Logger,
	owners ownerRecorder,
	owner *telego.User,
	chatID int64,
	msgID, threadID int,
	audioPath, caption, title, performer, tag string,
	deleteOriginal bool,
) (*telego.Message, repostOutcome, error) {
	fi, err := os.Stat(audioPath)
	if err != nil {
		log.Error(tag+": stat audio", "chat_id", chatID, "path", audioPath, "error", err)
		return nil, repostPermanent, err
	}
	if fi.Size() <= 0 {
		log.Info(tag+": empty audio file", "chat_id", chatID, "path", audioPath)
		return nil, repostPermanent, errors.New("spotify: empty audio file")
	}
	if fi.Size() > maxAudioSize {
		log.Info(tag+": audio too large", "chat_id", chatID, "size", fi.Size())
		return nil, repostPermanent, fmt.Errorf("%w (%d bytes)", errAudioTooLarge, fi.Size())
	}

	file, err := os.Open(audioPath)
	if err != nil {
		log.Error(tag+": opening audio for upload", "chat_id", chatID, "error", err)
		return nil, repostPermanent, err
	}
	defer file.Close()

	sent, sendErr := snd.SendAudio(ctx, &telego.SendAudioParams{
		ChatID:          telego.ChatID{ID: chatID},
		MessageThreadID: threadID,
		Audio:           telego.InputFile{File: file},
		Caption:         caption,
		ParseMode:       telego.ModeHTML,
		Title:           truncateUTF16(title, 64),
		Performer:       truncateUTF16(performer, 64),
	})
	if sendErr != nil {
		if isAPIPermanent(sendErr) {
			log.Warn(tag+": audio rejected by the API; leaving original intact",
				"chat_id", chatID, "error", sendErr)
			return nil, repostPermanent, sendErr
		}
		log.Warn(tag+": audio send failed transiently, queuing",
			"chat_id", chatID, "error", sendErr)
		return nil, repostTransient, sendErr
	}
	if sent == nil || sent.MessageID <= 0 {
		log.Warn(tag+": audio send returned no confirmed message ID; leaving original intact",
			"chat_id", chatID)
		return nil, repostTransient, errors.New("audio send returned no confirmed message ID")
	}

	if owners != nil && owner != nil {
		owners.RecordOwner(ownerRecord{
			ChatID:   chatID,
			MsgID:    sent.GetMessageID(),
			ThreadID: sent.MessageThreadID,
			Owner:    owner,
			Text:     repMessageText(sent),
		})
	}

	if deleteOriginal {
		if delErr := snd.DeleteMessage(ctx, &telego.DeleteMessageParams{
			ChatID:    telego.ChatID{ID: chatID},
			MessageID: msgID,
		}); delErr != nil {
			log.Info(tag+": reposted but delete failed; original kept",
				"chat_id", chatID, "message_id", msgID, "error", delErr)
		}
	} else {
		log.Info(tag+": original kept to preserve content the bot did not copy",
			"chat_id", chatID, "message_id", msgID)
	}

	log.Info(tag+": reposted audio", "chat_id", chatID, "message_id", msgID)
	return sent, repostSent, nil
}

// --- Pipeline -------------------------------------------------------------

// processSpotify runs the full pipeline: metadata (unless audioPath is a
// test-provided synthetic file), download, upload, delete-original.
func processSpotify(
	ctx context.Context,
	snd youtubeMediaSender,
	log *slog.Logger,
	queue DeferredQueuer,
	owners ownerRecorder,
	msg *telego.Message,
	trackURL string,
	audioPath string,
) {
	chatID := msg.Chat.ID
	msgID := msg.GetMessageID()
	threadID := msg.MessageThreadID
	if spotifyTrackID(trackURL) == "" {
		log.Warn("spotify: invalid track URL", "chat_id", chatID, "url", trackURL)
		return
	}

	meta := spotifyMeta{}
	if audioPath == "" {
		workDir, err := os.MkdirTemp("", "bidlobot-spotify-")
		if err != nil {
			log.Error("spotify: creating temp dir, queuing", "chat_id", chatID, "error", err)
			enqueueRepostOrFail(ctx, snd, log, queue, msg, storage.DeferredSpotify, trackURL)
			return
		}
		defer os.RemoveAll(workDir)
		meta, err = spotifyLookup(ctx, spotifyTrackID(trackURL))
		if err != nil {
			if errors.Is(err, errNoTrack) {
				log.Info("spotify: track unavailable, declining", "chat_id", chatID, "url", trackURL)
				sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "spotify: decline note send failed")
				return
			}
			log.Warn("spotify: metadata failed, queuing", "chat_id", chatID, "url", trackURL, "error", err)
			enqueueRepostOrFail(ctx, snd, log, queue, msg, storage.DeferredSpotify, trackURL)
			return
		}
		audioPath, err = spotifyDownload(ctx, meta, workDir)
		if err != nil {
			if errors.Is(err, errNoTrack) {
				log.Info("spotify: audio unavailable, declining", "chat_id", chatID, "url", trackURL, "error", err)
				sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "spotify: decline note send failed")
				return
			}
			log.Warn("spotify: download failed, queuing", "chat_id", chatID, "url", trackURL, "error", err)
			enqueueRepostOrFail(ctx, snd, log, queue, msg, storage.DeferredSpotify, trackURL)
			return
		}
	}
	defer os.Remove(audioPath)

	rawCaption := msg.Caption
	if rawCaption == "" {
		rawCaption = msg.Text
	}
	caption := spotifyAudioCaption(msg.From.Username, msg.From.FirstName, rawCaption)
	deleteOriginal := spotifyCanDeleteOriginal(msg, msg.From.Username, msg.From.FirstName, rawCaption)
	_, out, tailErr := repostAudioTail(ctx, snd, log, owners, msg.From, chatID, msgID, threadID, audioPath,
		caption, meta.Title, meta.Artist, "spotify", deleteOriginal)
	switch out {
	case repostPermanent:
		log.Warn("spotify: post rejected; leaving original intact", "chat_id", chatID, "error", tailErr)
		sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "spotify: decline note send failed")
	case repostTransient:
		log.Warn("spotify: post failed transiently, queuing", "chat_id", chatID, "error", tailErr)
		enqueueRepostOrFail(ctx, snd, log, queue, msg, storage.DeferredSpotify, trackURL)
	}
}

// trySpotifyExport attempts the full metadata->download->upload cycle for
// a queued job. Returns nil on success (caller removes it from the queue),
// errDeferredPermanent after a permanent failure (decline sent once, job
// dropped from the queue and counted as dropped), or a transient error that
// keeps the job for the next /flush. The original message is never deleted
// on replay: its contents may have been edited since the queued snapshot
// and the Bot API cannot verify them.
func trySpotifyExport(
	ctx context.Context,
	snd youtubeMediaSender,
	log *slog.Logger,
	owners ownerRecorder,
	chatID int64,
	msgID, threadID int,
	userID int64,
	url, username, firstName, caption string,
) error {
	id := spotifyTrackID(url)
	if id == "" {
		return fmt.Errorf("%w: invalid spotify track URL", errDeferredPermanent)
	}
	workDir, err := os.MkdirTemp("", "bidlobot-spotify-")
	if err != nil {
		return fmt.Errorf("temp dir: %w", err)
	}
	defer os.RemoveAll(workDir)

	meta, err := spotifyLookup(ctx, id)
	if err != nil {
		if errors.Is(err, errNoTrack) {
			log.Info("spotify flush: track unavailable, dropping job", "chat_id", chatID, "url", url)
			sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "spotify: decline note send failed")
			return fmt.Errorf("%w: %w", errDeferredPermanent, err)
		}
		return fmt.Errorf("metadata: %w", err)
	}
	audioPath, err := spotifyDownload(ctx, meta, workDir)
	if err != nil {
		if errors.Is(err, errNoTrack) {
			log.Info("spotify flush: audio unavailable, dropping job", "chat_id", chatID, "url", url, "error", err)
			sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "spotify: decline note send failed")
			return fmt.Errorf("%w: %w", errDeferredPermanent, err)
		}
		return fmt.Errorf("download: %w", err)
	}
	defer os.Remove(audioPath)

	owner := &telego.User{ID: userID, Username: username, FirstName: firstName}
	_, out, tailErr := repostAudioTail(ctx, snd, log, owners, owner, chatID, msgID, threadID, audioPath,
		spotifyAudioCaption(username, firstName, caption), meta.Title, meta.Artist, "spotify flush", false)
	if out == repostPermanent {
		log.Info("spotify flush: permanently rejected, dropping job",
			"chat_id", chatID, "url", url, "error", tailErr)
		sendDecline(ctx, snd, log, chatID, msgID, threadID, publicPureFailure(), "spotify: decline note send failed")
		return fmt.Errorf("%w: %w", errDeferredPermanent, tailErr)
	}
	if tailErr != nil {
		return fmt.Errorf("send: %w", tailErr)
	}
	return nil
}
