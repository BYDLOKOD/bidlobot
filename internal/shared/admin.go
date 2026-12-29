package shared

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/mymmrac/telego"
)

const (
	groupAnonymousBotID int64 = 1087968824
	adminFetchTimeout         = 15 * time.Second
)

type adminEntry struct {
	admins    map[int64]struct{}
	fetchedAt time.Time
}

type adminFetchCall struct {
	done  chan struct{}
	entry *adminEntry
	err   error
}

type AdminCache struct {
	mu       sync.RWMutex
	entries  map[int64]*adminEntry
	inflight map[int64]*adminFetchCall
	ttl      time.Duration
	api      TelegramAPI
	botID    int64
	log      *slog.Logger
}

func NewAdminCache(api TelegramAPI, botID int64, log *slog.Logger) *AdminCache {
	return &AdminCache{
		entries:  make(map[int64]*adminEntry),
		inflight: make(map[int64]*adminFetchCall),
		ttl:      60 * time.Second,
		api:      api,
		botID:    botID,
		log:      log,
	}
}

func (c *AdminCache) IsAdmin(absChatID int64, userID int64) (bool, error) {
	entry, err := c.getOrFetch(absChatID)
	if err != nil {
		return false, err
	}
	_, ok := entry.admins[userID]
	return ok, nil
}

func (c *AdminCache) Invalidate(absChatID int64) {
	c.mu.Lock()
	delete(c.entries, absChatID)
	c.mu.Unlock()
}

func (c *AdminCache) getOrFetch(absChatID int64) (*adminEntry, error) {
	c.mu.RLock()
	e, ok := c.entries[absChatID]
	if ok && time.Since(e.fetchedAt) < c.ttl {
		c.mu.RUnlock()
		return e, nil
	}
	c.mu.RUnlock()

	// Deduplicate concurrent fetches per chat without holding c.mu
	// across network I/O so one slow chat never blocks unrelated chats.
	c.mu.Lock()
	if e, ok = c.entries[absChatID]; ok && time.Since(e.fetchedAt) < c.ttl {
		c.mu.Unlock()
		return e, nil
	}
	if call, waiting := c.inflight[absChatID]; waiting {
		c.mu.Unlock()
		<-call.done
		return call.entry, call.err
	}
	call := &adminFetchCall{done: make(chan struct{})}
	c.inflight[absChatID] = call
	c.mu.Unlock()

	var entry *adminEntry
	var err error
	defer func() {
		c.mu.Lock()
		delete(c.inflight, absChatID)
		if entry != nil {
			c.entries[absChatID] = entry
			c.evictStaleLocked(entry.fetchedAt)
		}
		call.entry = entry
		call.err = err
		close(call.done)
		c.mu.Unlock()
	}()

	chatID := -absChatID
	ctx, cancel := context.WithTimeout(context.Background(), adminFetchTimeout)
	members, fetchErr := c.api.GetChatAdministrators(ctx, &telego.GetChatAdministratorsParams{
		ChatID: telego.ChatID{ID: chatID},
	})
	cancel()
	err = fetchErr

	if err == nil {
		entry = &adminEntry{
			admins:    make(map[int64]struct{}, len(members)),
			fetchedAt: time.Now(),
		}
		for _, m := range members {
			user := m.MemberUser()
			if user.IsBot {
				continue
			}
			entry.admins[user.ID] = struct{}{}
		}
	}

	return entry, err
}

func (c *AdminCache) evictStaleLocked(now time.Time) {
	cutoff := c.ttl * 5
	for id, e := range c.entries {
		if now.Sub(e.fetchedAt) > cutoff {
			delete(c.entries, id)
		}
	}
}

func IsAnonymousAdmin(userID int64) bool {
	return userID == groupAnonymousBotID
}
