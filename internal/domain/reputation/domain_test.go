package reputation

import (
	"errors"
	"fmt"
	"testing"
)

func TestKindConstantsDistinct(t *testing.T) {
	if KindPraise == KindRoast {
		t.Fatalf("KindPraise (%d) and KindRoast (%d) must be distinct", KindPraise, KindRoast)
	}
}

func TestSentinelErrorsMatchViaErrorsIs(t *testing.T) {
	sentinels := []struct {
		name string
		err  error
	}{
		{"ErrSelfTarget", ErrSelfTarget},
		{"ErrInsufficientBalance", ErrInsufficientBalance},
		{"ErrTargetInsufficientBalance", ErrTargetInsufficientBalance},
	}

	for i, s := range sentinels {
		if s.err == nil || s.err.Error() == "" {
			t.Fatalf("%s must be non-nil with non-empty message", s.name)
		}
		wrapped := fmt.Errorf("wrap: %w", s.err)
		if !errors.Is(wrapped, s.err) {
			t.Fatalf("errors.Is failed for wrapped %s", s.name)
		}
		for j, other := range sentinels {
			if i != j && errors.Is(wrapped, other.err) {
				t.Fatalf("wrapped %s falsely matched %s", s.name, other.name)
			}
		}
	}
}

func TestResultAndEntryValueSemantics(t *testing.T) {
	r := Result{ActorBalance: 9, TargetBalance: 11}
	if r.ActorBalance != 9 || r.TargetBalance != 11 {
		t.Fatalf("unexpected Result: %+v", r)
	}
	e := Entry{UserID: 42, Balance: 15}
	if e.UserID != 42 || e.Balance != 15 {
		t.Fatalf("unexpected Entry: %+v", e)
	}
}
