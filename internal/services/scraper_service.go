package services

import (
	"context"
	"errors"
	"fmt"
	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/models"
	"job-scraper/internal/processor"
	"job-scraper/internal/scraper"
	"job-scraper/internal/storage"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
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
	TotalJobs    int        `json:"total_jobs"`
	Saved        int        `json:"saved"`          // processed and saved
	SkippedKnown int        `json:"skipped_known"`  // already stored, not processed again
	SkippedNonIT int        `json:"skipped_non_it"` // skipped as not relevant (non-IT, apprenticeship, ...)
	Failed       int        `json:"failed"`         // detail fetch, LLM or storage error, or a panic
	StartedAt    time.Time  `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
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
	last    map[string]RunStatus    // last run per key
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

// ScrapingResult repräsentiert das Ergebnis eines Scraping-Durchlaufs
type ScrapingResult struct {
	TotalJobs     int // jobs found
	ProcessedJobs int // jobs processed and saved
	SkippedKnown  int
	SkippedNonIT  int
	FailedJobs    int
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
	context.AfterFunc(ctx, func() { cancel(ErrShuttingDown) })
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
		running:    make(map[string]*runCounters),
		last:       make(map[string]RunStatus),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// beginRun registers a run of key and returns its context, which ends when ctx or the
// base context ends (then carrying the base context's cause, ErrShuttingDown after
// Shutdown) or after runTimeout, and its counters, which Statuses shows while the run is
// going on. It fails with ErrShuttingDown after Shutdown and with ErrAlreadyRunning
// while key runs. The returned func must be called with the run's outcome when the run
// is over; it records the outcome as the key's last status.
func (s *ScraperService) beginRun(ctx context.Context, key string, pages int) (context.Context, *runCounters, func(*ScrapingResult, error), error) {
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

// errorCategory maps the error of the run with context ctx to the coarse text shown in
// RunStatus. Cancellation and timeout are taken from ctx, not from err: a Mongo or HTTP
// timeout inside a live run also wraps context.DeadlineExceeded.
func errorCategory(ctx context.Context, err error) string {
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
		switch {
		case errors.Is(context.Cause(ctx), ErrShuttingDown):
			return "cancelled: shutdown"
		case errors.Is(ctxErr, context.DeadlineExceeded):
			return "timeout"
		default:
			return "cancelled"
		}
	}
	switch {
	case errors.Is(err, ErrStorage):
		return "storage error"
	case errors.Is(err, errAllJobsFailed):
		return "all jobs failed"
	case errors.Is(err, ErrTooManyJobsFailed):
		return "partial failure"
	}
	return "scrape failed"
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

// errRunPanicked is the error of a run that panicked.
var errRunPanicked = errors.New("scrape run panicked")

// Outcomes of a job, the result label of jobscraper_scraper_job_results_total.
const (
	resultSaved        = "saved"
	resultSkippedKnown = "skipped_known"
	resultSkippedNonIT = "skipped_non_it"
	resultFailed       = "failed"
)

// runCounters are the counters of one run. They are created by beginRun, so that
// Statuses can show them while the run is going on and recoverRun can still report them
// after a panic. As a scraper.RunObserver they count the hits a scraper does not return.
type runCounters struct {
	key           string  // the run's key, the scraper label of the job results metric
	threshold     float64 // see ScraperService.failureThreshold
	minJobs       int64   // see ScraperService.failureMinJobs
	checkFailures bool

	total        atomic.Int64 // jobs found
	saved        atomic.Int64 // jobs processed and saved
	skippedKnown atomic.Int64 // jobs already stored
	skippedNonIT atomic.Int64 // jobs the processor skipped as not relevant
	failed       atomic.Int64 // jobs lost to a fetch, LLM or storage error or a panic
	panics       atomic.Int64 // jobs whose processing panicked
}

// count adds one job with outcome result to n and to the job results metric.
func (c *runCounters) count(n *atomic.Int64, result string) {
	n.Add(1)
	domains.ScraperJobResults.WithLabelValues(c.key, result).Inc()
}

// KnownSkipped counts a hit the scraper did not fetch because it is already stored.
func (c *runCounters) KnownSkipped() {
	c.total.Add(1)
	c.count(&c.skippedKnown, resultSkippedKnown)
}

// FetchFailed counts a hit whose details the scraper could not fetch.
func (c *runCounters) FetchFailed() {
	c.total.Add(1)
	c.count(&c.failed, resultFailed)
}

// fillStatus copies the job counts into st.
func (c *runCounters) fillStatus(st *RunStatus) {
	// Outcomes first, total last: a job is added to total before its outcome, so the
	// outcomes never add up to more than total, even while the run is going on.
	st.Saved = int(c.saved.Load())
	st.SkippedKnown = int(c.skippedKnown.Load())
	st.SkippedNonIT = int(c.skippedNonIT.Load())
	st.Failed = int(c.failed.Load())
	st.TotalJobs = int(c.total.Load())
	st.Jobs = st.Saved
}

// fillResult copies the job counts into r.
func (c *runCounters) fillResult(r *ScrapingResult) {
	var st RunStatus
	c.fillStatus(&st)
	r.TotalJobs = st.TotalJobs
	r.ProcessedJobs = st.Saved
	r.SkippedKnown = st.SkippedKnown
	r.SkippedNonIT = st.SkippedNonIT
	r.FailedJobs = st.Failed
}

// failureErr returns an error wrapping ErrTooManyJobsFailed if jobs failed and either
// there are fewer relevant jobs (total - skipped_known - skipped_non_it) than minJobs or
// the share failed / relevant exceeds the threshold; errAllJobsFailed if, in the latter
// case, no job was saved. Otherwise nil.
func (c *runCounters) failureErr() error {
	failed := c.failed.Load()
	if !c.checkFailures || failed == 0 {
		return nil
	}
	relevant := c.total.Load() - c.skippedKnown.Load() - c.skippedNonIT.Load()
	if relevant < c.minJobs {
		return fmt.Errorf("%w: %d of %d jobs failed (fewer than %d jobs, no share judged)",
			ErrTooManyJobsFailed, failed, relevant, c.minJobs)
	}
	if float64(failed)/float64(relevant) <= c.threshold {
		return nil
	}
	sentinel := ErrTooManyJobsFailed
	if c.saved.Load() == 0 {
		sentinel = errAllJobsFailed
	}
	return fmt.Errorf("%w: %d of %d jobs failed (threshold %.0f%%)", sentinel, failed, relevant, c.threshold*100)
}

// finish sets the final state of result: Cancelled if ctx has ended, Failed with abortErr
// or, if jobs panicked, with errRunPanicked; then, if too many jobs failed (see
// failureErr), CompletedWithErrors (Failed if none was saved); Completed otherwise.
func (c *runCounters) finish(ctx context.Context, result *ScrapingResult, abortErr error) (*ScrapingResult, error) {
	c.fillResult(result)
	if ctx.Err() != nil {
		return runCancelled(ctx, result)
	}
	if n := c.panics.Load(); abortErr == nil && n > 0 {
		abortErr = fmt.Errorf("%w: processing of %d job(s)", errRunPanicked, n)
	}
	if abortErr != nil {
		result.Status = StatusFailed
		result.Error = abortErr
		return result, abortErr
	}
	if err := c.failureErr(); err != nil {
		result.Status = StatusCompletedWithErrors
		if errors.Is(err, errAllJobsFailed) {
			result.Status = StatusFailed
		}
		result.Error = err
		return result, err
	}
	result.Status = StatusCompleted
	return result, nil
}

// recordPanic logs a recovered panic with its stack and counts it in the scraper's
// error metric.
func recordPanic(scraperName string, r any, msg string, fields map[string]any) {
	log.Error().Fields(fields).Str("stack", string(debug.Stack())).Msgf("%s: %v", msg, r)
	domains.ScraperErrors.WithLabelValues(scraperName, "panic").Inc()
}

// recoverRun turns a panic of the run into a failed result with the counts reached so
// far; call it deferred.
func recoverRun(scraperName string, c *runCounters, result **ScrapingResult, err *error) {
	if r := recover(); r != nil {
		recordPanic(scraperName, r, "Scrape run panicked", nil)
		*err = fmt.Errorf("%w: %v", errRunPanicked, r)
		*result = &ScrapingResult{Status: StatusFailed, Error: *err}
		c.fillResult(*result)
	}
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

// runCancelled marks result as cancelled and returns the run's error. The error wraps
// ctx.Err() and, if it differs, context.Cause(ctx), so callers can tell a shutdown
// (errors.Is(err, ErrShuttingDown)) from their own cancellation.
func runCancelled(ctx context.Context, result *ScrapingResult) (*ScrapingResult, error) {
	err := ctx.Err()
	if cause := context.Cause(ctx); cause != nil && cause != err { //nolint:errorlint // identity check: is the cause a different error?
		err = fmt.Errorf("%w: %w", err, cause)
	}
	result.Status = StatusCancelled
	result.Error = err

	msg := "Scrape run cancelled"
	if errors.Is(err, ErrShuttingDown) {
		msg = "Scrape run cancelled by shutdown"
	}
	log.Info().Err(err).
		Int("total_jobs", result.TotalJobs).
		Int("processed_jobs", result.ProcessedJobs).
		Msg(msg)
	return result, err
}

// pageScraper can scrape one page at a time and skip known URLs before detail fetch.
type pageScraper interface {
	scraper.Scraper
	ScrapePage(ctx context.Context, page int, skipURLs map[string]bool) ([]models.Job, int, error)
}

// ExecuteScraping führt den Scraping-Workflow aus (page-by-page, skip known, parallel LLM).
// key names the scraper in its config (e.g. "jobsch"); only one run per key runs at a
// time. The run ends early when ctx or the service's base context is cancelled or the
// run timeout expires. Without doing any work it returns ErrShuttingDown after Shutdown
// and ErrAlreadyRunning while key runs.
func (s *ScraperService) ExecuteScraping(ctx context.Context, key string, scr scraper.Scraper, pages int) (result *ScrapingResult, err error) {
	ctx, counters, endRun, err := s.beginRun(ctx, key, pages)
	if err != nil {
		return &ScrapingResult{Status: StatusFailed, Error: err}, err
	}
	defer func() { endRun(result, err) }()
	defer recoverRun(scr.Name(), counters, &result, &err) // runs first: a panic ends the run as failed
	return s.run(ctx, scr, pages, counters)
}

// StartScraping registers a run synchronously and executes it in the background, so the
// caller knows whether the run was accepted before it answers. Like ExecuteScraping it
// fails (with no wait func) with ErrShuttingDown or ErrAlreadyRunning. Otherwise wait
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
		defer recoverRun(scr.Name(), counters, &result, &runErr) // runs first: a panic ends the run as failed
		result, runErr = s.run(runCtx, scr, pages, counters)
	}()
	return func() (*ScrapingResult, error) {
		<-done
		return result, runErr
	}, nil
}

// run executes a run registered by beginRun; ctx is the run's context, c its counters.
func (s *ScraperService) run(ctx context.Context, scr scraper.Scraper, pages int, c *runCounters) (*ScrapingResult, error) {
	result := &ScrapingResult{Status: StatusRunning}
	stats := &processor.RunStats{}
	ctx = processor.WithRunStats(ctx, stats)
	ctx = scraper.WithRunObserver(ctx, c)
	defer logLLMSummary(scr.Name(), time.Now(), c, stats)

	existingURLs, err := s.storage.GetExistingURLs(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return runCancelled(ctx, result)
		}
		log.Error().Err(err).Msg("Failed to fetch existing URLs")
		err = fmt.Errorf("%w: %w", ErrStorage, err)
		result.Status = StatusFailed
		result.Error = err
		return result, err
	}

	var mu sync.Mutex // guards existingURLs

	processOne := func(job models.Job) {
		// A panic in one job (e.g. in the processor) must not kill the worker or the
		// process; the run goes on but ends as failed (see runCounters.finish).
		defer func() {
			if r := recover(); r != nil {
				c.panics.Add(1)
				c.count(&c.failed, resultFailed)
				recordPanic(scr.Name(), r, "Processing job panicked", map[string]any{"job_url": job.URL})
			}
		}()
		s.processJob(ctx, job, existingURLs, &mu, c)
	}

	if ps, ok := scr.(pageScraper); ok && pages > 0 {
		jobsCh := make(chan models.Job, 64)
		var wg sync.WaitGroup
		workers := s.workers
		if workers < 1 {
			workers = 1
		}
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobsCh {
					select {
					case <-ctx.Done():
						return
					default:
						processOne(job)
					}
				}
			}()
		}

		var closeOnce sync.Once
		stopWorkers := func() {
			closeOnce.Do(func() { close(jobsCh) })
			wg.Wait()
		}
		// Also on a panic in ScrapePage: otherwise the workers would wait in range jobsCh
		// for good.
		defer stopWorkers()

		cancelled := func() (*ScrapingResult, error) {
			stopWorkers()
			return c.finish(ctx, result, nil)
		}

		var abortErr error // set when ScrapePage aborts the run
		for page := 1; page <= pages; page++ {
			if ctx.Err() != nil {
				return cancelled()
			}

			mu.Lock()
			skipSnapshot := make(map[string]bool, len(existingURLs))
			for u, v := range existingURLs {
				skipSnapshot[u] = v
			}
			mu.Unlock()

			pageJobs, hitCount, pageErr := ps.ScrapePage(ctx, page, skipSnapshot)
			if pageErr == nil && hitCount == 0 {
				log.Info().Int("page", page).Msg("Empty search page, stopping pagination")
				break
			}
			// Jobs returned along with an error were fetched fine: process them too.
			c.total.Add(int64(len(pageJobs)))
			for _, job := range pageJobs {
				// Workers stop on cancel, so a plain send could block forever.
				select {
				case jobsCh <- job:
				case <-ctx.Done():
					return cancelled()
				}
			}
			if pageErr != nil {
				log.Error().Err(pageErr).Int("page", page).Msg("Failed to scrape page")
				if errors.Is(pageErr, scraper.ErrAbortRun) {
					abortErr = pageErr
					break
				}
			}
		}

		stopWorkers()
		// Workers drop queued jobs on cancel, and a failed last page only logs.
		return c.finish(ctx, result, abortErr)
	}

	// Fallback: legacy full scrape then process
	var jobs []models.Job
	if pScraper, ok := scr.(interface {
		ScrapePages(ctx context.Context, pages int) ([]models.Job, error)
	}); ok && pages > 0 {
		jobs, err = pScraper.ScrapePages(ctx, pages)
	} else {
		jobs, err = scr.Scrape(ctx)
	}
	var abortErr error
	if err != nil {
		if ctx.Err() != nil {
			return runCancelled(ctx, result)
		}
		log.Error().Err(err).Msg("Failed to scrape jobs")
		if !errors.Is(err, scraper.ErrAbortRun) {
			result.Status = StatusFailed
			result.Error = err
			return result, err
		}
		abortErr = err // process the jobs fetched before the abort, then fail
	}
	c.total.Add(int64(len(jobs))) // hits the scraper did not return are counted already
	for _, job := range jobs {
		if ctx.Err() != nil {
			break
		}
		processOne(job)
	}
	return c.finish(ctx, result, abortErr)
}

// logLLMSummary logs the job counts and the LLM requests of a run that started at start.
func logLLMSummary(scraperName string, start time.Time, c *runCounters, stats *processor.RunStats) {
	st := stats.Snapshot()
	ev := log.Info().
		Str("scraper", scraperName).
		Dur("run_duration", time.Since(start)).
		Int64("jobs_found", c.total.Load()).
		Int64("jobs_saved", c.saved.Load()).
		Int("llm_requests", st.Requests).
		Int("llm_failed_requests", st.FailedRequests).
		Dur("llm_duration_total", st.Duration).
		Dur("llm_slot_wait_total", st.SlotWait).
		Int64("llm_prompt_tokens", st.PromptTokens).
		Int64("llm_completion_tokens", st.CompletionTokens)
	if st.Requests > 0 {
		ev = ev.Dur("llm_duration_mean", st.Duration/time.Duration(st.Requests))
	}
	if st.Duration > 0 {
		ev = ev.Float64("llm_completion_tokens_per_s", float64(st.CompletionTokens)/st.Duration.Seconds())
	}
	ev.Msg("Scrape run LLM summary")
}

// processJob processes and saves one job and counts its outcome in c.
func (s *ScraperService) processJob(
	ctx context.Context,
	job models.Job,
	existingURLs map[string]bool,
	mu *sync.Mutex,
	c *runCounters,
) {
	if isKnown(mu, existingURLs, job.URL) {
		c.count(&c.skippedKnown, resultSkippedKnown)
		log.Info().Str("job_url", job.URL).Msg("Job already exists, skipping processing")
		return
	}

	processedJob, err := s.processor.Process(ctx, job)
	if errors.Is(err, processor.ErrSkipped) {
		c.count(&c.skippedNonIT, resultSkippedNonIT)
		ev := log.Info().Str("job_url", job.URL)
		var skip *processor.SkipError
		if errors.As(err, &skip) {
			ev = ev.Str("source_title", skip.SourceTitle).Str("reason", skip.Reason)
		}
		ev.Msg("Job skipped as not relevant")
		return
	}
	if err == nil {
		err = s.storage.SaveJob(ctx, processedJob)
	}
	if err != nil {
		// A job dropped by the cancellation of the run is not a failure of that job.
		if ctx.Err() == nil {
			c.count(&c.failed, resultFailed)
		}
		log.Error().Err(err).Str("job_url", job.URL).Msg("Failed to process job")
		return
	}

	markKnown(mu, existingURLs, job.URL)
	c.count(&c.saved, resultSaved)

	log.Info().
		Str("job_url", processedJob.URL).
		Str("job_title", processedJob.Title).
		Msg("Successfully processed and saved job")
}

// isKnown reports under mu whether url is in urls.
func isKnown(mu *sync.Mutex, urls map[string]bool, url string) bool {
	mu.Lock()
	defer mu.Unlock()
	return urls[url]
}

// markKnown adds url to urls under mu.
func markKnown(mu *sync.Mutex, urls map[string]bool, url string) {
	mu.Lock()
	defer mu.Unlock()
	urls[url] = true
}
