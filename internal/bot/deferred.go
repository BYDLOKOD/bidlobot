package bot

// Per-user deferred-job flush and TTL sweep.
//
// /flush is a supergroup command: any user can flush their own queue.
// The flush worker iterates the caller's deferred jobs and dispatches by
// type (tiktok, instagram, spotify, summarize). Successful and permanently failed
// jobs are removed from the queue; transient failures stay for the next
// flush. Entries older than 48h are swept by a periodic GC loop.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/domain/summarize"
	"github.com/veschin/bidlobot/internal/shared"
	"github.com/veschin/bidlobot/internal/storage"
)

// flushCooldown prevents /flush spam.
const flushCooldown = 30 * time.Second

// flushJobTimeout caps one entire /flush batch so a hung downstream cannot
// keep App.inFlight pinned forever.
const flushJobTimeout = 10 * time.Minute

// deferredBookkeepingTimeout bounds queue Delete during shutdown: a job whose
// send already succeeded must be removed before storage closes even though
// the export context was canceled, otherwise /flush could replay it.
const deferredBookkeepingTimeout = 5 * time.Second

// errDeferredPermanent marks a deferred job that can never succeed on a
// future retry (corrupt payload, demoted admin, ErrNoMessages, 4xx API
// refusal, unknown type) and must be dropped from the queue.
var errDeferredPermanent = errors.New("deferred: permanent failure")

// handleFlush is the public supergroup /flush command. Processes only the
// calling user's deferred jobs, rejecting concurrent flushes per user.
func (a *App) handleFlush(_ *th.Context, msg telego.Message) error {
	if msg.From == nil || a.deferredQ == nil {
		return nil
	}
	if !a.tryStartFlush(msg.From.ID) {
		_, _ = a.sender.SendMessage(context.Background(), &telego.SendMessageParams{
			ChatID:          telego.ChatID{ID: msg.Chat.ID},
			MessageThreadID: msg.MessageThreadID,
			Text:            "Выгрузка уже запущена, дождитесь окончания.",
		})
		return nil
	}

	ctx := context.Background()
	jobs, err := a.deferredQ.ListByUser(ctx, msg.From.ID)
	if err != nil {
		a.finishFlush(msg.From.ID)
		a.log.Warn("flush: list failed", "error", err)
		return nil
	}
	if len(jobs) == 0 {
		a.finishFlush(msg.From.ID)
		_, _ = a.sender.SendMessage(ctx, &telego.SendMessageParams{
			ChatID:          telego.ChatID{ID: msg.Chat.ID},
			MessageThreadID: msg.MessageThreadID,
			Text:            "Очередь пуста.",
		})
		return nil
	}

	_, _ = a.sender.SendMessage(ctx, &telego.SendMessageParams{
		ChatID:          telego.ChatID{ID: msg.Chat.ID},
		MessageThreadID: msg.MessageThreadID,
		Text:            fmt.Sprintf("Выгружаю %d...", len(jobs)),
	})

	userID := msg.From.ID
	chatID := msg.Chat.ID
	threadID := msg.MessageThreadID
	a.inFlight.Add(1)
	shared.Go(a.log, "flush", func() {
		defer a.inFlight.Done()
		defer a.finishFlush(userID)
		a.flushDeferredJobs(userID, chatID, threadID, jobs)
	})
	return nil
}

// flushDeferredJobs processes jobs sequentially and reports the outcome.
func (a *App) flushDeferredJobs(userID int64, reportChatID int64, threadID int, jobs []storage.DeferredJob) {
	ctx, cancel := context.WithTimeout(a.workerContext(), flushJobTimeout)
	defer cancel()
	deleteJob := func(key string) error {
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), deferredBookkeepingTimeout)
		defer dcancel()
		return a.deferredQ.Delete(dctx, key)
	}
	snd := a.sanitizerSender()
	succeeded, dropped, failed := 0, 0, 0
	for _, job := range jobs {
		if a.isStopped() || ctx.Err() != nil {
			failed += len(jobs) - (succeeded + dropped + failed)
			break
		}
		var err error
		switch job.Type {
		case storage.DeferredTikTok:
			var p storage.RepostPayload
			if jErr := json.Unmarshal(job.Payload, &p); jErr != nil {
				err = fmt.Errorf("%w: decode payload: %w", errDeferredPermanent, jErr)
			} else {
				select {
				case ttSlot <- struct{}{}:
					err = tryTikTokExport(ctx, snd, a.log, a.repReactor, a.tiktokVideos,
						job.ChatID, job.MessageID, p.MessageThreadID, job.UserID, p.URL, p.Username, p.FirstName, p.Caption)
					<-ttSlot
				case <-ctx.Done():
					err = ctx.Err()
				}
			}
		case storage.DeferredInstagram:
			var p storage.RepostPayload
			if jErr := json.Unmarshal(job.Payload, &p); jErr != nil {
				err = fmt.Errorf("%w: decode payload: %w", errDeferredPermanent, jErr)
			} else {
				select {
				case igSlot <- struct{}{}:
					err = tryInstagramExport(ctx, snd, a.log, a.repReactor, a.igOptions,
						job.ChatID, job.MessageID, p.MessageThreadID, job.UserID, p.URL, p.Username, p.FirstName, p.Caption)
					<-igSlot
				case <-ctx.Done():
					err = ctx.Err()
				}
			}
		case storage.DeferredSpotify:
			var p storage.RepostPayload
			if jErr := json.Unmarshal(job.Payload, &p); jErr != nil {
				err = fmt.Errorf("%w: decode payload: %w", errDeferredPermanent, jErr)
			} else {
				err = withSpotifySlot(ctx, func() error {
					return trySpotifyExport(ctx, snd, a.log, a.repReactor,
						job.ChatID, job.MessageID, p.MessageThreadID, job.UserID, p.URL, p.Username, p.FirstName, p.Caption)
				})
			}
		case storage.DeferredSummarize:
			err = a.retrySummarize(ctx, job)
		default:
			err = fmt.Errorf("%w: unknown job type %q", errDeferredPermanent, job.Type)
		}
		switch {
		case err == nil:
			if delErr := deleteJob(job.Key); delErr != nil {
				a.log.Warn("flush: delete completed job failed",
					"type", job.Type, "user_id", userID, "key", job.Key, "error", delErr)
			}
			succeeded++
		case errors.Is(err, errDeferredPermanent):
			a.log.Info("flush: job permanently failed, dropping from queue",
				"type", job.Type, "user_id", userID, "error", err)
			if delErr := deleteJob(job.Key); delErr != nil {
				a.log.Warn("flush: delete dropped job failed",
					"type", job.Type, "user_id", userID, "key", job.Key, "error", delErr)
			}
			dropped++
		default:
			a.log.Warn("flush: job failed, keeping in queue",
				"type", job.Type, "user_id", userID, "error", err)
			failed++
		}
	}

	var text string
	if dropped > 0 {
		text = fmt.Sprintf("Очередь: обработано %d, успешно %d, отброшено %d, осталось %d.",
			len(jobs), succeeded, dropped, failed)
	} else {
		text = fmt.Sprintf("Очередь: обработано %d, успешно %d, осталось %d.",
			len(jobs), succeeded, failed)
	}
	_, _ = a.sender.SendMessage(context.Background(), &telego.SendMessageParams{
		ChatID:          telego.ChatID{ID: reportChatID},
		MessageThreadID: threadID,
		Text:            text,
	})
}

// withSpotifySlot runs fn under the single Spotify download slot and always
// releases it, including when fn panics (the flush worker's recover must not
// leave the slot occupied until restart).
func withSpotifySlot(ctx context.Context, fn func() error) error {
	select {
	case spSlot <- struct{}{}:
		defer func() { <-spSlot }()
		return fn()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retrySummarize re-runs a failed summarize request and edits the
// original placeholder with the result. Re-enforces admin rights,
// per-chat concurrency lock, and global rate limit; drops permanent
// failures (disabled feature, corrupt payload, demoted admin, no
// messages, 4xx placeholder errors).
func (a *App) retrySummarize(ctx context.Context, job storage.DeferredJob) error {
	if a.summarize == nil || a.summarizeSender == nil || a.adminCache == nil {
		return fmt.Errorf("%w: summarize not configured", errDeferredPermanent)
	}
	var p storage.SummarizePayload
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return fmt.Errorf("%w: decode payload: %w", errDeferredPermanent, err)
	}

	absChatID := storage.AbsChatID(job.ChatID)
	isAdmin, err := a.adminCache.IsAdmin(absChatID, job.UserID)
	if err != nil {
		return fmt.Errorf("admin check: %w", err)
	}
	if !isAdmin {
		return fmt.Errorf("%w: user %d is no longer admin in chat %d", errDeferredPermanent, job.UserID, absChatID)
	}

	if !a.summarize.TryAcquire(absChatID) {
		return errors.New("summarize busy")
	}
	defer a.summarize.Release(absChatID)
	if !a.summarize.GlobalAllow() {
		return errors.New("summarize global limit")
	}

	body, meta, serr := a.summarize.Summarize(absChatID, p.N, p.Questions)
	if serr != nil {
		if errors.Is(serr, summarize.ErrNoMessages) {
			return fmt.Errorf("%w: %w", errDeferredPermanent, serr)
		}
		return fmt.Errorf("summarize: %w", serr)
	}

	final := composeSummaryMessage(body, meta, p.Requester, nil)
	ectx, ecancel := context.WithTimeout(ctx, summarizeEditTO)
	defer ecancel()
	if _, eerr := a.summarizeSender.EditMessageText(ectx, &telego.EditMessageTextParams{
		ChatID:    telego.ChatID{ID: job.ChatID},
		MessageID: p.PlaceholderID,
		Text:      final,
	}); eerr != nil {
		if isAPIPermanent(eerr) {
			return fmt.Errorf("%w: edit placeholder: %w", errDeferredPermanent, eerr)
		}
		return fmt.Errorf("edit placeholder: %w", eerr)
	}
	return nil
}

// runDeferredGC sweeps expired deferred jobs every interval. Entries
// older than storage.DeferredTTL are removed.
func (a *App) runDeferredGC(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := a.deferredQ.GarbageCollect(ctx, time.Now().UTC().Add(-storage.DeferredTTL))
			if err != nil {
				a.log.Warn("deferred GC failed", "error", err)
				continue
			}
			if n > 0 {
				a.log.Info("deferred GC removed expired jobs", "count", n)
			}
		}
	}
}
