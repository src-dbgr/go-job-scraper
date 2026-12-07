package maintenance

import (
	"context"
	"fmt"
	"strings"
	"time"

	"job-scraper/internal/lease"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
)

// checkTimeout bounds the lookup of running scrapes.
const checkTimeout = 5 * time.Second

// HoldMaintenanceLock takes the maintenance lock, so that the server starts no scrape
// run, and then makes sure no scrape run is going on (none holds a scrape lease). Both
// sides take their own lock before they look at the other's, so a run and a reprocess
// cannot both start. It fails with an error wrapping lease.ErrLocked, naming the
// holder or the running scrapers. See lease.Hold for the context and release func.
func HoldMaintenanceLock(ctx context.Context, locker storage.Locker, owner string) (context.Context, func(), error) {
	lockCtx, release, err := lease.Hold(ctx, locker, storage.MaintenanceLockID, owner, lease.TTL, lease.Heartbeat)
	if err != nil {
		return nil, nil, err
	}
	checkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	running, err := locker.ActiveLocks(checkCtx, storage.ScrapeLockPrefix)
	cancel()
	if err != nil {
		release()
		return nil, nil, fmt.Errorf("check running scrapes: %w", err)
	}
	if len(running) > 0 {
		release()
		names := make([]string, len(running))
		for i, l := range running {
			names[i] = strings.TrimPrefix(l.ID, storage.ScrapeLockPrefix)
		}
		return nil, nil, fmt.Errorf("%w: scrape running for %s; try again when it has finished",
			lease.ErrLocked, strings.Join(names, ", "))
	}
	log.Info().Str("owner", owner).Msg("Took the maintenance lock; scrape runs do not start meanwhile")
	return lockCtx, release, nil
}
