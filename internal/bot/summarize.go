package bot

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/domain/summarize"
	"github.com/veschin/bidlobot/internal/shared"
	"github.com/veschin/bidlobot/internal/storage"
	"github.com/veschin/bidlobot/internal/text"
)

const (
	// summarizeCooldown gates a single admin from re-firing an expensive
	// Pi call; over-frequency calls are dropped silently by gateMsg (a
	// "wait" reply would itself be public spam).
	summarizeDefaultN  = 200
	summarizeMaxN      = 4000 // also bounded by the buffer's per-chat cap
	summarizeBodyLimit = 3500 // runes; leaves headroom under Telegram's 4096
	summarizeCooldown  = 30 * time.Second

	// Placeholder send / result edit run on a context derived from the
	// app lifetime (not context.Background), so shutdown cancels them
	// instead of leaking a goroutine that writes after store.Close().
	summarizePlaceholderTO = 15 * time.Second
	summarizeEditTO        = 25 * time.Second
)

// summarizeSender is satisfied by the rate-limited shared.TelegramAPI
// wrapper (SendMessage for the placeholder, EditMessageText to swap in
// the result).

// summarizeRecorder is a passive observer (registered like
// statsCountHandler) that feeds the RAM window. It mirrors
// monthstats.ExtractSample's exclusion predicate exactly - non-bot, not
// an anonymous admin, no sender_chat - and additionally skips the bot's
// own command messages so a "/summarize 50" never pollutes the next
// transcript. Text or media caption is recorded; everything else is
// ignored. It never blocks the chain and never errors.
func summarizeRecorder(svc *summarize.Service) th.Handler {
	return func(ctx *th.Context, update telego.Update) error {
		msg := update.Message
		if msg != nil && msg.From != nil && !msg.From.IsBot &&
			!shared.IsAnonymousAdmin(msg.From.ID) && msg.SenderChat == nil {
			body := msg.Text
			if body == "" {
				body = msg.Caption
			}
			if body != "" && !strings.HasPrefix(strings.TrimSpace(msg.Text), "/") {
				svc.Record(storage.AbsChatID(msg.Chat.ID), summarize.Entry{
					MsgID:  msg.MessageID,
					UserID: msg.From.ID,
					Name:   summarizeName(msg.From),
					TS:     time.Unix(int64(msg.Date), 0).UTC(),
					Text:   body,
				})
			}
		}
		return ctx.Next(update)
	}
}

// handleSummarize is the public in-chat /summarize [N] entry point.
// Authorization is the project standard (AdminCache: getChatAdministrators
// + 60s TTL, re-checked every call). It returns fast: the multi-minute
// Pi call runs in a tracked background goroutine that edits a
// placeholder message in place, so the chat carries one artifact, never
// two, and the handler never holds a telego worker for minutes.
func (a *App) handleSummarize(_ *th.Context, msg telego.Message) error {
	if msg.Chat.Type != telego.ChatTypeSupergroup {
		return a.replySummarize(&msg, text.ErrStatsGroupOnly)
	}
	if msg.From == nil {
		return nil
	}
	// Anonymous admins post as the group: no user id to match against
	// getChatAdministrators. Same limitation the DM-only moderation
	// surface documents; tell them how to proceed instead of silently
	// dropping (they ARE an admin, just unidentifiable here).
	if shared.IsAnonymousAdmin(msg.From.ID) {
		return a.replySummarize(&msg, text.ErrSummarizeAnon)
	}

	absChatID := storage.AbsChatID(msg.Chat.ID)
	isAdmin, err := a.adminCache.IsAdmin(absChatID, msg.From.ID)
	if err != nil {
		a.log.Warn("summarize admin check failed", "abs_chat_id", absChatID, "error", err)
		return a.replySummarize(&msg, text.ErrSummarizeProvider)
	}
	if !isAdmin {
		// Non-admins get no reply at all: the whole privacy/anti-spam
		// posture is "never add public noise" - a refusal line is noise.
		return nil
	}

	if a.summarize == nil || a.summarizeSender == nil {
		return a.replySummarize(&msg, text.MsgSummarizeNotConfigured)
	}

	args := parseSummarizeArgs(msg.Text)
	requester := summarizeName(msg.From)

	available := a.summarize.Available(absChatID)
	if available == 0 {
		return a.replySummarize(&msg, text.MsgSummarizeEmpty)
	}

	if body, meta, ok := a.summarize.TryCache(absChatID, args.n, args.questions); ok {
		return a.replySummarize(&msg, composeSummaryMessage(body, meta, requester, nil))
	}

	if !a.summarize.TryAcquire(absChatID) {
		return a.replySummarize(&msg, text.MsgSummarizeBusy)
	}
	if !a.summarize.GlobalAllow() {
		a.summarize.Release(absChatID)
		return a.replySummarize(&msg, text.ErrSummarizeGlobalLimit)
	}

	pctx, pcancel := a.summarize.OpContext(summarizePlaceholderTO)
	placeholder, err := a.summarizeSender.SendMessage(pctx, &telego.SendMessageParams{
		ChatID:          telego.ChatID{ID: msg.Chat.ID},
		MessageThreadID: msg.MessageThreadID,
		Text:            text.MsgSummarizeWorking,
		ReplyParameters: &telego.ReplyParameters{MessageID: msg.MessageID},
	})
	pcancel()
	if err != nil || placeholder == nil {
		a.summarize.Release(absChatID)
		a.log.Warn("summarize placeholder send failed", "abs_chat_id", absChatID, "error", err)
		return nil
	}

	signedChatID := msg.Chat.ID
	placeholderID := placeholder.MessageID

	a.summarize.Go(func() {
		defer a.summarize.Release(absChatID)
		body, meta, serr := a.summarize.Summarize(absChatID, args.n, args.questions)

		// Enqueue for later retry only on transient failures (never on
		// ErrNoMessages or context.Canceled).
		if a.deferredQ != nil && shouldEnqueueSummarizeRetry(serr) {
			payload, _ := json.Marshal(storage.SummarizePayload{
				N:             args.n,
				Questions:     args.questions,
				PlaceholderID: placeholderID,
				Requester:     requester,
			})
			if err := a.deferredQ.Enqueue(context.Background(), storage.DeferredJob{
				UserID:    msg.From.ID,
				Type:      storage.DeferredSummarize,
				ChatID:    signedChatID,
				MessageID: msg.MessageID,
				Payload:   payload,
				CreatedAt: time.Now().UTC(),
			}); err != nil {
				a.log.Warn("summarize: enqueue deferred retry failed", "error", err)
			}
		}

		final := composeSummaryMessage(body, meta, requester, serr)
		ectx, ecancel := a.summarize.OpContext(summarizeEditTO)
		defer ecancel()
		if _, eerr := a.summarizeSender.EditMessageText(ectx, &telego.EditMessageTextParams{
			ChatID:    telego.ChatID{ID: signedChatID},
			MessageID: placeholderID,
			Text:      final,
		}); eerr != nil {
			a.log.Warn("summarize result edit failed",
				"abs_chat_id", absChatID, "error", eerr)
		}
	})
	return nil
}

// shouldEnqueueSummarizeRetry reports whether a summarize failure is
// transient and worth queuing for /flush (never ErrNoMessages or
// context.Canceled).
func shouldEnqueueSummarizeRetry(serr error) bool {
	if serr == nil {
		return false
	}
	return !errors.Is(serr, summarize.ErrNoMessages) && !errors.Is(serr, context.Canceled)
}

// composeSummaryMessage maps a Summarize outcome to the plain-text body
// that replaces the placeholder. The model output is untrusted and goes
// into a public message, so no ParseMode is ever set by the caller and
// nothing here emits markup.
func composeSummaryMessage(body string, meta summarize.Meta, requester string, serr error) string {
	if serr != nil {
		switch {
		case errors.Is(serr, summarize.ErrNoMessages):
			return text.MsgSummarizeEmpty
		case errors.Is(serr, summarize.ErrProviderFailure):
			return text.ErrSummarizeProvider
		case errors.Is(serr, summarize.ErrTimeout):
			return text.ErrSummarizeTimeout
		default:
			return text.ErrSummarizeProvider
		}
	}

	body = strings.TrimSpace(body)
	if body == "" {
		return text.ErrSummarizeProvider
	}
	// Defuse mentions BEFORE measuring/truncating against Telegram's
	// 4096 UTF-16 limit so a summary full of '@' or astral emoji can
	// never overflow after U+2060 insertion.
	footer := defuseMentions("\n\n—\n" + summarizeFooter(meta, requester))
	defusedBody := defuseMentions(body)
	if r := []rune(defusedBody); len(r) > summarizeBodyLimit {
		defusedBody = strings.TrimSpace(string(r[:summarizeBodyLimit])) + "..."
	}
	budget := telegoTextLimit - utf16Len(footer)
	if utf16Len(defusedBody) > budget {
		defusedBody = truncateUTF16(defusedBody, budget)
	}
	return defusedBody + footer
}

// defuseMentions breaks Telegram's bare-"@username" auto-mention in
// untrusted/model text. In a plain-text message Telegram still parses
// "@name" as a real, notifying mention; inserting a U+2060 WORD JOINER
// right after '@' is visually invisible but stops the parse. Applied to
// the whole final body+footer as the single choke point.
func defuseMentions(s string) string {
	return strings.ReplaceAll(s, "@", "@\u2060")
}

// summarizeFooter attributes the external model and reports the generation
// cost calculated from the provider's token usage. Cached summaries retain
// the original generation cost rather than claiming a free cache lookup cost.
func summarizeFooter(meta summarize.Meta, requester string) string {
	loc := time.FixedZone("MSK", 3*60*60)
	from := meta.From.In(loc).Format("15:04")
	to := meta.To.In(loc).Format("15:04")
	price := strconv.FormatFloat(meta.GenerationCostUSD, 'f', 4, 64)
	return "итог " + strconv.Itoa(meta.Included) + " сообщений (" + from + "-" + to +
		" МСК), сгенерировано DeepSeek V4 Flash via Pi по запросу @" + requester +
		"\nрасчетная стоимость: $" + price
}

type summarizeArgs struct {
	n         int
	questions string
}

func parseSummarizeArgs(cmdText string) summarizeArgs {
	args := summarizeArgs{n: summarizeDefaultN}
	parts := strings.Fields(cmdText)
	if len(parts) <= 1 {
		return args
	}

	rest := parts[1:]
	for len(rest) > 0 && strings.HasPrefix(rest[0], "@") {
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return args
	}

	if v, err := strconv.Atoi(rest[0]); err == nil && v > 0 {
		args.n = min(v, summarizeMaxN)
		rest = rest[1:]
	}
	if len(rest) > 0 {
		args.questions = strings.Join(rest, " ")
	}
	return args
}

// summarizeName is a clean plain display token for the transcript and
// the footer attribution: @handle when known (most stable), else the
// trimmed first/last name, else a numeric fallback. No HTML/Markdown -
// this is fed to the model and into a no-ParseMode message.
func summarizeName(u *telego.User) string {
	if u == nil {
		return "user"
	}
	if h := strings.TrimSpace(u.Username); h != "" {
		return h
	}
	name := strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
	if name != "" {
		return name
	}
	return "id" + strconv.FormatInt(u.ID, 10)
}
