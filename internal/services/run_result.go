package services

import (
	"context"
	"errors"
	"fmt"
	"job-scraper/internal/metrics/domains"
	"runtime/debug"
	"sync/atomic"

	"github.com/rs/zerolog/log"
)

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

	fetchedPages atomic.Int64 // search pages fetched (an empty page counts)
	failedPages  atomic.Int64 // search pages that could not be fetched

	seen seenURLs // stored jobs found again, whose lastSeen is still to be updated

	savedList savedJobs // jobs saved, for the new-jobs handler
}

// count adds one job with outcome result to n and to the job results metric.
func (c *runCounters) count(n *atomic.Int64, result string) {
	n.Add(1)
	domains.ScraperJobResults.WithLabelValues(c.key, result).Inc()
}

// KnownSkipped counts a hit the scraper did not fetch because it is already stored and
// keeps its URL for the next lastSeen update.
func (c *runCounters) KnownSkipped(url string) {
	c.total.Add(1)
	c.count(&c.skippedKnown, resultSkippedKnown)
	c.seen.addCurrent(url)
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
	st.FailedPages = int(c.failedPages.Load())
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
	r.FailedPages = st.FailedPages
}

// errNoSearchPage is wrapped by the error of a run in which no search page could be
// fetched (portal unreachable, 5xx after retries, ...): it found nothing because it
// reached nothing, so it fails ("scrape failed") instead of completing with 0 jobs.
var errNoSearchPage = errors.New("no search page could be fetched")

// countPage counts the outcome of one search page: failed if it returned an error
// without any hit (the search request itself failed), fetched otherwise. A page lost
// to the cancellation of the run is not counted.
func (c *runCounters) countPage(ctx context.Context, hitCount int, pageErr error) {
	switch {
	case pageErr == nil || hitCount > 0:
		c.fetchedPages.Add(1)
	case ctx.Err() == nil:
		c.failedPages.Add(1)
	}
}

// pagesErr returns an error wrapping errNoSearchPage and lastErr if search pages failed
// and none was fetched; otherwise nil. Single failed pages next to fetched ones only
// show in the failed_pages count.
func (c *runCounters) pagesErr(lastErr error) error {
	failed := c.failedPages.Load()
	if failed == 0 || c.fetchedPages.Load() > 0 {
		return nil
	}
	return fmt.Errorf("%w: %d search page(s) failed, last: %w", errNoSearchPage, failed, lastErr)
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
