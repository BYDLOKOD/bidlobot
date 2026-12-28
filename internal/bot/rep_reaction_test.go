package bot

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mymmrac/telego"

	"github.com/veschin/bidlobot/internal/domain/reputation"
	"github.com/veschin/bidlobot/internal/storage"
)

// ---------------------------------------------------------------------------
// Author index
// ---------------------------------------------------------------------------

func TestMsgAuthorIndexRecordLookup(t *testing.T) {
	idx := newMsgAuthorIndex(10)
	key := msgKey{chatID: -100, msgID: 42}
	if _, ok := idx.Lookup(key); ok {
		t.Fatal("lookup of unknown key must fail")
	}
	idx.Record(key, msgAuthor{userID: 7, username: "alice", firstName: "Alice"})
	a, ok := idx.Lookup(key)
	if !ok || a.userID != 7 || a.username != "alice" {
		t.Fatalf("lookup after record = %+v, %v", a, ok)
	}
}

func TestMsgAuthorIndexEvictsOldest(t *testing.T) {
	idx := newMsgAuthorIndex(2)
	idx.Record(msgKey{chatID: -100, msgID: 1}, msgAuthor{userID: 1})
	idx.Record(msgKey{chatID: -100, msgID: 2}, msgAuthor{userID: 2})
	idx.Record(msgKey{chatID: -100, msgID: 3}, msgAuthor{userID: 3}) // evicts 1

	if _, ok := idx.Lookup(msgKey{chatID: -100, msgID: 1}); ok {
		t.Fatal("oldest entry must be evicted")
	}
	if _, ok := idx.Lookup(msgKey{chatID: -100, msgID: 2}); !ok {
		t.Fatal("second entry must survive")
	}
	if _, ok := idx.Lookup(msgKey{chatID: -100, msgID: 3}); !ok {
		t.Fatal("newest entry must survive")
	}
}

func TestMsgAuthorIndexReRecordDoesNotGrow(t *testing.T) {
	idx := newMsgAuthorIndex(1)
	key := msgKey{chatID: -100, msgID: 1}
	idx.Record(key, msgAuthor{userID: 1})
	idx.Record(key, msgAuthor{userID: 2}) // refresh
	idx.Record(msgKey{chatID: -100, msgID: 2}, msgAuthor{userID: 3})
	// Capacity is 1; re-record must not have pushed a second FIFO entry,
	// so msgID 1 (refreshed) is evicted only by msgID 2.
	if _, ok := idx.Lookup(key); ok {
		t.Fatal("refreshed key must be evicted by newer message at capacity 1")
	}
}

// ---------------------------------------------------------------------------
// Emoji mapping
// ---------------------------------------------------------------------------

func TestRepEmojiToKind(t *testing.T) {
	cases := []struct {
		name      string
		emoji     string
		wantKind  reputation.Kind
		wantTrack bool
	}{
		{"like", emojiLike, reputation.KindPraise, true},
		{"dislike", emojiDislike, reputation.KindRoast, true},
		{"clown", emojiClown, reputation.KindRoast, true},
		{"untracked emoji", "🔥", 0, false},
		{"custom premium emoji", "", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var rs []telego.ReactionType
			if c.emoji != "" {
				rs = []telego.ReactionType{&telego.ReactionTypeEmoji{Emoji: c.emoji}}
			} else {
				rs = []telego.ReactionType{&telego.ReactionTypeCustomEmoji{CustomEmojiID: "5378452354"}}
			}
			kind, tracked := repEmojiToKind(rs)
			if tracked != c.wantTrack || (tracked && kind != c.wantKind) {
				t.Fatalf("repEmojiToKind(%q) = kind %v tracked %v", c.emoji, kind, tracked)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// repReactor
// ---------------------------------------------------------------------------

// newRepReactorForTest builds a reactor with a real bbolt reputation repo,
// a controllable admin checker, and a recording sender.
func newRepReactorForTest(t *testing.T) (*repReactor, *stubRepSender, *storage.ReputationRepo, func()) {
	t.Helper()
	dir := t.TempDir()
	bs, err := storage.NewBoltStore(dir + "/rep.db")
	if err != nil {
		t.Fatalf("NewBoltStore: %v", err)
	}
	store := storage.NewReputationRepo(bs.DB())
	sender := &stubRepSender{}
	r := NewRepReactor(store, stubAdminCacheFunc(func(id int64) bool { return false }), sender, testLogger())
	return r, sender, store, func() { _ = bs.Close() }
}

// reactionFor builds a message_reaction update: reactor reacts with emoji
// to msgID in chat.
func reactionFor(reactor *telego.User, msgID int, emoji string) telego.MessageReactionUpdated {
	return telego.MessageReactionUpdated{
		Chat:      telego.Chat{ID: -1001234567890},
		MessageID: msgID,
		User:      reactor,
		NewReaction: []telego.ReactionType{
			&telego.ReactionTypeEmoji{Emoji: emoji},
		},
	}
}

func TestRepReactorPraiseCreditsAuthor(t *testing.T) {
	r, _, store, cleanup := newRepReactorForTest(t)
	defer cleanup()
	// Alice writes message 5.
	r.RecordMessage(&telego.Message{
		MessageID: 5,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      aliceUser,
	})
	// Bob likes it.
	if err := r.Handle(nil, reactionFor(bobUser, 5, emojiLike)); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	bal, err := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if bal != 10+3 {
		t.Fatalf("alice balance after praise = %d, want %d", bal, 10+3)
	}
}

func TestRepReactorRoastDebitsAuthor(t *testing.T) {
	for _, emoji := range []string{emojiDislike, emojiClown} {
		t.Run(emoji, func(t *testing.T) {
			r, _, store, cleanup := newRepReactorForTest(t)
			defer cleanup()
			r.RecordMessage(&telego.Message{
				MessageID: 7,
				Chat:      telego.Chat{ID: -1001234567890},
				From:      aliceUser,
			})
			if err := r.Handle(nil, reactionFor(bobUser, 7, emoji)); err != nil {
				t.Fatalf("Handle: %v", err)
			}
			bal, err := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			if bal != 10-1 {
				t.Fatalf("alice balance after roast = %d, want %d", bal, 10-1)
			}
		})
	}
}

func TestRepReactorSkipsSelfReaction(t *testing.T) {
	r, _, store, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r.RecordMessage(&telego.Message{
		MessageID: 9,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      aliceUser,
	})
	_ = r.Handle(nil, reactionFor(aliceUser, 9, emojiLike))
	bal, _ := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
	if bal != 10 {
		t.Fatalf("self-reaction must not change balance, got %d", bal)
	}
}

func TestRepReactorCreditsOwnerOfBotRepost(t *testing.T) {
	r, _, store, cleanup := newRepReactorForTest(t)
	defer cleanup()
	// The bot reposts Alice's TikTok link as message 21; RecordOwner
	// indexes the bot-sent message under Alice. Bob likes the REPOST.
	r.RecordOwner(ownerRecord{ChatID: -1001234567890, MsgID: 21, Owner: aliceUser, Text: "ловите видос"})
	if err := r.Handle(nil, reactionFor(bobUser, 21, emojiLike)); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	bal, err := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if bal != 10+3 {
		t.Fatalf("alice balance after like on bot repost = %d, want %d", bal, 10+3)
	}
	// The owner cannot farm rep by liking their own repost.
	_ = r.Handle(nil, reactionFor(aliceUser, 21, emojiLike))
	bal2, _ := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
	if bal2 != 10+3 {
		t.Fatalf("self-like on own repost must not change balance, got %d", bal2)
	}
}

func TestRepReactorRecordOwnerNilSafety(t *testing.T) {
	var r *repReactor
	// Feature off (nil reactor) and nil user must be no-ops.
	r.RecordOwner(ownerRecord{ChatID: 1, MsgID: 2, Owner: aliceUser})
	r2, _, _, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r2.RecordOwner(ownerRecord{ChatID: 1, MsgID: 2})
	r2.RecordOwner(ownerRecord{ChatID: 1, MsgID: 2, Owner: &telego.User{ID: 1, IsBot: true}})
	// A send result with no usable id is not indexed either.
	r2.RecordOwner(ownerRecord{ChatID: 1, MsgID: 0, Owner: aliceUser})
	if _, ok := r2.index.Lookup(msgKey{chatID: 1, msgID: 2}); ok {
		t.Fatal("nil and bot users must not be indexed")
	}
	if _, ok := r2.index.Lookup(msgKey{chatID: 1, msgID: 0}); ok {
		t.Fatal("a message id of 0 must not be indexed")
	}
}

func TestRepReactorUnindexedBotMessageStillSkipped(t *testing.T) {
	r, _, store, cleanup := newRepReactorForTest(t)
	defer cleanup()
	// A bot message never seen by RecordOwner: no index entry, no rep.
	_ = r.Handle(nil, reactionFor(bobUser, 999, emojiLike))
	bal, _ := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
	if bal != 10 {
		t.Fatalf("unindexed message must not change balance, got %d", bal)
	}
}

func TestRepReactorSkipsAnonymousAndBotReactors(t *testing.T) {
	r, _, store, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r.RecordMessage(&telego.Message{
		MessageID: 11,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      aliceUser,
	})
	// Anonymous: User == nil, ActorChat set.
	anon := telego.MessageReactionUpdated{
		Chat:      telego.Chat{ID: -1001234567890},
		MessageID: 11,
		ActorChat: &telego.Chat{ID: -1001234567890},
		NewReaction: []telego.ReactionType{
			&telego.ReactionTypeEmoji{Emoji: emojiLike},
		},
	}
	if err := r.Handle(nil, anon); err != nil {
		t.Fatalf("Handle anonymous: %v", err)
	}
	// Bot reactor.
	bot := &telego.User{ID: 999, IsBot: true, Username: "somebot"}
	if err := r.Handle(nil, reactionFor(bot, 11, emojiLike)); err != nil {
		t.Fatalf("Handle bot: %v", err)
	}
	bal, _ := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
	if bal != 10 {
		t.Fatalf("anonymous/bot reactions must not change balance, got %d", bal)
	}
}

func TestRepReactorSkipsUnknownMessage(t *testing.T) {
	r, _, store, cleanup := newRepReactorForTest(t)
	defer cleanup()
	// No RecordMessage for message 13.
	_ = r.Handle(nil, reactionFor(bobUser, 13, emojiLike))
	bal, _ := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
	if bal != 10 {
		t.Fatalf("unattributed reaction must not change balance, got %d", bal)
	}
}

func TestRepReactorSkipsBotAuthorMessage(t *testing.T) {
	r, _, store, cleanup := newRepReactorForTest(t)
	defer cleanup()
	botAuthor := &telego.User{ID: 999, IsBot: true, Username: "somebot"}
	r.RecordMessage(&telego.Message{
		MessageID: 15,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      botAuthor,
	})
	_ = r.Handle(nil, reactionFor(bobUser, 15, emojiLike))
	bal, _ := store.Balance(context.Background(), 1001234567890, bobUser.ID, false)
	if bal != 10 {
		t.Fatalf("reaction on bot message must not debit reactor, got %d", bal)
	}
}

func TestRepReactorRemovalDoesNotReverse(t *testing.T) {
	r, _, store, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r.RecordMessage(&telego.Message{
		MessageID: 17,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      aliceUser,
	})
	// Bob likes.
	_ = r.Handle(nil, reactionFor(bobUser, 17, emojiLike))
	// Bob removes the reaction: NewReaction empty.
	removed := telego.MessageReactionUpdated{
		Chat:        telego.Chat{ID: -1001234567890},
		MessageID:   17,
		User:        bobUser,
		OldReaction: []telego.ReactionType{&telego.ReactionTypeEmoji{Emoji: emojiLike}},
	}
	if err := r.Handle(nil, removed); err != nil {
		t.Fatalf("Handle removal: %v", err)
	}
	bal, _ := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
	if bal != 13 {
		t.Fatalf("removal must not reverse the praise, want 13 got %d", bal)
	}
}

func TestRepReactorAdminTargetGetsSix(t *testing.T) {
	r, _, store, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r.admins = stubAdminCacheFunc(func(id int64) bool { return id == aliceUser.ID })
	r.RecordMessage(&telego.Message{
		MessageID: 19,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      aliceUser, // alice is admin
	})
	_ = r.Handle(nil, reactionFor(bobUser, 19, emojiLike))
	bal, _ := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
	if bal != 20+6 {
		t.Fatalf("admin target praise = %d, want %d", bal, 20+6)
	}
}

// ---------------------------------------------------------------------------
// repBatcher
// ---------------------------------------------------------------------------

// stubRepSender is already defined in reputation_test.go; this helper
// waits until n messages have been sent.
func waitForSends(t *testing.T, s *stubRepSender, n int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		got := len(s.Sent)
		s.mu.Unlock()
		if got >= n {
			s.mu.Lock()
			defer s.mu.Unlock()
			var texts []string
			for _, p := range s.Sent {
				texts = append(texts, p.Text)
			}
			return texts
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Fatalf("timed out waiting for %d sends, got %d", n, len(s.Sent))
	return nil
}

func TestRepBatcherFlushesCombinedMessage(t *testing.T) {
	sender := &stubRepSender{}
	r := newRepBatcher(sender, testLogger())
	r.window = 30 * time.Millisecond

	r.Add(-100, repEvent{kind: reputation.KindPraise, actor: "carol", target: "alice", delta: 3, actorBalance: 10, targetBalance: 13})
	r.Add(-100, repEvent{kind: reputation.KindRoast, actor: "dave", target: "bob", delta: -1, actorBalance: 5, targetBalance: 2})
	texts := waitForSends(t, sender, 1)

	if !strings.Contains(texts[0], "держи +3 от carol.") || !strings.Contains(texts[0], "Баланс: carol: 10, alice: 13") {
		t.Fatalf("combined message missing praise entry, got %q", texts[0])
	}
	if !strings.Contains(texts[0], "лови -1, чучело, от dave.") || !strings.Contains(texts[0], "Баланс: dave: 5, bob: 2") {
		t.Fatalf("combined message missing roast entry, got %q", texts[0])
	}
}

func TestRepBatcherSplitsWindows(t *testing.T) {
	sender := &stubRepSender{}
	r := newRepBatcher(sender, testLogger())
	r.window = 30 * time.Millisecond

	r.Add(-100, repEvent{kind: reputation.KindPraise, actor: "carol", target: "alice", delta: 3, actorBalance: 10, targetBalance: 13})
	texts := waitForSends(t, sender, 1)
	if !strings.Contains(texts[0], "alice") {
		t.Fatalf("first window message wrong: %q", texts[0])
	}

	// Second event lands after the window flushed -> new window, new message.
	time.Sleep(60 * time.Millisecond)
	r.Add(-100, repEvent{kind: reputation.KindPraise, actor: "carol", target: "carol", delta: 3, actorBalance: 10, targetBalance: 16})
	texts = waitForSends(t, sender, 2)
	if !strings.Contains(texts[1], "carol") {
		t.Fatalf("second window message wrong: %q", texts[1])
	}
}

func TestRepBatcherSeparatesChats(t *testing.T) {
	sender := &stubRepSender{}
	r := newRepBatcher(sender, testLogger())
	r.window = 30 * time.Millisecond

	r.Add(-100, repEvent{kind: reputation.KindPraise, actor: "carol", target: "alice", delta: 3, actorBalance: 10, targetBalance: 13})
	r.Add(-200, repEvent{kind: reputation.KindRoast, actor: "dave", target: "bob", delta: -1, actorBalance: 5, targetBalance: 2})
	texts := waitForSends(t, sender, 2)
	if len(texts) != 2 {
		t.Fatalf("two chats must produce two messages, got %d: %v", len(texts), texts)
	}
}

// ---------------------------------------------------------------------------
// Integration: fanout path
// ---------------------------------------------------------------------------

func TestRepReactorHandleBatchesIntoFanout(t *testing.T) {
	// Verify the reactor feeds its batcher: two reactions in the same
	// window produce one combined message via the sender.
	r, sender, _, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r.batch.window = 30 * time.Millisecond

	r.RecordMessage(&telego.Message{
		MessageID: 21,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      aliceUser,
	})
	r.RecordMessage(&telego.Message{
		MessageID: 22,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      bobUser,
	})
	_ = r.Handle(nil, reactionFor(carolUser, 21, emojiLike))
	_ = r.Handle(nil, reactionFor(daveUser, 22, emojiLike))

	texts := waitForSends(t, sender, 1)
	if !strings.Contains(texts[0], "alice") || !strings.Contains(texts[0], "bob") {
		t.Fatalf("batcher must combine both reactions, got %q", texts[0])
	}
}

// ---------------------------------------------------------------------------
// What was liked, and where to tap
// ---------------------------------------------------------------------------

func TestRepQuoteTextCollapsesWhitespace(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"whitespace only", "   \n\t ", ""},
		{"collapses runs", "  лови\n\n\n  этот\tвидео  ", "лови этот видео"},
		{"keeps markup for the composer to escape", `<b>a & b</b>`, `<b>a & b</b>`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := repQuoteText(c.in); got != c.want {
				t.Fatalf("repQuoteText(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestRepQuoteTextTruncatesOnRuneBoundary(t *testing.T) {
	long := strings.Repeat("ё", repQuoteMaxRunes+30)
	got := repQuoteText(long)
	if !utf8.ValidString(got) {
		t.Fatalf("truncation broke UTF-8: %q", got)
	}
	if n := utf8.RuneCountInString(got); n != repQuoteMaxRunes+1 {
		t.Fatalf("quote has %d runes, want %d (+ ellipsis)", n, repQuoteMaxRunes+1)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("truncated quote must end with an ellipsis: %q", got)
	}

	// A quote exactly at the limit is kept whole, without an ellipsis.
	exact := strings.Repeat("я", repQuoteMaxRunes)
	if got := repQuoteText(exact); got != exact {
		t.Fatalf("quote at the limit must not be touched, got %d runes", utf8.RuneCountInString(got))
	}
}

func TestRepQuoteForPrefersTextAndLabelsMedia(t *testing.T) {
	cases := []struct {
		name string
		msg  *telego.Message
		want string
	}{
		{"text", &telego.Message{Text: "привет"}, "привет"},
		{"caption", &telego.Message{Caption: "подпись"}, "подпись"},
		{"caption beats media label", &telego.Message{Video: &telego.Video{}, Caption: "смотри"}, "смотри"},
		{"bare photo", &telego.Message{Photo: []telego.PhotoSize{{}}}, "фото"},
		{"bare video", &telego.Message{Video: &telego.Video{}}, "видео"},
		{"bare video note", &telego.Message{VideoNote: &telego.VideoNote{}}, "кружок"},
		{"bare sticker", &telego.Message{Sticker: &telego.Sticker{}}, "стикер"},
		{"bare dice", &telego.Message{Dice: &telego.Dice{}}, "кубик"},
		{"bare location", &telego.Message{Location: &telego.Location{}}, "геолокация"},
		{"bare contact", &telego.Message{Contact: &telego.Contact{}}, "контакт"},
		{"bare game", &telego.Message{Game: &telego.Game{}}, "игра"},
		{"nothing at all", &telego.Message{}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := repQuoteFor(c.msg); got != c.want {
				t.Fatalf("repQuoteFor = %q, want %q", got, c.want)
			}
		})
	}
}

func TestComposeRepEntryLinksTheQuote(t *testing.T) {
	text := composeRepMessage([]repEvent{{
		kind: reputation.KindPraise, actor: "carol", target: "alice",
		delta: 6, actorBalance: 10, targetBalance: 16,
		quote: "починил деплой",
		link:  "https://t.me/c/1234567890/42",
	}})

	want := `<a href="https://t.me/c/1234567890/42">«починил деплой»</a>`
	if !strings.Contains(text, want) {
		t.Fatalf("quote must be the permalink's link text:\n%s", text)
	}
	if !strings.Contains(text, "держи +6 от carol.") {
		t.Fatalf("action line lost:\n%s", text)
	}
	if !strings.Contains(text, "Баланс: carol: 10, alice: 16") {
		t.Fatalf("balance line lost:\n%s", text)
	}
	if strings.Index(text, "«") > strings.Index(text, "Баланс") {
		t.Fatalf("quote must sit above the balance report:\n%s", text)
	}
}

func TestComposeRepEntryEscapesAndDefusesQuote(t *testing.T) {
	text := composeRepMessage([]repEvent{{
		kind: reputation.KindRoast, actor: "carol", target: "alice", delta: -1,
		quote: `<b>@dave</b> & co`,
	}})

	if strings.Contains(text, "<b>") {
		t.Fatalf("markup from the quoted message must be escaped:\n%s", text)
	}
	if !strings.Contains(text, "&lt;b&gt;") || !strings.Contains(text, "&amp; co") {
		t.Fatalf("quote must be HTML-escaped:\n%s", text)
	}
	// U+2060 breaks Telegram's bare-@mention parse: quoting someone else's
	// text must never ping the people it names.
	if !strings.Contains(text, "@\u2060dave") {
		t.Fatalf("mention in the quote must be defused:\n%s", text)
	}
}

func TestComposeRepEntryFallsBackToNameLink(t *testing.T) {
	// No quote (a pre-restart message, or a bot repost with no text): the
	// target's name carries the permalink instead.
	text := composeRepMessage([]repEvent{{
		kind: reputation.KindRoast, actor: "carol", target: "bob", delta: -1,
		link: "https://t.me/c/1234567890/7",
	}})
	if !strings.Contains(text, `<a href="https://t.me/c/1234567890/7">bob</a>`) {
		t.Fatalf("target name must carry the link when there is no quote:\n%s", text)
	}
	if strings.Contains(text, "«") {
		t.Fatalf("no quote line expected:\n%s", text)
	}

	// Nothing known at all: plain inert text, as before.
	plain := composeRepMessage([]repEvent{{
		kind: reputation.KindPraise, actor: "carol", target: "bob", delta: 3,
	}})
	if strings.Contains(plain, "<a href") {
		t.Fatalf("no link expected without one:\n%s", plain)
	}
}

func TestComposeRepMessagesSplitsOnBudget(t *testing.T) {
	events := make([]repEvent, 0, 40)
	for i := 0; i < 40; i++ {
		events = append(events, repEvent{
			kind: reputation.KindPraise, actor: "carol", target: "alice",
			delta: 3, actorBalance: 1, targetBalance: 2,
			quote: strings.Repeat("я", repQuoteMaxRunes),
			link:  "https://t.me/c/1234567890/42",
			// Production events carry the phrase drawn in Handle; the
			// fixture must too, or the split would measure a different
			// render than it emits and the budget assertion would be
			// soft again.
			tmpl: praiseTemplates[0],
		})
	}

	// The chunk the batcher measures must be the chunk it sends: with the
	// phrase fixed per event, composing twice has to yield the same text.
	if a, b := composeRepMessage(events), composeRepMessage(events); a != b {
		t.Fatal("composeRepMessage must be deterministic for events that carry their phrase")
	}

	msgs := composeRepMessages(events)
	if len(msgs) < 2 {
		t.Fatalf("a 40-event batch must split, got %d message(s)", len(msgs))
	}
	total := 0
	for _, m := range msgs {
		// The budget is measured in bytes (len of a Go string), while
		// Telegram counts UTF-16 units: assert both, so a regression to
		// rune counting cannot slip through on Cyrillic text.
		if len(m) > repMessageMaxChars {
			t.Fatalf("chunk of %d bytes equals or exceeds the %d-byte budget", len(m), repMessageMaxChars)
		}
		if u := utf16Units(m); u > 4096 {
			t.Fatalf("chunk of %d UTF-16 units exceeds Telegram's 4096 limit", u)
		}
		total += strings.Count(m, "Баланс:")
	}
	if total != len(events) {
		t.Fatalf("splitting dropped entries: %d of %d survived", total, len(events))
	}

	if got := composeRepMessages(events[:1]); len(got) != 1 {
		t.Fatalf("a single event must stay one message, got %d", len(got))
	}
	if got := composeRepMessages(nil); got != nil {
		t.Fatalf("no events must compose nothing, got %v", got)
	}
}

// utf16Units counts the UTF-16 code units of s, which is what Telegram
// measures against its 4096 limit (an emoji outside the BMP costs two).
func utf16Units(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
			continue
		}
		n++
	}
	return n
}

func TestSentMessagesOf(t *testing.T) {
	// The album return path: Telegram answers one Message per album item,
	// and each carries the topic it landed in.
	if got := sentMessageOf(nil); got != (sentMessage{}) {
		t.Fatalf("sentMessageOf(nil) = %+v, want the zero value", got)
	}
	ms := []telego.Message{
		{MessageID: 7},
		{MessageID: 8, MessageThreadID: 17},
	}
	got := sentMessagesOf(ms)
	want := []sentMessage{{ID: 7}, {ID: 8, ThreadID: 17}}
	if len(got) != len(want) {
		t.Fatalf("sentMessagesOf = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sentMessagesOf[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	if got := sentMessagesOf(nil); len(got) != 0 {
		t.Fatalf("no messages must map to no records, got %+v", got)
	}
}

func TestRepBatcherDisablesLinkPreview(t *testing.T) {
	sender := &stubRepSender{}
	b := newRepBatcher(sender, testLogger())
	b.window = 20 * time.Millisecond

	b.Add(-100, repEvent{
		kind: reputation.KindPraise, actor: "carol", target: "alice", delta: 3,
		quote: "починил деплой", link: "https://t.me/c/1234567890/42",
	})
	waitForSends(t, sender, 1)

	sender.mu.Lock()
	defer sender.mu.Unlock()
	p := sender.Sent[0]
	if p.LinkPreviewOptions == nil || !p.LinkPreviewOptions.IsDisabled {
		t.Fatalf("the permalink must not expand into a web preview, got %+v", p.LinkPreviewOptions)
	}
	if p.ParseMode != telego.ModeHTML {
		t.Fatalf("rep report must stay HTML, got %q", p.ParseMode)
	}
}

func TestRepReactorReportsQuoteAndPermalink(t *testing.T) {
	r, sender, _, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r.batch.window = 30 * time.Millisecond

	r.RecordMessage(&telego.Message{
		MessageID: 42,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      aliceUser,
		Text:      "починил деплой на проде",
	})
	_ = r.Handle(nil, reactionFor(bobUser, 42, emojiLike))

	texts := waitForSends(t, sender, 1)
	if !strings.Contains(texts[0], "https://t.me/c/1234567890/42") {
		t.Fatalf("entry must link the reacted message:\n%s", texts[0])
	}
	if !strings.Contains(texts[0], "починил деплой на проде") {
		t.Fatalf("entry must quote the reacted message:\n%s", texts[0])
	}
}

func TestRepReactorTopicPermalinkCarriesThread(t *testing.T) {
	r, sender, _, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r.batch.window = 30 * time.Millisecond

	r.RecordMessage(&telego.Message{
		MessageID:       42,
		MessageThreadID: 17,
		Chat:            telego.Chat{ID: -1001234567890},
		From:            aliceUser,
		Text:            "в топике",
	})
	_ = r.Handle(nil, reactionFor(bobUser, 42, emojiLike))

	texts := waitForSends(t, sender, 1)
	if !strings.Contains(texts[0], "https://t.me/c/1234567890/17/42") {
		t.Fatalf("forum topic link must carry the topic id:\n%s", texts[0])
	}
}

func TestRepReactorOwnerRepostCarriesQuote(t *testing.T) {
	// A liked TikTok/X repost credits the human who posted the link and
	// quotes what the bot posted for them.
	r, sender, _, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r.batch.window = 30 * time.Millisecond

	r.RecordOwner(ownerRecord{
		ChatID: -1001234567890, MsgID: 21, Owner: aliceUser,
		Text: "👤 Иван писал(а): ловите видос",
	})
	_ = r.Handle(nil, reactionFor(bobUser, 21, emojiLike))

	texts := waitForSends(t, sender, 1)
	if !strings.Contains(texts[0], "ловите видос") {
		t.Fatalf("repost quote lost:\n%s", texts[0])
	}
	if !strings.Contains(texts[0], "https://t.me/c/1234567890/21") {
		t.Fatalf("repost permalink lost:\n%s", texts[0])
	}
}

// silence the unused-import guard for sync in case stubs change.
var _ = sync.Mutex{}

func TestRepReactorIgnoresPreExistingReactionOnSecondEmoji(t *testing.T) {
	r, _, store, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r.RecordMessage(&telego.Message{
		MessageID: 33,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      aliceUser,
	})
	// Premium user already had 👍 in OldReaction and adds 🔥 in NewReaction.
	upd := telego.MessageReactionUpdated{
		Chat:      telego.Chat{ID: -1001234567890},
		MessageID: 33,
		User:      bobUser,
		OldReaction: []telego.ReactionType{
			&telego.ReactionTypeEmoji{Emoji: emojiLike},
		},
		NewReaction: []telego.ReactionType{
			&telego.ReactionTypeEmoji{Emoji: emojiLike},
			&telego.ReactionTypeEmoji{Emoji: "🔥"},
		},
	}
	if err := r.Handle(nil, upd); err != nil {
		t.Fatal(err)
	}
	bal, err := store.Balance(context.Background(), 1001234567890, aliceUser.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if bal != 10 {
		t.Fatalf("existing 👍 in OldReaction must NOT award rep again; alice balance=%d want 10", bal)
	}
}

func TestRepDisplayNoDoubleEscape(t *testing.T) {
	got := repDisplay("", "Tom & Jerry", 42)
	if strings.Contains(got, "&amp;amp;") {
		t.Fatalf("repDisplay double-escaped HTML: %q", got)
	}
	if got != "Tom &amp; Jerry" {
		t.Fatalf("repDisplay = %q, want %q", got, "Tom &amp; Jerry")
	}
}

func TestRepReactorFlushAllDrainsImmediately(t *testing.T) {
	r, sender, _, cleanup := newRepReactorForTest(t)
	defer cleanup()
	r.batch.window = time.Hour

	r.RecordMessage(&telego.Message{
		MessageID: 55,
		Chat:      telego.Chat{ID: -1001234567890},
		From:      aliceUser,
		Text:      "pending flush",
	})
	if err := r.Handle(nil, reactionFor(bobUser, 55, emojiLike)); err != nil {
		t.Fatal(err)
	}
	r.FlushAll()

	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.Sent) != 1 {
		t.Fatalf("FlushAll must send pending batch immediately, got %d sends", len(sender.Sent))
	}
	if !strings.Contains(sender.Sent[0].Text, "pending flush") {
		t.Fatalf("unexpected flushed text: %q", sender.Sent[0].Text)
	}
}
