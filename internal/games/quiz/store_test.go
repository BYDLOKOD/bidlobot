package quiz

import (
	"sync"
	"testing"
	"time"
)

func TestActiveQuizzesRegisterAndGet(t *testing.T) {
	a := NewActiveQuizzes()
	q := &ActiveQuiz{MessageID: 100, AbsChatID: 1, SnippetIdx: 0, CorrectIdx: 1, Options: []Lang{LangPython, LangGo, LangJS, LangRust}}
	a.Register(q)
	got := a.Get(1, 100)
	if got == nil || got.MessageID != q.MessageID || got.AbsChatID != q.AbsChatID || got.CorrectIdx != q.CorrectIdx {
		t.Fatalf("Get must return a matching copy of the registered quiz, got %+v", got)
	}
	if a.Active() != 1 {
		t.Errorf("expected 1 active, got %d", a.Active())
	}
}

func TestActiveQuizzesRegisterIgnoresZeroOrNil(t *testing.T) {
	a := NewActiveQuizzes()
	a.Register(nil)
	a.Register(&ActiveQuiz{MessageID: 0})
	if a.Active() != 0 {
		t.Errorf("zero/nil quizzes must be ignored, got %d active", a.Active())
	}
}

func TestActiveQuizzesGetMissing(t *testing.T) {
	a := NewActiveQuizzes()
	if a.Get(1, 99) != nil {
		t.Error("expected nil for missing quiz")
	}
}

func TestActiveQuizzesMarkSolvedFirstWins(t *testing.T) {
	a := NewActiveQuizzes()
	a.Register(&ActiveQuiz{MessageID: 100, AbsChatID: 1, StartedAt: time.Now().UTC()})
	if !a.MarkSolved(1, 100, 200, "@alice") {
		t.Error("first solver should win")
	}
	if a.MarkSolved(1, 100, 300, "@bob") {
		t.Error("second solver should lose")
	}
	q := a.Get(1, 100)
	if q.WinnerID != 200 || q.WinnerName != "@alice" {
		t.Errorf("winner should be alice, got id=%d name=%q", q.WinnerID, q.WinnerName)
	}
}

func TestActiveQuizzesMarkSolvedMissing(t *testing.T) {
	a := NewActiveQuizzes()
	if a.MarkSolved(1, 99, 200, "x") {
		t.Error("MarkSolved on unknown msg must return false")
	}
}

func TestActiveQuizzesForget(t *testing.T) {
	a := NewActiveQuizzes()
	a.Register(&ActiveQuiz{MessageID: 100, AbsChatID: 1})
	a.Forget(1, 100)
	if a.Get(1, 100) != nil {
		t.Error("Forget should remove the quiz")
	}
	if a.Active() != 0 {
		t.Errorf("expected 0 active after Forget, got %d", a.Active())
	}
	// Forget on missing ID is a no-op
	a.Forget(1, 99)
}

func TestActiveQuizzesChatIsolationAndValueCopyNoRace(t *testing.T) {
	a := NewActiveQuizzes()
	a.Register(&ActiveQuiz{MessageID: 42, AbsChatID: 1, CorrectIdx: 1, StartedAt: time.Now().UTC()})
	a.Register(&ActiveQuiz{MessageID: 42, AbsChatID: 2, CorrectIdx: 2, StartedAt: time.Now().UTC()})

	// Chat 2 solving message 42 must NOT solve chat 1's message 42.
	if !a.MarkSolved(2, 42, 900, "@chat2") {
		t.Fatal("chat 2 solver should win chat 2 quiz")
	}
	q1 := a.Get(1, 42)
	if q1 == nil || q1.WinnerID != 0 {
		t.Fatalf("chat 1 quiz must remain unsolved, got %+v", q1)
	}

	// Concurrent Get + read of WinnerID/WinnerName + MarkSolved must be race-free.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if q := a.Get(1, 42); q != nil {
				_ = q.WinnerID
				_ = q.WinnerName
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			a.MarkSolved(1, 42, int64(i+1), "@racer")
		}
	}()
	wg.Wait()
}

func TestActiveQuizzesEvictsExpiredAndCapsSize(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	a := NewActiveQuizzes()
	a.now = func() time.Time { return now }
	a.cap = 3
	a.ttl = time.Hour

	a.Register(&ActiveQuiz{MessageID: 1, AbsChatID: 1, StartedAt: now})
	a.Register(&ActiveQuiz{MessageID: 2, AbsChatID: 1, StartedAt: now.Add(time.Minute)})
	a.Register(&ActiveQuiz{MessageID: 3, AbsChatID: 1, StartedAt: now.Add(2 * time.Minute)})
	// 4th insert must evict oldest (MessageID 1).
	a.Register(&ActiveQuiz{MessageID: 4, AbsChatID: 1, StartedAt: now.Add(3 * time.Minute)})
	if a.Active() != 3 {
		t.Fatalf("expected cap=3, got %d", a.Active())
	}
	if a.Get(1, 1) != nil {
		t.Fatal("oldest quiz should have been evicted")
	}

	// Advance past TTL: all entries expire.
	now = now.Add(3 * time.Hour)
	if a.Active() != 0 {
		t.Fatalf("expected all expired quizzes evicted, got %d", a.Active())
	}
}
