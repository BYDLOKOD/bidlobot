package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	bolt "go.etcd.io/bbolt"

	"github.com/veschin/bidlobot/internal/domain/captcha"
	"github.com/veschin/bidlobot/internal/domain/gracekick"
	"github.com/veschin/bidlobot/internal/domain/membership"
	"github.com/veschin/bidlobot/internal/domain/monthstats"
	"github.com/veschin/bidlobot/internal/domain/referral"
	"github.com/veschin/bidlobot/internal/domain/stats"
	"github.com/veschin/bidlobot/internal/games/dice"
	"github.com/veschin/bidlobot/internal/games/guess"
	"github.com/veschin/bidlobot/internal/games/hangman"
	"github.com/veschin/bidlobot/internal/games/quiz"
)

var (
	bktInactivitySettings = []byte("inactivity_settings")
	bktProfessions        = []byte("professions")
	bktProfessionStacks   = []byte("profession_stacks")
)

// MigrationReport summarizes a chat-id rekey for diagnostics.
type MigrationReport struct {
	OldAbsChatID      int64
	NewAbsChatID      int64
	StatsRekeyed      int
	StatsIndexes      int
	Members           int
	MemberIndex       int
	Chats             int
	MonthStatsRekeyed int
	MonthStateMoved   int
	MonthSummaryMoved int
	MonthImportedIDs  int
	DailyStatsRekeyed int
	ReferralServices  int
	Referrals         int
	BirthdayGreeted   int
	ReputationRekeyed int
	GamesRekeyed      int
	CaptchasRekeyed   int
	GraceKickRekeyed  int
	MenusRekeyed      int
	DeferredRekeyed   int
	TikTokPruned      int
}

type kvPair struct {
	key []byte
	val []byte
}

// snapshotPrefix copies all (key, val) pairs matching prefix into memory
// so callers can safely Put/Delete on the bucket without invalidating a
// live bbolt cursor or mutating zero-copy mmap slices.
func snapshotPrefix(bkt *bolt.Bucket, prefix []byte) []kvPair {
	var rows []kvPair
	c := bkt.Cursor()
	for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
		rows = append(rows, kvPair{
			key: append([]byte(nil), k...),
			val: append([]byte(nil), v...),
		})
	}
	return rows
}

// MigrateChatID rewrites every chat-scoped record keyed by oldAbs to
// newAbs inside a single bbolt write transaction. If records already
// exist at newAbs, counters and sets are merged additively so post-upgrade
// traffic is never clobbered. The archived profiles* buckets are skipped.
func MigrateChatID(_ context.Context, db *bolt.DB, oldAbs, newAbs int64) (*MigrationReport, error) {
	if oldAbs == 0 || newAbs == 0 {
		return nil, fmt.Errorf("migrate: invalid chat ids (old=%d new=%d)", oldAbs, newAbs)
	}
	if oldAbs == newAbs {
		return &MigrationReport{OldAbsChatID: oldAbs, NewAbsChatID: newAbs}, nil
	}

	report := &MigrationReport{OldAbsChatID: oldAbs, NewAbsChatID: newAbs}

	err := db.Update(func(tx *bolt.Tx) error {
		if err := migrateStats(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("stats: %w", err)
		}
		if err := migrateMembers(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("members: %w", err)
		}
		if err := migrateChats(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("chats: %w", err)
		}
		if err := migrateMonthStats(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("monthstats: %w", err)
		}
		if err := migrateMonthState(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("monthstate: %w", err)
		}
		if err := migrateMonthSummary(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("monthsummary: %w", err)
		}
		if err := migrateMonthImportedIDs(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("monthimportedids: %w", err)
		}
		if err := migrateDailyStats(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("dailystats: %w", err)
		}
		if err := migrateBirthdayGreeted(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("birthdaygreeted: %w", err)
		}
		if err := migrateReferrals(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("referrals: %w", err)
		}
		if err := migrateReputation(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("reputation: %w", err)
		}
		if err := migrateGames(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("games: %w", err)
		}
		if err := migrateCaptchas(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("captchas: %w", err)
		}
		if err := migrateGraceKick(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("gracekick: %w", err)
		}
		if err := migrateMemberMenus(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("membermenus: %w", err)
		}
		if err := migrateDeferredJobs(tx, oldAbs, newAbs, report); err != nil {
			return fmt.Errorf("deferredjobs: %w", err)
		}
		if err := pruneTikTokVideos(tx, oldAbs, report); err != nil {
			return fmt.Errorf("tiktokvideos: %w", err)
		}
		return nil
	})
	if err != nil {
		return report, err
	}
	return report, nil
}

func mergeStatsRecord(oldStat, dest stats.Stats) stats.Stats {
	merged := dest
	merged.MessageCount += oldStat.MessageCount
	if !oldStat.FirstSeen.IsZero() && (merged.FirstSeen.IsZero() || oldStat.FirstSeen.Before(merged.FirstSeen)) {
		merged.FirstSeen = oldStat.FirstSeen
	}
	if oldStat.LastSeen.After(merged.LastSeen) {
		merged.LastSeen = oldStat.LastSeen
	}
	return merged
}

// migrateStats rewrites `stats` and `stats_by_chat`, merging additively
// if the destination already accumulated messages.
func migrateStats(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	statsBkt := tx.Bucket(bktStats)
	idxBkt := tx.Bucket(bktStatsByChat)
	if statsBkt == nil || idxBkt == nil {
		return nil
	}

	prefix := StatsChatPrefix(oldAbs)
	var users []int64
	for _, row := range snapshotPrefix(idxBkt, prefix) {
		parts := bytes.SplitN(row.key, []byte(":"), 3)
		if len(parts) < 3 {
			continue
		}
		users = append(users, parseID(parts[2]))
	}

	for _, userID := range users {
		oldKey := StatsKey(userID, oldAbs)
		newKey := StatsKey(userID, newAbs)

		data := statsBkt.Get(oldKey)
		if data == nil {
			if err := idxBkt.Delete(StatsChatIndex(oldAbs, userID)); err != nil {
				return err
			}
			continue
		}
		var s stats.Stats
		if err := json.Unmarshal(data, &s); err != nil {
			return fmt.Errorf("decode stats user=%d: %w", userID, err)
		}
		s.ChatID = newAbs
		if existing := statsBkt.Get(newKey); existing != nil {
			var dest stats.Stats
			if err := json.Unmarshal(existing, &dest); err != nil {
				return fmt.Errorf("decode dest stats user=%d: %w", userID, err)
			}
			s = mergeStatsRecord(s, dest)
			s.ChatID = newAbs
		}
		updated, err := json.Marshal(&s)
		if err != nil {
			return fmt.Errorf("encode stats user=%d: %w", userID, err)
		}
		if err := statsBkt.Put(newKey, updated); err != nil {
			return err
		}
		if err := statsBkt.Delete(oldKey); err != nil {
			return err
		}
		if err := idxBkt.Put(StatsChatIndex(newAbs, userID), nil); err != nil {
			return err
		}
		if err := idxBkt.Delete(StatsChatIndex(oldAbs, userID)); err != nil {
			return err
		}
		report.StatsRekeyed++
		report.StatsIndexes++
	}
	return nil
}

func mergeMemberRecord(oldMem, dest membership.Member) membership.Member {
	// Destination is newer post-migration observation; keep fresher
	// profile/status from whichever record has the newer UpdatedAt, while
	// summing activity counts and preserving earliest join/first-seen.
	merged := dest
	if oldMem.UpdatedAt.After(dest.UpdatedAt) {
		merged.Username = oldMem.Username
		merged.FirstName = oldMem.FirstName
		merged.IsBot = oldMem.IsBot
		merged.IsPremium = oldMem.IsPremium
		merged.Status = oldMem.Status
		merged.UpdatedAt = oldMem.UpdatedAt
	} else {
		if merged.Username == "" {
			merged.Username = oldMem.Username
		}
		if merged.FirstName == "" {
			merged.FirstName = oldMem.FirstName
		}
		if merged.Status == membership.StatusUnknown {
			merged.Status = oldMem.Status
		}
	}
	if oldMem.KnownVia != "" && (merged.KnownVia == "" || merged.KnownVia == membership.SourceImport) {
		merged.KnownVia = oldMem.KnownVia
	}
	merged.MessageCount += oldMem.MessageCount
	merged.ReactionCount += oldMem.ReactionCount
	if !oldMem.JoinedAt.IsZero() && (merged.JoinedAt.IsZero() || oldMem.JoinedAt.Before(merged.JoinedAt)) {
		merged.JoinedAt = oldMem.JoinedAt
	}
	if !oldMem.FirstSeenAt.IsZero() && (merged.FirstSeenAt.IsZero() || oldMem.FirstSeenAt.Before(merged.FirstSeenAt)) {
		merged.FirstSeenAt = oldMem.FirstSeenAt
	}
	if oldMem.LastMessageAt.After(merged.LastMessageAt) {
		merged.LastMessageAt = oldMem.LastMessageAt
	}
	if oldMem.LastReactionAt.After(merged.LastReactionAt) {
		merged.LastReactionAt = oldMem.LastReactionAt
	}
	if oldMem.LastSeenAt.After(merged.LastSeenAt) {
		merged.LastSeenAt = oldMem.LastSeenAt
	}
	if oldMem.LeftAt.After(merged.LeftAt) {
		merged.LeftAt = oldMem.LeftAt
	}
	return merged
}

func migrateMembers(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	memBkt := tx.Bucket(bktMembers)
	idxBkt := tx.Bucket(bktMembersByChat)
	if memBkt == nil || idxBkt == nil {
		return nil
	}

	prefix := MemberChatPrefix(oldAbs)
	var users []int64
	for _, row := range snapshotPrefix(idxBkt, prefix) {
		users = append(users, parseID(row.key[len(prefix):]))
	}

	for _, userID := range users {
		oldKey := MemberKey(userID, oldAbs)
		newKey := MemberKey(userID, newAbs)

		data := memBkt.Get(oldKey)
		if data == nil {
			if err := idxBkt.Delete(MemberChatIndex(oldAbs, userID)); err != nil {
				return err
			}
			continue
		}
		var m membership.Member
		if err := json.Unmarshal(data, &m); err != nil {
			return fmt.Errorf("decode member user=%d: %w", userID, err)
		}
		m.AbsChatID = newAbs
		if existing := memBkt.Get(newKey); existing != nil {
			var dest membership.Member
			if err := json.Unmarshal(existing, &dest); err != nil {
				return fmt.Errorf("decode dest member user=%d: %w", userID, err)
			}
			m = mergeMemberRecord(m, dest)
			m.AbsChatID = newAbs
		}
		updated, err := json.Marshal(&m)
		if err != nil {
			return fmt.Errorf("encode member user=%d: %w", userID, err)
		}
		if err := memBkt.Put(newKey, updated); err != nil {
			return err
		}
		if err := memBkt.Delete(oldKey); err != nil {
			return err
		}
		if err := idxBkt.Put(MemberChatIndex(newAbs, userID), nil); err != nil {
			return err
		}
		if err := idxBkt.Delete(MemberChatIndex(oldAbs, userID)); err != nil {
			return err
		}
		report.Members++
		report.MemberIndex++
	}
	return nil
}

func migrateChats(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	bkt := tx.Bucket(bktChats)
	if bkt == nil {
		return nil
	}
	oldKey := ChatKey(oldAbs)
	data := bkt.Get(oldKey)
	if data == nil {
		return nil
	}
	var c membership.Chat
	if err := json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("decode chat: %w", err)
	}
	c.AbsChatID = newAbs

	if existing := bkt.Get(ChatKey(newAbs)); existing != nil {
		var prev membership.Chat
		if err := json.Unmarshal(existing, &prev); err == nil {
			if !prev.InstalledAt.IsZero() && (c.InstalledAt.IsZero() || prev.InstalledAt.Before(c.InstalledAt)) {
				c.InstalledAt = prev.InstalledAt
			}
			if prev.LastUpdateAt.After(c.LastUpdateAt) {
				prev.InstalledAt = c.InstalledAt
				c = prev
				c.AbsChatID = newAbs
			}
		}
	}
	updated, err := json.Marshal(&c)
	if err != nil {
		return fmt.Errorf("encode chat: %w", err)
	}
	if err := bkt.Put(ChatKey(newAbs), updated); err != nil {
		return err
	}
	if err := bkt.Delete(oldKey); err != nil {
		return err
	}
	report.Chats++
	return nil
}

func migrateMonthStats(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	monthBkt := tx.Bucket(bktMonth)
	idxBkt := tx.Bucket(bktMonthIdx)
	if monthBkt == nil || idxBkt == nil {
		return nil
	}

	prefix := MonthStatsChatIndexPrefix(oldAbs)
	var months []string
	for _, row := range snapshotPrefix(idxBkt, prefix) {
		parts := bytes.SplitN(row.key, []byte(":"), 3)
		if len(parts) < 3 {
			continue
		}
		months = append(months, string(parts[2]))
	}

	for _, month := range months {
		monthPrefix := MonthStatsMonthPrefix(oldAbs, month)
		for _, row := range snapshotPrefix(monthBkt, monthPrefix) {
			parts := bytes.SplitN(row.key, []byte(":"), 4)
			if len(parts) < 4 {
				continue
			}
			newKey := []byte(fmt.Sprintf("ms:%020d:%s:%s", newAbs, parts[2], parts[3]))
			userID := parseID(parts[3])

			if userID == monthstats.MetaUserID {
				var meta monthstats.MonthMeta
				if err := json.Unmarshal(row.val, &meta); err != nil {
					return fmt.Errorf("decode monthmeta row %s: %w", row.key, err)
				}
				meta.AbsChatID = newAbs
				if existing := monthBkt.Get(newKey); existing != nil {
					var dest monthstats.MonthMeta
					if err := json.Unmarshal(existing, &dest); err != nil {
						return fmt.Errorf("decode dest monthmeta row %s: %w", newKey, err)
					}
					dest.TotalMsgs += meta.TotalMsgs
					dest.TotalRunes += meta.TotalRunes
					if meta.LongestRunes > dest.LongestRunes {
						dest.LongestRunes = meta.LongestRunes
						dest.LongestUserID = meta.LongestUserID
						dest.LongestExcerpt = meta.LongestExcerpt
						dest.LongestFull = meta.LongestFull
					}
					meta = dest
					meta.AbsChatID = newAbs
				}
				updated, err := json.Marshal(&meta)
				if err != nil {
					return fmt.Errorf("encode monthmeta row %s: %w", row.key, err)
				}
				if err := monthBkt.Put(newKey, updated); err != nil {
					return err
				}
			} else {
				var us monthstats.MonthUserStat
				if err := json.Unmarshal(row.val, &us); err != nil {
					return fmt.Errorf("decode monthuserstat row %s: %w", row.key, err)
				}
				us.AbsChatID = newAbs
				if existing := monthBkt.Get(newKey); existing != nil {
					var dest monthstats.MonthUserStat
					if err := json.Unmarshal(existing, &dest); err != nil {
						return fmt.Errorf("decode dest monthuserstat row %s: %w", newKey, err)
					}
					dest.MsgCount += us.MsgCount
					dest.RuneCount += us.RuneCount
					dest.CustomEmoji += us.CustomEmoji
					dest.Code += us.Code
					dest.Mention += us.Mention
					dest.BotCommand += us.BotCommand
					dest.KeywordCount += us.KeywordCount
					if !us.FirstSeen.IsZero() && (dest.FirstSeen.IsZero() || us.FirstSeen.Before(dest.FirstSeen)) {
						dest.FirstSeen = us.FirstSeen
					}
					us = dest
					us.AbsChatID = newAbs
				}
				updated, err := json.Marshal(&us)
				if err != nil {
					return fmt.Errorf("encode monthuserstat row %s: %w", row.key, err)
				}
				if err := monthBkt.Put(newKey, updated); err != nil {
					return err
				}
			}
			if err := monthBkt.Delete(row.key); err != nil {
				return err
			}
			report.MonthStatsRekeyed++
		}

		oldIdxKey := MonthStatsChatIndex(oldAbs, month)
		newIdxKey := MonthStatsChatIndex(newAbs, month)
		if idxBkt.Get(oldIdxKey) != nil {
			if err := idxBkt.Put(newIdxKey, nil); err != nil {
				return err
			}
			if err := idxBkt.Delete(oldIdxKey); err != nil {
				return err
			}
		}
	}
	return nil
}

func migrateMonthState(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	bkt := tx.Bucket(bktMonthState)
	if bkt == nil {
		return nil
	}

	oldKey := MonthStatsStateKey(oldAbs)
	data := bkt.Get(oldKey)
	if data == nil {
		return nil
	}

	var st monthstats.MonthState
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("decode monthstate: %w", err)
	}
	st.AbsChatID = newAbs
	if existing := bkt.Get(MonthStatsStateKey(newAbs)); existing != nil {
		var dest monthstats.MonthState
		if err := json.Unmarshal(existing, &dest); err == nil {
			if !dest.LiveTrackStart.IsZero() && (st.LiveTrackStart.IsZero() || dest.LiveTrackStart.Before(st.LiveTrackStart)) {
				st.LiveTrackStart = dest.LiveTrackStart
			}
			if dest.UpdatedAt.After(st.UpdatedAt) {
				st.UpdatedAt = dest.UpdatedAt
			}
		}
	}
	updated, err := json.Marshal(&st)
	if err != nil {
		return fmt.Errorf("encode monthstate: %w", err)
	}
	if err := bkt.Put(MonthStatsStateKey(newAbs), updated); err != nil {
		return err
	}
	if err := bkt.Delete(oldKey); err != nil {
		return err
	}
	report.MonthStateMoved++
	return nil
}

func migrateMonthSummary(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	bkt := tx.Bucket(bktMonthSummary)
	if bkt == nil {
		return nil
	}

	oldPrefix := []byte(fmt.Sprintf("msum:%020d:", oldAbs))
	for _, row := range snapshotPrefix(bkt, oldPrefix) {
		parts := bytes.SplitN(row.key, []byte(":"), 3)
		if len(parts) < 3 {
			continue
		}
		newKey := []byte(fmt.Sprintf("msum:%020d:%s", newAbs, parts[2]))

		var s monthstats.MonthSummary
		if err := json.Unmarshal(row.val, &s); err != nil {
			return fmt.Errorf("decode monthsummary %s: %w", row.key, err)
		}
		s.AbsChatID = newAbs
		updated, err := json.Marshal(&s)
		if err != nil {
			return fmt.Errorf("encode monthsummary %s: %w", row.key, err)
		}
		if err := bkt.Put(newKey, updated); err != nil {
			return err
		}
		if err := bkt.Delete(row.key); err != nil {
			return err
		}
		report.MonthSummaryMoved++
	}
	return nil
}

func migrateMonthImportedIDs(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	bkt := tx.Bucket(bktMonthImportedIDs)
	if bkt == nil {
		return nil
	}

	oldPrefix := MonthStatsImportedIDPrefix(oldAbs)
	for _, row := range snapshotPrefix(bkt, oldPrefix) {
		parts := bytes.SplitN(row.key, []byte(":"), 3)
		if len(parts) < 3 {
			continue
		}
		newKey := []byte(fmt.Sprintf("mii:%020d:%s", newAbs, parts[2]))
		if err := bkt.Put(newKey, nil); err != nil {
			return err
		}
		if err := bkt.Delete(row.key); err != nil {
			return err
		}
		report.MonthImportedIDs++
	}
	return nil
}

func migrateDailyStats(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	bkt := tx.Bucket(bktStatsDaily)
	if bkt == nil {
		return nil
	}

	oldPrefix := StatsDailyChatPrefix(oldAbs)
	for _, row := range snapshotPrefix(bkt, oldPrefix) {
		parts := bytes.SplitN(row.key, []byte(":"), 4)
		if len(parts) < 4 {
			continue
		}
		newKey := []byte(fmt.Sprintf("sd:%020d:%s:%s", newAbs, parts[2], parts[3]))

		var s stats.Stats
		if err := json.Unmarshal(row.val, &s); err != nil {
			return fmt.Errorf("decode dailystats row %s: %w", row.key, err)
		}
		s.ChatID = newAbs
		if existing := bkt.Get(newKey); existing != nil {
			var dest stats.Stats
			if err := json.Unmarshal(existing, &dest); err != nil {
				return fmt.Errorf("decode dest dailystats row %s: %w", newKey, err)
			}
			s = mergeStatsRecord(s, dest)
			s.ChatID = newAbs
		}
		updated, err := json.Marshal(&s)
		if err != nil {
			return fmt.Errorf("encode dailystats row %s: %w", row.key, err)
		}
		if err := bkt.Put(newKey, updated); err != nil {
			return err
		}
		if err := bkt.Delete(row.key); err != nil {
			return err
		}
		report.DailyStatsRekeyed++
	}
	return nil
}

func migrateBirthdayGreeted(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	b := tx.Bucket(bktBirthdayGreeted)
	if b == nil {
		return nil
	}
	prefix := BirthdayGreetedChatPrefix(oldAbs)
	for _, r := range snapshotPrefix(b, prefix) {
		suffix := bytes.TrimPrefix(r.key, prefix)
		newKey := append(append([]byte(nil), BirthdayGreetedChatPrefix(newAbs)...), suffix...)
		if err := b.Put(newKey, r.val); err != nil {
			return err
		}
		if err := b.Delete(r.key); err != nil {
			return err
		}
		report.BirthdayGreeted++
	}
	return nil
}

func migrateReferrals(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	svcBkt := tx.Bucket(bktReferralServices)
	nameBkt := tx.Bucket(bktReferralServicesName)
	refBkt := tx.Bucket(bktReferrals)
	if svcBkt == nil && refBkt == nil {
		return nil
	}

	destByKey := make(map[string]uint64)
	if svcBkt != nil {
		for _, row := range snapshotPrefix(svcBkt, ReferralServicePrefix(newAbs)) {
			var svc referral.Service
			if err := json.Unmarshal(row.val, &svc); err == nil {
				destByKey[svc.NameKey] = svc.ID
			}
		}
	}

	destURLs := make(map[string]struct{})
	if refBkt != nil {
		for _, row := range snapshotPrefix(refBkt, ReferralPrefix(newAbs)) {
			var ref referral.Referral
			if err := json.Unmarshal(row.val, &ref); err == nil {
				destURLs[ref.URL] = struct{}{}
			}
		}
	}

	serviceRemap := make(map[uint64]uint64)

	if svcBkt != nil {
		for _, row := range snapshotPrefix(svcBkt, ReferralServicePrefix(oldAbs)) {
			var svc referral.Service
			if err := json.Unmarshal(row.val, &svc); err != nil {
				continue
			}
			if destID, ok := destByKey[svc.NameKey]; ok {
				serviceRemap[svc.ID] = destID
				if err := svcBkt.Delete(row.key); err != nil {
					return err
				}
				if nameBkt != nil {
					if err := nameBkt.Delete(ReferralServiceNameKey(oldAbs, svc.NameKey)); err != nil {
						return err
					}
				}
				continue
			}
			svc.AbsChatID = newAbs
			buf, err := json.Marshal(&svc)
			if err != nil {
				return fmt.Errorf("encode referral service %d: %w", svc.ID, err)
			}
			if err := svcBkt.Put(ReferralServiceKey(newAbs, svc.ID), buf); err != nil {
				return err
			}
			if err := svcBkt.Delete(row.key); err != nil {
				return err
			}
			if nameBkt != nil {
				idBytes := []byte(fmt.Sprintf("%020d", svc.ID))
				if err := nameBkt.Put(ReferralServiceNameKey(newAbs, svc.NameKey), idBytes); err != nil {
					return err
				}
				if err := nameBkt.Delete(ReferralServiceNameKey(oldAbs, svc.NameKey)); err != nil {
					return err
				}
			}
			destByKey[svc.NameKey] = svc.ID
			report.ReferralServices++
		}
	}

	if refBkt != nil {
		for _, row := range snapshotPrefix(refBkt, ReferralPrefix(oldAbs)) {
			var ref referral.Referral
			if err := json.Unmarshal(row.val, &ref); err != nil {
				continue
			}
			if _, dup := destURLs[ref.URL]; dup {
				if err := refBkt.Delete(row.key); err != nil {
					return err
				}
				continue
			}
			if remap, ok := serviceRemap[ref.ServiceID]; ok {
				ref.ServiceID = remap
			}
			ref.AbsChatID = newAbs
			buf, err := json.Marshal(&ref)
			if err != nil {
				return fmt.Errorf("encode referral %d: %w", ref.ID, err)
			}
			if err := refBkt.Put(ReferralKey(newAbs, ref.ID), buf); err != nil {
				return err
			}
			if err := refBkt.Delete(row.key); err != nil {
				return err
			}
			destURLs[ref.URL] = struct{}{}
			report.Referrals++
		}
	}
	return nil
}

func migrateReputation(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	bkt := tx.Bucket(bktReputation)
	if bkt == nil {
		return nil
	}
	for _, row := range snapshotPrefix(bkt, repChatPrefix(oldAbs)) {
		userID := parseUserIDFromRepKey(row.key)
		newKey := repKey(newAbs, userID)
		if existing := bkt.Get(newKey); existing != nil {
			oldBal, err1 := decodeBalance(row.val)
			destBal, err2 := decodeBalance(existing)
			if err1 == nil && err2 == nil {
				if err := writeBalance(bkt, newAbs, userID, oldBal+destBal); err != nil {
					return err
				}
			}
		} else {
			if err := bkt.Put(newKey, row.val); err != nil {
				return err
			}
		}
		if err := bkt.Delete(row.key); err != nil {
			return err
		}
		report.ReputationRekeyed++
	}
	return nil
}

func migrateGames(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	// dice_leaderboard: dl:<abs20>:<emoji> -> dice.Record
	if bkt := tx.Bucket(bktDiceLeaderboard); bkt != nil {
		prefix := keyf("dl:%020d:", oldAbs)
		for _, row := range snapshotPrefix(bkt, prefix) {
			var rec dice.Record
			if err := json.Unmarshal(row.val, &rec); err != nil {
				return fmt.Errorf("decode dice %s: %w", row.key, err)
			}
			rec.AbsChatID = newAbs
			newKey := DiceKey(newAbs, rec.Emoji)
			if existing := bkt.Get(newKey); existing != nil {
				var dest dice.Record
				if err := json.Unmarshal(existing, &dest); err == nil && dest.Value >= rec.Value {
					rec = dest
					rec.AbsChatID = newAbs
				}
			}
			buf, err := json.Marshal(&rec)
			if err != nil {
				return err
			}
			if err := bkt.Put(newKey, buf); err != nil {
				return err
			}
			if err := bkt.Delete(row.key); err != nil {
				return err
			}
			report.GamesRekeyed++
		}
	}

	// quiz_leaderboard: ql:<abs20>:<user20> -> quiz.Entry
	if bkt := tx.Bucket(bktQuizLeaderboard); bkt != nil {
		for _, row := range snapshotPrefix(bkt, QuizChatPrefix(oldAbs)) {
			var e quiz.Entry
			if err := json.Unmarshal(row.val, &e); err != nil {
				return fmt.Errorf("decode quiz %s: %w", row.key, err)
			}
			e.AbsChatID = newAbs
			newKey := QuizKey(newAbs, e.UserID)
			if existing := bkt.Get(newKey); existing != nil {
				var dest quiz.Entry
				if err := json.Unmarshal(existing, &dest); err == nil {
					e.CorrectCount += dest.CorrectCount
					if dest.LastPlayedAt.After(e.LastPlayedAt) {
						e.LastPlayedAt = dest.LastPlayedAt
						if dest.Username != "" {
							e.Username = dest.Username
						}
						if dest.FirstName != "" {
							e.FirstName = dest.FirstName
						}
					}
				}
			}
			buf, err := json.Marshal(&e)
			if err != nil {
				return err
			}
			if err := bkt.Put(newKey, buf); err != nil {
				return err
			}
			if err := bkt.Delete(row.key); err != nil {
				return err
			}
			report.GamesRekeyed++
		}
	}

	// guess_round: gr:<abs20> -> guess.Round
	if bkt := tx.Bucket(bktGuessRound); bkt != nil {
		oldKey := guessRoundKey(oldAbs)
		if data := bkt.Get(oldKey); data != nil {
			newKey := guessRoundKey(newAbs)
			if bkt.Get(newKey) == nil {
				var r guess.Round
				if err := json.Unmarshal(data, &r); err != nil {
					return fmt.Errorf("decode guess round: %w", err)
				}
				r.AbsChatID = newAbs
				buf, err := json.Marshal(&r)
				if err != nil {
					return err
				}
				if err := bkt.Put(newKey, buf); err != nil {
					return err
				}
			}
			if err := bkt.Delete(oldKey); err != nil {
				return err
			}
			report.GamesRekeyed++
		}
	}

	// guess_wins: gw:<abs20>:<user20> -> guess.WinEntry
	if bkt := tx.Bucket(bktGuessWins); bkt != nil {
		for _, row := range snapshotPrefix(bkt, guessWinChatPrefix(oldAbs)) {
			var e guess.WinEntry
			if err := json.Unmarshal(row.val, &e); err != nil {
				return fmt.Errorf("decode guess wins %s: %w", row.key, err)
			}
			e.AbsChatID = newAbs
			newKey := guessWinKey(newAbs, e.UserID)
			if existing := bkt.Get(newKey); existing != nil {
				var dest guess.WinEntry
				if err := json.Unmarshal(existing, &dest); err == nil {
					e.Wins += dest.Wins
					if dest.LastWonAt.After(e.LastWonAt) {
						e.LastWonAt = dest.LastWonAt
						if dest.Username != "" {
							e.Username = dest.Username
						}
						if dest.FirstName != "" {
							e.FirstName = dest.FirstName
						}
					}
				}
			}
			buf, err := json.Marshal(&e)
			if err != nil {
				return err
			}
			if err := bkt.Put(newKey, buf); err != nil {
				return err
			}
			if err := bkt.Delete(row.key); err != nil {
				return err
			}
			report.GamesRekeyed++
		}
	}

	// hangman_round: hr:<abs20> -> hangman.Round
	if bkt := tx.Bucket(bktHangmanRound); bkt != nil {
		oldKey := hangmanRoundKey(oldAbs)
		if data := bkt.Get(oldKey); data != nil {
			newKey := hangmanRoundKey(newAbs)
			if bkt.Get(newKey) == nil {
				var r hangman.Round
				if err := json.Unmarshal(data, &r); err != nil {
					return fmt.Errorf("decode hangman round: %w", err)
				}
				r.AbsChatID = newAbs
				buf, err := json.Marshal(&r)
				if err != nil {
					return err
				}
				if err := bkt.Put(newKey, buf); err != nil {
					return err
				}
			}
			if err := bkt.Delete(oldKey); err != nil {
				return err
			}
			report.GamesRekeyed++
		}
	}
	return nil
}

func migrateCaptchas(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	capBkt := tx.Bucket(bktCaptcha)
	idxBkt := tx.Bucket(bktCaptchaUser)
	if capBkt == nil {
		return nil
	}
	var rows []kvPair
	c := capBkt.Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var ch captcha.Challenge
		if err := json.Unmarshal(v, &ch); err != nil {
			continue
		}
		if ch.AbsChatID == oldAbs {
			rows = append(rows, kvPair{key: append([]byte(nil), k...), val: append([]byte(nil), v...)})
		}
	}
	for _, row := range rows {
		var ch captcha.Challenge
		if err := json.Unmarshal(row.val, &ch); err != nil {
			continue
		}
		oldIdx := CaptchaUserIndex(oldAbs, ch.UserID)
		newIdx := CaptchaUserIndex(newAbs, ch.UserID)
		// If destination already has a newer active challenge for this user,
		// do not clobber its user index — drop the stale old challenge.
		if idxBkt != nil && idxBkt.Get(newIdx) != nil {
			if err := capBkt.Delete(row.key); err != nil {
				return err
			}
			if bytes.Equal(idxBkt.Get(oldIdx), []byte(ch.ID)) {
				if err := idxBkt.Delete(oldIdx); err != nil {
					return err
				}
			}
			continue
		}
		ch.AbsChatID = newAbs
		buf, err := json.Marshal(&ch)
		if err != nil {
			return err
		}
		if err := capBkt.Put(row.key, buf); err != nil {
			return err
		}
		if idxBkt != nil && bytes.Equal(idxBkt.Get(oldIdx), []byte(ch.ID)) {
			if err := idxBkt.Put(newIdx, []byte(ch.ID)); err != nil {
				return err
			}
			if err := idxBkt.Delete(oldIdx); err != nil {
				return err
			}
		}
		report.CaptchasRekeyed++
	}
	// Sweep any orphaned ccu:<oldAbs>:* index entries whose challenge row was already gone.
	if idxBkt != nil {
		oldPrefix := keyf("ccu:%020d:", oldAbs)
		for _, row := range snapshotPrefix(idxBkt, oldPrefix) {
			if err := idxBkt.Delete(row.key); err != nil {
				return err
			}
		}
	}
	return nil
}

func migrateGraceKick(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	bkt := tx.Bucket(bktGraceKick)
	if bkt == nil {
		return nil
	}
	for _, row := range snapshotPrefix(bkt, GraceKickChatPrefix(oldAbs)) {
		var rec gracekick.Record
		if err := json.Unmarshal(row.val, &rec); err != nil {
			return fmt.Errorf("decode gracekick %s: %w", row.key, err)
		}
		rec.AbsChatID = newAbs
		newKey := GraceKickKey(newAbs, rec.UserID)
		if bkt.Get(newKey) == nil {
			buf, err := json.Marshal(&rec)
			if err != nil {
				return err
			}
			if err := bkt.Put(newKey, buf); err != nil {
				return err
			}
		}
		if err := bkt.Delete(row.key); err != nil {
			return err
		}
		report.GraceKickRekeyed++
	}
	return nil
}

func migrateMemberMenus(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	// inactivity_settings: c:<abs20> -> ASCII integer hours
	if bkt := tx.Bucket(bktInactivitySettings); bkt != nil {
		oldKey, newKey := ChatKey(oldAbs), ChatKey(newAbs)
		if val := bkt.Get(oldKey); val != nil {
			if bkt.Get(newKey) == nil {
				if err := bkt.Put(newKey, append([]byte(nil), val...)); err != nil {
					return err
				}
			}
			if err := bkt.Delete(oldKey); err != nil {
				return err
			}
			report.MenusRekeyed++
		}
	}

	// professions: c:<abs20> -> JSON []{name, user_ids}
	if bkt := tx.Bucket(bktProfessions); bkt != nil {
		oldKey, newKey := ChatKey(oldAbs), ChatKey(newAbs)
		if val := bkt.Get(oldKey); val != nil {
			type profEntry struct {
				Name    string  `json:"name"`
				UserIDs []int64 `json:"user_ids,omitempty"`
			}
			if existing := bkt.Get(newKey); existing != nil {
				var oldEntries, destEntries []profEntry
				if json.Unmarshal(val, &oldEntries) == nil && json.Unmarshal(existing, &destEntries) == nil {
					byName := make(map[string]int, len(destEntries))
					for i, e := range destEntries {
						byName[e.Name] = i
					}
					for _, e := range oldEntries {
						if idx, ok := byName[e.Name]; ok {
							for _, uid := range e.UserIDs {
								if !slices.Contains(destEntries[idx].UserIDs, uid) {
									destEntries[idx].UserIDs = append(destEntries[idx].UserIDs, uid)
								}
							}
						} else {
							byName[e.Name] = len(destEntries)
							destEntries = append(destEntries, e)
						}
					}
					merged, err := json.Marshal(destEntries)
					if err != nil {
						return err
					}
					if err := bkt.Put(newKey, merged); err != nil {
						return err
					}
				}
			} else {
				if err := bkt.Put(newKey, append([]byte(nil), val...)); err != nil {
					return err
				}
			}
			if err := bkt.Delete(oldKey); err != nil {
				return err
			}
			report.MenusRekeyed++
		}
	}

	// profession_stacks: mc:<abs20>:<user20> -> JSON []string
	if bkt := tx.Bucket(bktProfessionStacks); bkt != nil {
		prefix := MemberChatPrefix(oldAbs)
		for _, row := range snapshotPrefix(bkt, prefix) {
			userID := parseID(row.key[len(prefix):])
			newKey := MemberChatIndex(newAbs, userID)
			if existing := bkt.Get(newKey); existing != nil {
				var oldStack, destStack []string
				if json.Unmarshal(row.val, &oldStack) == nil && json.Unmarshal(existing, &destStack) == nil {
					for _, item := range oldStack {
						if !slices.Contains(destStack, item) {
							destStack = append(destStack, item)
						}
					}
					merged, err := json.Marshal(destStack)
					if err != nil {
						return err
					}
					if err := bkt.Put(newKey, merged); err != nil {
						return err
					}
				}
			} else {
				if err := bkt.Put(newKey, row.val); err != nil {
					return err
				}
			}
			if err := bkt.Delete(row.key); err != nil {
				return err
			}
			report.MenusRekeyed++
		}
	}
	return nil
}

func migrateDeferredJobs(tx *bolt.Tx, oldAbs, newAbs int64, report *MigrationReport) error {
	bkt := tx.Bucket(bktDeferred)
	if bkt == nil {
		return nil
	}
	var rows []kvPair
	c := bkt.Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var job DeferredJob
		if err := json.Unmarshal(v, &job); err != nil {
			continue
		}
		if AbsChatID(job.ChatID) == oldAbs {
			rows = append(rows, kvPair{key: append([]byte(nil), k...), val: append([]byte(nil), v...)})
		}
	}
	for _, row := range rows {
		var job DeferredJob
		if err := json.Unmarshal(row.val, &job); err != nil {
			continue
		}
		if job.ChatID < 0 {
			job.ChatID = -newAbs
		} else {
			job.ChatID = newAbs
		}
		buf, err := json.Marshal(&job)
		if err != nil {
			return err
		}
		if err := bkt.Put(row.key, buf); err != nil {
			return err
		}
		report.DeferredRekeyed++
	}
	return nil
}

// pruneTikTokVideos deletes oldAbs entries from tiktok_videos because
// Telegram resets message IDs on group -> supergroup migration.
func pruneTikTokVideos(tx *bolt.Tx, oldAbs int64, report *MigrationReport) error {
	bkt := tx.Bucket(bktTikTokVideos)
	if bkt == nil {
		return nil
	}
	prefix := keyf("tv:%020d:", oldAbs)
	for _, row := range snapshotPrefix(bkt, prefix) {
		if err := bkt.Delete(row.key); err != nil {
			return err
		}
		report.TikTokPruned++
	}
	return nil
}
