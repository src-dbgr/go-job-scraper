package services

import (
	"context"
	"fmt"
	"job-scraper/internal/metrics/domains"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// beginRun registers a run of key and returns its context, which ends when ctx or the
// base context ends (then carrying the base context's cause, ErrShuttingDown after
// Shutdown) or after runTimeout, and its counters, which Statuses shows while the run is
// going on. It fails with ErrShuttingDown after Shutdown and with ErrAlreadyRunning
// while key runs. The returned func must be called with the run's outcome when the run
// is over; it records the outcome as the key's last status.
func (s *ScraperService) beginRun(ctx context.Context, key string, pages int) (context.Context, *runCounters, func(*ScrapingResult, error), error) {
	if err := s.checkMaintenance(ctx); err != nil {
		return nil, nil, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// base ends on SIGINT/SIGTERM before Shutdown sets closing.
	if s.closing || s.base.Err() != nil {
		return nil, nil, nil, ErrShuttingDown
	}
	if _, busy := s.running[key]; busy {
		return nil, nil, nil, ErrAlreadyRunning
	}
	counters := &runCounters{
		key:           key,
		threshold:     s.failureThreshold,
		minJobs:       s.failureMinJobs,
		checkFailures: s.checkFailures,
	}
	s.running[key] = counters
	status := RunStatus{Name: key, Status: StatusRunning, Pages: pages, StartedAt: time.Now().UTC()}
	s.last[key] = status
	s.runs.Add(1)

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
		s.mu.Lock()
		delete(s.running, key)
		s.last[key] = status
		s.mu.Unlock()
		s.runs.Done()
	}, nil
}

// maintenanceCheckTimeout bounds the lock lookup before a run.
const maintenanceCheckTimeout = 3 * time.Second

// checkMaintenance returns ErrMaintenanceRunning (with the lock's owner and expiry)
// while a maintenance command holds the lock. A failed lookup is logged and lets the
// run start: the lock only protects the LLM from overload.
func (s *ScraperService) checkMaintenance(ctx context.Context) error {
	if s.maintenance == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, maintenanceCheckTimeout)
	defer cancel()
	lock, err := s.maintenance.MaintenanceLockHolder(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Could not read the maintenance lock; starting the run anyway")
		return nil
	}
	if lock != nil {
		return fmt.Errorf("%w (%s, lock expires %s unless renewed)", ErrMaintenanceRunning,
			lock.Owner, lock.ExpiresAt.UTC().Format(time.RFC3339))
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
		Int("failed", st.Failed)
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
	s.cancelBase(ErrShuttingDown)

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
