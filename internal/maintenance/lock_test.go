package maintenance

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/lease"
	"job-scraper/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mapLocker is an in-memory storage.Locker without expiry.
type mapLocker struct {
	mu    sync.Mutex
	locks map[string]storage.Lock
}

func (m *mapLocker) ActiveLocks(_ context.Context, id string) ([]storage.Lock, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []storage.Lock
	for k, l := range m.locks {
		if k == id || (strings.HasSuffix(id, ":") && strings.HasPrefix(k, id)) {
			out = append(out, l)
		}
	}
	return out, nil
}

func (m *mapLocker) AcquireLock(_ context.Context, id, owner string, ttl time.Duration) (bool, *storage.Lock, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l, ok := m.locks[id]; ok {
		return false, &l, nil
	}
	m.locks[id] = storage.Lock{ID: id, Owner: owner, ExpiresAt: time.Now().Add(ttl)}
	return true, nil, nil
}

func (m *mapLocker) RenewLock(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}

func (m *mapLocker) ReleaseLock(_ context.Context, id, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locks[id].Owner == owner {
		delete(m.locks, id)
	}
	return nil
}

func TestHoldMaintenanceLockRefusedWhileScrapeRuns(t *testing.T) {
	locker := &mapLocker{locks: map[string]storage.Lock{
		storage.ScrapeLockPrefix + "jobup": {ID: storage.ScrapeLockPrefix + "jobup", Owner: "scrape jobup"},
	}}
	_, _, err := HoldMaintenanceLock(context.Background(), locker, "reprocess")
	require.ErrorIs(t, err, lease.ErrLocked)
	assert.Contains(t, err.Error(), "scrape running for jobup")
	_, held := locker.locks[storage.MaintenanceLockID]
	assert.False(t, held, "the maintenance lock is given back")

	delete(locker.locks, storage.ScrapeLockPrefix+"jobup")
	ctx, release, err := HoldMaintenanceLock(context.Background(), locker, "reprocess")
	require.NoError(t, err)
	assert.NoError(t, ctx.Err())
	assert.Equal(t, "reprocess", locker.locks[storage.MaintenanceLockID].Owner)
	release()
	assert.Empty(t, locker.locks)
}
