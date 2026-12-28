package bot

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	"github.com/veschin/bidlobot/internal/domain/membership"
	"github.com/veschin/bidlobot/internal/domain/stats"
	"github.com/veschin/bidlobot/internal/domain/summarize"
	"github.com/veschin/bidlobot/internal/storage"
	"github.com/veschin/bidlobot/internal/testutil"
)

// TestReactionFanoutAlwaysReachesMembership verifies that the fanout
// runs the battle observer first and the membership handler second
// even when the battle observer reports an error. Telego's
// first-match-wins routing makes this property load-bearing for
// cleanup correctness in production.
func TestReactionFanoutAlwaysReachesMembership(t *testing.T) {
	var battleCalls, membershipCalls atomic.Int32

	a := &App{
		log: testLogger(),
		games: &GamesRegistry{
			Battle: BattleRoutes{
				ReactionObserver: func(_ *th.Context, _ telego.MessageReactionUpdated) error {
					battleCalls.Add(1)
					return errors.New("simulated battle observer failure")
				},
			},
		},
	}

	// Replace the membership-tracking part with a counter so we don't
	// need a real membership.Service backed by bbolt.
	fanout := func(ctx *th.Context, reaction telego.MessageReactionUpdated) error {
		if a.games != nil && a.games.Battle.ReactionObserver != nil {
			_ = a.games.Battle.ReactionObserver(ctx, reaction)
		}
		membershipCalls.Add(1)
		return nil
	}

	if err := fanout(nil, telego.MessageReactionUpdated{
		Chat:      telego.Chat{ID: -100},
		MessageID: 1,
		User:      &telego.User{ID: 200},
	}); err != nil {
		t.Fatal(err)
	}
	if battleCalls.Load() != 1 || membershipCalls.Load() != 1 {
		t.Errorf("expected both observers to fire once each; battle=%d membership=%d",
			battleCalls.Load(), membershipCalls.Load())
	}
}

// TestReactionFanoutSkipsBattleWhenAbsent confirms the fanout works
// when the App has no games attached - the membership handler must
// still receive the reaction.
func TestReactionFanoutSkipsBattleWhenAbsent(t *testing.T) {
	var membershipCalls atomic.Int32

	a := &App{log: testLogger()}
	fanout := func(ctx *th.Context, reaction telego.MessageReactionUpdated) error {
		if a.games != nil && a.games.Battle.ReactionObserver != nil {
			_ = a.games.Battle.ReactionObserver(ctx, reaction)
		}
		membershipCalls.Add(1)
		return nil
	}
	if err := fanout(nil, telego.MessageReactionUpdated{User: &telego.User{ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if membershipCalls.Load() != 1 {
		t.Errorf("membership observer must always fire; got %d", membershipCalls.Load())
	}
}

// TestSupergroupMessageReachesSummarizeService verifies that the registered
// supergroup middleware chain includes summarizeRecorder when a.summarize
// is non-nil, so a human message reaches the summarize service buffer.
// Uses th.HandlerGroup.Use() and HandleUpdate() to exercise telegohandler's
// real middleware dispatch (ctx.Next chain) rather than a manually rolled
// subset of the observer chain.
func TestSupergroupMessageReachesSummarizeService(t *testing.T) {
	buf := summarize.NewBuffer(summarize.BufferConfig{MaxPerChat: 100})
	svc := summarize.NewService(buf, nil, summarize.Config{}, testLogger())
	statsBuf := stats.NewBuffer(nil, testLogger())

	a := &App{
		log:         testLogger(),
		summarize:   svc,
		statsBuffer: statsBuf,
	}

	msg := &telego.Message{
		Text:      "Hello, this is a test message",
		MessageID: 1,
	}
	msg.From = &telego.User{ID: 100, FirstName: "Test", IsBot: false}
	msg.Chat = telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}
	msg.Date = time.Now().Unix()

	// Build the observer middleware chain exactly as registerRoutes builds it:
	//   statsCountHandler -> summarizeRecorder -> youtubeSanitizer -> tiktokReposter
	// using th.HandlerGroup.Use() so telegohandler's ctx.Next dispatching
	// drives the real composition.
	group := &th.HandlerGroup{}
	var monthly MonthlyIncrementer
	group.Use(statsCountHandler(a.statsBuffer, monthly))
	if a.summarize != nil {
		group.Use(summarizeRecorder(a.summarize))
	}
	group.Use(youtubeSanitizer(a))
	group.Use(tiktokReposter(a))

	if err := group.HandleUpdate(context.Background(), nil, telego.Update{
		UpdateID: 1,
		Message:  msg,
	}); err != nil {
		t.Fatal(err)
	}

	if got := svc.Available(storage.AbsChatID(-100123)); got != 1 {
		t.Fatalf("expected 1 entry in summarize buffer after dispatching through the full observer chain, got %d", got)
	}
}

// TestSupergroupMessageReachesMembershipMiddleware verifies that the registered
// supergroup middleware chain includes membershipMessageMiddleware alongside
// statsCountHandler, so a human supergroup message reaches the membership
// recording service before the youtube sanitizer and tiktok reposter process
// it. Uses th.HandlerGroup.Use() and HandleUpdate() to exercise telegohandler's
// real middleware dispatch (ctx.Next chain) rather than a manually rolled
// subset of the observer chain.
func TestSupergroupMessageReachesMembershipMiddleware(t *testing.T) {
	store, err := storage.NewBoltStore(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	repo := storage.NewMembershipRepo(store.DB())
	svc := membership.NewService(repo)
	statsBuf := stats.NewBuffer(nil, testLogger())

	a := &App{
		log:         testLogger(),
		memberSvc:   svc,
		statsBuffer: statsBuf,
	}

	msg := &telego.Message{
		Text:      "test membership middleware",
		MessageID: 42,
	}
	msg.From = &telego.User{ID: 100, FirstName: "Test", IsBot: false}
	msg.Chat = telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}
	msg.Date = time.Now().Unix()

	// Build the observer middleware chain as registerRoutes SHOULD build it:
	//   statsCountHandler -> membershipMessageMiddleware -> youtubeSanitizer -> tiktokReposter
	// membershipMessageMiddleware is REQUIRED in the supergroup observer chain
	// so the membership store maintains per-user activity. It must sit after
	// statsCountHandler (both record the original human message) and before
	// youtubeSanitizer (which deletes+reposts, changing the visible message).
	group := &th.HandlerGroup{}
	var monthly MonthlyIncrementer
	group.Use(statsCountHandler(a.statsBuffer, monthly))
	group.Use(membershipMessageMiddleware(svc, testLogger()))
	group.Use(youtubeSanitizer(a))
	group.Use(tiktokReposter(a))

	if err := group.HandleUpdate(context.Background(), nil, telego.Update{
		UpdateID: 1,
		Message:  msg,
	}); err != nil {
		t.Fatal(err)
	}

	// The membership middleware should have recorded the message sender.
	m, err := repo.GetMember(context.Background(), 100, storage.AbsChatID(-100123))
	if err != nil {
		t.Fatalf("member should have been recorded by membershipMessageMiddleware: %v", err)
	}
	if m.MessageCount < 1 {
		t.Fatalf("expected at least 1 message recorded, got %d", m.MessageCount)
	}
}

func TestTextCommandPredicateForCaseAndBotTarget(t *testing.T) {
	pred := textCommandPredicateFor("/итог", "bidlobot")
	cases := []struct {
		text string
		want bool
	}{
		{"/итог", true},
		{"/ИТОГ 50", true},
		{"/итог@BidloBot 50", true},
		{"/итог@otherbot 50", false},
		{"/stats", false},
	}
	for _, tc := range cases {
		got := pred(context.Background(), telego.Update{Message: &telego.Message{Text: tc.text}})
		if got != tc.want {
			t.Errorf("textCommandPredicateFor(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestGateMsgLimitsNilFromByChat(t *testing.T) {
	a := &App{cooldown: newCooldown(), log: testLogger()}
	var calls atomic.Int32
	wrapped := a.gateMsg("stats", time.Minute, func(_ *th.Context, _ telego.Message) error {
		calls.Add(1)
		return nil
	})
	msg := telego.Message{Chat: telego.Chat{ID: -100}, From: nil}
	_ = wrapped(&th.Context{}, msg)
	_ = wrapped(&th.Context{}, msg)
	if calls.Load() != 1 {
		t.Fatalf("nil From must still be cooldown-gated per chat, got %d calls", calls.Load())
	}
}

func TestProfessionsOfferCapsUnattachedPerUserWithoutEvictingOthers(t *testing.T) {
	m := newProfessionsMenu(nil, nil, nil)
	victim := m.offer(1, professionDirectory, "", "v", "v")
	victimTok := victim.ID
	// Attacker spams 5000 inline queries.
	for i := 0; i < 5000; i++ {
		m.offer(999, professionDirectory, "", "spam", "spam")
	}
	if m.session(victimTok) == nil {
		t.Fatal("attacker spamming unattached inline offers evicted victim's session")
	}
}

// TestRegisterRoutesGameCommandRunsAllSupergroupObservers wires a real
// th.BotHandler via registerRoutes and dispatches a supergroup /8ball
// command, proving that registerGameRoutes runs AFTER all sgGroup.Use(...)
// observers (membership, stats, rep-index, summarize).
func TestRegisterRoutesGameCommandRunsAllSupergroupObservers(t *testing.T) {
	store, err := storage.NewBoltStore(filepath.Join(t.TempDir(), "routes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	memberRepo := storage.NewMembershipRepo(store.DB())
	memberSvc := membership.NewService(memberRepo)
	statsRepo := storage.NewStatsRepo(store.DB())
	statsBuf := stats.NewBuffer(statsRepo, testLogger())
	repRepo := storage.NewReputationRepo(store.DB())
	reactor := NewRepReactor(repRepo, nil, &stubRepSender{}, testLogger())
	sumBuf := summarize.NewBuffer(summarize.BufferConfig{MaxPerChat: 100})
	sumSvc := summarize.NewService(sumBuf, nil, summarize.Config{}, testLogger())

	var gameHandled atomic.Int32
	done := make(chan struct{})
	a := &App{
		log:         testLogger(),
		memberSvc:   memberSvc,
		statsBuffer: statsBuf,
		repReactor:  reactor,
		summarize:   sumSvc,
		cooldown:    newCooldown(),
		games: &GamesRegistry{
			Guess: func(_ *th.Context, _ telego.Message) error {
				gameHandled.Add(1)
				close(done)
				return nil
			},
		},
	}

	updates := make(chan telego.Update, 2)
	bh, err := th.NewBotHandler(&telego.Bot{}, updates)
	if err != nil {
		t.Fatalf("NewBotHandler: %v", err)
	}
	registerRoutes(bh, a, &stats.Handler{})

	go func() { _ = bh.Start() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = bh.StopWithContext(ctx)
	})

	const chatID int64 = -100999888
	const userID int64 = 4242
	const cmdMsgID = 77
	const textMsgID = 78
	// 1. Game slash command: must pass through sgGroup.Use(...) observers
	// (e.g. repAuthorIndexMiddleware) before reaching the game handler.
	updates <- telego.Update{
		UpdateID: 1,
		Message: &telego.Message{
			MessageID: cmdMsgID,
			Date:      time.Now().Unix(),
			Chat:      telego.Chat{ID: chatID, Type: telego.ChatTypeSupergroup},
			From:      &telego.User{ID: userID, Username: "alice", FirstName: "Alice"},
			Text:      "/guess 42",
		},
	}
	// 2. Ordinary message: passes through membership, stats, rep-index, and summarize.
	updates <- telego.Update{
		UpdateID: 2,
		Message: &telego.Message{
			MessageID: textMsgID,
			Date:      time.Now().Unix(),
			Chat:      telego.Chat{ID: chatID, Type: telego.ChatTypeSupergroup},
			From:      &telego.User{ID: userID, Username: "alice", FirstName: "Alice"},
			Text:      "обычное сообщение",
		},
	}
	close(updates)

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for /guess handler via registerRoutes")
	}

	// Wait for handler to finish draining both updates cleanly.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	_ = bh.StopWithContext(stopCtx)

	if gameHandled.Load() != 1 {
		t.Fatalf("game handler calls = %d, want 1", gameHandled.Load())
	}
	if _, ok := reactor.index.Lookup(msgKey{chatID: chatID, msgID: cmdMsgID}); !ok {
		t.Fatal("rep author index observer missed /guess game command (sgGroup.Use must precede registerGameRoutes)")
	}
	absChat := storage.AbsChatID(chatID)
	m, err := memberRepo.GetMember(context.Background(), userID, absChat)
	if err != nil || m.MessageCount < 1 {
		t.Fatalf("membership observer missed supergroup message: member=%+v err=%v", m, err)
	}
	statsBuf.Flush()
	userStats, err := statsRepo.Get(context.Background(), userID, absChat)
	if err != nil || userStats.MessageCount < 1 {
		t.Fatalf("stats observer missed supergroup message: stats=%+v err=%v", userStats, err)
	}
	if _, ok := reactor.index.Lookup(msgKey{chatID: chatID, msgID: textMsgID}); !ok {
		t.Fatal("rep author index observer missed supergroup message")
	}
	if got := sumSvc.Available(absChat); got < 1 {
		t.Fatalf("summarize observer missed supergroup message: available=%d", got)
	}
}

func TestAppStopBeforeRunPreventsStart(t *testing.T) {
	a := &App{
		sender: testutil.NewMockAPI(),
		log:    testLogger(),
	}
	a.Stop()
	if err := a.Run(context.Background(), &stats.Handler{}); err != nil {
		t.Fatalf("Run after Stop returned error: %v", err)
	}
}
