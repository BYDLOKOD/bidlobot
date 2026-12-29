package storage

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSpotifyLibraryPersistsAndPrunesOnMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spotify.db")
	store, err := NewBoltStore(path)
	if err != nil {
		t.Fatal(err)
	}
	lib := NewSpotifyRepo(store.DB())
	for _, row := range []struct {
		chat int64
		msg  int
	}{{-123, 10}, {-123, 11}, {-456, 20}} {
		if err := lib.SaveTrack(row.chat, "track", row.msg); err != nil {
			t.Fatal(err)
		}
	}
	store.Close()
	store, err = NewBoltStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	lib = NewSpotifyRepo(store.DB())
	if err := lib.ForgetTrack(-123, "track", 10); err != nil {
		t.Fatal(err)
	}
	check := func(chat int64, want int) {
		t.Helper()
		if got, err := lib.FindTrack(chat, "track"); err != nil || got != want {
			t.Fatalf("chat %d: got %d, %v, want %d", chat, got, err, want)
		}
	}
	check(-123, 11)
	if _, err := MigrateChatID(context.Background(), store.DB(), 123, 456); err != nil {
		t.Fatal(err)
	}
	check(-123, 0)
	check(-456, 20)
}
