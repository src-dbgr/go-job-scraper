package maintenance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"job-scraper/internal/models"
	"job-scraper/internal/parser"
	"job-scraper/internal/processor"
	"job-scraper/internal/scraper/jobsch"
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

// defaultPreviewLimit is the number of jobs a preview processes without --limit.
const defaultPreviewLimit = 5

// ReprocessOptions configure Reprocess.
type ReprocessOptions struct {
	DryRun bool // only count the candidates; no LLM call, nothing written
	// Preview processes the jobs with the LLM but writes nothing; it prints the field
	// changes per job. Without Limit it processes defaultPreviewLimit jobs.
	Preview bool
	// AllowEmpty lets an empty result value (empty string, 0, empty list, zero time)
	// replace a non-empty stored one; by default the stored value is kept.
	AllowEmpty bool
	Limit      int64     // at most this many sources, newest first; 0 = all
	Since      time.Time // only sources fetched at or after Since; zero = all
	Scraper    string    // only sources of this scraper key (e.g. jobsch); empty = all
}

// ReprocessResult sums up a reprocess run. The counts add up to Candidates.
type ReprocessResult struct {
	Candidates  int64
	Updated     int64 // processed again and written (in a preview: would be written)
	Unchanged   int64 // processed again, nothing to write
	NotRelevant int64 // left unchanged: the LLM now marks the job as not relevant
	Missing     int64 // left unchanged: job or source data no longer stored
	Failed      int64 // LLM, parse or storage error; the job is left unchanged
	NotDone     int64 // not processed because the run was interrupted
}

// ErrJobsFailed is returned by Normalize and Reprocess when at least one job failed.
var ErrJobsFailed = errors.New("some jobs failed")

// concurrencyLimiter is implemented by processors that limit their requests in flight.
type concurrencyLimiter interface {
	Concurrency() int
}

// keptFields are the job fields Reprocess never writes: the identity of the job and
// what the scrape runs and verify-listings observed about it (source, firstSeen,
// lastSeen, delistedAt), which the source data does not hold.
var keptFields = map[string]bool{
	"_id": true, "url": true, "link": true,
	"source": true, "firstSeen": true, "lastSeen": true, "lastSeenPage": true, "delistedAt": true,
}

// reprocessedFields are the job fields Reprocess writes: everything the processor
// derives from the source data. A field added to models.Job must be put here or in
// keptFields (a test enforces it); fields of the stored document outside both lists are
// never touched.
var reprocessedFields = []string{
	"title", "sourceTitle", "description", "company", "location", "employmentType",
	"postingDate", "expirationDate", "isActive", "jobCategories", "mustSkills",
	"optionalSkills", "salary", "yearsOfExperience", "educationLevel", "benefits",
	"companySize", "workCulture", "remote", "workModel", "languages",
	"salaryMin", "salaryMax", "salaryCurrency", "salaryPeriod", "salarySource",
}

// salaryFields are the structured salary fields: they are written together or not at
// all, so a new range never mixes with a bound of the old one.
var salaryFields = map[string]bool{
	"salaryMin": true, "salaryMax": true, "salaryCurrency": true, "salaryPeriod": true, "salarySource": true,
}

// jobFieldIndex maps the BSON name of each stored models.Job field to its index.
var jobFieldIndex = func() map[string]int {
	t := reflect.TypeOf(models.Job{})
	idx := make(map[string]int, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("bson"), ","); name != "" && name != "-" {
			idx[name] = i
		}
	}
	return idx
}()

// fieldValue returns the value of the job field stored as name.
func fieldValue(job models.Job, name string) any {
	return reflect.ValueOf(job).Field(jobFieldIndex[name]).Interface()
}

// isEmpty reports whether v is an empty value: "", 0, an empty list or the zero time.
// A bool is never empty: false is a real answer.
func isEmpty(v any) bool {
	switch x := v.(type) {
	case string:
		return x == ""
	case int:
		return x == 0
	case []string:
		return len(x) == 0
	case time.Time:
		return x.IsZero()
	}
	return false
}

// sameValue compares two values of one job field; nil and empty lists are equal, times
// are compared at the millisecond precision MongoDB stores.
func sameValue(a, b any) bool {
	switch x := a.(type) {
	case []string:
		y, _ := b.([]string)
		return slices.Equal(x, y)
	case time.Time:
		y, _ := b.(time.Time)
		return x.Truncate(time.Millisecond).Equal(y.Truncate(time.Millisecond))
	}
	return a == b
}

// reprocessChanges returns the fields of reprocessedFields that differ between the
// stored job and the new result. Unless allowEmpty, a result value that may only be a
// default is not written; kept lists those fields:
//   - an empty value (see isEmpty) does not replace a non-empty stored one;
//   - isActive only counts if the source data has is_active (sourceIsActive): otherwise
//     false is just the LLM's guess;
//   - remote only counts with a work model: without one, false means "not stated".
//
// The structured salary fields are one group (see salaryGroupChanges).
func reprocessChanges(stored, result models.Job, allowEmpty, sourceIsActive bool) (changes []fieldChange, kept []string) {
	textChanged := false
	for _, name := range reprocessedFields {
		if salaryFields[name] {
			continue
		}
		before, after := fieldValue(stored, name), fieldValue(result, name)
		if sameValue(before, after) {
			continue
		}
		if !allowEmpty && ((isEmpty(after) && !isEmpty(before)) ||
			(name == "isActive" && !sourceIsActive) ||
			(name == "remote" && result.WorkModel == "")) {
			kept = append(kept, name)
			continue
		}
		textChanged = textChanged || name == "salary"
		changes = append(changes, fieldChange{name, before, after})
	}
	group, groupKept := salaryGroupChanges(stored, result, textChanged, allowEmpty)
	return append(changes, group...), append(kept, groupKept...)
}

// salaryGroupChanges decides on the structured salary fields as one group, so a new
// range never mixes with a bound of the old one:
//   - a stored salary from the portal data (source) stays unless the result has one too;
//   - a result with a structured salary that differs from the stored one replaces it;
//   - a result without one clears the stored one (all five fields) if the salary text
//     changed (or with allowEmpty), else the stored one stays.
//
// A replacement always lists all five fields, changed or not; an empty value means the
// field is removed.
func salaryGroupChanges(stored, result models.Job, textChanged, allowEmpty bool) (changes []fieldChange, kept []string) {
	differs := []string{}
	for _, name := range reprocessedFields {
		if salaryFields[name] && !sameValue(fieldValue(stored, name), fieldValue(result, name)) {
			differs = append(differs, name)
		}
	}
	if len(differs) == 0 {
		return nil, nil
	}
	replace := false
	switch {
	case stored.SalarySource == parser.SalarySourcePortal && result.SalarySource != parser.SalarySourcePortal:
	case result.SalarySource != "":
		replace = true
	case stored.SalarySource != "" || stored.SalaryMin != 0 || stored.SalaryMax != 0:
		replace = textChanged || allowEmpty
	}
	if !replace {
		return nil, differs
	}
	for _, name := range reprocessedFields {
		if salaryFields[name] {
			changes = append(changes, fieldChange{name, fieldValue(stored, name), fieldValue(result, name)})
		}
	}
	return changes, nil
}

// jobOutcome is the result of reprocessing one job.
type jobOutcome int

const (
	outcomeUpdated jobOutcome = iota
	outcomeUnchanged
	outcomeNotRelevant
	outcomeMissing
	outcomeFailed
	outcomeNotDone
)

// reprocessRun is one Reprocess call.
type reprocessRun struct {
	store ReprocessStore
	proc  processor.JobProcessor
	opts  ReprocessOptions

	outMu sync.Mutex // guards out: workers print previews
	out   io.Writer
}

// Reprocess runs the stored source data of the selected jobs through proc again, the
// configured LLM processor with its request limit (concurrency) and metrics, and writes
// the fields in reprocessedFields that changed; _id, url, link and any other field of
// the stored document stay. Unless opts.AllowEmpty, an empty result value never
// replaces a non-empty stored one. Jobs the LLM now marks as not relevant, and failed
// jobs, are left unchanged. When ctx ends (SIGINT), no further job is started, jobs in
// flight are dropped and the jobs updated so far stay updated; the summary is printed
// in any case. A dry run only counts the candidates; a preview calls the LLM and prints
// the changes but writes nothing.
func Reprocess(ctx context.Context, store ReprocessStore, proc processor.JobProcessor, opts ReprocessOptions, out io.Writer) (ReprocessResult, error) {
	var res ReprocessResult
	if opts.Preview && opts.Limit == 0 {
		opts.Limit = defaultPreviewLimit
	}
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
	log.Info().Int64("candidates", res.Candidates).Int("workers", workers).Bool("preview", opts.Preview).
		Msg("Reprocessing jobs from stored source data")

	run := &reprocessRun{store: store, proc: proc, opts: opts, out: out}
	var counts [outcomeNotDone + 1]atomic.Int64
	var done atomic.Int64
	urlCh := make(chan string)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for url := range urlCh {
				outcome := run.one(ctx, url)
				counts[outcome].Add(1)
				if outcome == outcomeNotDone {
					continue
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

	res.Updated = counts[outcomeUpdated].Load()
	res.Unchanged = counts[outcomeUnchanged].Load()
	res.NotRelevant = counts[outcomeNotRelevant].Load()
	res.Missing = counts[outcomeMissing].Load()
	res.Failed = counts[outcomeFailed].Load()
	res.NotDone = res.Candidates - res.Updated - res.Unchanged - res.NotRelevant - res.Missing - res.Failed
	logReprocessSummary(res, opts.Preview, start, stats)
	verb := "updated"
	if opts.Preview {
		verb = "would update (preview, nothing written)"
	}
	_, _ = fmt.Fprintf(out, "reprocess: %d selected, %d %s, %d unchanged, %d not relevant, %d missing, %d failed, %d not done\n",
		res.Candidates, res.Updated, verb, res.Unchanged, res.NotRelevant, res.Missing, res.Failed, res.NotDone)

	if err := ctx.Err(); err != nil {
		return res, err
	}
	if res.Failed > 0 {
		return res, fmt.Errorf("%w: %d of %d", ErrJobsFailed, res.Failed, res.Candidates)
	}
	return res, nil
}

// one processes the stored source of url again and updates its job.
func (r *reprocessRun) one(ctx context.Context, url string) (outcome jobOutcome) {
	if ctx.Err() != nil {
		return outcomeNotDone
	}
	defer func() {
		if p := recover(); p != nil {
			log.Error().Interface("panic", p).Str("job_url", url).Msg("Reprocessing job panicked")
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

	src, err := r.store.GetJobSource(ctx, url)
	if err != nil {
		return failed(err, "Failed to read job source")
	}
	job, err := r.store.GetJobByURL(ctx, url)
	if err != nil {
		return failed(err, "Failed to read job")
	}
	if src == nil || job == nil {
		log.Warn().Str("job_url", url).Bool("source_found", src != nil).Bool("job_found", job != nil).
			Msg("Job or source data no longer stored, skipping")
		return outcomeMissing
	}

	link := job.Link
	if link == "" {
		link = src.Link
	}
	// The processor gets the same compact input as during a scrape.
	input := models.Job{ID: job.ID, URL: job.URL, Link: link, Description: string(jobsch.CompactDetail([]byte(src.Data)))}
	result, err := r.proc.Process(ctx, input)
	if errors.Is(err, processor.ErrSkipped) {
		log.Info().Err(err).Str("job_url", url).Msg("LLM marked the job as not relevant now; left unchanged")
		return outcomeNotRelevant
	}
	if err != nil {
		return failed(err, "Failed to reprocess job")
	}

	changes, kept := reprocessChanges(*job, result, r.opts.AllowEmpty, hasIsActive(src.Data))
	if len(kept) > 0 {
		log.Debug().Str("job_url", url).Strs("fields", kept).
			Msg("Kept stored values the new result leaves empty (use --allow-empty to clear them)")
	}
	if len(changes) == 0 {
		log.Info().Str("job_url", url).Msg("Reprocessed job, nothing changed")
		return outcomeUnchanged
	}
	if r.opts.Preview {
		r.printChanges(*job, changes)
		return outcomeUpdated
	}

	set := make(bson.D, 0, len(changes))
	names := make([]string, 0, len(changes))
	var match bson.D
	for _, c := range changes {
		value := c.after
		if salaryFields[c.field] {
			if isEmpty(value) {
				value = nil // removed ($unset)
			}
			if c.field == fieldSalarySource {
				// Optimistic: a normalize run may have derived a salary meanwhile; the
				// group must not mix with it.
				match = bson.D{unchangedSince(fieldSalarySource, job.SalarySource)}
			}
		}
		set = append(set, bson.E{Key: c.field, Value: value})
		names = append(names, c.field)
	}
	matched, err := r.store.UpdateJobFields(ctx, job.ID, match, set)
	if err != nil {
		return failed(err, "Failed to update reprocessed job")
	}
	if !matched {
		log.Warn().Str("job_url", url).Msg("Job deleted or its salary changed meanwhile, skipping; run reprocess again")
		return outcomeMissing
	}
	log.Debug().Str("job_url", url).Strs("changed_fields", names).Msg("Wrote reprocessed fields")
	log.Info().Str("job_url", url).Str("job_title", result.Title).Int("changed_fields", len(names)).Msg("Reprocessed job")
	return outcomeUpdated
}

// hasIsActive reports whether the JobCloud source data states is_active (true or false).
func hasIsActive(data string) bool {
	var src struct {
		IsActive *bool `json:"is_active"`
	}
	return json.Unmarshal([]byte(data), &src) == nil && src.IsActive != nil
}

// maxPreviewValueRunes caps a value in the preview output (descriptions are long).
const maxPreviewValueRunes = 120

// printChanges prints the field changes of one job as one block.
func (r *reprocessRun) printChanges(job models.Job, changes []fieldChange) {
	var b bytes.Buffer
	_, _ = fmt.Fprintf(&b, "%s %s\n", job.ID.Hex(), job.URL)
	for _, c := range changes {
		_, _ = fmt.Fprintf(&b, "  %s: %s -> %s\n", c.field, previewValue(c.before), previewValue(c.after))
	}
	r.outMu.Lock()
	defer r.outMu.Unlock()
	_, _ = r.out.Write(b.Bytes())
}

func previewValue(v any) string {
	var s string
	switch x := v.(type) {
	case time.Time:
		if x.IsZero() {
			return `""`
		}
		s = x.Format(time.DateOnly)
	case string:
		s = fmt.Sprintf("%q", x)
	default:
		s = fmt.Sprintf("%v", x)
	}
	if utf8.RuneCountInString(s) > maxPreviewValueRunes {
		s = string([]rune(s)[:maxPreviewValueRunes]) + "…"
	}
	return s
}

func logReprocessSummary(res ReprocessResult, preview bool, start time.Time, stats *processor.RunStats) {
	st := stats.Snapshot()
	ev := log.Info().
		Bool("preview", preview).
		Int64("candidates", res.Candidates).
		Int64("updated", res.Updated).
		Int64("unchanged", res.Unchanged).
		Int64("skipped_not_relevant", res.NotRelevant).
		Int64("skipped_missing", res.Missing).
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
