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
	"time"

	"github.com/rs/zerolog/log"
)

// pageScraper can scrape one page at a time and skip known URLs before detail fetch.
type pageScraper interface {
	scraper.Scraper
	ScrapePage(ctx context.Context, page int, skipURLs map[string]bool) ([]models.Job, int, error)
}

// run executes a run registered by beginRun; ctx is the run's context, c its counters.
func (s *ScraperService) run(ctx context.Context, scr scraper.Scraper, pages int, c *runCounters) (*ScrapingResult, error) {
	result := &ScrapingResult{Status: StatusRunning}
	stats := &processor.RunStats{}
	ctx = processor.WithRunStats(ctx, stats)
	ctx = scraper.WithRunObserver(ctx, c)
	defer logLLMSummary(scr.Name(), time.Now(), c, stats)
	// Last: jobs found stored meanwhile by the workers (after stopWorkers below).
	defer func() { s.flushSeen(ctx, c, s.now(), 0) }()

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
				recordPanic(c.key, r, "Processing job panicked", map[string]any{"job_url": job.URL})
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
		var lastPageErr error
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

			pageAt := s.now()
			pageJobs, hitCount, pageErr := ps.ScrapePage(ctx, page, skipSnapshot)
			// One bulk update of lastSeen for the known hits of this page; no detail
			// fetch and no LLM call for them.
			s.flushSeen(ctx, c, pageAt, page)
			stampSeen(pageJobs, c.key, pageAt, page)
			c.countPage(ctx, hitCount, pageErr)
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
				lastPageErr = pageErr
				log.Error().Err(pageErr).Int("page", page).Msg("Failed to scrape page")
				if errors.Is(pageErr, scraper.ErrAbortRun) {
					abortErr = pageErr
					break
				}
			}
		}

		stopWorkers()
		if abortErr == nil {
			abortErr = c.pagesErr(lastPageErr) // no search page reached: the run failed
		}
		// Workers drop queued jobs on cancel, and a failed page next to fetched ones only
		// counts in failed_pages.
		return c.finish(ctx, result, abortErr)
	}

	// Fallback: legacy full scrape then process
	var jobs []models.Job
	scrapeAt := s.now()
	if pScraper, ok := scr.(interface {
		ScrapePages(ctx context.Context, pages int) ([]models.Job, error)
	}); ok && pages > 0 {
		jobs, err = pScraper.ScrapePages(ctx, pages)
	} else {
		jobs, err = scr.Scrape(ctx)
	}
	// ScrapePages hides on which page a hit was: lastSeenPage stays unknown (0).
	s.flushSeen(ctx, c, scrapeAt, 0)
	stampSeen(jobs, c.key, scrapeAt, 0)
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
		// Returned although stored (fallback path, or stored by an earlier page of this
		// run): still found, so its lastSeen moves on.
		c.count(&c.skippedKnown, resultSkippedKnown)
		c.seen.add(job.URL, job.LastSeenPage)
		log.Info().Str("job_url", job.URL).Msg("Job already exists, skipping processing")
		return
	}

	processedJob, err := s.processor.Process(ctx, job)
	// What the run observed, not what the LLM derived (see stampSeen).
	processedJob.Source, processedJob.FirstSeen, processedJob.LastSeen = job.Source, job.FirstSeen, job.LastSeen
	processedJob.LastSeenPage = job.LastSeenPage
	processedJob.DelistedAt = nil // a new job is listed; only verify-listings sets it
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
	if errors.Is(err, storage.ErrJobExists) {
		// Stored in the meantime (e.g. by another instance or by hand): counted as known
		// like a job skipped before processing; its stored source data stays.
		markKnown(mu, existingURLs, job.URL)
		c.count(&c.skippedKnown, resultSkippedKnown)
		c.seen.add(job.URL, job.LastSeenPage)
		log.Info().Str("job_url", job.URL).Msg("Job stored meanwhile, counted as known")
		return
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
	c.savedList.add(processedJob)
	s.saveSource(ctx, job, c.key)

	log.Info().
		Str("job_url", processedJob.URL).
		Str("job_title", processedJob.Title).
		Msg("Successfully processed and saved job")
}

// sourceSaveTimeout bounds saving the source data of a saved job.
const sourceSaveTimeout = 5 * time.Second

// saveSource stores the source data of a newly saved job under the scraper key, if the
// service keeps sources. It runs even if the run was cancelled right after the job was
// saved, so that job and source data stay together. A failure only logs: the job
// itself is saved, it just cannot be reprocessed from stored data.
func (s *ScraperService) saveSource(ctx context.Context, job models.Job, key string) {
	if s.sources == nil || (job.SourceData == "" && job.Description == "") {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sourceSaveTimeout)
	defer cancel()
	if err := s.sources.SaveJobSource(ctx, models.NewJobSource(job, key, time.Now())); err != nil {
		log.Warn().Err(err).Str("job_url", job.URL).Msg("Failed to save job source data; the job is saved")
	}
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
