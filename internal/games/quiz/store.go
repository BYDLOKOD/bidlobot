package quiz

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrNotFound is returned by Store.GetEntry when the requested
// (chat, user) pair has no recorded score yet.
var ErrNotFound = errors.New("quiz: leaderboard entry not found")

// Entry is one user's leaderboard standing in one chat.
type Entry struct {
	AbsChatID    int64     `json:"abs_chat_id"`
	UserID       int64     `json:"user_id"`
	Username     string    `json:"username,omitempty"`
	FirstName    string    `json:"first_name,omitempty"`
	CorrectCount int64     `json:"correct_count"`
	LastPlayedAt time.Time `json:"last_played_at"`
}

// Store is the persistence contract for the per-chat leaderboard.
// IncrementCorrect both creates and updates: callers do not need to
// pre-check existence.
type Store interface {
	IncrementCorrect(ctx context.Context, e Entry) error
	GetEntry(ctx context.Context, absChatID, userID int64) (*Entry, error)
	TopByChat(ctx context.Context, absChatID int64, limit int) ([]Entry, error)
}

const (
	defaultActiveQuizTTL = 2 * time.Hour
	maxActiveQuizzes     = 512
)

type quizKey struct {
	absChatID int64
	messageID int64
}

// ActiveQuizzes tracks in-flight quiz messages keyed by (absChatID,
// messageID). Solving a quiz is "first correct tap wins"; the rest of
// the buttons either show a "wrong guess" toast or, after the quiz is
// solved, an "already solved" toast.
//
// State lives only in memory with a TTL and hard cap so abandoned
// quizzes cannot leak memory. Get returns a value copy so callers never
// race with MarkSolved.
type ActiveQuizzes struct {
	mu    sync.Mutex
	byMsg map[quizKey]ActiveQuiz
	ttl   time.Duration
	cap   int
	now   func() time.Time
}

// ActiveQuiz captures everything the callback handler needs to validate
// a tap and award credit.
type ActiveQuiz struct {
	MessageID  int64
	AbsChatID  int64
	SnippetIdx int
	CorrectIdx int    // index into Options (0..3)
	Options    []Lang // the four guess buttons in displayed order
	StartedAt  time.Time
	WinnerID   int64  // 0 until first correct tap; nonzero after
	WinnerName string // display name of the winner
}

func cloneActiveQuiz(q ActiveQuiz) ActiveQuiz {
	if len(q.Options) > 0 {
		opts := make([]Lang, len(q.Options))
		copy(opts, q.Options)
		q.Options = opts
	}
	return q
}

func NewActiveQuizzes() *ActiveQuizzes {
	return &ActiveQuizzes{
		byMsg: make(map[quizKey]ActiveQuiz),
		ttl:   defaultActiveQuizTTL,
		cap:   maxActiveQuizzes,
		now:   func() time.Time { return time.Now().UTC() },
	}
}

// Register inserts a quiz keyed by (AbsChatID, MessageID). Expired
// quizzes are pruned and oldest entries are evicted if the cap is hit.
func (a *ActiveQuizzes) Register(q *ActiveQuiz) {
	if q == nil || q.MessageID == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	now := a.now()
	cp := cloneActiveQuiz(*q)
	if cp.StartedAt.IsZero() {
		cp.StartedAt = now
	}
	a.pruneLocked(now)

	k := quizKey{absChatID: cp.AbsChatID, messageID: cp.MessageID}
	if _, exists := a.byMsg[k]; !exists && a.cap > 0 && len(a.byMsg) >= a.cap {
		a.evictOldestLocked()
	}
	a.byMsg[k] = cp
}

// Get returns a copy of the active quiz for (absChatID, messageID), or
// nil if not tracked or expired.
func (a *ActiveQuizzes) Get(absChatID, messageID int64) *ActiveQuiz {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := quizKey{absChatID: absChatID, messageID: messageID}
	q, ok := a.byMsg[k]
	if !ok {
		return nil
	}
	if a.isExpiredLocked(q, a.now()) {
		delete(a.byMsg, k)
		return nil
	}
	cp := cloneActiveQuiz(q)
	return &cp
}

// MarkSolved atomically marks the quiz as solved by userID/name. Returns
// true if the caller is the first solver, false if someone else got
// there first or the quiz is absent/expired.
func (a *ActiveQuizzes) MarkSolved(absChatID, messageID, userID int64, displayName string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := quizKey{absChatID: absChatID, messageID: messageID}
	q, ok := a.byMsg[k]
	if !ok {
		return false
	}
	if a.isExpiredLocked(q, a.now()) {
		delete(a.byMsg, k)
		return false
	}
	if q.WinnerID != 0 {
		return false
	}
	q.WinnerID = userID
	q.WinnerName = displayName
	a.byMsg[k] = q
	return true
}

// Forget removes a tracked quiz. Called when the quiz is solved (or
// when explicit cleanup wants to reclaim the memory).
func (a *ActiveQuizzes) Forget(absChatID, messageID int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.byMsg, quizKey{absChatID: absChatID, messageID: messageID})
}

// Active returns the count of non-expired in-flight quizzes.
func (a *ActiveQuizzes) Active() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(a.now())
	return len(a.byMsg)
}

func (a *ActiveQuizzes) isExpiredLocked(q ActiveQuiz, now time.Time) bool {
	return a.ttl > 0 && !q.StartedAt.IsZero() && now.Sub(q.StartedAt) > a.ttl
}

func (a *ActiveQuizzes) pruneLocked(now time.Time) {
	if a.ttl <= 0 {
		return
	}
	for k, q := range a.byMsg {
		if a.isExpiredLocked(q, now) {
			delete(a.byMsg, k)
		}
	}
}

func (a *ActiveQuizzes) evictOldestLocked() {
	var oldestKey quizKey
	var oldestAt time.Time
	first := true
	for k, q := range a.byMsg {
		if first || q.StartedAt.Before(oldestAt) {
			oldestKey, oldestAt, first = k, q.StartedAt, false
		}
	}
	if !first {
		delete(a.byMsg, oldestKey)
	}
}
