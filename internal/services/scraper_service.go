package services

import (
	"context"
	"errors"
	"fmt"
	"job-scraper/internal/processor"
	"job-scraper/internal/scraper"
	"job-scraper/internal/storage"
	"sync"
	"sync/atomic"
	"time"
)

// defaultProcessWorkers is the number of jobs processed at once per run. A processor
// with a higher Concurrency gets as many workers; the processor itself limits the LLM
// requests in flight (jobs beyond its limit wait for a slot).
const defaultProcessWorkers = 3

// concurrencyLimiter is implemented by processors that limit their requests in flight.
type concurrencyLimiter interface {
	Concurrency() int
}

// ErrShuttingDown is returned by ExecuteScraping once Shutdown has been called. It is
// also the context.Cause of runs cancelled by Shutdown, and the error of such a run
// wraps it (next to context.Canceled).
var ErrShuttingDown = errors.New("scraper service is shutting down")

// ErrAlreadyRunning is returned by ExecuteScraping and StartScraping while a run with the
// same key (scheduled or API-triggered) is still going on.
var ErrAlreadyRunning = errors.New("scraper is already running")

// ErrMaintenanceRunning is returned by ExecuteScraping and StartScraping while a
// maintenance command (reprocess, dedupe) holds the maintenance lock: reprocess keeps the
// LLM busy and dedupe deletes jobs, so no run starts meanwhile. See WithMaintenanceLock.
var ErrMaintenanceRunning = errors.New("maintenance running")

// ErrStorage wraps storage failures that end a run.
var ErrStorage = errors.New("storage error")

// ErrTooManyJobsFailed is wrapped by the error of a run in which the share of failed
// jobs exceeded the failure threshold (see WithFailureThreshold). errAllJobsFailed
// marks such a run that saved no job at all.
var (
	ErrTooManyJobsFailed = errors.New("too many jobs failed")
	errAllJobsFailed     = fmt.Errorf("%w, none saved", ErrTooManyJobsFailed)
)

// Run states as reported in ScrapingResult.Status and RunStatus.Status.
const (
	StatusRunning   = "Running"
	StatusCompleted = "Completed"
	// StatusCompletedWithErrors: the run went through, but the share of failed jobs
	// exceeded the failure threshold.
	StatusCompletedWithErrors = "CompletedWithErrors"
	StatusFailed              = "Failed"
	StatusCancelled           = "Cancelled"
)

// RunStatus is the state of the last run of a scraper, scheduled or API-triggered. It
// stays available after the run has ended, until the next run of that scraper. The job
// counts grow while the run is going on.
type RunStatus struct {
	Name string `json:"name"`
	// Status is Running, Completed, CompletedWithErrors, Failed or Cancelled.
	Status string `json:"status"`
	Pages  int    `json:"pages"`
	Jobs   int    `json:"jobs"` // jobs processed and saved; same as Saved, kept for compatibility
	// TotalJobs counts the jobs found: SkippedKnown + SkippedNonIT + Saved + Failed, plus
	// jobs not yet done (still running, or dropped by a cancellation).
	TotalJobs    int `json:"total_jobs"`
	Saved        int `json:"saved"`          // processed and saved
	SkippedKnown int `json:"skipped_known"`  // already stored (before processing, or meanwhile)
	SkippedNonIT int `json:"skipped_non_it"` // skipped as not relevant (non-IT, apprenticeship, ...)
	Failed       int `json:"failed"`         // detail fetch, LLM or storage error, or a panic
	// FailedPages counts the search pages that could not be fetched. If no page could be
	// fetched at all, the run fails ("scrape failed").
	FailedPages int        `json:"failed_pages"`
	StartedAt   time.Time  `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	// Error is a coarse category ("storage error", "scrape failed", "partial failure",
	// "all jobs failed", "cancelled: shutdown", "cancelled", "timeout"); the details are
	// only logged.
	Error string `json:"error,omitempty"`
}

// ScraperService kapselt die Scraping-Logik
type ScraperService struct {
	storage   storage.Storage
	processor processor.JobProcessor
	workers   int
	// sources keeps the source data of every saved job (nil = not kept); see
	// WithSourceStore.
	sources storage.SourceStore
	// seen records the lastSeen of known jobs found again (nil = not recorded); see
	// WithSeenStore.
	seen storage.SeenStore
	// now is the clock of firstSeen/lastSeen; replaced in tests.
	now func() time.Time
	// locks holds a lease per running scrape and tells whether a maintenance command
	// holds its lock (nil = no locks); see WithLocks.
	locks storage.Locker
	// newJobs gets the jobs each run saved (nil = nobody); see WithNewJobsHandler.
	newJobs NewJobsHandler
	// newJobsGrace is how long after the shutdown began a new-jobs handler may still
	// run; stoppedAt is when it began (nil = running).
	newJobsGrace time.Duration
	stoppedAt    atomic.Pointer[time.Time]

	// base is the app-wide context; every run is cancelled when it ends or Shutdown is called.
	base       context.Context
	cancelBase context.CancelCauseFunc

	// runTimeout bounds every run, so that a hanging run cannot block its key for good;
	// 0 = no deadline.
	runTimeout time.Duration

	// failureThreshold is the share of failed jobs above which a run does not end as
	// Completed, judged from failureMinJobs relevant jobs on; only checked if
	// checkFailures is set (see WithFailureThreshold).
	failureThreshold float64
	failureMinJobs   int64
	checkFailures    bool

	mu      sync.Mutex
	closing bool
	runs    sync.WaitGroup
	running map[string]*runCounters // counters of the runs in progress, by key
	// starting holds the keys whose run is being set up (lease, maintenance check).
	starting map[string]bool
	last     map[string]RunStatus // last run per key
}

// Option configures a ScraperService.
type Option func(*ScraperService)

// WithFailureThreshold makes a run whose share of failed jobs exceeds threshold (0..1)
// end as CompletedWithErrors, or as Failed if it saved no job. The share is taken of the
// relevant jobs: those found minus those already stored and those skipped as not
// relevant. With fewer than minJobs relevant jobs the share says little: then any
// failed job ends the run as CompletedWithErrors, never as Failed. Without this option
// failed jobs do not change the end state.
func WithFailureThreshold(threshold float64, minJobs int) Option {
	return func(s *ScraperService) {
		s.failureThreshold = threshold
		s.failureMinJobs = int64(max(minJobs, 1))
		s.checkFailures = true
	}
}

// WithSourceStore makes the service store the scraped source data of every job it saves
// (models.JobSource), so that the job can be processed again later without fetching it
// from the portal. A failure to store it is logged; the saved job stays.
func WithSourceStore(store storage.SourceStore) Option {
	return func(s *ScraperService) { s.sources = store }
}

// WithLocks coordinates runs with the maintenance commands through locks: every run
// holds a lease (storage.ScrapeLockPrefix + key) while it goes on, so that reprocess
// does not start, and no run starts (ErrMaintenanceRunning) while reprocess holds the
// maintenance lock. Both fail open: if the locks cannot be read or written, the run
// starts anyway and only a warning is logged.
func WithLocks(locks storage.Locker) Option {
	return func(s *ScraperService) { s.locks = locks }
}

// ScrapingResult repräsentiert das Ergebnis eines Scraping-Durchlaufs
type ScrapingResult struct {
	TotalJobs     int // jobs found
	ProcessedJobs int // jobs processed and saved
	SkippedKnown  int
	SkippedNonIT  int
	FailedJobs    int
	FailedPages   int // search pages that could not be fetched
	Status        string
	Error         error
}

// NewScraperService creates the service. ctx is the app-wide base context: when it is
// cancelled (SIGINT/SIGTERM), all running scrapes are cancelled too, with cause
// ErrShuttingDown just as after Shutdown. runTimeout is the deadline of every run
// (0 = none).
func NewScraperService(ctx context.Context, storage storage.Storage, processor processor.JobProcessor, runTimeout time.Duration, opts ...Option) *ScraperService {
	// Not derived from ctx directly: its own cause (context.Canceled) would win over
	// ErrShuttingDown, because the signal context ends before Shutdown is called.
	base, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	workers := defaultProcessWorkers
	if l, ok := processor.(concurrencyLimiter); ok && l.Concurrency() > workers {
		workers = l.Concurrency()
	}
	s := &ScraperService{
		storage:    storage,
		processor:  processor,
		workers:    workers,
		base:       base,
		cancelBase: cancel,
		runTimeout: runTimeout,
		now:        time.Now,

		newJobsGrace: newJobsShutdownGrace,
		running:      make(map[string]*runCounters),
		starting:     make(map[string]bool),
		last:         make(map[string]RunStatus),
	}
	for _, opt := range opts {
		opt(s)
	}
	context.AfterFunc(ctx, s.stopBase)
	return s
}

// stopBase notes when the shutdown began (once) and cancels the base context.
func (s *ScraperService) stopBase() {
	now := time.Now()
	s.stoppedAt.CompareAndSwap(nil, &now)
	s.cancelBase(ErrShuttingDown)
}

// ExecuteScraping führt den Scraping-Workflow aus (page-by-page, skip known, parallel LLM).
// key names the scraper in its config (e.g. "jobsch"); only one run per key runs at a
// time. The run ends early when ctx or the service's base context is cancelled or the
// run timeout expires. Without doing any work it returns ErrShuttingDown after Shutdown,
// ErrAlreadyRunning while key runs and ErrMaintenanceRunning during maintenance.
func (s *ScraperService) ExecuteScraping(ctx context.Context, key string, scr scraper.Scraper, pages int) (result *ScrapingResult, err error) {
	ctx, counters, endRun, err := s.beginRun(ctx, key, pages)
	if err != nil {
		return &ScrapingResult{Status: StatusFailed, Error: err}, err
	}
	defer func() { endRun(result, err) }()
	defer recoverRun(counters, &result, &err) // runs first: a panic ends the run as failed
	return s.run(ctx, scr, pages, counters)
}

// StartScraping registers a run synchronously and executes it in the background, so the
// caller knows whether the run was accepted before it answers. Like ExecuteScraping it
// fails (with no wait func) with ErrShuttingDown, ErrAlreadyRunning or
// ErrMaintenanceRunning. Otherwise wait
// blocks until the run has ended and returns what ExecuteScraping would have returned;
// it may be called more than once.
func (s *ScraperService) StartScraping(ctx context.Context, key string, scr scraper.Scraper, pages int) (wait func() (*ScrapingResult, error), err error) {
	runCtx, counters, endRun, err := s.beginRun(ctx, key, pages)
	if err != nil {
		return nil, err
	}

	var (
		result *ScrapingResult
		runErr error
		done   = make(chan struct{})
	)
	go func() {
		defer close(done)
		defer func() { endRun(result, runErr) }()
		defer recoverRun(counters, &result, &runErr) // runs first: a panic ends the run as failed
		result, runErr = s.run(runCtx, scr, pages, counters)
	}()
	return func() (*ScrapingResult, error) {
		<-done
		return result, runErr
	}, nil
}
