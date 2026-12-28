package storage_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/veschin/bidlobot/internal/domain/captcha"
	"github.com/veschin/bidlobot/internal/domain/gracekick"
	"github.com/veschin/bidlobot/internal/domain/membership"
	"github.com/veschin/bidlobot/internal/domain/monthstats"
	"github.com/veschin/bidlobot/internal/domain/reputation"
	"github.com/veschin/bidlobot/internal/domain/stats"
	"github.com/veschin/bidlobot/internal/games/dice"
	"github.com/veschin/bidlobot/internal/games/guess"
	"github.com/veschin/bidlobot/internal/games/hangman"
	"github.com/veschin/bidlobot/internal/games/quiz"
	"github.com/veschin/bidlobot/internal/storage"
	bolt "go.etcd.io/bbolt"
)

func newMigrationStore(t *testing.T) *storage.BoltStore {
	t.Helper()
	path := filepath.Join(t.TempDir(), "migrate.db")
	s, err := storage.NewBoltStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMigrateChatID_RekeysAllBuckets(t *testing.T) {
	store := newMigrationStore(t)
	ctx := context.Background()
	const oldAbs int64 = 1234567890
	const newAbs int64 = 9876543210

	// Seed stats: two users.
	statsRepo := storage.NewStatsRepo(store.DB())
	now := time.Now().UTC()
	if err := statsRepo.FlushAtomic(ctx, map[stats.FlushKey]*stats.FlushDelta{
		{UserID: 100, AbsChatID: oldAbs}: {CountDelta: 5, FirstSeen: now, LastSeen: now},
		{UserID: 200, AbsChatID: oldAbs}: {CountDelta: 3, FirstSeen: now, LastSeen: now},
		// Unrelated chat to confirm we don't touch it.
		{UserID: 100, AbsChatID: 555}: {CountDelta: 1, FirstSeen: now, LastSeen: now},
	}, nil); err != nil {
		t.Fatalf("seed stats: %v", err)
	}

	// Seed members.
	memberRepo := storage.NewMembershipRepo(store.DB())
	username1 := "alice"
	if _, err := memberRepo.UpsertMember(ctx, membership.MemberPatch{
		UserID:    100,
		AbsChatID: oldAbs,
		Username:  &username1,
		Status:    membership.StatusMember,
		Now:       now,
	}); err != nil {
		t.Fatal(err)
	}
	username2 := "bob"
	if _, err := memberRepo.UpsertMember(ctx, membership.MemberPatch{
		UserID:    200,
		AbsChatID: oldAbs,
		Username:  &username2,
		Status:    membership.StatusMember,
		Now:       now,
	}); err != nil {
		t.Fatal(err)
	}
	// Seed unrelated chat membership.
	if _, err := memberRepo.UpsertMember(ctx, membership.MemberPatch{
		UserID:    100,
		AbsChatID: 555,
		Username:  &username1,
		Status:    membership.StatusMember,
		Now:       now,
	}); err != nil {
		t.Fatal(err)
	}

	// Seed chats.
	if err := memberRepo.UpsertChat(ctx, membership.Chat{
		AbsChatID:    oldAbs,
		Title:        "Old Group",
		Type:         "group",
		BotStatus:    membership.StatusAdministrator,
		LastUpdateAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Migrate.
	report, err := storage.MigrateChatID(ctx, store.DB(), oldAbs, newAbs)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if report.StatsRekeyed != 2 || report.StatsIndexes != 2 {
		t.Errorf("stats counters: %+v", report)
	}
	if report.Members != 2 || report.MemberIndex != 2 {
		t.Errorf("member counters: %+v", report)
	}
	if report.Chats != 1 {
		t.Errorf("chats counter: %+v", report)
	}

	// Verify stats moved.
	if _, err := statsRepo.Get(ctx, 100, oldAbs); err == nil {
		t.Errorf("stats user 100 still readable at oldAbs")
	}
	got, err := statsRepo.Get(ctx, 100, newAbs)
	if err != nil {
		t.Fatalf("stats user 100 missing at newAbs: %v", err)
	}
	if got.ChatID != newAbs {
		t.Errorf("stats.ChatID expected %d, got %d", newAbs, got.ChatID)
	}
	if got.MessageCount != 5 {
		t.Errorf("stats lost message count: %d", got.MessageCount)
	}

	listOld, _ := statsRepo.ListByChat(ctx, oldAbs)
	if len(listOld) != 0 {
		t.Errorf("oldAbs should have 0 stats, got %d", len(listOld))
	}
	listNew, _ := statsRepo.ListByChat(ctx, newAbs)
	if len(listNew) != 2 {
		t.Errorf("newAbs should have 2 stats, got %d", len(listNew))
	}

	// Unrelated chat should be untouched.
	listOther, _ := statsRepo.ListByChat(ctx, 555)
	if len(listOther) != 1 {
		t.Errorf("unrelated chat should have 1 stats, got %d", len(listOther))
	}

	// Verify members moved.
	if _, err := memberRepo.GetMember(ctx, 100, oldAbs); err == nil {
		t.Errorf("member 100 still at oldAbs")
	}
	mem, err := memberRepo.GetMember(ctx, 100, newAbs)
	if err != nil {
		t.Fatalf("member 100 missing at newAbs: %v", err)
	}
	if mem.AbsChatID != newAbs {
		t.Errorf("member.AbsChatID expected %d, got %d", newAbs, mem.AbsChatID)
	}
	if mem.Username != "alice" {
		t.Errorf("member alice lost: %v", mem)
	}

	memListOld, _ := memberRepo.ListByChat(ctx, oldAbs)
	if len(memListOld) != 0 {
		t.Errorf("oldAbs members should be 0, got %d", len(memListOld))
	}
	memListNew, _ := memberRepo.ListByChat(ctx, newAbs)
	if len(memListNew) != 2 {
		t.Errorf("newAbs members should be 2, got %d", len(memListNew))
	}
	memListOther, _ := memberRepo.ListByChat(ctx, 555)
	if len(memListOther) != 1 {
		t.Errorf("unrelated members should be 1, got %d", len(memListOther))
	}

	// Verify by-username lookup still works after migration.
	bob, err := memberRepo.GetMemberByUsername(ctx, newAbs, "bob")
	if err != nil {
		t.Fatalf("by-username lookup post-migration: %v", err)
	}
	if bob.UserID != 200 {
		t.Errorf("by-username got wrong user: %v", bob)
	}

	// Verify chats moved.
	if _, err := memberRepo.GetChat(ctx, oldAbs); err == nil {
		t.Errorf("chat record still at oldAbs")
	}
	ch, err := memberRepo.GetChat(ctx, newAbs)
	if err != nil {
		t.Fatalf("chat record missing at newAbs: %v", err)
	}
	if ch.AbsChatID != newAbs || ch.Title != "Old Group" {
		t.Errorf("chat record corrupted: %+v", ch)
	}
}

func TestMigrateChatID_NoOpSameID(t *testing.T) {
	store := newMigrationStore(t)
	ctx := context.Background()
	report, err := storage.MigrateChatID(ctx, store.DB(), 42, 42)
	if err != nil {
		t.Fatal(err)
	}
	if report.StatsRekeyed+report.Members+report.Chats != 0 {
		t.Errorf("expected zero work for same-id, got %+v", report)
	}
}

func TestMigrateChatID_RejectsZero(t *testing.T) {
	store := newMigrationStore(t)
	ctx := context.Background()
	if _, err := storage.MigrateChatID(ctx, store.DB(), 0, 7); err == nil {
		t.Error("expected error for zero old")
	}
	if _, err := storage.MigrateChatID(ctx, store.DB(), 7, 0); err == nil {
		t.Error("expected error for zero new")
	}
}

func TestMigrateChatID_EmptyDB(t *testing.T) {
	store := newMigrationStore(t)
	ctx := context.Background()
	report, err := storage.MigrateChatID(ctx, store.DB(), 100, 200)
	if err != nil {
		t.Fatalf("empty migrate failed: %v", err)
	}
	if report.StatsRekeyed+report.Members+report.Chats != 0 {
		t.Errorf("expected zero counters on empty db: %+v", report)
	}
}

func TestMigrateChatID_PreservesChatInstalledAt(t *testing.T) {
	store := newMigrationStore(t)
	ctx := context.Background()
	memberRepo := storage.NewMembershipRepo(store.DB())

	installedAt := time.Now().Add(-30 * 24 * time.Hour).UTC()
	if err := memberRepo.UpsertChat(ctx, membership.Chat{
		AbsChatID:    111,
		InstalledAt:  installedAt,
		LastUpdateAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := storage.MigrateChatID(ctx, store.DB(), 111, 222); err != nil {
		t.Fatal(err)
	}
	got, err := memberRepo.GetChat(ctx, 222)
	if err != nil {
		t.Fatalf("get migrated chat: %v", err)
	}
	if !got.InstalledAt.Equal(installedAt) {
		t.Errorf("InstalledAt not preserved: want %v, got %v", installedAt, got.InstalledAt)
	}
}

// TestMigrateChatID_PreservesMonthStats verifies that monthly statistics
// (MonthMeta + per-user MonthUserStat) survive a chat-ID migration with
// their counters and types intact.
func TestMigrateChatID_PreservesMonthStats(t *testing.T) {
	store := newMigrationStore(t)
	ctx := context.Background()
	const oldAbs int64 = 1234567890
	const newAbs int64 = 9876543210
	month := "2026-06"
	now := time.Now().UTC()

	mon := storage.NewMonthStatsRepo(store.DB())

	// Seed one month: a meta row (userID 0) and a per-user row.
	if err := mon.Flush(ctx, map[monthstats.FlushKey]*monthstats.FlushDelta{
		{AbsChatID: oldAbs, Month: month, UserID: monthstats.MetaUserID}: {
			MsgDelta: 5, RuneDelta: 200,
			LongestRunes: 60, LongestUserID: 100,
		},
		{AbsChatID: oldAbs, Month: month, UserID: 100}: {
			MsgDelta: 5, RuneDelta: 200, Code: 2, Mention: 1,
			FirstSeen: now,
		},
	}); err != nil {
		t.Fatalf("seed monthstats: %v", err)
	}

	// Migrate.
	if _, err := storage.MigrateChatID(ctx, store.DB(), oldAbs, newAbs); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Verify data survived at the new ID.
	meta, users, err := mon.GetMonth(ctx, newAbs, month)
	if err != nil {
		t.Fatalf("GetMonth at newAbs: %v", err)
	}
	if meta == nil {
		t.Fatal("MonthMeta is nil after migration")
	}
	if meta.TotalMsgs != 5 || meta.TotalRunes != 200 {
		t.Fatalf("MonthMeta counters: msgs=%d runes=%d, want 5/200",
			meta.TotalMsgs, meta.TotalRunes)
	}
	if meta.LongestRunes != 60 || meta.LongestUserID != 100 {
		t.Fatalf("MonthMeta longest: runes=%d user=%d, want 60/100",
			meta.LongestRunes, meta.LongestUserID)
	}
	if meta.AbsChatID != newAbs {
		t.Fatalf("MonthMeta.AbsChatID = %d, want %d", meta.AbsChatID, newAbs)
	}

	if len(users) != 1 {
		t.Fatalf("expected 1 user row, got %d", len(users))
	}
	u := users[0]
	if u.UserID != 100 || u.MsgCount != 5 || u.RuneCount != 200 {
		t.Fatalf("user stat: id=%d msgs=%d runes=%d, want 100/5/200",
			u.UserID, u.MsgCount, u.RuneCount)
	}
	if u.Code != 2 || u.Mention != 1 {
		t.Fatalf("user stat entities: code=%d mention=%d, want 2/1",
			u.Code, u.Mention)
	}
	if u.AbsChatID != newAbs {
		t.Fatalf("user stat AbsChatID = %d, want %d", u.AbsChatID, newAbs)
	}

	// Old ID must have no monthstats.
	if oldMeta, _, _ := mon.GetMonth(ctx, oldAbs, month); oldMeta != nil {
		t.Fatal("MonthMeta still present at oldAbs after migration")
	}
	if months, _ := mon.ListMonths(ctx, oldAbs); len(months) != 0 {
		t.Fatalf("oldAbs months = %v, want empty", months)
	}
}

func TestMigrateChatID_MultiMonthAndDailyNoCursorSkip(t *testing.T) {
	store := newMigrationStore(t)
	ctx := context.Background()
	const oldAbs int64 = 1001
	const newAbs int64 = 2002
	now := time.Now().UTC().Truncate(time.Second)

	mon := storage.NewMonthStatsRepo(store.DB())
	statsRepo := storage.NewStatsRepo(store.DB())

	months := []string{"2026-01", "2026-02", "2026-03"}
	batch := make(map[monthstats.FlushKey]*monthstats.FlushDelta)
	for _, m := range months {
		batch[monthstats.FlushKey{AbsChatID: oldAbs, Month: m, UserID: monthstats.MetaUserID}] = &monthstats.FlushDelta{
			MsgDelta: 60, RuneDelta: 600, LongestRunes: 50, LongestUserID: 1,
		}
		for u := int64(1); u <= 6; u++ {
			batch[monthstats.FlushKey{AbsChatID: oldAbs, Month: m, UserID: u}] = &monthstats.FlushDelta{
				MsgDelta: 10, RuneDelta: 100, FirstSeen: now,
			}
		}
	}
	if err := mon.Flush(ctx, batch); err != nil {
		t.Fatalf("seed monthstats: %v", err)
	}
	if err := mon.SetLiveTrackStart(ctx, oldAbs, now); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	for _, m := range months {
		if err := mon.PutSummary(ctx, &monthstats.MonthSummary{
			AbsChatID: oldAbs, Month: m, HTML: "<b>" + m + "</b>", BuiltAt: now, SchemaVer: 1,
		}); err != nil {
			t.Fatalf("seed summary %s: %v", m, err)
		}
	}

	daily := map[string]map[stats.FlushKey]*stats.FlushDelta{
		"2026-03-01": {},
		"2026-03-02": {},
	}
	for u := int64(1); u <= 4; u++ {
		daily["2026-03-01"][stats.FlushKey{UserID: u, AbsChatID: oldAbs}] = &stats.FlushDelta{CountDelta: u, FirstSeen: now, LastSeen: now}
		daily["2026-03-02"][stats.FlushKey{UserID: u, AbsChatID: oldAbs}] = &stats.FlushDelta{CountDelta: u * 2, FirstSeen: now, LastSeen: now}
	}
	if err := statsRepo.FlushAtomic(ctx, nil, daily); err != nil {
		t.Fatalf("seed daily: %v", err)
	}

	report, err := storage.MigrateChatID(ctx, store.DB(), oldAbs, newAbs)
	if err != nil {
		t.Fatalf("MigrateChatID: %v", err)
	}
	if report.MonthStatsRekeyed != 3*7 {
		t.Errorf("MonthStatsRekeyed = %d, want %d", report.MonthStatsRekeyed, 3*7)
	}
	if report.MonthStateMoved != 1 {
		t.Errorf("MonthStateMoved = %d, want 1", report.MonthStateMoved)
	}
	if report.MonthSummaryMoved != 3 {
		t.Errorf("MonthSummaryMoved = %d, want 3", report.MonthSummaryMoved)
	}
	if report.DailyStatsRekeyed != 8 {
		t.Errorf("DailyStatsRekeyed = %d, want 8", report.DailyStatsRekeyed)
	}

	for _, m := range months {
		meta, users, err := mon.GetMonth(ctx, newAbs, m)
		if err != nil {
			t.Fatalf("GetMonth(%s): %v", m, err)
		}
		if meta == nil || len(users) != 6 {
			t.Errorf("month %s at newAbs: meta=%v users=%d, want non-nil and 6", m, meta != nil, len(users))
		}
		oldMeta, oldUsers, _ := mon.GetMonth(ctx, oldAbs, m)
		if oldMeta != nil || len(oldUsers) != 0 {
			t.Errorf("month %s still has rows at oldAbs: meta=%v users=%d", m, oldMeta != nil, len(oldUsers))
		}
		if _, err := mon.GetSummary(ctx, newAbs, m); err != nil {
			t.Errorf("summary %s missing at newAbs: %v", m, err)
		}
		if _, err := mon.GetSummary(ctx, oldAbs, m); err == nil {
			t.Errorf("summary %s still at oldAbs", m)
		}
	}
	for _, day := range []string{"2026-03-01", "2026-03-02"} {
		gotNew, err := statsRepo.GetDaily(ctx, newAbs, day)
		if err != nil {
			t.Fatalf("GetDaily(%s): %v", day, err)
		}
		if len(gotNew) != 4 {
			t.Errorf("daily %s at newAbs: got %d users, want 4", day, len(gotNew))
		}
		gotOld, _ := statsRepo.GetDaily(ctx, oldAbs, day)
		if len(gotOld) != 0 {
			t.Errorf("daily %s still has %d users at oldAbs", day, len(gotOld))
		}
	}
}

func TestMigrateChatID_MergesExistingDestination(t *testing.T) {
	store := newMigrationStore(t)
	ctx := context.Background()
	const oldAbs int64 = 3001
	const newAbs int64 = 4002
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)

	statsRepo := storage.NewStatsRepo(store.DB())
	memberRepo := storage.NewMembershipRepo(store.DB())
	monRepo := storage.NewMonthStatsRepo(store.DB())

	if err := statsRepo.FlushAtomic(ctx, map[stats.FlushKey]*stats.FlushDelta{
		{UserID: 10, AbsChatID: oldAbs}: {CountDelta: 5, FirstSeen: t1, LastSeen: t1},
		{UserID: 10, AbsChatID: newAbs}: {CountDelta: 7, FirstSeen: t2, LastSeen: t2},
	}, map[string]map[stats.FlushKey]*stats.FlushDelta{
		"2026-02-01": {
			{UserID: 10, AbsChatID: oldAbs}: {CountDelta: 2, FirstSeen: t1, LastSeen: t1},
			{UserID: 10, AbsChatID: newAbs}: {CountDelta: 3, FirstSeen: t2, LastSeen: t2},
		},
	}); err != nil {
		t.Fatal(err)
	}
	uOld, uNew := "alice_old", "alice_new"
	if _, err := memberRepo.UpsertMember(ctx, membership.MemberPatch{
		UserID: 10, AbsChatID: oldAbs, Username: &uOld, Status: membership.StatusMember,
		IncMessageCount: 5, LastMessageAt: t1, Now: t1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := memberRepo.UpsertMember(ctx, membership.MemberPatch{
		UserID: 10, AbsChatID: newAbs, Username: &uNew, Status: membership.StatusAdministrator,
		IncMessageCount: 7, LastMessageAt: t2, Now: t2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := monRepo.Flush(ctx, map[monthstats.FlushKey]*monthstats.FlushDelta{
		{AbsChatID: oldAbs, Month: "2026-02", UserID: monthstats.MetaUserID}: {MsgDelta: 4, RuneDelta: 40, LongestRunes: 30, LongestUserID: 10},
		{AbsChatID: newAbs, Month: "2026-02", UserID: monthstats.MetaUserID}: {MsgDelta: 6, RuneDelta: 60, LongestRunes: 20, LongestUserID: 10},
		{AbsChatID: oldAbs, Month: "2026-02", UserID: 10}:                    {MsgDelta: 4, RuneDelta: 40, Code: 1, FirstSeen: t1},
		{AbsChatID: newAbs, Month: "2026-02", UserID: 10}:                    {MsgDelta: 6, RuneDelta: 60, Code: 2, FirstSeen: t2},
	}); err != nil {
		t.Fatal(err)
	}
	repRepo := storage.NewReputationRepo(store.DB())
	if _, err := repRepo.Apply(ctx, oldAbs, 10, 20, reputation.KindPraise, false, false); err != nil {
		t.Fatal(err) // oldAbs: u10=9, u20=13
	}
	if _, err := repRepo.Apply(ctx, newAbs, 10, 20, reputation.KindPraise, false, false); err != nil {
		t.Fatal(err) // newAbs: u10=9, u20=13
	}
	diceRepo := storage.NewDiceRepo(store.DB())
	if err := diceRepo.Put(ctx, dice.Record{AbsChatID: oldAbs, Emoji: "🎲", UserID: 10, Value: 6, SetAt: t1}); err != nil {
		t.Fatal(err)
	}
	if err := diceRepo.Put(ctx, dice.Record{AbsChatID: newAbs, Emoji: "🎲", UserID: 20, Value: 4, SetAt: t2}); err != nil {
		t.Fatal(err)
	}
	quizRepo := storage.NewQuizRepo(store.DB())
	if err := quizRepo.IncrementCorrect(ctx, quiz.Entry{AbsChatID: oldAbs, UserID: 10, LastPlayedAt: t1}); err != nil {
		t.Fatal(err)
	}
	if err := quizRepo.IncrementCorrect(ctx, quiz.Entry{AbsChatID: newAbs, UserID: 10, LastPlayedAt: t2}); err != nil {
		t.Fatal(err)
	}
	guessRepo := storage.NewGuessRepo(store.DB())
	if err := guessRepo.IncrementWin(ctx, guess.WinEntry{AbsChatID: oldAbs, UserID: 10, LastWonAt: t1}); err != nil {
		t.Fatal(err)
	}
	if err := guessRepo.IncrementWin(ctx, guess.WinEntry{AbsChatID: newAbs, UserID: 10, LastWonAt: t2}); err != nil {
		t.Fatal(err)
	}
	capRepo := storage.NewCaptchaRepo(store.DB())
	if err := capRepo.Create(ctx, captcha.Challenge{
		ID: "old-cap", AbsChatID: oldAbs, UserID: 10, CorrectAnswer: 2, CreatedAt: t1, ExpiresAt: t1.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := capRepo.Create(ctx, captcha.Challenge{
		ID: "new-cap", AbsChatID: newAbs, UserID: 10, CorrectAnswer: 4, CreatedAt: t2, ExpiresAt: t2.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket([]byte("professions")).Put(storage.ChatKey(oldAbs), []byte(`[{"name":"Backend","user_ids":[10]}]`)); err != nil {
			return err
		}
		if err := tx.Bucket([]byte("professions")).Put(storage.ChatKey(newAbs), []byte(`[{"name":"Backend","user_ids":[20]}]`)); err != nil {
			return err
		}
		if err := tx.Bucket([]byte("profession_stacks")).Put(storage.MemberChatIndex(oldAbs, 10), []byte(`["Go","SQL"]`)); err != nil {
			return err
		}
		return tx.Bucket([]byte("profession_stacks")).Put(storage.MemberChatIndex(newAbs, 10), []byte(`["Rust","Go"]`))
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := storage.MigrateChatID(ctx, store.DB(), oldAbs, newAbs); err != nil {
		t.Fatalf("MigrateChatID: %v", err)
	}

	if bal, err := repRepo.Balance(ctx, newAbs, 20, false); err != nil || bal != 26 {
		t.Errorf("merged reputation u20 = %d err=%v, want 26", bal, err)
	}
	if rec, err := diceRepo.Get(ctx, newAbs, "🎲"); err != nil || rec.Value != 6 {
		t.Errorf("merged dice = %+v err=%v, want value 6", rec, err)
	}
	if entry, err := quizRepo.GetEntry(ctx, newAbs, 10); err != nil || entry.CorrectCount != 2 {
		t.Errorf("merged quiz = %+v err=%v, want 2", entry, err)
	}
	if wins, err := guessRepo.TopWins(ctx, newAbs, 10); err != nil || len(wins) != 1 || wins[0].Wins != 2 {
		t.Errorf("merged guess wins = %+v err=%v, want 2", wins, err)
	}
	if ch, err := capRepo.GetByUser(ctx, newAbs, 10); err != nil || ch.ID != "new-cap" {
		t.Errorf("captcha destination clobbered: ch=%+v err=%v, want new-cap", ch, err)
	}
	if err := store.DB().View(func(tx *bolt.Tx) error {
		if v := string(tx.Bucket([]byte("professions")).Get(storage.ChatKey(newAbs))); v != `[{"name":"Backend","user_ids":[20,10]}]` {
			t.Errorf("merged professions = %s", v)
		}
		if v := string(tx.Bucket([]byte("profession_stacks")).Get(storage.MemberChatIndex(newAbs, 10))); v != `["Rust","Go","SQL"]` {
			t.Errorf("merged profession_stacks = %s", v)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	st, err := statsRepo.Get(ctx, 10, newAbs)
	if err != nil {
		t.Fatal(err)
	}
	if st.MessageCount != 12 || !st.FirstSeen.Equal(t1) || !st.LastSeen.Equal(t2) {
		t.Errorf("merged stats = %+v, want count=12 first=%v last=%v", st, t1, t2)
	}
	daily, err := statsRepo.GetDaily(ctx, newAbs, "2026-02-01")
	if err != nil || daily[10] == nil || daily[10].MessageCount != 5 {
		t.Errorf("merged daily = %+v, want count=5", daily[10])
	}
	mem, err := memberRepo.GetMember(ctx, 10, newAbs)
	if err != nil {
		t.Fatal(err)
	}
	if mem.MessageCount != 12 || mem.Username != "alice_new" || mem.Status != membership.StatusAdministrator {
		t.Errorf("merged member = %+v, want count=12 username=alice_new status=administrator", mem)
	}
	meta, users, err := monRepo.GetMonth(ctx, newAbs, "2026-02")
	if err != nil || meta == nil || len(users) != 1 {
		t.Fatalf("merged month: meta=%+v users=%+v err=%v", meta, users, err)
	}
	if meta.TotalMsgs != 10 || meta.TotalRunes != 100 || meta.LongestRunes != 30 {
		t.Errorf("merged meta = %+v, want msgs=10 runes=100 longest=30", meta)
	}
	if users[0].MsgCount != 10 || users[0].Code != 3 || !users[0].FirstSeen.Equal(t1) {
		t.Errorf("merged user = %+v, want msgs=10 code=3 first=%v", users[0], t1)
	}
}

func TestMigrateChatID_RekeysAllActiveChatBuckets(t *testing.T) {
	store := newMigrationStore(t)
	ctx := context.Background()
	const oldAbs int64 = 5001
	const newAbs int64 = 6002
	now := time.Now().UTC().Truncate(time.Second)

	repRepo := storage.NewReputationRepo(store.DB())
	if _, err := repRepo.Apply(ctx, oldAbs, 1, 2, reputation.KindPraise, false, false); err != nil {
		t.Fatal(err)
	}
	diceRepo := storage.NewDiceRepo(store.DB())
	if err := diceRepo.Put(ctx, dice.Record{AbsChatID: oldAbs, Emoji: "🎲", UserID: 1, Value: 6, SetAt: now}); err != nil {
		t.Fatal(err)
	}
	quizRepo := storage.NewQuizRepo(store.DB())
	if err := quizRepo.IncrementCorrect(ctx, quiz.Entry{AbsChatID: oldAbs, UserID: 1, LastPlayedAt: now}); err != nil {
		t.Fatal(err)
	}
	guessRepo := storage.NewGuessRepo(store.DB())
	if err := guessRepo.PutRound(ctx, guess.Round{AbsChatID: oldAbs, Secret: 42, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := guessRepo.IncrementWin(ctx, guess.WinEntry{AbsChatID: oldAbs, UserID: 1, LastWonAt: now}); err != nil {
		t.Fatal(err)
	}
	hangmanRepo := storage.NewHangmanRepo(store.DB())
	if err := hangmanRepo.PutRound(ctx, hangman.Round{AbsChatID: oldAbs, Word: "GOLANG", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	capRepo := storage.NewCaptchaRepo(store.DB())
	if err := capRepo.Create(ctx, captcha.Challenge{
		ID: "cap1", AbsChatID: oldAbs, UserID: 7, CorrectAnswer: 3, CreatedAt: now, ExpiresAt: now.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	gkRepo := storage.NewGraceKickRepo(store.DB())
	if err := gkRepo.Put(ctx, gracekick.Record{
		AbsChatID: oldAbs, UserID: 9, TaggedAt: now, GraceDeadline: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	// Seed inactivity_settings, professions, profession_stacks, stats_month_imported_ids.
	if err := store.DB().Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket([]byte("inactivity_settings")).Put(storage.ChatKey(oldAbs), []byte("72")); err != nil {
			return err
		}
		if err := tx.Bucket([]byte("professions")).Put(storage.ChatKey(oldAbs), []byte(`[{"name":"Backend","user_ids":[1]}]`)); err != nil {
			return err
		}
		if err := tx.Bucket([]byte("stats_month_imported_ids")).Put(append(storage.MonthStatsImportedIDPrefix(oldAbs), []byte("101")...), nil); err != nil {
			return err
		}
		return tx.Bucket([]byte("profession_stacks")).Put(storage.MemberChatIndex(oldAbs, 1), []byte(`["Go"]`))
	}); err != nil {
		t.Fatal(err)
	}
	defRepo := storage.NewDeferredRepo(store.DB())
	if err := defRepo.Enqueue(ctx, storage.DeferredJob{
		UserID: 1, Type: storage.DeferredTikTok, ChatID: -oldAbs, MessageID: 42, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	ttRepo := storage.NewTikTokVideoRepo(store.DB())
	if err := ttRepo.RecordVideo(ctx, -oldAbs, "vid1", 99); err != nil {
		t.Fatal(err)
	}

	report, err := storage.MigrateChatID(ctx, store.DB(), oldAbs, newAbs)
	if err != nil {
		t.Fatalf("MigrateChatID: %v", err)
	}
	if report.ReputationRekeyed != 2 || report.GamesRekeyed != 5 || report.CaptchasRekeyed != 1 ||
		report.GraceKickRekeyed != 1 || report.MenusRekeyed != 3 || report.DeferredRekeyed != 1 ||
		report.TikTokPruned != 1 || report.MonthImportedIDs != 1 {
		t.Errorf("unexpected MigrationReport counters: %+v", report)
	}
	if gks, err := gkRepo.ListByChat(ctx, newAbs); err != nil || len(gks) != 1 || gks[0].AbsChatID != newAbs {
		t.Errorf("gracekick at newAbs: %+v err=%v", gks, err)
	}

	lb, err := repRepo.Leaderboard(ctx, newAbs, 10)
	if err != nil || len(lb) != 2 {
		t.Errorf("reputation at newAbs: len=%d err=%v, want 2", len(lb), err)
	}
	oldLB, _ := repRepo.Leaderboard(ctx, oldAbs, 10)
	if len(oldLB) != 0 {
		t.Errorf("reputation still at oldAbs: %d", len(oldLB))
	}
	if rec, err := diceRepo.Get(ctx, newAbs, "🎲"); err != nil || rec.AbsChatID != newAbs || rec.Value != 6 {
		t.Errorf("dice at newAbs: rec=%+v err=%v", rec, err)
	}
	if entry, err := quizRepo.GetEntry(ctx, newAbs, 1); err != nil || entry.CorrectCount != 1 {
		t.Errorf("quiz at newAbs: entry=%+v err=%v", entry, err)
	}
	if r, err := guessRepo.GetRound(ctx, newAbs); err != nil || r.AbsChatID != newAbs || r.Secret != 42 {
		t.Errorf("guess round at newAbs: r=%+v err=%v", r, err)
	}
	if wins, err := guessRepo.TopWins(ctx, newAbs, 10); err != nil || len(wins) != 1 || wins[0].Wins != 1 {
		t.Errorf("guess wins at newAbs: %+v err=%v", wins, err)
	}
	if hr, err := hangmanRepo.GetRound(ctx, newAbs); err != nil || hr.AbsChatID != newAbs || hr.Word != "GOLANG" {
		t.Errorf("hangman round at newAbs: hr=%+v err=%v", hr, err)
	}
	if ch, err := capRepo.GetByUser(ctx, newAbs, 7); err != nil || ch.AbsChatID != newAbs {
		t.Errorf("captcha at newAbs: ch=%+v err=%v", ch, err)
	}
	if err := store.DB().View(func(tx *bolt.Tx) error {
		if v := tx.Bucket([]byte("inactivity_settings")).Get(storage.ChatKey(newAbs)); string(v) != "72" {
			t.Errorf("inactivity_settings at newAbs = %q, want 72", string(v))
		}
		if v := tx.Bucket([]byte("professions")).Get(storage.ChatKey(newAbs)); len(v) == 0 {
			t.Errorf("professions missing at newAbs")
		}
		if v := tx.Bucket([]byte("profession_stacks")).Get(storage.MemberChatIndex(newAbs, 1)); string(v) != `["Go"]` {
			t.Errorf("profession_stacks at newAbs = %q, want [\"Go\"]", string(v))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	jobs, err := defRepo.ListByUser(ctx, 1)
	if err != nil || len(jobs) != 1 || jobs[0].ChatID != -newAbs {
		t.Errorf("deferred job ChatID = %+v err=%v, want -%d", jobs, err, newAbs)
	}
	if _, found, _ := ttRepo.FindVideo(ctx, -oldAbs, "vid1"); found {
		t.Errorf("stale tiktok_videos entry still present at oldAbs")
	}
}
