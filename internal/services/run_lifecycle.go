package services

import (
	"context"
	"fmt"
	"job-scraper/internal/lease"
	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/storage"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// beginRun registers a run of key and returns its context, which ends when ctx or the
// base context ends (then carrying the base context's cause, ErrShuttingDown after
// Shutdown) or after runTimeout, and its counters, which Statuses shows while the run is
// going on. It fails with ErrShuttingDown after Shutdown, with ErrAlreadyRunning while
// key runs and with ErrMaintenanceRunning during maintenance (checked in this order).
// The run holds its scrape lease until the returned func is called. The returned func must be called with the run's outcome when the run
// is over; it records the outcome as the key's last status.
func (s *ScraperService) beginRun(ctx context.Context, key string, pages int) (context.Context, *runCounters, func(*ScrapingResult, error), error) {
	// Reserve key (counted in s.runs, so Shutdown waits for the setup too), then take
	// the run's lease and look for the maintenance lock outside the mutex (both talk to
	// MongoDB). The lease comes first: reprocess checks for leases after taking its
	// lock, so the two cannot both start.
	if err := s.reserve(key); err != nil {
		return nil, nil, nil, err
	}
	parent := ctx // the caller's context, for the new-jobs handler after the run
	started := false
	defer func() {
		if !started {
			s.mu.Lock()
			delete(s.starting, key)
			s.mu.Unlock()
			s.runs.Done()
		}
	}()
	releaseLease := s.takeLease(ctx, key)
	maintenanceErr := s.checkMaintenance(ctx)

	s.mu.Lock()
	var err error
	switch {
	case s.closing || s.base.Err() != nil: // base ends on SIGINT/SIGTERM before Shutdown sets closing
		err = ErrShuttingDown
	case maintenanceErr != nil:
		err = maintenanceErr
	}
	if err != nil {
		s.mu.Unlock()
		releaseLease()
		return nil, nil, nil, err
	}
	defer s.mu.Unlock()
	delete(s.starting, key)
	started = true
	counters := &runCounters{
		key:           key,
		threshold:     s.failureThreshold,
		minJobs:       s.failureMinJobs,
		checkFailures: s.checkFailures,
	}
	s.running[key] = counters
	status := RunStatus{Name: key, Status: StatusRunning, Pages: pages, StartedAt: time.Now().UTC()}
	s.last[key] = status

	runCtx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(s.base, func() { cancel(context.Cause(s.base)) })
	ctx, cancelTimeout := runCtx, context.CancelFunc(func() {})
	if s.runTimeout > 0 {
		ctx, cancelTimeout = context.WithTimeout(runCtx, s.runTimeout)
	}
	return ctx, counters, func(result *ScrapingResult, err error) {
		category := ""
		if err != nil {
			category = errorCategory(ctx, err) // before the cancels below end ctx
		}
		stop()
		cancelTimeout()
		cancel(nil)

		finished := time.Now().UTC()
		status.FinishedAt = &finished
		if result != nil {
			status.Status = result.Status
		}
		counters.fillStatus(&status)
		if err != nil {
			status.Error = category
			if status.Status == StatusRunning {
				status.Status = StatusFailed
			}
		}
		duration := finished.Sub(status.StartedAt)
		domains.ScraperRunDuration.WithLabelValues(key, statusLabel(status.Status)).Observe(duration.Seconds())
		logRunFinished(status, duration)
		releaseLease()
		s.mu.Lock()
		delete(s.running, key)
		s.last[key] = status
		s.mu.Unlock()
		s.notifyNewJobs(parent, key, counters)
		s.runs.Done()
	}, nil
}

// reserve marks key as starting and counts it in s.runs; it fails with ErrShuttingDown
// after Shutdown and with ErrAlreadyRunning while key runs or starts.
func (s *ScraperService) reserve(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.base.Err() != nil {
		return ErrShuttingDown
	}
	if _, busy := s.running[key]; busy || s.starting[key] {
		return ErrAlreadyRunning
	}
	s.starting[key] = true
	s.runs.Add(1)
	return nil
}

// lockCheckTimeout bounds the lock calls before a run.
const lockCheckTimeout = 3 * time.Second

// takeLease takes the lease of a run of key and returns the func that gives it back.
// Fail-open: without the lease (locks unreachable, held elsewhere) the run starts
// anyway; a lease not taken or lost is taken again every heartbeat (lease.Keep).
func (s *ScraperService) takeLease(ctx context.Context, key string) func() {
	if s.locks == nil {
		return func() {}
	}
	held, release := lease.Keep(ctx, s.locks, storage.ScrapeLockPrefix+key, lease.Owner("scrape "+key),
		lease.TTL, lease.Heartbeat)
	if !held {
		log.Warn().Str("scraper", key).Msg("Could not take the scrape lease; starting the run anyway")
	}
	return release
}

// checkMaintenance returns ErrMaintenanceRunning (with the lock's owner and expiry)
// while a maintenance command holds the lock. A failed lookup is logged and lets the
// run start: the lock only protects the LLM from overload.
func (s *ScraperService) checkMaintenance(ctx context.Context) error {
	if s.locks == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, lockCheckTimeout)
	defer cancel()
	locks, err := s.locks.ActiveLocks(ctx, storage.MaintenanceLockID)
	if err != nil {
		log.Warn().Err(err).Msg("Could not read the maintenance lock; starting the run anyway")
		return nil
	}
	if len(locks) > 0 {
		return fmt.Errorf("%w (%s, lock expires %s unless renewed)", ErrMaintenanceRunning,
			locks[0].Owner, locks[0].ExpiresAt.UTC().Format(time.RFC3339))
	}
	return nil
}

// statusLabel is the status label of jobscraper_scraper_run_duration_seconds for a run
// state, e.g. completed_with_errors.
func statusLabel(status string) string {
	if status == StatusCompletedWithErrors {
		return "completed_with_errors"
	}
	return strings.ToLower(status)
}

// logRunFinished logs the end of a run with all its job counts.
func logRunFinished(st RunStatus, duration time.Duration) {
	ev := log.Info().
		Str("scraper", st.Name).
		Str("status", st.Status).
		Dur("run_duration", duration).
		Int("pages", st.Pages).
		Int("total_jobs", st.TotalJobs).
		Int("saved", st.Saved).
		Int("skipped_known", st.SkippedKnown).
		Int("skipped_non_it", st.SkippedNonIT).
		Int("failed", st.Failed).
		Int("failed_pages", st.FailedPages)
	if st.Error != "" {
		ev = ev.Str("error_category", st.Error)
	}
	ev.Msg("Scrape run finished")
}

// Statuses returns the last run of every key that has run, sorted by key; a run in
// progress with its counts so far.
func (s *ScraperService) Statuses() []RunStatus {
	s.mu.Lock()
	out := make([]RunStatus, 0, len(s.last))
	for key, st := range s.last {
		if c, ok := s.running[key]; ok {
			c.fillStatus(&st)
		}
		out = append(out, st)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Shutdown stops accepting new runs, cancels the running ones and waits until they have
// returned or ctx ends. It returns ctx.Err() if the runs did not finish in time.
func (s *ScraperService) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	s.stopBase()

	done := make(chan struct{})
	go func() {
		s.runs.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
