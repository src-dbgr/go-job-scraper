package services

import (
	"context"
	"errors"
	"fmt"
	"job-scraper/internal/models"
	"job-scraper/internal/processor"
	"job-scraper/internal/scraper"
	"job-scraper/internal/storage"
	"sync"
	"sync/atomic"

	"github.com/rs/zerolog/log"
)

const defaultProcessWorkers = 3

// ErrShuttingDown is returned by ExecuteScraping once Shutdown has been called. It is
// also the context.Cause of runs cancelled by Shutdown, and the error of such a run
// wraps it (next to context.Canceled).
var ErrShuttingDown = errors.New("scraper service is shutting down")

// ScraperService kapselt die Scraping-Logik
type ScraperService struct {
	storage   storage.Storage
	processor processor.JobProcessor
	workers   int

	// base is the app-wide context; every run is cancelled when it ends or Shutdown is called.
	base       context.Context
	cancelBase context.CancelCauseFunc

	mu      sync.Mutex
	closing bool
	runs    sync.WaitGroup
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
// ErrShuttingDown just as after Shutdown.
func NewScraperService(ctx context.Context, storage storage.Storage, processor processor.JobProcessor) *ScraperService {
	// Not derived from ctx directly: its own cause (context.Canceled) would win over
	// ErrShuttingDown, because the signal context ends before Shutdown is called.
	base, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	context.AfterFunc(ctx, func() { cancel(ErrShuttingDown) })
	return &ScraperService{
		storage:    storage,
		processor:  processor,
		workers:    defaultProcessWorkers,
		base:       base,
		cancelBase: cancel,
	}
}

// beginRun registers a run and returns its context, which ends when ctx or the base
// context ends; in the latter case it carries the base context's cause (ErrShuttingDown
// after Shutdown). The returned func must be called when the run is over.
func (s *ScraperService) beginRun(ctx context.Context) (context.Context, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return nil, nil, ErrShuttingDown
	}
	s.runs.Add(1)
	runCtx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(s.base, func() { cancel(context.Cause(s.base)) })
	return runCtx, func() {
		stop()
		cancel(nil)
		s.runs.Done()
	}, nil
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
	if cause := context.Cause(ctx); cause != nil && cause != err {
		err = fmt.Errorf("%w: %w", err, cause)
	}
	result.Status = "Cancelled"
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
// The run ends early when ctx or the service's base context is cancelled; after Shutdown
// it returns ErrShuttingDown without doing any work.
func (s *ScraperService) ExecuteScraping(ctx context.Context, scr scraper.Scraper, pages int) (*ScrapingResult, error) {
	ctx, endRun, err := s.beginRun(ctx)
	if err != nil {
		return &ScrapingResult{Status: "Failed", Error: err}, err
	}
	defer endRun()
	return s.run(ctx, scr, pages)
}

// StartScraping registers a run synchronously and executes it in the background, so the
// caller knows whether the run was accepted before it answers. It returns ErrShuttingDown
// (and no wait func) once Shutdown has been called. Otherwise wait blocks until the run
// has ended and returns what ExecuteScraping would have returned; it may be called more
// than once. The run ends early when ctx or the service's base context is cancelled.
func (s *ScraperService) StartScraping(ctx context.Context, scr scraper.Scraper, pages int) (wait func() (*ScrapingResult, error), err error) {
	runCtx, endRun, err := s.beginRun(ctx)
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
		defer endRun()
		result, runErr = s.run(runCtx, scr, pages)
	}()
	return func() (*ScrapingResult, error) {
		<-done
		return result, runErr
	}, nil
}

// run executes a run registered by beginRun; ctx is the run's context.
func (s *ScraperService) run(ctx context.Context, scr scraper.Scraper, pages int) (*ScrapingResult, error) {
	result := &ScrapingResult{Status: "Running"}

	existingURLs, err := s.storage.GetExistingURLs(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return runCancelled(ctx, result)
		}
		log.Error().Err(err).Msg("Failed to fetch existing URLs")
		result.Status = "Failed"
		result.Error = err
		return result, err
	}

	var (
		mu              sync.Mutex
		processedAtomic int64
		totalAtomic     int64
	)

	processOne := func(job models.Job) {
		if err := s.processJob(ctx, job, existingURLs, &mu, &processedAtomic); err != nil {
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

		cancelled := func() (*ScrapingResult, error) {
			close(jobsCh)
			wg.Wait()
			result.TotalJobs = int(atomic.LoadInt64(&totalAtomic))
			result.ProcessedJobs = int(atomic.LoadInt64(&processedAtomic))
			return runCancelled(ctx, result)
		}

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
			if pageErr != nil {
				log.Error().Err(pageErr).Int("page", page).Msg("Failed to scrape page")
				continue
			}
			if hitCount == 0 {
				log.Info().Int("page", page).Msg("Empty search page, stopping pagination")
				break
			}
			atomic.AddInt64(&totalAtomic, int64(len(pageJobs)))
			for _, job := range pageJobs {
				// Workers stop on cancel, so a plain send could block forever.
				select {
				case jobsCh <- job:
				case <-ctx.Done():
					return cancelled()
				}
			}
		}

		close(jobsCh)
		wg.Wait()
		result.TotalJobs = int(atomic.LoadInt64(&totalAtomic))
		result.ProcessedJobs = int(atomic.LoadInt64(&processedAtomic))
		// Workers drop queued jobs on cancel, and a failed last page only logs.
		if ctx.Err() != nil {
			return runCancelled(ctx, result)
		}
		result.Status = "Completed"
		return result, nil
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
	if err != nil {
		if ctx.Err() != nil {
			return runCancelled(ctx, result)
		}
		log.Error().Err(err).Msg("Failed to scrape jobs")
		result.Status = "Failed"
		result.Error = err
		return result, err
	}
	result.TotalJobs = len(jobs)
	for _, job := range jobs {
		select {
		case <-ctx.Done():
			result.ProcessedJobs = int(atomic.LoadInt64(&processedAtomic))
			return runCancelled(ctx, result)
		default:
			processOne(job)
		}
	}
	result.ProcessedJobs = int(atomic.LoadInt64(&processedAtomic))
	if ctx.Err() != nil {
		return runCancelled(ctx, result)
	}
	result.Status = "Completed"
	return result, nil
}

func (s *ScraperService) processJob(
	ctx context.Context,
	job models.Job,
	existingURLs map[string]bool,
	mu *sync.Mutex,
	processed *int64,
) error {
	mu.Lock()
	if existingURLs[job.URL] {
		mu.Unlock()
		log.Info().Str("job_url", job.URL).Msg("Job already exists, skipping processing")
		return nil
	}
	mu.Unlock()

	processedJob, err := s.processor.Process(ctx, job)
	if err != nil {
		return err
	}

	if err := s.storage.SaveJob(ctx, processedJob); err != nil {
		return err
	}

	mu.Lock()
	existingURLs[job.URL] = true
	mu.Unlock()
	atomic.AddInt64(processed, 1)

	log.Info().
		Str("job_url", processedJob.URL).
		Str("job_title", processedJob.Title).
		Msg("Successfully processed and saved job")

	return nil
}
