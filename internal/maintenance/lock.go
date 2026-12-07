package maintenance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
)

// Timing of the maintenance lock: it is renewed every LockHeartbeat and expires LockTTL
// after the last renewal, so the lock of a crashed process frees itself within LockTTL
// (plus up to a minute until MongoDB's TTL monitor deletes the document).
const (
	LockTTL       = 2 * time.Minute
	LockHeartbeat = 30 * time.Second
)

// lockReleaseTimeout bounds giving the lock back, also after a cancel.
const lockReleaseTimeout = 5 * time.Second

// ErrLocked is returned by HoldLock while another process holds the lock.
var ErrLocked = errors.New("maintenance lock is held by another process")

// ErrLockLost is the cause of the context of HoldLock when the lock could not be renewed
// in time (e.g. MongoDB unreachable) or was taken by another process.
var ErrLockLost = errors.New("maintenance lock lost")

// LockOwner names this process as the holder of the lock, for the messages of others.
func LockOwner(command string) string {
	host, err := os.Hostname()
	if err != nil {
		host = "unknown-host"
	}
	return fmt.Sprintf("%s on %s (pid %d, since %s)", command, host, os.Getpid(), time.Now().UTC().Format(time.RFC3339))
}

// HoldLock takes the maintenance lock for owner and keeps renewing it every heartbeat.
// It returns a context that ends with ctx, or with cause ErrLockLost once the lock
// cannot be kept, and a release func that stops the renewal and gives the lock back
// (also after a cancel). It fails with ErrLocked while another process holds the lock.
func HoldLock(ctx context.Context, locker storage.MaintenanceLocker, owner string, ttl, heartbeat time.Duration) (context.Context, func(), error) {
	acquired, holder, err := locker.AcquireMaintenanceLock(ctx, owner, ttl)
	if err != nil {
		return nil, nil, fmt.Errorf("take maintenance lock: %w", err)
	}
	if !acquired {
		return nil, nil, fmt.Errorf("%w: %s, expires %s unless renewed", ErrLocked,
			holder.Owner, holder.ExpiresAt.UTC().Format(time.RFC3339))
	}
	log.Info().Str("owner", owner).Dur("ttl", ttl).Msg("Took the maintenance lock; scrape runs do not start meanwhile")

	lockCtx, cancel := context.WithCancelCause(ctx)
	stopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(heartbeat)
		defer ticker.Stop()
		validUntil := time.Now().Add(ttl)
		for {
			select {
			case <-stopped:
				return
			case <-lockCtx.Done():
				return
			case <-ticker.C:
			}
			ok, err := locker.RenewMaintenanceLock(lockCtx, owner, ttl)
			switch {
			case err == nil && ok:
				validUntil = time.Now().Add(ttl)
			case err == nil:
				log.Error().Str("owner", owner).Msg("Maintenance lock was taken by another process; stopping")
				cancel(ErrLockLost)
				return
			case time.Until(validUntil) < heartbeat:
				// The next attempt would come too late: others may take the lock now.
				log.Error().Err(err).Str("owner", owner).Msg("Could not renew the maintenance lock in time; stopping")
				cancel(ErrLockLost)
				return
			default:
				log.Warn().Err(err).Str("owner", owner).Msg("Could not renew the maintenance lock; retrying")
			}
		}
	}()

	release := func() {
		close(stopped)
		<-done
		releaseCtx, cancelRelease := context.WithTimeout(context.WithoutCancel(ctx), lockReleaseTimeout)
		defer cancelRelease()
		if err := locker.ReleaseMaintenanceLock(releaseCtx, owner); err != nil {
			log.Warn().Err(err).Str("owner", owner).Msg("Could not release the maintenance lock; it expires by itself")
		} else {
			log.Info().Str("owner", owner).Msg("Released the maintenance lock")
		}
		cancel(nil)
	}
	return lockCtx, release, nil
}
