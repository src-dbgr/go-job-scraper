package services

import (
	"context"
	"job-scraper/internal/models"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// NewJobsHandler is told about the jobs a run saved (see WithNewJobsHandler).
type NewJobsHandler interface {
	// NotifyNewJobs gets the jobs run key saved, without description. It must handle
	// its own errors: the run has ended already.
	NotifyNewJobs(ctx context.Context, key string, jobs []models.Job)
}

// WithNewJobsHandler hands the jobs each run saved to h once the run has ended (also a
// cancelled or failed run: what it saved is stored). It is called before the run is
// counted as finished, so Shutdown waits for it, bounded by newJobsTimeout.
func WithNewJobsHandler(h NewJobsHandler) Option {
	return func(s *ScraperService) { s.newJobs = h }
}

// newJobsTimeout bounds the new-jobs handler of one run (job alerts: a few HTTP
// requests with retries; config.AlertRunBudget). It is independent of the run's
// context, which has ended. Once the shutdown has begun, every handler ends at the
// latest newJobsShutdownGrace after that moment (not after the handler started), so
// that the wait for runs, cancelled runs and handlers together stays below the 15 s the
// app waits (internal/app runsShutdownTimeout).
const (
	newJobsTimeout       = 30 * time.Second
	newJobsShutdownGrace = 10 * time.Second
)

// savedJobs collects the jobs a run saved, for the new-jobs handler.
type savedJobs struct {
	mu   sync.Mutex
	jobs []models.Job
}

// add keeps job without its large text fields.
func (s *savedJobs) add(job models.Job) {
	job.Description, job.SourceData = "", ""
	s.mu.Lock()
	s.jobs = append(s.jobs, job)
	s.mu.Unlock()
}

func (s *savedJobs) take() []models.Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	jobs := s.jobs
	s.jobs = nil
	return jobs
}

// shutdownDeadline is when new-jobs handlers must end after the shutdown began.
func (s *ScraperService) shutdownDeadline() time.Time {
	if at := s.stoppedAt.Load(); at != nil {
		return at.Add(s.newJobsGrace)
	}
	return time.Now().Add(s.newJobsGrace)
}

// notifyNewJobs calls the new-jobs handler with the jobs of run key, if any. A panic
// in the handler is logged; it must not take the service down.
func (s *ScraperService) notifyNewJobs(parent context.Context, key string, c *runCounters) {
	jobs := c.savedList.take()
	if s.newJobs == nil || len(jobs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), newJobsTimeout)
	defer cancel()
	// A grace timer left over after return only cancels a finished context.
	stop := context.AfterFunc(s.base, func() { time.AfterFunc(time.Until(s.shutdownDeadline()), cancel) })
	defer stop()
	defer func() {
		if r := recover(); r != nil {
			log.Error().Interface("panic", r).Str("scraper", key).Msg("New-jobs handler panicked")
		}
	}()
	s.newJobs.NotifyNewJobs(ctx, key, jobs)
}
