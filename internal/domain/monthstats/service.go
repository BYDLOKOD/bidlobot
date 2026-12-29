package monthstats

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/veschin/bidlobot/internal/shared"
)

// Service renders the legacy chat-export.org monthly nominations and owns
// the seal/memoization lifecycle: a past (immutable) month is rendered
// once and cached; the in-progress month is rendered fresh from the
// DB+buffer merge every call. A cached summary is auto-invalidated when
// a later write advances MonthState.UpdatedAt, so no explicit cache-bust
// is needed.
type Service struct {
	store   Store
	buffer  *Buffer
	display shared.DisplayResolver
	log     *slog.Logger
	now     func() time.Time // injectable clock for deterministic seal tests
}

func NewService(store Store, buffer *Buffer, display shared.DisplayResolver, log *slog.Logger) *Service {
	return &Service{
		store:   store,
		buffer:  buffer,
		display: display,
		log:     log,
		now:     func() time.Time { return time.Now().UTC() },
	}
}

func (s *Service) currentMonth() string { return s.now().UTC().Format("2006-01") }

func (s *Service) displayFor(ctx context.Context, abs, uid int64) string {
	if s.display == nil {
		return fmt.Sprintf("User %d", uid)
	}
	if d := s.display.UserDisplay(ctx, abs, uid); d != "" {
		return d
	}
	return fmt.Sprintf("User %d", uid)
}

// Months lists every month the chat has data for, newest first.
func (s *Service) Months(ctx context.Context, absChatID int64) (string, error) {
	months, err := s.buffer.ListMergedMonths(ctx, absChatID)
	if err != nil {
		return "", err
	}
	if len(months) == 0 {
		return "<b>Помесячная статистика</b>\nПока нет данных. История чата не загружена, а живой учёт ещё не накопил ни одного полного месяца.", nil
	}
	cur := s.currentMonth()
	var b strings.Builder
	b.WriteString("<b>Помесячная статистика</b>\nДоступные месяцы (свежие сверху):\n")
	for i := len(months) - 1; i >= 0; i-- {
		m := months[i]
		tag := ""
		if m >= cur {
			tag = " - идёт сейчас"
		}
		fmt.Fprintf(&b, "- <code>%s</code>%s\n", m, tag)
	}
	b.WriteString("\nОтчёт за месяц: <code>/stats month ГГГГ-ММ</code>")
	return b.String(), nil
}

// isValidMonth checks strict "YYYY-MM" format (7 ASCII chars, month 01..12).
func isValidMonth(m string) bool {
	if len(m) != 7 || m[4] != '-' {
		return false
	}
	t, err := time.Parse("2006-01", m)
	if err != nil {
		return false
	}
	return t.Format("2006-01") == m
}

// MonthReport returns the rendered nominations board for one month.
// month "" defaults to the last complete month (or the current one if no
// prior month exists).
func (s *Service) MonthReport(ctx context.Context, absChatID int64, month string) (string, error) {
	if month == "" {
		var err error
		month, err = s.defaultMonth(ctx, absChatID)
		if err != nil {
			return "", err
		}
	} else if !isValidMonth(month) {
		return "Неверный формат месяца. Используйте <code>ГГГГ-ММ</code>, например <code>/stats month 2026-04</code>.", nil
	}
	cur := s.currentMonth()

	// In-progress month: always fresh, never memoized.
	if month >= cur {
		meta, users, err := s.buffer.GetMergedMonth(ctx, absChatID, month)
		if err != nil {
			return "", err
		}
		return s.render(ctx, absChatID, month, meta, users, true), nil
	}

	// Immutable (past) month: serve the memoized summary unless a later
	// import invalidated it (BuiltAt before the chat's import UpdatedAt)
	// or the render schema changed.
	var stUpdated time.Time
	if st, err := s.store.GetState(ctx, absChatID); err == nil && st != nil {
		stUpdated = st.UpdatedAt
	}
	if sum, err := s.store.GetSummary(ctx, absChatID, month); err == nil && sum != nil &&
		sum.SchemaVer == SummarySchemaVer &&
		(stUpdated.IsZero() || !sum.BuiltAt.Before(stUpdated)) {
		return sum.HTML, nil
	}

	meta, users, err := s.buffer.GetMergedMonth(ctx, absChatID, month)
	if err != nil {
		return "", err
	}
	rendered := s.render(ctx, absChatID, month, meta, users, false)
	// Do not memoize empty months so probing arbitrary past YYYY-MM strings
	// cannot pollute stats_month_summary.
	if len(users) > 0 && meta != nil && meta.TotalMsgs > 0 {
		if perr := s.store.PutSummary(ctx, &MonthSummary{
			AbsChatID: absChatID, Month: month, HTML: rendered,
			BuiltAt: s.now().UTC(), SchemaVer: SummarySchemaVer,
		}); perr != nil {
			s.log.Warn("monthstats summary memoize failed", "error", perr, "chat", absChatID, "month", month)
		}
	}
	return rendered, nil
}

func (s *Service) defaultMonth(ctx context.Context, absChatID int64) (string, error) {
	months, err := s.buffer.ListMergedMonths(ctx, absChatID)
	if err != nil {
		return "", err
	}
	if len(months) == 0 {
		return s.currentMonth(), nil
	}
	cur := s.currentMonth()
	// Prefer the newest month strictly before the current one.
	for i := len(months) - 1; i >= 0; i-- {
		if months[i] < cur {
			return months[i], nil
		}
	}
	return months[len(months)-1], nil
}

// sortRanked sorts a copy of users by metric desc, tie-broken by earlier
// FirstSeen (mirrors stats.Service deterministic ordering), and returns
// the top n. zerosDrop removes entries whose metric is 0 (legacy
// `remove zero?`, applied only to entity/keyword nominations).
func sortRanked(users []MonthUserStat, metric func(MonthUserStat) int64, n int, zerosDrop bool) []MonthUserStat {
	cp := make([]MonthUserStat, 0, len(users))
	for _, u := range users {
		if zerosDrop && metric(u) == 0 {
			continue
		}
		cp = append(cp, u)
	}
	sort.SliceStable(cp, func(i, j int) bool {
		mi, mj := metric(cp[i]), metric(cp[j])
		if mi != mj {
			return mi > mj
		}
		return cp[i].FirstSeen.Before(cp[j].FirstSeen)
	})
	if len(cp) > n {
		cp = cp[:n]
	}
	return cp
}

func pct(part, total int64) int64 {
	if total <= 0 {
		return 0
	}
	return part * 100 / total // integer truncation, matches legacy (int (* 100 (/ ..)))
}

func (s *Service) section(ctx context.Context, b *strings.Builder, abs int64, title string, users []MonthUserStat, metric func(MonthUserStat) int64, total int64, withPct, zerosDrop bool) {
	top := sortRanked(users, metric, 10, zerosDrop)
	if len(top) == 0 {
		return
	}
	fmt.Fprintf(b, "\n<b>%s</b>\n", title)
	for i, u := range top {
		// displayFor output is already HTML-safe (resolver escapes the
		// name; @handle is safe chars) - do NOT re-escape (double-escape).
		name := s.displayFor(ctx, abs, u.UserID)
		if withPct {
			fmt.Fprintf(b, "%d. %s - %s (%d%%)\n", i+1, name,
				shared.FormatNumber(metric(u)), pct(metric(u), total))
		} else {
			fmt.Fprintf(b, "%d. %s - %s\n", i+1, name, shared.FormatNumber(metric(u)))
		}
	}
}

// maxReportUTF16 keeps rendered monthly HTML safely inside Telegram's
// 4096-character sendMessage limit with margin for a truncation footer.
const maxReportUTF16 = 4000

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func appendBounded(dst *strings.Builder, block string, truncated *bool) {
	if *truncated || block == "" {
		return
	}
	if utf16Len(dst.String())+utf16Len(block) <= maxReportUTF16 {
		dst.WriteString(block)
		return
	}
	*truncated = true
}

func (s *Service) render(ctx context.Context, abs int64, month string, meta *MonthMeta, users []MonthUserStat, inProgress bool) string {
	if meta == nil {
		meta = &MonthMeta{AbsChatID: abs, Month: month}
	}
	var b strings.Builder
	tag := ""
	if inProgress {
		tag = " (идёт сейчас)"
	}
	fmt.Fprintf(&b, "<b>📊 Итоги месяца %s%s</b>\n", html.EscapeString(month), tag)

	if len(users) == 0 || meta.TotalMsgs == 0 {
		b.WriteString("\nЗа этот месяц нет данных.")
		return b.String()
	}

	active := len(users)
	twentyPlus := 0
	for _, u := range users {
		if u.MsgCount > 20 { // legacy code is strictly >20 (header says "20+")
			twentyPlus++
		}
	}
	// Section titles are the user's own coined nominations from
	// chat-export.org, kept verbatim - the crude register is the
	// "БЫДЛОКОД" chat culture and is deliberate, not to be sanitized.
	fmt.Fprintf(&b, "\nВсего сообщений: <b>%s</b>\nУникальных за период: <b>%d</b> (из них 20+ сообщений: <b>%d</b>)\n",
		shared.FormatNumber(meta.TotalMsgs), active, twentyPlus)

	var truncated bool
	appendSection := func(title string, metric func(MonthUserStat) int64, total int64, withPct, zerosDrop bool) {
		if truncated {
			return
		}
		var sb strings.Builder
		s.section(ctx, &sb, abs, title, users, metric, total, withPct, zerosDrop)
		appendBounded(&b, sb.String(), &truncated)
	}

	appendSection("Самый срущий автор", func(u MonthUserStat) int64 { return u.MsgCount }, meta.TotalMsgs, true, false)
	appendSection("Самый срущий автор по длине сообщения", func(u MonthUserStat) int64 { return u.RuneCount }, meta.TotalRunes, true, false)

	if meta.LongestRunes > 0 && !truncated {
		name := s.displayFor(ctx, abs, meta.LongestUserID) // already HTML-safe
		ex := html.EscapeString(meta.LongestExcerpt)
		cut := ""
		if !meta.LongestFull {
			cut = " <i>(обрезано)</i>"
		}
		block := fmt.Sprintf("\n<b>Самое длинное сообщение</b>\n%s - %s символов%s\n<blockquote>%s</blockquote>\n",
			name, shared.FormatNumber(meta.LongestRunes), cut, ex)
		appendBounded(&b, block, &truncated)
	}

	appendSection("Самый кодирующий автор", func(u MonthUserStat) int64 { return u.Code }, 0, false, true)
	appendSection("Самый емоджинутый автор", func(u MonthUserStat) int64 { return u.CustomEmoji }, 0, false, true)
	appendSection("Самый тегающий автор", func(u MonthUserStat) int64 { return u.Mention }, 0, false, true)
	appendSection("Говорящие с ботами", func(u MonthUserStat) int64 { return u.BotCommand }, 0, false, true)
	appendSection("Самый курсористый тип", func(u MonthUserStat) int64 { return u.KeywordCount }, 0, false, true)

	if truncated {
		b.WriteString("\n<i>…отчёт сокращён из-за лимита Telegram</i>")
	}

	return b.String()
}
