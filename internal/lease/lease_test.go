package lease

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memLocker is an in-memory storage.Locker.
type memLocker struct {
	mu         sync.Mutex
	locks      map[string]*storage.Lock
	renewErr   error
	acquireErr error
	block      chan struct{} // if set, RenewLock blocks until ctx ends or block closes
	deaf       bool          // with block: RenewLock ignores ctx, like a stalled driver call
	renewals   int
}

func (m *memLocker) ActiveLocks(_ context.Context, id string) ([]storage.Lock, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []storage.Lock
	for k, l := range m.locks {
		match := k == id || (strings.HasSuffix(id, ":") && strings.HasPrefix(k, id))
		if match && l.ExpiresAt.After(time.Now()) {
			out = append(out, *l)
		}
	}
	return out, nil
}

func (m *memLocker) AcquireLock(_ context.Context, id, owner string, ttl time.Duration) (bool, *storage.Lock, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.acquireErr != nil {
		return false, nil, m.acquireErr
	}
	if m.locks == nil {
		m.locks = map[string]*storage.Lock{}
	}
	now := time.Now()
	if l := m.locks[id]; l != nil && l.ExpiresAt.After(now) {
		c := *l
		return false, &c, nil
	}
	m.locks[id] = &storage.Lock{ID: id, Owner: owner, AcquiredAt: now, ExpiresAt: now.Add(ttl)}
	return true, nil, nil
}

func (m *memLocker) RenewLock(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	m.renewals++
	block := m.block
	m.mu.Unlock()
	if block != nil && m.deaf {
		<-block
	} else if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.renewErr != nil {
		return false, m.renewErr
	}
	l := m.locks[id]
	if l == nil || l.Owner != owner {
		return false, nil
	}
	l.ExpiresAt = time.Now().Add(ttl)
	return true, nil
}

func (m *memLocker) ReleaseLock(_ context.Context, id, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l := m.locks[id]; l != nil && l.Owner == owner {
		delete(m.locks, id)
	}
	return nil
}

func (m *memLocker) owner(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l := m.locks[id]; l != nil {
		return l.Owner
	}
	return ""
}

func TestHoldRejectsSecondHolderUntilReleased(t *testing.T) {
	locker := &memLocker{}
	ctx, release, err := Hold(context.Background(), locker, "maintenance", "first", time.Minute, time.Hour)
	require.NoError(t, err)

	_, _, err = Hold(context.Background(), locker, "maintenance", "second", time.Minute, time.Hour)
	require.ErrorIs(t, err, ErrLocked)
	assert.Contains(t, err.Error(), "first", "the message names the holder")

	release()
	release() // a second call does nothing
	assert.Error(t, ctx.Err(), "the lease context ends with release")
	assert.Empty(t, locker.owner("maintenance"), "release gives the lock back")

	_, release2, err := Hold(context.Background(), locker, "maintenance", "second", time.Minute, time.Hour)
	require.NoError(t, err)
	release2()
}

func TestHoldTakesOverExpiredLock(t *testing.T) {
	locker := &memLocker{locks: map[string]*storage.Lock{
		"maintenance": {Owner: "crashed", ExpiresAt: time.Now().Add(-time.Second)},
	}}
	_, release, err := Hold(context.Background(), locker, "maintenance", "new", time.Minute, time.Hour)
	require.NoError(t, err)
	defer release()
	assert.Equal(t, "new", locker.owner("maintenance"))
}

func TestHoldRenewsAndStopsWhenLost(t *testing.T) {
	locker := &memLocker{}
	ctx, release, err := Hold(context.Background(), locker, "maintenance", "me", time.Second, 10*time.Millisecond)
	require.NoError(t, err)
	defer release()

	require.Eventually(t, func() bool {
		locker.mu.Lock()
		defer locker.mu.Unlock()
		return locker.renewals >= 3
	}, time.Second, 5*time.Millisecond, "the lock is renewed")
	assert.NoError(t, ctx.Err(), "renewals keep the lease beyond nothing but its TTL")

	locker.mu.Lock()
	locker.locks["maintenance"].Owner = "someone else" // taken over after an expiry
	locker.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("the lease did not end after the lock was lost")
	}
	assert.ErrorIs(t, context.Cause(ctx), ErrLost)
}

func TestHoldEndsWhenRenewalKeepsFailing(t *testing.T) {
	locker := &memLocker{renewErr: errors.New("mongo unreachable")}
	start := time.Now()
	ctx, release, err := Hold(context.Background(), locker, "maintenance", "me", 80*time.Millisecond, 10*time.Millisecond)
	require.NoError(t, err)
	defer release()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("the lease did not end although the lock could not be renewed")
	}
	assert.ErrorIs(t, context.Cause(ctx), ErrLost)
	assert.GreaterOrEqual(t, time.Since(start), 80*time.Millisecond, "not before the lock expires")
}

// A renewal that hangs (stalled connection) must not keep the lease alive: it ends at
// the lock's expiry, fail-closed.
func TestHoldEndsAtExpiryWhileRenewalHangs(t *testing.T) {
	block := make(chan struct{})
	defer close(block) // lets the deaf renewal return
	for _, deaf := range []bool{false, true} {
		locker := &memLocker{block: block, deaf: deaf}
		ctx, release, err := Hold(context.Background(), locker, "maintenance", "me", 60*time.Millisecond, 20*time.Millisecond)
		require.NoError(t, err)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatalf("deaf=%v: the lease outlived its lock while the renewal hung", deaf)
		}
		assert.ErrorIs(t, context.Cause(ctx), ErrLost)
		if !deaf {
			release() // a deaf renewal would block release until the test unblocks it
		}
	}
}

// held reports whether owner holds an unexpired lock id.
func (m *memLocker) held(id, owner string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.locks[id]
	return l != nil && l.Owner == owner && l.ExpiresAt.After(time.Now())
}

func (m *memLocker) setErrs(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.renewErr, m.acquireErr = err, err
}

// A scrape lease survives an outage longer than its TTL: it is taken again once the
// store answers.
func TestKeepRetakesLeaseAfterOutage(t *testing.T) {
	locker := &memLocker{}
	held, release := Keep(context.Background(), locker, "scrape:jobsch", "run", 60*time.Millisecond, 10*time.Millisecond)
	defer release()
	require.True(t, held)

	locker.setErrs(errors.New("mongo unreachable"))
	require.Eventually(t, func() bool { return !locker.held("scrape:jobsch", "run") },
		time.Second, 5*time.Millisecond, "the lease expires during the outage")
	time.Sleep(30 * time.Millisecond) // a few failed attempts to take it again

	locker.setErrs(nil)
	require.Eventually(t, func() bool { return locker.held("scrape:jobsch", "run") },
		time.Second, 5*time.Millisecond, "the lease is taken again after the outage")

	release()
	assert.False(t, locker.held("scrape:jobsch", "run"), "release gives it back")
}

func TestKeepStartsWithoutLeaseAndTakesItLater(t *testing.T) {
	locker := &memLocker{acquireErr: errors.New("mongo unreachable")}
	held, release := Keep(context.Background(), locker, "scrape:jobsch", "run", time.Minute, 10*time.Millisecond)
	defer release()
	assert.False(t, held, "fail-open: no lease at the start")
	locker.setErrs(nil)
	require.Eventually(t, func() bool { return locker.held("scrape:jobsch", "run") }, time.Second, 5*time.Millisecond)
}

// release returns at once while a renewal hangs (a stalled connection that still
// honours its context).
func TestReleaseDoesNotWaitForHangingRenewal(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	locker := &memLocker{block: block}
	// The renewal starts after 1 s and would time out after 500 ms.
	_, release, err := Hold(context.Background(), locker, "maintenance", "me", time.Hour, time.Second)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		locker.mu.Lock()
		defer locker.mu.Unlock()
		return locker.renewals > 0
	}, 3*time.Second, time.Millisecond, "a renewal is in flight")

	start := time.Now()
	release()
	assert.Less(t, time.Since(start), 250*time.Millisecond, "release waited for the hanging renewal")
	assert.Empty(t, locker.owner("maintenance"))
}
