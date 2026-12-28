package stats

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// moscowTZ is UTC+3 year-round (Russia abolished DST in 2014). Using a
// fixed zone avoids disk tzdata lookups on every message and eliminates
// nil-location panics in minimal container images.
var moscowTZ = time.FixedZone("MSK", 3*60*60)

type bufferEntry struct {
	countDelta int64
	firstSeen  time.Time
	lastSeen   time.Time
}

type dailyEntry struct {
	countDelta int64
	lastSeen   time.Time
}

// moscowDay returns the Europe/Moscow calendar day for ts, as "YYYY-MM-DD".
func moscowDay(ts time.Time) string {
	return ts.In(moscowTZ).Format("2006-01-02")
}

// Buffer accumulates lifetime and daily (Moscow-calendar) deltas, flushing
// both atomically to the Store. The daily layer makes GetTodayByChat
// durable across flushes and restarts.
//
// Lock ordering: flushMu -> mu (strictly acyclic). Increment acquires only
// mu so hot-path writes never block behind DB I/O. Readers acquire
// flushMu.RLock() so no delta can disappear mid-flush between DB and pending.
type Buffer struct {
	flushMu      sync.RWMutex
	mu           sync.Mutex
	pending      map[FlushKey]*bufferEntry
	dailyPending map[string]map[FlushKey]*dailyEntry
	store        Store
	log          *slog.Logger

	runMu    sync.Mutex
	started  bool
	doneCh   chan struct{}
	stopCh   chan struct{}
	stopOnce sync.Once
}

// NewBuffer создаёт новый буфер со слоём накопления дельт для последующей записи.
func NewBuffer(store Store, log *slog.Logger) *Buffer {
	return &Buffer{
		pending:      make(map[FlushKey]*bufferEntry),
		dailyPending: make(map[string]map[FlushKey]*dailyEntry),
		store:        store,
		log:          log,
		stopCh:       make(chan struct{}),
	}
}

// Increment добавляет единицу к счётчику сообщений для пары (userID, absChatID)
// как в lifetime, так и в Moscow-day статистику.
func (b *Buffer) Increment(userID, absChatID int64, ts time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()

	// Lifetime delta
	key := FlushKey{UserID: userID, AbsChatID: absChatID}
	entry, exists := b.pending[key]
	if !exists {
		entry = &bufferEntry{firstSeen: ts}
		b.pending[key] = entry
	}
	entry.countDelta++
	if ts.After(entry.lastSeen) {
		entry.lastSeen = ts
	}

	// Daily delta (Moscow calendar day)
	day := moscowDay(ts)
	dayMap, ok := b.dailyPending[day]
	if !ok {
		dayMap = make(map[FlushKey]*dailyEntry)
		b.dailyPending[day] = dayMap
	}
	de, deExists := dayMap[key]
	if !deExists {
		de = &dailyEntry{}
		dayMap[key] = de
	}
	de.countDelta++
	if de.lastSeen.IsZero() || ts.After(de.lastSeen) {
		de.lastSeen = ts
	}
}

// Run запускает горутину с периодическим сбросом буфера.
// Завершение вызывается по закрытии ctx или явному Stop.
func (b *Buffer) Run(ctx context.Context, interval time.Duration) {
	b.runMu.Lock()
	if b.started {
		b.runMu.Unlock()
		return
	}
	b.started = true
	doneCh := make(chan struct{})
	b.doneCh = doneCh
	b.runMu.Unlock()

	ticker := time.NewTicker(interval)
	go func() {
		defer close(doneCh)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				b.flush(ctx)
			case <-b.stopCh:
				finalCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				b.flush(finalCtx)
				cancel()
				return
			case <-ctx.Done():
				finalCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				b.flush(finalCtx)
				cancel()
				return
			}
		}
	}()
}

// flush performs an atomic swap: flushMu.Lock -> swap pending under mu ->
// store.FlushAtomic. On error, deltas are re-queued into the buffer additively.
func (b *Buffer) flush(ctx context.Context) {
	b.flushMu.Lock()
	defer b.flushMu.Unlock()

	b.mu.Lock()
	toFlush := b.pending
	b.pending = make(map[FlushKey]*bufferEntry)
	toFlushDaily := b.dailyPending
	b.dailyPending = make(map[string]map[FlushKey]*dailyEntry)
	b.mu.Unlock()
	if len(toFlush) == 0 && len(toFlushDaily) == 0 {
		return
	}

	batch := make(map[FlushKey]*FlushDelta, len(toFlush))
	for key, entry := range toFlush {
		batch[key] = &FlushDelta{
			CountDelta: entry.countDelta,
			FirstSeen:  entry.firstSeen,
			LastSeen:   entry.lastSeen,
		}
	}
	dailyBatch := make(map[string]map[FlushKey]*FlushDelta, len(toFlushDaily))
	for day, dayMap := range toFlushDaily {
		db := make(map[FlushKey]*FlushDelta, len(dayMap))
		for key, de := range dayMap {
			db[key] = &FlushDelta{
				CountDelta: de.countDelta,
				LastSeen:   de.lastSeen,
			}
		}
		dailyBatch[day] = db
	}
	if err := b.store.FlushAtomic(ctx, batch, dailyBatch); err != nil {
		// Restore deltas on failure - both lifetime and daily,
		// since nothing was committed atomically.
		b.mu.Lock()
		for key, entry := range toFlush {
			if existing, ok := b.pending[key]; ok {
				existing.countDelta += entry.countDelta
				if entry.firstSeen.Before(existing.firstSeen) {
					existing.firstSeen = entry.firstSeen
				}
				if entry.lastSeen.After(existing.lastSeen) {
					existing.lastSeen = entry.lastSeen
				}
			} else {
				b.pending[key] = entry
			}
		}
		for day, dayMap := range toFlushDaily {
			dailyMap, ok := b.dailyPending[day]
			if !ok {
				dailyMap = make(map[FlushKey]*dailyEntry)
				b.dailyPending[day] = dailyMap
			}
			for key, de := range dayMap {
				if existing, ok := dailyMap[key]; ok {
					existing.countDelta += de.countDelta
					if de.lastSeen.After(existing.lastSeen) {
						existing.lastSeen = de.lastSeen
					}
				} else {
					dailyMap[key] = de
				}
			}
		}
		b.mu.Unlock()
		b.log.Error("flush failed", "error", err)
	}
}

// Stop инициирует завершение горутины сброса с финальным сбросом и ждёт её выхода.
func (b *Buffer) Stop() {
	b.stopOnce.Do(func() {
		close(b.stopCh)
	})
	b.runMu.Lock()
	doneCh := b.doneCh
	b.runMu.Unlock()
	if doneCh != nil {
		<-doneCh
	}
}

// Flush выполняет немедленный сброс буфера в БД.
func (b *Buffer) Flush() {
	b.flush(context.Background())
}

// GetMerged возвращает данные пользователя из БД с наложением текущих значений буфера.
func (b *Buffer) GetMerged(ctx context.Context, userID, absChatID int64) (*Stats, error) {
	b.flushMu.RLock()
	defer b.flushMu.RUnlock()

	dbStats, err := b.store.Get(ctx, userID, absChatID)
	if err != nil && err != ErrNotFound {
		return nil, err
	}

	b.mu.Lock()
	key := FlushKey{UserID: userID, AbsChatID: absChatID}
	var entryCopy bufferEntry
	exists := false
	if entry, ok := b.pending[key]; ok {
		entryCopy = *entry
		exists = true
	}
	b.mu.Unlock()

	if dbStats == nil && !exists {
		return nil, ErrNotFound
	}

	if dbStats == nil {
		dbStats = &Stats{
			UserID:    userID,
			ChatID:    absChatID,
			FirstSeen: entryCopy.firstSeen,
			LastSeen:  entryCopy.lastSeen,
		}
	}

	if exists {
		dbStats.MessageCount += entryCopy.countDelta
		if entryCopy.firstSeen.Before(dbStats.FirstSeen) {
			dbStats.FirstSeen = entryCopy.firstSeen
		}
		if entryCopy.lastSeen.After(dbStats.LastSeen) {
			dbStats.LastSeen = entryCopy.lastSeen
		}
	}

	return dbStats, nil
}

// ListMergedByChat возвращает все записи статистики для чата с наложением буфера.
func (b *Buffer) ListMergedByChat(ctx context.Context, absChatID int64) ([]Stats, error) {
	b.flushMu.RLock()
	defer b.flushMu.RUnlock()

	dbStats, err := b.store.ListByChat(ctx, absChatID)
	if err != nil {
		return nil, err
	}

	b.mu.Lock()
	mergeMap := make(map[int64]*Stats, len(dbStats))
	for i := range dbStats {
		userID := dbStats[i].UserID
		mergeMap[userID] = &dbStats[i]
	}

	for key, entry := range b.pending {
		if key.AbsChatID != absChatID {
			continue
		}
		if s, ok := mergeMap[key.UserID]; ok {
			s.MessageCount += entry.countDelta
			if entry.firstSeen.Before(s.FirstSeen) {
				s.FirstSeen = entry.firstSeen
			}
			if entry.lastSeen.After(s.LastSeen) {
				s.LastSeen = entry.lastSeen
			}
		} else {
			mergeMap[key.UserID] = &Stats{
				UserID:       key.UserID,
				ChatID:       key.AbsChatID,
				MessageCount: entry.countDelta,
				FirstSeen:    entry.firstSeen,
				LastSeen:     entry.lastSeen,
			}
		}
	}
	b.mu.Unlock()

	results := make([]Stats, 0, len(mergeMap))
	for _, s := range mergeMap {
		results = append(results, *s)
	}
	return results, nil
}

// GetTodayByChat возвращает число сообщений и уникальных пользователей
// за текущий день по Europe/Moscow, читая durable daily данные из БД
// и объединяя с незаписанными daily дельтами из буфера.
func (b *Buffer) GetTodayByChat(ctx context.Context, absChatID int64) (totalMsgs, activeUsers int64) {
	b.flushMu.RLock()
	defer b.flushMu.RUnlock()

	todayStr := time.Now().In(moscowTZ).Format("2006-01-02")

	seen := make(map[int64]bool)

	// Durable daily данные из БД.
	durable, err := b.store.GetDaily(ctx, absChatID, todayStr)
	if err == nil {
		for _, s := range durable {
			totalMsgs += s.MessageCount
			seen[s.UserID] = true
		}
	}

	// Незаписанные daily дельты из буфера.
	b.mu.Lock()
	if dayMap, ok := b.dailyPending[todayStr]; ok {
		for key, de := range dayMap {
			if key.AbsChatID == absChatID {
				totalMsgs += de.countDelta
				seen[key.UserID] = true
			}
		}
	}
	b.mu.Unlock()

	activeUsers = int64(len(seen))
	return
}
