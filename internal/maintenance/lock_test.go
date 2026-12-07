package maintenance

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memLocker is an in-memory storage.MaintenanceLocker.
type memLocker struct {
	mu       sync.Mutex
	lock     *storage.MaintenanceLock
	renewErr error
	renewals int
}

func (m *memLocker) MaintenanceLockHolder(context.Context) (*storage.MaintenanceLock, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lock == nil || !m.lock.ExpiresAt.After(time.Now()) {
		return nil, nil
	}
	l := *m.lock
	return &l, nil
}

func (m *memLocker) AcquireMaintenanceLock(_ context.Context, owner string, ttl time.Duration) (bool, *storage.MaintenanceLock, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if m.lock != nil && m.lock.ExpiresAt.After(now) {
		l := *m.lock
		return false, &l, nil
	}
	m.lock = &storage.MaintenanceLock{Owner: owner, AcquiredAt: now, ExpiresAt: now.Add(ttl)}
	return true, nil, nil
}

func (m *memLocker) RenewMaintenanceLock(_ context.Context, owner string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.renewals++
	if m.renewErr != nil {
		return false, m.renewErr
	}
	if m.lock == nil || m.lock.Owner != owner {
		return false, nil
	}
	m.lock.ExpiresAt = time.Now().Add(ttl)
	return true, nil
}

func (m *memLocker) ReleaseMaintenanceLock(_ context.Context, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lock != nil && m.lock.Owner == owner {
		m.lock = nil
	}
	return nil
}

func TestHoldLockRejectsSecondHolderUntilReleased(t *testing.T) {
	locker := &memLocker{}
	ctx, release, err := HoldLock(context.Background(), locker, "first", time.Minute, time.Hour)
	require.NoError(t, err)

	_, _, err = HoldLock(context.Background(), locker, "second", time.Minute, time.Hour)
	require.ErrorIs(t, err, ErrLocked)
	assert.Contains(t, err.Error(), "first", "the message names the holder")

	release()
	assert.Error(t, ctx.Err(), "the lock context ends with release")
	held, err := locker.MaintenanceLockHolder(context.Background())
	require.NoError(t, err)
	assert.Nil(t, held, "release gives the lock back")

	_, release2, err := HoldLock(context.Background(), locker, "second", time.Minute, time.Hour)
	require.NoError(t, err)
	release2()
}

func TestHoldLockTakesOverExpiredLock(t *testing.T) {
	locker := &memLocker{lock: &storage.MaintenanceLock{Owner: "crashed", ExpiresAt: time.Now().Add(-time.Second)}}
	_, release, err := HoldLock(context.Background(), locker, "new", time.Minute, time.Hour)
	require.NoError(t, err)
	defer release()
	assert.Equal(t, "new", locker.lock.Owner)
}

func TestHoldLockRenewsAndStopsWhenLost(t *testing.T) {
	locker := &memLocker{}
	ctx, release, err := HoldLock(context.Background(), locker, "me", time.Second, 10*time.Millisecond)
	require.NoError(t, err)
	defer release()

	require.Eventually(t, func() bool {
		locker.mu.Lock()
		defer locker.mu.Unlock()
		return locker.renewals >= 2
	}, time.Second, 5*time.Millisecond, "the lock is renewed")
	assert.NoError(t, ctx.Err())

	locker.mu.Lock()
	locker.lock.Owner = "someone else" // taken over after an expiry
	locker.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("the lock context did not end after the lock was lost")
	}
	assert.ErrorIs(t, context.Cause(ctx), ErrLockLost)
}

func TestHoldLockStopsWhenRenewalKeepsFailing(t *testing.T) {
	locker := &memLocker{renewErr: errors.New("mongo unreachable")}
	ctx, release, err := HoldLock(context.Background(), locker, "me", 50*time.Millisecond, 10*time.Millisecond)
	require.NoError(t, err)
	defer release()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("the lock context did not end although the lock could not be renewed")
	}
	assert.ErrorIs(t, context.Cause(ctx), ErrLockLost)
}
