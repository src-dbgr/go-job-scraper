package maintenance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/processor"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// ReprocessStore is the storage the reprocess command needs.
type ReprocessStore interface {
	// ListJobSourceURLs returns the URLs of the stored sources that match f.
	ListJobSourceURLs(ctx context.Context, f storage.SourceFilter) ([]string, error)
	// GetJobSource and GetJobByURL return nil, nil if nothing is stored under url.
	GetJobSource(ctx context.Context, url string) (*models.JobSource, error)
	GetJobByURL(ctx context.Context, url string) (*models.Job, error)
	UpdateJobFields(ctx context.Context, id primitive.ObjectID, match, set bson.D) (matched bool, err error)
}

// ReprocessOptions configure Reprocess.
type ReprocessOptions struct {
	DryRun  bool      // only count the candidates; no LLM call, nothing written
	Limit   int64     // at most this many sources, newest first; 0 = all
	Since   time.Time // only sources fetched at or after Since; zero = all
	Scraper string    // only sources of this scraper key (e.g. jobsch); empty = all
}

// ReprocessResult sums up a reprocess run. Candidates = OK + Skipped + Failed + NotDone.
type ReprocessResult struct {
	Candidates int64
	OK         int64 // processed again and updated
	Skipped    int64 // left unchanged: the LLM marked the job not relevant, or no job or source is stored
	Failed     int64 // LLM, parse or storage error; the job is left unchanged
	NotDone    int64 // not processed because the run was interrupted
}

// ErrJobsFailed is returned by Normalize and Reprocess when at least one job failed.
var ErrJobsFailed = errors.New("some jobs failed")

// concurrencyLimiter is implemented by processors that limit their requests in flight.
type concurrencyLimiter interface {
	Concurrency() int
}

// keptFields are the job fields Reprocess never overwrites: the identity of the job.
var keptFields = map[string]bool{"_id": true, "url": true, "link": true}

// structuredFields returns every stored field of job except keptFields, as a $set that
// replaces the processed result in full (also fields that are empty now).
func structuredFields(job models.Job) bson.D {
	v := reflect.ValueOf(job)
	t := v.Type()
	set := make(bson.D, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("bson"), ",")
		if name == "" || name == "-" || keptFields[name] {
			continue
		}
		set = append(set, bson.E{Key: name, Value: v.Field(i).Interface()})
	}
	return set
}

// jobOutcome is the result of reprocessing one job.
type jobOutcome int

const (
	outcomeOK jobOutcome = iota
	outcomeSkipped
	outcomeFailed
	outcomeNotDone
)

// Reprocess runs the stored source data of the selected jobs through proc again, the
// configured LLM processor with its request limit (concurrency) and metrics, and
// overwrites the structured fields of each job with the new result; _id, url and link
// stay. Jobs the LLM now marks as not relevant, and failed jobs, are left unchanged.
// When ctx ends (SIGINT), no further job is started, jobs in flight are dropped and
// the jobs updated so far stay updated; the summary is printed in any case. A dry run
// only counts the candidates.
func Reprocess(ctx context.Context, store ReprocessStore, proc processor.JobProcessor, opts ReprocessOptions, out io.Writer) (ReprocessResult, error) {
	var res ReprocessResult
	urls, err := store.ListJobSourceURLs(ctx, storage.SourceFilter{Source: opts.Scraper, Since: opts.Since, Limit: opts.Limit})
	if err != nil {
		return res, fmt.Errorf("list job sources: %w", err)
	}
	res.Candidates = int64(len(urls))
	if opts.DryRun {
		_, _ = fmt.Fprintf(out, "reprocess (dry run, no LLM calls): %d jobs with stored source data selected\n", res.Candidates)
		return res, nil
	}

	workers := 1
	if l, ok := proc.(concurrencyLimiter); ok && l.Concurrency() > 1 {
		workers = l.Concurrency()
	}
	stats := &processor.RunStats{}
	ctx = processor.WithRunStats(ctx, stats)
	start := time.Now()
	log.Info().Int64("candidates", res.Candidates).Int("workers", workers).Msg("Reprocessing jobs from stored source data")

	var ok, skipped, failed, done atomic.Int64
	urlCh := make(chan string)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for url := range urlCh {
				switch reprocessOne(ctx, store, proc, url) {
				case outcomeOK:
					ok.Add(1)
				case outcomeSkipped:
					skipped.Add(1)
				case outcomeFailed:
					failed.Add(1)
				case outcomeNotDone:
					continue // interrupted: not counted as done
				}
				log.Info().
					Int64("done", done.Add(1)).
					Int64("total", res.Candidates).
					Str("job_url", url).
					Msg("Reprocess progress")
			}
		}()
	}
feed:
	for _, url := range urls {
		select {
		case urlCh <- url:
		case <-ctx.Done():
			break feed
		}
	}
	close(urlCh)
	wg.Wait()

	res.OK, res.Skipped, res.Failed = ok.Load(), skipped.Load(), failed.Load()
	res.NotDone = res.Candidates - res.OK - res.Skipped - res.Failed
	logReprocessSummary(res, start, stats)
	_, _ = fmt.Fprintf(out, "reprocess: %d selected, %d updated, %d skipped, %d failed, %d not done\n",
		res.Candidates, res.OK, res.Skipped, res.Failed, res.NotDone)

	if err := ctx.Err(); err != nil {
		return res, err
	}
	if res.Failed > 0 {
		return res, fmt.Errorf("%w: %d of %d", ErrJobsFailed, res.Failed, res.Candidates)
	}
	return res, nil
}

// reprocessOne processes the stored source of url again and updates its job.
func reprocessOne(ctx context.Context, store ReprocessStore, proc processor.JobProcessor, url string) (outcome jobOutcome) {
	if ctx.Err() != nil {
		return outcomeNotDone
	}
	defer func() {
		if r := recover(); r != nil {
			log.Error().Interface("panic", r).Str("job_url", url).Msg("Reprocessing job panicked")
			outcome = outcomeFailed
		}
	}()
	// failed counts err as a failure unless the run was interrupted.
	failed := func(err error, msg string) jobOutcome {
		if ctx.Err() != nil {
			return outcomeNotDone
		}
		log.Error().Err(err).Str("job_url", url).Msg(msg)
		return outcomeFailed
	}

	src, err := store.GetJobSource(ctx, url)
	if err != nil {
		return failed(err, "Failed to read job source")
	}
	job, err := store.GetJobByURL(ctx, url)
	if err != nil {
		return failed(err, "Failed to read job")
	}
	if src == nil || job == nil {
		log.Warn().Str("job_url", url).Bool("source_found", src != nil).Bool("job_found", job != nil).
			Msg("Job or source data no longer stored, skipping")
		return outcomeSkipped
	}

	link := job.Link
	if link == "" {
		link = src.Link
	}
	result, err := proc.Process(ctx, models.Job{ID: job.ID, URL: job.URL, Link: link, Description: src.Data})
	if errors.Is(err, processor.ErrSkipped) {
		log.Info().Err(err).Str("job_url", url).Msg("LLM marked the job as not relevant now; left unchanged")
		return outcomeSkipped
	}
	if err != nil {
		return failed(err, "Failed to reprocess job")
	}
	matched, err := store.UpdateJobFields(ctx, job.ID, nil, structuredFields(result))
	if err != nil {
		return failed(err, "Failed to update reprocessed job")
	}
	if !matched {
		log.Warn().Str("job_url", url).Msg("Job deleted meanwhile, skipping")
		return outcomeSkipped
	}
	log.Info().Str("job_url", url).Str("job_title", result.Title).Msg("Reprocessed job")
	return outcomeOK
}

func logReprocessSummary(res ReprocessResult, start time.Time, stats *processor.RunStats) {
	st := stats.Snapshot()
	ev := log.Info().
		Int64("candidates", res.Candidates).
		Int64("updated", res.OK).
		Int64("skipped", res.Skipped).
		Int64("failed", res.Failed).
		Int64("not_done", res.NotDone).
		Dur("run_duration", time.Since(start)).
		Int("llm_requests", st.Requests).
		Int("llm_failed_requests", st.FailedRequests).
		Dur("llm_duration_total", st.Duration).
		Dur("llm_slot_wait_total", st.SlotWait).
		Int64("llm_prompt_tokens", st.PromptTokens).
		Int64("llm_completion_tokens", st.CompletionTokens)
	if st.Requests > 0 {
		ev = ev.Dur("llm_duration_mean", st.Duration/time.Duration(st.Requests))
	}
	ev.Msg("Reprocess finished")
}
