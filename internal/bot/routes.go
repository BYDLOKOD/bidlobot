package bot

import (
	"log/slog"
	"time"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/domain/stats"
)

// reactionFanout returns the single message_reaction handler that runs
// every observer the bot needs: membership tracking (always), plus the
// battle observer (when games are wired). Telego routes a reaction to
// the first matching handler only, so we cannot register them as
// siblings - one would mask the other.
func reactionFanout(a *App, log *slog.Logger) th.MessageReactionHandler {
	membership := membershipReactionHandler(a.memberSvc, log)
	return func(ctx *th.Context, reaction telego.MessageReactionUpdated) error {
		if a.games != nil && a.games.Battle.ReactionObserver != nil {
			if err := a.games.Battle.ReactionObserver(ctx, reaction); err != nil {
				log.Warn("battle reaction observer failed", "error", err)
			}
		}
		if a.repReactor != nil {
			if err := a.repReactor.Handle(ctx, reaction); err != nil {
				log.Warn("rep reaction observer failed", "error", err)
			}
		}
		return membership(ctx, reaction)
	}
}

// chatMemberFanout returns the single chat_member handler that runs both
// membership tracking (always) and the new-member captcha (when wired).
// Telego routes chat_member to the first matching handler only, so - like
// reactionFanout - both observers must share one entry point. The captcha
// handler is nil-tolerant: when the feature is off it is a pure
// pass-through to membership.
func chatMemberFanout(a *App, log *slog.Logger) th.ChatMemberUpdatedHandler {
	membership := membershipChatMemberHandler(a.memberSvc, a.adminCache, log)
	captcha := captchaChatMemberHandler(a.captchaSvc, log)
	return func(ctx *th.Context, cmu telego.ChatMemberUpdated) error {
		if err := membership(ctx, cmu); err != nil {
			log.Warn("membership chat-member handler failed", "error", err)
		}
		return captcha(ctx, cmu)
	}
}

func registerRoutes(
	bh *th.BotHandler,
	a *App,
	statsH *stats.Handler,
) {
	bh.Use(loggingHandler(a.log))

	// Private chat exposes help plus the owner-only installation console.
	privateGroup := bh.Group(privatePredicate())
	privateGroup.HandleMessage(a.handleHelpDM, th.CommandEqual("help"))
	privateGroup.HandleMessage(a.handleHelpDM, th.CommandEqual("start"))
	privateGroup.HandleMessage(a.handleOwnerChats, th.CommandEqual("chats"))

	sgGroup := bh.Group(supergroupPredicate())

	// Avoid the typed-nil-interface trap: a nil *monthstats.Buffer boxed
	// into MonthlyIncrementer is a non-nil interface, so pass an untyped
	// nil when the monthly engine is not wired (e.g. minimal test apps).
	var monthly MonthlyIncrementer
	if a.monthBuffer != nil {
		monthly = a.monthBuffer
	}
	sgGroup.Use(membershipMessageMiddleware(a.memberSvc, a.log))
	sgGroup.Use(statsCountHandler(a.statsBuffer, monthly))
	// Reaction-rep author index: records (chat, messageID) -> author for
	// every supergroup message so a later reaction can be attributed.
	// Runs before the reposters so the original human message is always
	// indexed even when a later middleware deletes it.
	if a.repReactor != nil {
		sgGroup.Use(repAuthorIndexMiddleware(a.repReactor))
	}
	if a.inlineSvc != nil && a.inlineSvc.professions != nil {
		menu := a.inlineSvc.professions
		sgGroup.Use(func(ctx *th.Context, update telego.Update) error {
			menu.observe(update.Message, menu.botID)
			return ctx.Next(update)
		})
	}
	// Passive RAM recorder for the Pi/OMP summarization feature. Like
	// the stats observer it must see the original human message, so it
	// sits among the observers, before the YouTube sanitizer (which
	// deletes+reposts). Wired when a.summarize is set.
	if a.summarize != nil {
		sgGroup.Use(summarizeRecorder(a.summarize))
	}
	// Per-update claim flag: when one message contains links from multiple
	// platforms, only the first matching content middleware handles it.
	sgGroup.Use(contentClaimMiddleware())

	// Runs after the passive observers (membership/stats see the original
	// human message); it deletes+reposts a YouTube link carrying the si=
	// share-tracking param. nil-tolerant against a minimal test App.
	sgGroup.Use(youtubeSanitizer(a))

	// TikTok video repost: download, trim watermark end-screen, repost
	// attributed. Same privacy gate as the YouTube sanitizer.
	sgGroup.Use(tiktokReposter(a))

	// Instagram reel/post repost: yt-dlp download, repost attributed.
	// Same privacy gate as the TikTok reposter, which it runs after.
	sgGroup.Use(instagramReposter(a))

	// X post render and media downloads run asynchronously behind one slot.
	sgGroup.Use(xpostReposter(a))

	// Spotify track links: oEmbed metadata + yt-dlp audio download, repost
	// attributed. Same claim guard and repost-then-delete contract.
	sgGroup.Use(spotifyReposter(a))

	// Game routes (dice, battle, quiz, 8ball, roast/praise, etc.) are
	// registered AFTER all sgGroup.Use(...) observers so every slash
	// command passes through membership, stats, rep-index, professions,
	// and summarize observers uniformly.
	registerGameRoutes(bh, sgGroup, a)

	// Stats stays public: it is read-only, not chat management. Help
	// stays public so members can discover the bot.
	sgGroup.HandleMessage(a.gateMsg("stats", 5*time.Second, statsH.HandleStats), th.CommandEqual("stats"))
	sgGroup.HandleMessage(a.gateMsg("flush", flushCooldown, a.handleFlush), th.CommandEqual("flush"))
	sgGroup.HandleMessage(a.handleHelpSupergroup, th.CommandEqual("help"))

	// /summarize is admin-only (checked inside the handler) but read-only
	// and not chat-management, so it stays a public command like /stats.
	// Registered even when the feature is off so the slash menu stays
	// honest - the handler replies "not configured" to admins. The
	// Cyrillic /итог alias uses textCommandPredicate, NOT th.CommandEqual:
	// the latter compiles to an ASCII-only RE2 \w regex that never
	// matches Cyrillic. It is typed-only (setMyCommands also rejects
	// non-ASCII names so it stays out of the menu). gateMsg shares one
	// per-user cooldown key across both spellings.
	sgGroup.HandleMessage(a.gateMsg("summarize", summarizeCooldown, a.handleSummarize), th.CommandEqual("summarize"))
	sgGroup.HandleMessage(a.gateMsg("summarize", summarizeCooldown, a.handleSummarize), textCommandPredicateFor("/итог", a.botUsername))

	// Referral catalog: /refs lists, /refreg registers, /refreport is
	// admin moderation. The /ref and /ref-reg aliases share one
	// cooldown key with their canonical forms so a user cannot dodge
	// the throttle by alternating spellings. The awaited registration
	// reply bypasses gateMsg (no cooldown) but is scoped by
	// RegistrationInputPredicate so it never swallows ordinary chat
	// traffic.
	if a.referrals != nil {
		sgGroup.HandleMessage(a.gateMsg("refs", 5*time.Second, a.referrals.HandleList), th.CommandEqual("refs"))
		sgGroup.HandleMessage(a.gateMsg("refs", 5*time.Second, a.referrals.HandleList), textCommandPredicateFor("/ref", a.botUsername))
		sgGroup.HandleMessage(a.gateMsg("refreg", 5*time.Second, a.referrals.HandleRegister), th.CommandEqual("refreg"))
		sgGroup.HandleMessage(a.gateMsg("refreg", 5*time.Second, a.referrals.HandleRegister), textCommandPredicateFor("/ref-reg", a.botUsername))
		sgGroup.HandleMessage(a.gateMsg("refreport", 5*time.Second, a.referrals.HandleReport), th.CommandEqual("refreport"))
		sgGroup.HandleMessage(a.referrals.HandleRegistrationInput, a.referrals.RegistrationInputPredicate())
	}

	bh.HandleMessageReaction(reactionFanout(a, a.log), th.AnyMessageReaction())
	bh.HandleMyChatMemberUpdated(membershipMyChatMemberHandler(a.memberSvc, a, a.log))
	bh.HandleChatMemberUpdated(chatMemberFanout(a, a.log))

	if a.inlineSvc != nil {
		bh.HandleInlineQuery(a.inlineSvc.Handler())
		if menu := a.inlineSvc.inactivity; menu != nil {
			bh.HandleCallbackQuery(func(ctx *th.Context, query telego.CallbackQuery) error {
				return menu.callback(ctx.Context(), query)
			}, th.CallbackDataPrefix("ina:"))
		}
		if menu := a.inlineSvc.professions; menu != nil {
			bh.HandleCallbackQuery(func(ctx *th.Context, query telego.CallbackQuery) error {
				return menu.callback(ctx.Context(), query)
			}, th.CallbackDataPrefix(professionsPrefix))
		}
	}

	// Callback namespaces are disjoint ("g1:", "ina:", "pro:", "cap:",
	// "rf:", "oc:"). Within "g1:", trivia ("g1:t:") is registered before
	// quiz ("g1:") inside registerGameRoutes.
	if a.captchaSvc != nil {
		bh.HandleCallbackQuery(captchaCallbackHandler(a.captchaSvc, a.log), captchaCallbackPredicate())
	}
	if a.referrals != nil {
		bh.HandleCallbackQuery(a.referrals.HandleCallback, ReferralCallbackPredicate())
	}
	bh.HandleCallbackQuery(a.handleOwnerChatsCallback, ownerChatsCallbackPredicate())
}
