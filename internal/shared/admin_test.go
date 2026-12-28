package shared_test

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mymmrac/telego"

	"github.com/veschin/bidlobot/internal/shared"
	"github.com/veschin/bidlobot/internal/testutil"
)

type blockingAdminAPI struct {
	testutil.MockAPI
	blockChatID int64
	blockCh     chan struct{}
	calls       atomic.Int32
}

func (a *blockingAdminAPI) GetChatAdministrators(ctx context.Context, params *telego.GetChatAdministratorsParams) ([]telego.ChatMember, error) {
	a.calls.Add(1)
	if params.ChatID.ID == a.blockChatID {
		select {
		case <-a.blockCh:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []telego.ChatMember{
		&telego.ChatMemberAdministrator{
			Status: telego.MemberStatusAdministrator,
			User:   telego.User{ID: 42},
		},
	}, nil
}

func TestAdminCache_SlowChatDoesNotBlockOtherChat(t *testing.T) {
	blockCh := make(chan struct{})
	api := &blockingAdminAPI{blockChatID: -1001, blockCh: blockCh}
	cache := shared.NewAdminCache(api, 999, slog.New(slog.NewTextHandler(io.Discard, nil)))

	doneA := make(chan error, 1)
	go func() {
		_, err := cache.IsAdmin(1001, 42)
		doneA <- err
	}()

	// Wait briefly until Chat A is blocked inside GetChatAdministrators.
	deadline := time.Now().Add(time.Second)
	for api.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}

	doneB := make(chan bool, 1)
	go func() {
		ok, err := cache.IsAdmin(2002, 42)
		if err != nil {
			t.Errorf("chat B IsAdmin error: %v", err)
		}
		doneB <- ok
	}()

	select {
	case ok := <-doneB:
		if !ok {
			t.Fatal("chat B expected user 42 to be admin")
		}
	case <-time.After(200 * time.Millisecond):
		close(blockCh)
		t.Fatal("chat B blocked behind slow GetChatAdministrators for chat A")
	}

	close(blockCh)
	if err := <-doneA; err != nil {
		t.Fatalf("chat A error: %v", err)
	}
}

type dedupAdminAPI struct {
	testutil.MockAPI
	calls       atomic.Int32
	hasDeadline atomic.Bool
	release     chan struct{}
}

func (a *dedupAdminAPI) GetChatAdministrators(ctx context.Context, _ *telego.GetChatAdministratorsParams) ([]telego.ChatMember, error) {
	if _, ok := ctx.Deadline(); ok {
		a.hasDeadline.Store(true)
	}
	a.calls.Add(1)
	<-a.release
	return []telego.ChatMember{
		&telego.ChatMemberAdministrator{Status: telego.MemberStatusAdministrator, User: telego.User{ID: 7}},
	}, nil
}

func TestAdminCache_DeduplicatesConcurrentFetchesAndSetsDeadline(t *testing.T) {
	api := &dedupAdminAPI{release: make(chan struct{})}
	cache := shared.NewAdminCache(api, 999, slog.New(slog.NewTextHandler(io.Discard, nil)))

	errCh := make(chan error, 3)
	for i := 0; i < 3; i++ {
		go func() {
			ok, err := cache.IsAdmin(555, 7)
			if err == nil && !ok {
				t.Errorf("expected admin=true")
			}
			errCh <- err
		}()
	}
	time.Sleep(25 * time.Millisecond)
	close(api.release)
	for i := 0; i < 3; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("IsAdmin err: %v", err)
		}
	}
	if got := api.calls.Load(); got != 1 {
		t.Fatalf("expected 1 deduplicated API call, got %d", got)
	}
	if !api.hasDeadline.Load() {
		t.Fatal("expected GetChatAdministrators context to carry a deadline")
	}
}

func BenchmarkAdminCacheIsAdminHit(b *testing.B) {
	api := &dedupAdminAPI{release: make(chan struct{})}
	close(api.release)
	cache := shared.NewAdminCache(api, 999, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := cache.IsAdmin(555, 7); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ok, err := cache.IsAdmin(555, 7)
		if err != nil || !ok {
			b.Fatalf("IsAdmin = %v, %v", ok, err)
		}
	}
}
