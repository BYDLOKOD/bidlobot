package bot

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/domain/birthday"
	"github.com/veschin/bidlobot/internal/domain/captcha"
	"github.com/veschin/bidlobot/internal/domain/membership"
	"github.com/veschin/bidlobot/internal/domain/monthstats"
	"github.com/veschin/bidlobot/internal/domain/stats"
	"github.com/veschin/bidlobot/internal/domain/summarize"
	"github.com/veschin/bidlobot/internal/shared"
)

// ShutdownTimeout caps how long App.Stop blocks waiting for in-flight
// handlers. Telegram-side updates we lose during shutdown will be
// replayed on next start via long-polling offset, so a hard cap is
// preferable to a hung process.
const ShutdownTimeout = 10 * time.Second

// Poll-loop settings for the bot-local getUpdates loop (pollUpdates).
// They mirror the defaults of the telego long-poll loop this replaced:
// an 8s pause before retrying a failed fetch and a 100-update channel
// buffer.
const (
	longPollingRetryTimeout     = 8 * time.Second
	longPollingUpdateChanBuffer = 100
)

type App struct {
	bot          *telego.Bot
	log          *slog.Logger
	handlerMu    sync.Mutex
	handler      *th.BotHandler
	stopped      bool
	workerCtx    context.Context
	workerCancel context.CancelFunc
	adminCache   *shared.AdminCache
	statsBuffer  *stats.Buffer
	monthBuffer  *monthstats.Buffer
	memberSvc    *membership.Service
	inlineSvc    *InlineService
	games        *GamesRegistry
	cooldown     *cooldown

	// summarize is the always-on Pi/OMP summarization feature.
	// nil only in tests that do not wire it.
	summarize       *summarize.Service
	summarizeSender shared.TelegramAPI

	// tweetTranslator renders non-ru/en X-post texts in Russian for the
	// single-message repost. nil (tests, feature off) keeps originals.
	tweetTranslator func(ctx context.Context, text string) (string, error)

	// sender is the rate-limited + retried wrapper used for every
	// outgoing message on the public surface (help, onboarding, the
	// moderation-redirect notice). Distinct from `bot`, which stays the
	// raw *telego.Bot because telego's long-poll + handler machinery
	// needs the concrete type. Required NewApp parameter.
	sender shared.TelegramAPI
	leaver ChatLeaver

	// inFlight tracks handler goroutines AND background workers (e.g.
	// captcha sweep, birthdays, deferred GC) so that Stop can wait for
	// them within ShutdownTimeout.
	inFlight sync.WaitGroup

	// healthCheck is the optional /health introspection target. nil when
	// HEALTH_PORT is set to 0.
	healthCheck  *healthChecker
	healthServer *HealthServer

	// botOwnerID is the required Telegram user ID of the bot owner.
	// Only this user may add the bot to a supergroup; non-owner adds
	// trigger an immediate LeaveChat.
	botOwnerID        int64
	botUsername       string
	admissionAttempts AdmissionAttemptStore
	// captchaSvc is the opt-in new-member captcha. nil (default) means
	// the feature is off: no join messages, no buttons, no sweep.
	captchaSvc *captcha.Service
	// birthdays is the opt-in daily profile-birth-date greeting job.
	// nil (default) means the feature is off.
	birthdays *birthday.Service
	// referrals is the opt-in referral catalog UX. nil (default) means
	// /refs, /refreg, and /refreport are not wired.
	referrals *ReferralHandler
	// deferredQ is the per-user deferred-job queue (TikTok exports,
	// summarize retries). nil (default) means failures get a decline
	// reply instead of being queued.
	deferredQ DeferredQueuer
	flushMu   sync.Mutex
	flushing  map[int64]struct{}
	// tiktokVideos records the bot's TikTok reposts per (chat, video) so
	// a comment quote can reply to a video already in the chat. nil
	// (default) means quotes always stand alone and reposts are not
	// recorded.
	tiktokVideos tiktokVideoIndex
	// repReactor is the reaction->rep pipeline (👍 +rep, 👎/🤡 -rep).
	// nil (default) means reactions are ignored for reputation.
	repReactor *repReactor
	// igOptions carries the optional egress knobs for the Instagram
	// repost download (proxy, cookie jar). The zero value - no proxy, no
	// cookies - is the default: a direct, anonymous yt-dlp call.
	igOptions InstagramDownloadOptions
}

// InFlight exposes the WaitGroup for executors that need to register
// background workers. Stop() blocks on this WaitGroup so any registered
// goroutine must respect cancellation via App's run context to ensure
// shutdown completes within ShutdownTimeout.
func (a *App) InFlight() *sync.WaitGroup {
	return &a.inFlight
}

type ChatLeaver interface {
	LeaveChat(ctx context.Context, params *telego.LeaveChatParams) error
}

type AdmissionAttemptStore interface {
	RecordUnauthorizedAdmission(ctx context.Context, userID int64) (uint64, error)
}

// NewApp wires the App. `sender` MUST be the rate-limited tgclient
// wrapper, not the raw *telego.Bot: it carries every public-surface
// send (help, onboarding, the moderation-redirect notice) so a busy
// chat stays inside Telegram's 20 msg/min/chat budget. It is a
// constructor parameter (not a setter) so the type system forbids
// forgetting it.
func NewApp(bot *telego.Bot, sender shared.TelegramAPI, log *slog.Logger, adminCache *shared.AdminCache, statsBuffer *stats.Buffer, monthBuffer *monthstats.Buffer, memberSvc *membership.Service, inlineSvc *InlineService) *App {
	workerCtx, workerCancel := context.WithCancel(context.Background())
	return &App{
		bot:          bot,
		leaver:       bot,
		sender:       sender,
		log:          log,
		workerCtx:    workerCtx,
		workerCancel: workerCancel,
		adminCache:   adminCache,
		statsBuffer:  statsBuffer,
		monthBuffer:  monthBuffer,
		memberSvc:    memberSvc,
		inlineSvc:    inlineSvc,
		cooldown:     newCooldown(),
	}
}

// workerContext returns the cancellable context shared by tracked background
// content workers. App literals built in tests without NewApp fall back to
// context.Background so they keep working.
func (a *App) workerContext() context.Context {
	a.handlerMu.Lock()
	defer a.handlerMu.Unlock()
	if a.workerCtx != nil {
		return a.workerCtx
	}
	return context.Background()
}

// cancelWorkers cancels outstanding background media workers so shutdown can
// drain their queue writes before storage closes.
func (a *App) cancelWorkers() {
	a.handlerMu.Lock()
	cancel := a.workerCancel
	a.handlerMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// SetBotOwnerID sets the Telegram user ID of the bot owner for
// owner-only admission control. Must be called before Run.
func (a *App) SetBotOwnerID(ownerID int64) {
	a.botOwnerID = ownerID
}

// SetBotUsername records the bot's Telegram username (from GetMe) so
// textCommandPredicate ignores @otherbot-addressed commands.
func (a *App) SetBotUsername(username string) {
	a.botUsername = username
}

// SetAdmissionAttemptStore enables durable suppression of repeated
// unauthorized-admission notices.
func (a *App) SetAdmissionAttemptStore(store AdmissionAttemptStore) {
	a.admissionAttempts = store
}

// SetDeferredQueue wires the per-user deferred-job queue for failed
// TikTok and Instagram exports and summarize retries. Call before Run.
func (a *App) SetDeferredQueue(q DeferredQueuer) {
	a.deferredQ = q
}

// SetInstagramOptions wires the optional egress settings for the
// Instagram repost download (INSTAGRAM_PROXY / INSTAGRAM_COOKIES). Call
// before Run; the zero value keeps the download direct and anonymous.
func (a *App) SetInstagramOptions(opts InstagramDownloadOptions) {
	a.igOptions = opts
}

// AttachTikTokVideoIndex wires the recorded TikTok repost index the
// comment-quote pipeline uses to reply to a video already in the chat.
// Call before Run; nil (not wired) leaves quotes standalone.
func (a *App) AttachTikTokVideoIndex(v tiktokVideoIndex) {
	a.tiktokVideos = v
}

// AttachRepReactions wires the reaction->rep pipeline (👍 +rep, 👎/🤡 -rep
// with a 10s combined-message batcher). Call before Run so registerRoutes
// sees the wiring. A nil reactor is a no-op (feature off).
func (a *App) AttachRepReactions(r *repReactor) {
	a.repReactor = r
}

// AttachHealth wires the /health, /livez and /version listener and the
// in-memory healthChecker the bot heartbeats as its poll loop completes
// cycles. dbOpen must report whether the bbolt instance is live; getMeOK
// should call the bot's GetMe (typically through the rate-limited
// wrapper). Either callback may be nil to skip that check.
//
// version and commit override the runtime/debug.ReadBuildInfo defaults.
// Pass empty strings to use whatever the binary was built with.
func (a *App) AttachHealth(dbOpen func() bool, getMeOK func(ctx context.Context) bool, version, commit string) error {
	port, start, err := healthPortFromEnv()
	if err != nil {
		return err
	}
	a.healthCheck = newHealthChecker(dbOpen, getMeOK, version, commit)
	if !start {
		a.log.Info("health server disabled (HEALTH_PORT=0)")
		return nil
	}
	srv, err := newHealthServer(port, a.log, a.healthCheck)
	if err != nil {
		return err
	}
	a.healthServer = srv
	return nil
}

// AttachGames installs the mini-games registry. Call before Run so that
// registerRoutes sees the wiring. Passing nil is a no-op.
func (a *App) AttachGames(g *GamesRegistry) {
	if g == nil {
		return
	}
	a.games = g
	if a.inlineSvc != nil && g.InlineRouter != nil {
		a.inlineSvc.SetGameRouter(g.InlineRouter)
	}
}

// AttachSummarize wires the Pi/OMP summarization feature.
// Call before Run so registerRoutes wires the passive recorder and the
// /summarize command. A nil service or sender is a no-op (feature off).
func (a *App) AttachSummarize(svc *summarize.Service, sender shared.TelegramAPI) {
	if svc == nil || sender == nil {
		return
	}
	a.summarize = svc
	a.summarizeSender = sender
}

// AttachTweetTranslator wires the LLM translator used by the X-post
// reposter (non-ru/en tweets are reposted in Russian). Nil or a nil
// func is a no-op - the reposter then keeps original texts.
func (a *App) AttachTweetTranslator(f func(ctx context.Context, text string) (string, error)) {
	if f == nil {
		return
	}
	a.tweetTranslator = f
}

func (a *App) Run(ctx context.Context, statsH *stats.Handler) error {
	// Defense in depth: the constructor already requires sender, but a
	// future refactor that builds App via a struct literal would slip a
	// nil through to every public send path. Fail loudly at startup
	// rather than panic in a handler goroutine on first contact.
	if a.sender == nil {
		return errors.New("bot: nil sender; construct App via NewApp with the tgclient wrapper")
	}

	a.handlerMu.Lock()
	if a.stopped || ctx.Err() != nil {
		a.handlerMu.Unlock()
		return nil
	}
	a.handlerMu.Unlock()
	stopWorkers := context.AfterFunc(ctx, a.cancelWorkers)
	defer stopWorkers()

	// Bot-local poll loop instead of telego's UpdatesViaLongPolling: the
	// loop must heartbeat /health after every successful getUpdates call
	// (empty or not), and telego's internal loop offers no hook for that.
	updates := a.pollUpdates(ctx, a.bot.GetUpdates, telego.GetUpdatesParams{
		// Explicit: telego requires Timeout whenever non-nil params are
		// passed, and the poll must stay under the HTTP read timeout.
		Timeout: 30,
		AllowedUpdates: []string{
			"message",
			"callback_query",
			"my_chat_member",
			"chat_member",
			"message_reaction",
			"inline_query",
		},
	}, longPollingRetryTimeout)

	if err := setCommands(ctx, a.bot, a.botOwnerID); err != nil {
		a.log.Warn("set commands failed", "error", err)
	}

	bh, err := th.NewBotHandler(a.bot, updates)
	if err != nil {
		return err
	}
	a.handlerMu.Lock()
	if a.stopped || ctx.Err() != nil {
		a.handlerMu.Unlock()
		return nil
	}
	a.handler = bh
	a.handlerMu.Unlock()
	// Registered first so it is the outermost frame: telegohandler runs
	// every update on its own goroutine, and a panic anywhere below would
	// otherwise kill the process.
	bh.Use(a.recoverMiddleware())
	bh.Use(a.inFlightMiddleware())

	registerRoutes(bh, a, statsH)

	if a.statsBuffer != nil {
		a.statsBuffer.Run(ctx, 60*time.Second)
	}
	if a.monthBuffer != nil {
		a.monthBuffer.Run(ctx, 60*time.Second)
	}
	if a.deferredQ != nil {
		a.inFlight.Add(1)
		go func() {
			defer a.inFlight.Done()
			a.runDeferredGC(ctx, 10*time.Minute)
		}()
	}
	if a.captchaSvc != nil {
		// Sized from the timeout so the expiry->kick gap stays small.
		// Tracked in inFlight: the tick kicks + writes bbolt, so Stop
		// must wait for it before the DB closes.
		interval := a.captchaSvc.Timeout() / 3
		if interval > 30*time.Second {
			interval = 30 * time.Second
		}
		if interval < 5*time.Second {
			interval = 5 * time.Second
		}
		a.inFlight.Add(1)
		go func() {
			defer a.inFlight.Done()
			a.runCaptchaSweep(ctx, interval)
		}()
	}
	if a.birthdays != nil {
		// Tracked in inFlight: the job sends messages and writes the
		// greeting markers, so Stop must wait for it before the DB
		// closes.
		a.inFlight.Add(1)
		go func() {
			defer a.inFlight.Done()
			a.birthdays.Run(ctx)
		}()
	}

	if a.healthServer != nil {
		a.healthServer.Start()
	}

	a.log.Info("bot started, polling for updates")
	startErr := make(chan error, 1)
	go func() { startErr <- bh.Start() }()

	select {
	case <-ctx.Done():
		return nil
	case err := <-startErr:
		// bh.Start returned without us asking it to (the normal
		// shutdown path cancels ctx, so we'd take the case above).
		// This means the long-poll/handler loop died on its own -
		// surface it so main cancels the app context and we shut down
		// instead of becoming a silent zombie that only /health
		// notices minutes later.
		if err != nil {
			a.log.Error("bot handler exited unexpectedly", "error", err)
			return err
		}
		a.log.Warn("bot handler stopped without shutdown signal")
		return nil
	}
}

// AttachCaptcha enables the opt-in new-member captcha. Call before Run so
// registerRoutes wires the join fanout and the callback predicate. A nil
// svc leaves the feature off.
func (a *App) AttachCaptcha(svc *captcha.Service) {
	a.captchaSvc = svc
}

// AttachBirthdays enables the daily profile-birth-date greeting job.
// Call before Run; a nil service leaves the feature off.
func (a *App) AttachBirthdays(svc *birthday.Service) {
	if svc == nil {
		return
	}
	a.birthdays = svc
}

// AttachReferrals wires the chat-scoped referral catalog UX. Call
// before Run so registerRoutes sees the wiring. A nil handler leaves
// /refs, /refreg, and /refreport unwired.
func (a *App) AttachReferrals(h *ReferralHandler) {
	a.referrals = h
}

// runCaptchaSweep ticks every interval and kicks every user whose captcha
// expired unanswered. The interval is sized from the configured timeout
// (min 30s, capped at timeout/3) so the gap between expiry and kick stays
// small relative to the answer window. Tracked in inFlight so Stop waits
// for an in-flight tick before the DB closes.
func (a *App) runCaptchaSweep(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := a.captchaSvc.Sweep(ctx, time.Now().UTC()); err != nil {
				a.log.Warn("captcha sweep failed", "error", err)
			}
		}
	}
}

// Stop runs the shutdown sequence:
//  1. Tell the long-poll loop to stop accepting new updates (handler.StopWithContext).
//  2. Wait for in-flight handlers and tracked background loops up to ShutdownTimeout.
//  3. Flush pending reaction-rep batches, then stop and flush stats/monthstats buffers.
//  4. Stop the health listener.
//
// The order matters: in-flight handlers may still write to the stats
// buffer, so stopping/flushing buffers must happen after they have settled
// and before main closes bbolt.
func (a *App) Stop() {
	a.handlerMu.Lock()
	a.stopped = true
	bh := a.handler
	a.handlerMu.Unlock()
	a.cancelWorkers()

	if bh != nil {
		ctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
		defer cancel()
		if err := bh.StopWithContext(ctx); err != nil && !errors.Is(err, context.Canceled) {
			a.log.Warn("handler stop", "error", err)
		}
	}

	// Wait for our own in-flight middleware-tracked work in addition to
	// telegohandler's internal WaitGroup, with the same hard deadline.
	waitCh := make(chan struct{})
	go func() {
		a.inFlight.Wait()
		close(waitCh)
	}()
	select {
	case <-waitCh:
	case <-time.After(ShutdownTimeout):
		a.log.Warn("shutdown: in-flight handlers did not finish in time", "timeout", ShutdownTimeout)
	}

	if a.games != nil && a.games.Battle.Stop != nil {
		a.games.Battle.Stop()
	}
	if a.repReactor != nil {
		a.repReactor.FlushAll()
	}

	if a.statsBuffer != nil {
		a.statsBuffer.Stop()
		a.statsBuffer.Flush()
	}
	if a.monthBuffer != nil {
		a.monthBuffer.Stop()
		a.monthBuffer.Flush()
	}

	if a.healthServer != nil {
		a.healthServer.Stop()
	}

	a.log.Info("handler stopped, stats flushed")
}

// recoverMiddleware converts a panic anywhere in the update chain into a
// log entry. Without it a panic kills the process: telegohandler runs each
// update on its own goroutine and nothing on that goroutine recovers.
func (a *App) recoverMiddleware() th.Handler {
	return func(ctx *th.Context, update telego.Update) error {
		defer func() {
			if r := recover(); r != nil {
				a.log.Error("update handler panic recovered",
					"update_id", update.UpdateID, "panic", r, "stack", string(debug.Stack()))
			}
		}()
		return ctx.Next(update)
	}
}

// inFlightMiddleware tracks the per-update handler chain in App.inFlight
// so that Stop can wait for it. We Add(1) before the chain runs and
// Done() after, even on error - the goal is "don't drop work mid-flight",
// not "succeed".
func (a *App) inFlightMiddleware() th.Handler {
	return func(ctx *th.Context, update telego.Update) error {
		a.inFlight.Add(1)
		defer a.inFlight.Done()
		return ctx.Next(update)
	}
}

// getUpdatesFunc matches the *telego.Bot.GetUpdates method so the poll
// loop can be unit-tested with a scripted fetch instead of a live bot.
type getUpdatesFunc func(ctx context.Context, params *telego.GetUpdatesParams) ([]telego.Update, error)

// pollUpdates runs the bot-local getUpdates long-poll loop and returns
// the update channel (buffer 100, telego's old default). It replaces
// telego's UpdatesViaLongPolling because that loop is not observable:
// /health must heartbeat after every successful poll cycle - empty long
// polls included - and telego offers no hook for that. Semantics mirror
// telego v1.8.0 doLongPolling:
//
//   - fetch is called with the same params each cycle; only updates with
//     UpdateID >= params.Offset are forwarded, and the offset advances
//     past every forwarded update so the next call acknowledges it
//     (Telegram redelivers anything unacknowledged).
//   - forwarded updates carry update.WithContext(ctx).
//   - a fetch error logs, waits retryTimeout, and retries; a cancelled
//     fetch (context.Canceled) or a cancelled ctx ends the loop.
//
// The channel is closed when the loop exits. Every successful fetch
// records the /health heartbeat (a no-op without the health listener).
func (a *App) pollUpdates(ctx context.Context, fetch getUpdatesFunc, params telego.GetUpdatesParams, retryTimeout time.Duration) <-chan telego.Update {
	updates := make(chan telego.Update, longPollingUpdateChanBuffer)
	go func() {
		defer close(updates)
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}

			batch, err := fetch(ctx, &params)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return
				}
				a.log.Error("getUpdates failed", "error", err, "retry_in", retryTimeout)
				if !waitContext(ctx, retryTimeout) {
					return
				}
				continue
			}

			// A completed cycle - even one that carried no updates -
			// proves the loop and Telegram are alive; that is the
			// heartbeat /health's freshness window is keyed on.
			a.markPollHeartbeat(time.Now())

			for _, update := range batch {
				if update.UpdateID < params.Offset {
					continue
				}
				params.Offset = update.UpdateID + 1
				select {
				case <-ctx.Done():
					return
				case updates <- update.WithContext(ctx):
				}
			}
		}
	}()
	return updates
}

// waitContext waits for d or until ctx is done; it reports whether the
// full wait elapsed (false: the caller should stop).
func waitContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// markPollHeartbeat records a completed poll cycle for /health. No-op
// when the health listener is disabled (HEALTH_PORT=0) or not attached.
func (a *App) markPollHeartbeat(t time.Time) {
	if a.healthCheck != nil {
		a.healthCheck.MarkPoll(t)
	}
}

func (a *App) handleHelpDM(_ *th.Context, msg telego.Message) error {
	owner := msg.From != nil && msg.From.ID == a.botOwnerID
	_, err := a.sender.SendMessage(context.Background(), &telego.SendMessageParams{
		ChatID:    telego.ChatID{ID: msg.Chat.ID},
		Text:      buildHelpMarkdown(owner),
		ParseMode: telego.ModeMarkdownV2,
	})
	return err
}

// handleHelpSupergroup sends the full command reference to the caller's
// private chat with the bot, so a long list never spams the group. If the
// DM cannot be delivered (user has not started the bot), it falls back to
// a short group reply instead of leaving the user in silence.
func (a *App) tryStartFlush(userID int64) bool {
	a.flushMu.Lock()
	defer a.flushMu.Unlock()
	if a.flushing == nil {
		a.flushing = make(map[int64]struct{})
	}
	if _, busy := a.flushing[userID]; busy {
		return false
	}
	a.flushing[userID] = struct{}{}
	return true
}

func (a *App) finishFlush(userID int64) {
	a.flushMu.Lock()
	delete(a.flushing, userID)
	a.flushMu.Unlock()
}

func (a *App) isStopped() bool {
	a.handlerMu.Lock()
	defer a.handlerMu.Unlock()
	return a.stopped
}

func (a *App) handleHelpSupergroup(_ *th.Context, msg telego.Message) error {
	if msg.From == nil {
		_, err := a.sender.SendMessage(context.Background(), &telego.SendMessageParams{
			ChatID:          telego.ChatID{ID: msg.Chat.ID},
			MessageThreadID: msg.MessageThreadID,
			Text:            helpSupergroup,
		})
		return err
	}
	owner := msg.From.ID == a.botOwnerID
	_, err := a.sender.SendMessage(context.Background(), &telego.SendMessageParams{
		ChatID:    telego.ChatID{ID: msg.From.ID},
		Text:      buildHelpMarkdown(owner),
		ParseMode: telego.ModeMarkdownV2,
	})
	if err != nil {
		a.log.Warn("help DM failed, falling back to group", "user_id", msg.From.ID, "error", err)
		_, err = a.sender.SendMessage(context.Background(), &telego.SendMessageParams{
			ChatID:          telego.ChatID{ID: msg.Chat.ID},
			MessageThreadID: msg.MessageThreadID,
			Text:            helpSupergroup,
		})
	}
	return err
}

// replySummarize sends text as a reply to msg. Uses context.Background so
// this must succeed even after the handler ctx is cancelled (the result
// edits a placeholder). Errors are logged, never returned: the handler has
// already committed to its reply path.
func (a *App) replySummarize(msg *telego.Message, reply string) error {
	_, err := a.sender.SendMessage(context.Background(), &telego.SendMessageParams{
		ChatID:          telego.ChatID{ID: msg.Chat.ID},
		MessageThreadID: msg.MessageThreadID,
		Text:            reply,
		ReplyParameters: &telego.ReplyParameters{MessageID: msg.MessageID},
	})
	if err != nil {
		a.log.Warn("replySummarize failed", "chat_id", msg.Chat.ID, "error", err)
	}
	return nil
}

const helpSupergroup = `BidloBot - статистика, мини-игры и полезные утилиты чата.

  /stats         - обзор чата
  /stats top     - топ участников
  /stats today   - активность за день
  /dice [emoji]  - бросок кубика
  /battle X Y    - голосование реакциями за 60с
  /quiz          - угадай язык по сниппету
  /refs          - все рефки
  /refreg        - добавить рефку

Админы: /summarize [N] - итог последних сообщений через AI.
Админы: /refreport ID - удалить рефку.`
