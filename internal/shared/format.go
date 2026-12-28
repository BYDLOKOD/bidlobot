package shared

import (
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"
)

// DefuseMentions inserts U+2060 WORD JOINER after every '@' so Telegram
// never parses user-supplied or third-party handles as notifying mentions.
func DefuseMentions(s string) string {
	if !strings.ContainsRune(s, '@') {
		return s
	}
	return strings.ReplaceAll(s, "@", "@\u2060")
}

func FormatNumber(n int64) string {
	neg := n < 0
	var u uint64
	if neg {
		// Two's complement conversion safely handles math.MinInt64 without overflow.
		u = ^uint64(n) + 1
	} else {
		u = uint64(n)
	}
	if u < 1000 {
		if neg {
			return "-" + strconv.FormatUint(u, 10)
		}
		return strconv.FormatUint(u, 10)
	}
	s := strconv.FormatUint(u, 10)
	var b strings.Builder
	extra := (len(s) - 1) / 3
	if neg {
		extra++
	}
	b.Grow(len(s) + extra)
	if neg {
		b.WriteByte('-')
	}
	off := len(s) % 3
	if off == 0 {
		off = 3
	}
	b.WriteString(s[:off])
	for i := off; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func FormatDate(t time.Time) string {
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if t.UTC().After(today) || t.UTC().Equal(today) {
		return "Today"
	}
	return t.UTC().Format("Jan 2, 2006")
}

// UserDisplay renders a member's identity as INERT text: handles are shown
// without a leading '@', and any '@' inside FirstName is defused with
// U+2060 so Telegram never turns a display name into a notifying mention.
// Output is HTML-safe; callers must NOT re-escape it.
func UserDisplay(username, firstName string) string {
	handle := DefuseMentions(html.EscapeString(strings.TrimPrefix(strings.TrimSpace(username), "@")))
	if handle != "" {
		return handle
	}
	return DefuseMentions(html.EscapeString(firstName))
}

// UserDisplayFull shows BOTH the human name and the handle when known:
// "Имя (handle)" without '@', with any '@' in FirstName defused. Output
// is HTML-safe; callers must NOT re-escape it.
func UserDisplayFull(username, firstName string) string {
	name := DefuseMentions(html.EscapeString(strings.TrimSpace(firstName)))
	handle := DefuseMentions(html.EscapeString(strings.TrimPrefix(strings.TrimSpace(username), "@")))
	switch {
	case name != "" && handle != "":
		return fmt.Sprintf("%s (%s)", name, handle)
	case handle != "":
		return handle
	default:
		return name
	}
}
