// Package lease holds a lock of the locks collection (storage.Locker) for as long as
// some work runs: it takes the lock, renews it on a heartbeat and gives it back.
package lease

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
)

// Timing of a lease: it is renewed every Heartbeat and expires TTL after the last
// renewal, so the lock of a crashed process frees itself within TTL (plus up to a
// minute until MongoDB's TTL monitor deletes the document).
const (
	TTL       = 2 * time.Minute
	Heartbeat = 30 * time.Second
)

// acquireTimeout and releaseTimeout bound taking and giving back a lock.
const (
	acquireTimeout = 5 * time.Second
	releaseTimeout = 5 * time.Second
)

// ErrLocked is returned by Hold while another owner holds the lock.
var ErrLocked = errors.New("lock is held by another process")

// ErrLost is the cause of the context of Hold once the lock can no longer be counted
// on: it was taken over, or it was not renewed before it expired (fail-closed, also if
// a renewal hangs).
var ErrLost = errors.New("lock lost")

var ownerSeq atomic.Int64

// Owner names this process (and, with a sequence number, this lease) as a lock holder,
// for the messages of others.
func Owner(what string) string {
	host, err := os.Hostname()
	if err != nil {
		host = "unknown-host"
	}
	return fmt.Sprintf("%s on %s (pid %d, since %s, #%d)", what, host, os.Getpid(),
		time.Now().UTC().Format(time.RFC3339), ownerSeq.Add(1))
}

// Hold takes lock id for owner and renews it every heartbeat, each renewal bounded by
// heartbeat. It returns a context that ends with ctx, or with cause ErrLost once the
// lock can no longer be counted on, and a release func that stops the renewal and gives
// the lock back (also after a cancel; safe to call more than once). It fails with an
// error wrapping ErrLocked while another owner holds the lock.
func Hold(ctx context.Context, locker storage.Locker, id, owner string, ttl, heartbeat time.Duration) (context.Context, func(), error) {
	acquireCtx, cancelAcquire := context.WithTimeout(ctx, acquireTimeout)
	acquired, holder, err := locker.AcquireLock(acquireCtx, id, owner, ttl)
	cancelAcquire()
	if err != nil {
		return nil, nil, fmt.Errorf("take lock %s: %w", id, err)
	}
	if !acquired {
		return nil, nil, fmt.Errorf("%w: %s held by %s until %s unless renewed", ErrLocked, id,
			holder.Owner, holder.ExpiresAt.UTC().Format(time.RFC3339))
	}
	log.Debug().Str("lock", id).Str("owner", owner).Dur("ttl", ttl).Msg("Took lock")

	leaseCtx, cancel := context.WithCancelCause(ctx)
	// Fail-closed: the lease ends when the lock expires, whatever a renewal does.
	expiry := time.AfterFunc(ttl, func() {
		log.Error().Str("lock", id).Str("owner", owner).Msg("Lock not renewed before it expired; stopping")
		cancel(ErrLost)
	})
	stopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(heartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-leaseCtx.Done():
				return
			case <-ticker.C:
			}
			sent := time.Now()
			renewCtx, cancelRenew := context.WithTimeout(leaseCtx, heartbeat)
			ok, err := locker.RenewLock(renewCtx, id, owner, ttl)
			cancelRenew()
			switch {
			case err == nil && ok:
				// The stored expiry is at least sent+ttl.
				expiry.Reset(time.Until(sent.Add(ttl)))
			case err == nil:
				log.Error().Str("lock", id).Str("owner", owner).Msg("Lock was taken by another process; stopping")
				cancel(ErrLost)
				return
			default:
				log.Warn().Err(err).Str("lock", id).Str("owner", owner).Msg("Could not renew lock; retrying")
			}
		}
	}()

	var once atomic.Bool
	release := func() {
		if once.Swap(true) {
			return
		}
		close(stopped)
		<-done
		expiry.Stop()
		releaseCtx, cancelRelease := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		defer cancelRelease()
		if err := locker.ReleaseLock(releaseCtx, id, owner); err != nil {
			log.Warn().Err(err).Str("lock", id).Str("owner", owner).Msg("Could not release lock; it expires by itself")
		} else {
			log.Debug().Str("lock", id).Str("owner", owner).Msg("Released lock")
		}
		cancel(nil)
	}
	return leaseCtx, release, nil
}
