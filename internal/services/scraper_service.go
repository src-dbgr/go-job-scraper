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

// Run states as reported in ScrapingResult.Status and RunStatus.Status.
const (
	StatusRunning   = "Running"
	StatusCompleted = "Completed"
	StatusFailed    = "Failed"
	StatusCancelled = "Cancelled"
)

// RunStatus is the state of the last run of a scraper, scheduled or API-triggered. It
// stays available after the run has ended, until the next run of that scraper.
type RunStatus struct {
	Name string `json:"name"`
	// Status is Running, Completed, Failed or Cancelled.
	Status     string     `json:"status"`
	Pages      int        `json:"pages"`
	Jobs       int        `json:"jobs"`       // jobs processed and saved
	TotalJobs  int        `json:"total_jobs"` // jobs found
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Error is a coarse category ("storage error", "scrape failed", "cancelled: shutdown",
	// "cancelled", "timeout"); the details are only logged.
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

	mu      sync.Mutex
	closing bool
	runs    sync.WaitGroup
	running map[string]struct{}  // keys of the runs in progress
	last    map[string]RunStatus // last run per key
}

// ScrapingResult repräsentiert das Ergebnis eines Scraping-Durchlaufs
type ScrapingResult struct {
	TotalJobs     int
	ProcessedJobs int
	Status        string
	Error         error
}

// NewScraperService creates the service. ctx is the app-wide base context: when it is
// cancelled (SIGINT/SIGTERM), all running scrapes are cancelled too, with cause
// ErrShuttingDown just as after Shutdown. runTimeout is the deadline of every run
// (0 = none).
func NewScraperService(ctx context.Context, storage storage.Storage, processor processor.JobProcessor, runTimeout time.Duration) *ScraperService {
	// Not derived from ctx directly: its own cause (context.Canceled) would win over
	// ErrShuttingDown, because the signal context ends before Shutdown is called.
	base, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	context.AfterFunc(ctx, func() { cancel(ErrShuttingDown) })
	workers := defaultProcessWorkers
	if l, ok := processor.(concurrencyLimiter); ok && l.Concurrency() > workers {
		workers = l.Concurrency()
	}
	return &ScraperService{
		storage:    storage,
		processor:  processor,
		workers:    workers,
		base:       base,
		cancelBase: cancel,
		runTimeout: runTimeout,
		running:    make(map[string]struct{}),
		last:       make(map[string]RunStatus),
	}
}

// beginRun registers a run of key and returns its context, which ends when ctx or the
// base context ends (then carrying the base context's cause, ErrShuttingDown after
// Shutdown) or after runTimeout. It fails with ErrShuttingDown after Shutdown and with
// ErrAlreadyRunning while key runs. The returned func must be called with the run's
// outcome when the run is over; it records the outcome as the key's last status.
func (s *ScraperService) beginRun(ctx context.Context, key string, pages int) (context.Context, func(*ScrapingResult, error), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// base ends on SIGINT/SIGTERM before Shutdown sets closing.
	if s.closing || s.base.Err() != nil {
		return nil, nil, ErrShuttingDown
	}
	if _, busy := s.running[key]; busy {
		return nil, nil, ErrAlreadyRunning
	}
	s.running[key] = struct{}{}
	status := RunStatus{Name: key, Status: StatusRunning, Pages: pages, StartedAt: time.Now().UTC()}
	s.last[key] = status
	s.runs.Add(1)

	runCtx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(s.base, func() { cancel(context.Cause(s.base)) })
	ctx, cancelTimeout := runCtx, context.CancelFunc(func() {})
	if s.runTimeout > 0 {
		ctx, cancelTimeout = context.WithTimeout(runCtx, s.runTimeout)
	}
	return ctx, func(result *ScrapingResult, err error) {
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
			status.Jobs = result.ProcessedJobs
			status.TotalJobs = result.TotalJobs
		}
		if err != nil {
			status.Error = category
			if status.Status == StatusRunning {
				status.Status = StatusFailed
			}
		}
		domains.ScraperRunDuration.WithLabelValues(key, strings.ToLower(status.Status)).
			Observe(finished.Sub(status.StartedAt).Seconds())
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
	if errors.Is(err, ErrStorage) {
		return "storage error"
	}
	return "scrape failed"
}

// errRunPanicked is the error of a run that panicked.
var errRunPanicked = errors.New("scrape run panicked")

// runCounters are the counters of one run. They are created outside the run, so that
// recoverRun can still report them after a panic.
type runCounters struct {
	total     atomic.Int64 // jobs found
	processed atomic.Int64 // jobs processed and saved
	panics    atomic.Int64 // jobs whose processing panicked
}

// finish sets the final state of result: Cancelled if ctx has ended, Failed with abortErr
// or, if jobs panicked, with errRunPanicked, Completed otherwise.
func (c *runCounters) finish(ctx context.Context, result *ScrapingResult, abortErr error) (*ScrapingResult, error) {
	result.TotalJobs = int(c.total.Load())
	result.ProcessedJobs = int(c.processed.Load())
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
		*result = &ScrapingResult{
			Status:        StatusFailed,
			Error:         *err,
			TotalJobs:     int(c.total.Load()),
			ProcessedJobs: int(c.processed.Load()),
		}
	}
}

// Statuses returns the last run of every key that has run, sorted by key.
func (s *ScraperService) Statuses() []RunStatus {
	s.mu.Lock()
	out := make([]RunStatus, 0, len(s.last))
	for _, st := range s.last {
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
	ctx, endRun, err := s.beginRun(ctx, key, pages)
	if err != nil {
		return &ScrapingResult{Status: StatusFailed, Error: err}, err
	}
	counters := &runCounters{}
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
	runCtx, endRun, err := s.beginRun(ctx, key, pages)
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
		counters := &runCounters{}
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
				recordPanic(scr.Name(), r, "Processing job panicked", map[string]any{"job_url": job.URL})
			}
		}()
		if err := s.processJob(ctx, job, existingURLs, &mu, &c.processed); err != nil {
			log.Error().Err(err).Str("job_url", job.URL).Msg("Failed to process job")
		}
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
	c.total.Store(int64(len(jobs)))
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
		Int64("jobs_saved", c.processed.Load()).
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

func (s *ScraperService) processJob(
	ctx context.Context,
	job models.Job,
	existingURLs map[string]bool,
	mu *sync.Mutex,
	processed *atomic.Int64,
) error {
	if isKnown(mu, existingURLs, job.URL) {
		log.Info().Str("job_url", job.URL).Msg("Job already exists, skipping processing")
		return nil
	}

	processedJob, err := s.processor.Process(ctx, job)
	if err != nil {
		return err
	}

	if err := s.storage.SaveJob(ctx, processedJob); err != nil {
		return err
	}

	markKnown(mu, existingURLs, job.URL)
	processed.Add(1)

	log.Info().
		Str("job_url", processedJob.URL).
		Str("job_title", processedJob.Title).
		Msg("Successfully processed and saved job")

	return nil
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
