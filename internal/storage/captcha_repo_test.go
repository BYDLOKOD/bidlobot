package storage_test

import (
	"context"
	"testing"
	"time"

	"github.com/veschin/bidlobot/internal/domain/captcha"
	"github.com/veschin/bidlobot/internal/storage"
)

func TestCaptchaRepo_DeleteDoesNotClobberNewerChallengeIndex(t *testing.T) {
	store := newTestStore(t)
	repo := storage.NewCaptchaRepo(store.DB())
	ctx := context.Background()
	now := time.Now().UTC()

	c1 := captcha.Challenge{
		ID: "old-id-1", AbsChatID: 100, UserID: 42,
		CorrectAnswer: 5, CreatedAt: now, ExpiresAt: now.Add(time.Minute),
	}
	c2 := captcha.Challenge{
		ID: "new-id-2", AbsChatID: 100, UserID: 42,
		CorrectAnswer: 7, CreatedAt: now.Add(time.Second), ExpiresAt: now.Add(2 * time.Minute),
	}
	if err := repo.Create(ctx, c1); err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(ctx, c2); err != nil {
		t.Fatal(err)
	}

	// Deleting stale c1 must NOT delete the user index now pointing to c2.
	if err := repo.Delete(ctx, c1.ID); err != nil {
		t.Fatal(err)
	}
	got, err := repo.GetByUser(ctx, 100, 42)
	if err != nil {
		t.Fatalf("GetByUser lost active challenge c2 after deleting stale c1: %v", err)
	}
	if got.ID != c2.ID {
		t.Fatalf("GetByUser returned %q, want %q", got.ID, c2.ID)
	}
}
