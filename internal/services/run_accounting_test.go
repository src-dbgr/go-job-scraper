package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/models"
	"job-scraper/internal/processor"
	"job-scraper/internal/scraper"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// Job URLs of the accounting fakes end in their outcome: .../ok-1, .../nonit-1, ...
const (
	outcomeOK      = "ok"
	outcomeNonIT   = "nonit"
	outcomeFail    = "fail"
	outcomeKnown   = "known"   // already stored: the scraper skips it before fetching
	outcomeFetch   = "fetch"   // the scraper fails to fetch its details
	outcomeBlocked = "blocked" // processed fine, but only once the gate is closed
)

// knownStorage is a fakeStorage that already holds urls.
type knownStorage struct {
	fakeStorage
	urls []string
}

func (s *knownStorage) GetExistingURLs(context.Context) (map[string]bool, error) {
	m := make(map[string]bool, len(s.urls))
	for _, u := range s.urls {
		m[u] = true
	}
	return m, nil
}

// accountingScraper serves one page with one hit per outcome and reports, like the
// JobCloud scraper, the known and the unfetchable hits to the run's observer.
type accountingScraper struct{ outcomes []string }

func accountingURL(outcome string, i int) string {
	return fmt.Sprintf("https://example.test/acc/%s-%d", outcome, i)
}

func (a *accountingScraper) Name() string                                 { return "accounting" }
func (a *accountingScraper) Scrape(context.Context) ([]models.Job, error) { return nil, nil }
func (a *accountingScraper) ScrapePage(ctx context.Context, page int, skip map[string]bool) ([]models.Job, int, error) {
	if page > 1 {
		return nil, 0, nil
	}
	obs := scraper.RunObserverFrom(ctx)
	var jobs []models.Job
	for i, o := range a.outcomes {
		url := accountingURL(o, i)
		switch {
		case skip[url]:
			obs.KnownSkipped(url)
		case o == outcomeFetch:
			obs.FetchFailed()
		default:
			jobs = append(jobs, models.Job{URL: url})
		}
	}
	return jobs, len(a.outcomes), nil
}

// knownURLs returns the URLs of the known hits of outcomes.
func knownURLs(outcomes []string) []string {
	var urls []string
	for i, o := range outcomes {
		if o == outcomeKnown {
			urls = append(urls, accountingURL(o, i))
		}
	}
	return urls
}

// scriptedProcessor processes a job by the outcome in its URL. A blocked job waits for
// gate to be closed and signals blocked first.
type scriptedProcessor struct {
	gate    chan struct{}
	blocked chan struct{}
}

func (p *scriptedProcessor) Process(ctx context.Context, job models.Job) (models.Job, error) {
	switch {
	case strings.Contains(job.URL, "/"+outcomeNonIT+"-"):
		return job, &processor.SkipError{Reason: "LLM result has no title", SourceTitle: "Koch/Köchin EFZ"}
	case strings.Contains(job.URL, "/"+outcomeFail+"-"):
		return job, errors.New("LLM timeout")
	case strings.Contains(job.URL, "/"+outcomeBlocked+"-"):
		p.blocked <- struct{}{}
		select {
		case <-p.gate:
		case <-ctx.Done():
			return job, ctx.Err()
		}
	}
	job.Title = "Go Developer"
	return job, nil
}

func newScriptedProcessor() *scriptedProcessor {
	return &scriptedProcessor{gate: make(chan struct{}), blocked: make(chan struct{}, 1)}
}

func counts(st RunStatus) string {
	return fmt.Sprintf("total=%d saved=%d jobs=%d known=%d non_it=%d failed=%d",
		st.TotalJobs, st.Saved, st.Jobs, st.SkippedKnown, st.SkippedNonIT, st.Failed)
}

func TestStatusShowsCountsWhileRunning(t *testing.T) {
	outcomes := []string{outcomeOK, outcomeKnown, outcomeNonIT, outcomeFail, outcomeFetch, outcomeBlocked}
	proc := newScriptedProcessor()
	svc := NewScraperService(context.Background(), &knownStorage{urls: knownURLs(outcomes)}, proc, 0)

	wait, err := svc.StartScraping(context.Background(), "live", &accountingScraper{outcomes: outcomes}, 3)
	if err != nil {
		t.Fatalf("StartScraping: %v", err)
	}
	<-proc.blocked

	// Everything but the blocked job is done; the run is still going on.
	want := "total=6 saved=1 jobs=1 known=1 non_it=1 failed=2"
	deadline := time.Now().Add(2 * time.Second)
	for {
		st := svc.Statuses()[0]
		if st.Status != StatusRunning {
			t.Fatalf("status = %q while a job is still blocked", st.Status)
		}
		if sum := st.Saved + st.SkippedKnown + st.SkippedNonIT + st.Failed; sum > st.TotalJobs {
			t.Fatalf("outcomes add up to %d > total %d", sum, st.TotalJobs)
		}
		if counts(st) == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("live counts = %s, want %s", counts(st), want)
		}
		time.Sleep(5 * time.Millisecond)
	}

	close(proc.gate)
	res, err := wait()
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("without a threshold the run completes: %+v, %v", res, err)
	}
	if res.TotalJobs != 6 || res.ProcessedJobs != 2 || res.SkippedKnown != 1 || res.SkippedNonIT != 1 || res.FailedJobs != 2 {
		t.Errorf("result = %+v", res)
	}
	st := svc.Statuses()[0]
	if got := counts(st); got != "total=6 saved=2 jobs=2 known=1 non_it=1 failed=2" || st.FinishedAt == nil {
		t.Errorf("final status = %s, finished %v", got, st.FinishedAt)
	}

	// The JSON field names of the API.
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"jobs":2`, `"total_jobs":6`, `"saved":2`, `"skipped_known":1`, `"skipped_non_it":1`, `"failed":2`} {
		if !strings.Contains(string(raw), field) {
			t.Errorf("status JSON %s lacks %s", raw, field)
		}
	}
}

// syncBuffer is a bytes.Buffer safe for the concurrent writes of the workers.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// logLines returns the JSON log lines written while fn ran.
func logLines(t *testing.T, fn func()) []map[string]any {
	t.Helper()
	var buf syncBuffer
	oldLogger, oldLevel := log.Logger, zerolog.GlobalLevel()
	log.Logger = zerolog.New(&buf)
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	defer func() { log.Logger = oldLogger; zerolog.SetGlobalLevel(oldLevel) }()
	fn()

	buf.mu.Lock()
	defer buf.mu.Unlock()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.buf.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		lines = append(lines, m)
	}
	return lines
}

func TestNonITJobIsSkippedWithInfoLog(t *testing.T) {
	key := fmt.Sprintf("nonit-%d", runKeySeq.Add(1)) // collectors are process-global
	outcomes := []string{outcomeOK, outcomeNonIT}
	svc := NewScraperService(context.Background(), &fakeStorage{}, newScriptedProcessor(), 0, WithFailureThreshold(0, 1))

	var res *ScrapingResult
	var err error
	lines := logLines(t, func() {
		res, err = svc.ExecuteScraping(context.Background(), key, &accountingScraper{outcomes: outcomes}, 1)
	})
	// A skip is no failure, not even with threshold 0.
	if err != nil || res.Status != StatusCompleted || res.SkippedNonIT != 1 || res.FailedJobs != 0 {
		t.Fatalf("run: %+v, %v", res, err)
	}

	nonITURL := accountingURL(outcomeNonIT, 1)
	var skipped, finished int
	for _, l := range lines {
		if l["job_url"] == nonITURL {
			if l["level"] != "info" || l["message"] != "Job skipped as not relevant" {
				t.Errorf("log line for the non-IT job: %v", l)
			}
			if l["source_title"] != "Koch/Köchin EFZ" || l["reason"] != "LLM result has no title" {
				t.Errorf("skip line lacks title or reason: %v", l)
			}
			skipped++
		}
		if l["message"] == "Scrape run finished" {
			finished++
			if l["level"] != "info" || l["scraper"] != key || l["status"] != StatusCompleted ||
				l["total_jobs"] != 2.0 || l["saved"] != 1.0 || l["skipped_known"] != 0.0 ||
				l["skipped_non_it"] != 1.0 || l["failed"] != 0.0 {
				t.Errorf("run summary = %v", l)
			}
		}
	}
	if skipped != 1 || finished != 1 {
		t.Errorf("skip lines = %d, summary lines = %d, want 1 and 1", skipped, finished)
	}

	for result, want := range map[string]float64{"saved": 1, "skipped_non_it": 1, "failed": 0, "skipped_known": 0} {
		if got := testutil.ToFloat64(domains.ScraperJobResults.WithLabelValues(key, result)); got != want {
			t.Errorf("job_results_total{%s} = %v, want %v", result, got, want)
		}
	}
}

func TestFailureThresholdSetsEndState(t *testing.T) {
	ok, fail, nonIT, known, fetch := outcomeOK, outcomeFail, outcomeNonIT, outcomeKnown, outcomeFetch
	cases := []struct {
		name      string
		opts      []Option
		outcomes  []string
		status    string
		category  string
		wantErrIs error
	}{
		{"at the threshold", []Option{WithFailureThreshold(0.2, 1)}, []string{ok, ok, ok, ok, fail}, StatusCompleted, "", nil},
		{"known and non-IT do not count", []Option{WithFailureThreshold(0.2, 1)},
			[]string{ok, ok, ok, ok, fail, known, known, nonIT, nonIT}, StatusCompleted, "", nil},
		{"above the threshold", []Option{WithFailureThreshold(0.2, 1)}, []string{ok, ok, ok, fail, fetch},
			StatusCompletedWithErrors, "partial failure", ErrTooManyJobsFailed},
		{"nothing saved", []Option{WithFailureThreshold(0.2, 1)}, []string{fail, fetch, nonIT, known},
			StatusFailed, "all jobs failed", ErrTooManyJobsFailed},
		{"threshold 0", []Option{WithFailureThreshold(0, 1)}, []string{ok, ok, ok, ok, ok, ok, ok, ok, ok, fail},
			StatusCompletedWithErrors, "partial failure", ErrTooManyJobsFailed},
		{"threshold 1", []Option{WithFailureThreshold(1, 1)}, []string{fail, fail}, StatusCompleted, "", nil},
		{"only skips", []Option{WithFailureThreshold(0, 1)}, []string{known, nonIT}, StatusCompleted, "", nil},
		{"no threshold", nil, []string{fail, fail}, StatusCompleted, "", nil},
		// 40 hits, 39 already stored, 1 failed: 1 relevant job is too few to judge a share
		// (it would be 100% and "all jobs failed").
		{"40 hits, 39 known, 1 failed", []Option{WithFailureThreshold(0.2, 5)},
			append(repeat(known, 39), fail), StatusCompletedWithErrors, "partial failure", ErrTooManyJobsFailed},
		{"below min jobs, nothing saved", []Option{WithFailureThreshold(0.2, 5)}, []string{fail, fetch, nonIT, known},
			StatusCompletedWithErrors, "partial failure", ErrTooManyJobsFailed},
		{"below min jobs, no failure", []Option{WithFailureThreshold(0.2, 5)}, []string{ok, ok, known, nonIT},
			StatusCompleted, "", nil},
		{"at min jobs, share decides", []Option{WithFailureThreshold(0.2, 5)}, []string{ok, ok, ok, ok, fail, known},
			StatusCompleted, "", nil},
		{"at min jobs, all failed", []Option{WithFailureThreshold(0.2, 5)}, repeat(fail, 5),
			StatusFailed, "all jobs failed", ErrTooManyJobsFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := fmt.Sprintf("threshold-%d", runKeySeq.Add(1))
			svc := NewScraperService(context.Background(), &knownStorage{urls: knownURLs(tc.outcomes)},
				newScriptedProcessor(), 0, tc.opts...)

			res, err := svc.ExecuteScraping(context.Background(), key, &accountingScraper{outcomes: tc.outcomes}, 1)
			if res.Status != tc.status {
				t.Errorf("status = %q, want %q (err %v)", res.Status, tc.status, err)
			}
			if tc.wantErrIs == nil && err != nil {
				t.Errorf("err = %v, want nil", err)
			}
			if tc.wantErrIs != nil && (!errors.Is(err, tc.wantErrIs) || !errors.Is(res.Error, tc.wantErrIs)) {
				t.Errorf("err = %v, want %v", err, tc.wantErrIs)
			}
			st := svc.Statuses()[0]
			if st.Status != tc.status || st.Error != tc.category {
				t.Errorf("RunStatus = %q/%q, want %q/%q", st.Status, st.Error, tc.status, tc.category)
			}
			if got := runDurationCount(t, key, statusLabel(tc.status)); got != 1 {
				t.Errorf("run duration samples (%s) = %d, want 1", statusLabel(tc.status), got)
			}
		})
	}
	if statusLabel(StatusCompletedWithErrors) != "completed_with_errors" {
		t.Errorf("status label = %q", statusLabel(StatusCompletedWithErrors))
	}
}

// Abort, cancellation and timeout keep their end state and category, even when many
// jobs failed before.
func TestFailureThresholdKeepsAbortAndCancelCategories(t *testing.T) {
	// abortingPageScraper's jobs fail in a processor that always fails.
	svc := NewScraperService(context.Background(), &fakeStorage{}, failingProcessor{}, 0, WithFailureThreshold(0, 1))
	res, err := svc.ExecuteScraping(context.Background(), "abort", &abortingPageScraper{abortPage: 1}, 3)
	if !errors.Is(err, scraper.ErrAbortRun) || errors.Is(err, ErrTooManyJobsFailed) || res.Status != StatusFailed {
		t.Fatalf("abort: %+v, %v", res, err)
	}
	if st := svc.Statuses()[0]; st.Error != "scrape failed" || st.Failed != 2 {
		t.Errorf("abort status = %+v", st)
	}

	// A failed job, then the run is cancelled while the next one is blocked.
	outcomes := []string{outcomeFail, outcomeBlocked}
	for _, tc := range []struct {
		name     string
		cancel   func(svc *ScraperService, cancelRun context.CancelFunc)
		category string
	}{
		{"cancelled", func(_ *ScraperService, cancelRun context.CancelFunc) { cancelRun() }, "cancelled"},
		{"shutdown", func(svc *ScraperService, _ context.CancelFunc) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := svc.Shutdown(ctx); err != nil {
				t.Errorf("Shutdown: %v", err)
			}
		}, "cancelled: shutdown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proc := newScriptedProcessor()
			svc := NewScraperService(context.Background(), &fakeStorage{}, proc, 0, WithFailureThreshold(0, 1))
			ctx, cancelRun := context.WithCancel(context.Background())
			defer cancelRun()
			wait, err := svc.StartScraping(ctx, "cancel", &accountingScraper{outcomes: outcomes}, 1)
			if err != nil {
				t.Fatalf("StartScraping: %v", err)
			}
			<-proc.blocked
			// The failed job runs on another worker: wait until it is counted, so the
			// cancellation cannot drop it.
			waitForStatus(t, svc, func(st RunStatus) bool { return st.Failed == 1 })
			tc.cancel(svc, cancelRun)
			res, err := wait()
			if err == nil || errors.Is(err, ErrTooManyJobsFailed) || res.Status != StatusCancelled {
				t.Fatalf("%+v, %v", res, err)
			}
			st := svc.Statuses()[0]
			// The job dropped by the cancellation is no failure.
			if st.Status != StatusCancelled || st.Error != tc.category || st.Failed != 1 {
				t.Errorf("status = %+v", st)
			}
		})
	}

	svc = NewScraperService(context.Background(), &fakeStorage{}, newScriptedProcessor(), 50*time.Millisecond, WithFailureThreshold(0, 1))
	res, err = svc.ExecuteScraping(context.Background(), "timeout", &accountingScraper{outcomes: outcomes}, 1)
	if !errors.Is(err, context.DeadlineExceeded) || res.Status != StatusCancelled {
		t.Fatalf("timeout: %+v, %v", res, err)
	}
	if st := svc.Statuses()[0]; st.Error != "timeout" {
		t.Errorf("timeout status = %+v", st)
	}
}

// failingProcessor fails every job.
type failingProcessor struct{}

func (failingProcessor) Process(_ context.Context, job models.Job) (models.Job, error) {
	return job, errors.New("LLM down")
}

// The legacy path counts known jobs itself (the scraper does not skip them).
func TestFallbackPathCountsKnownJobs(t *testing.T) {
	st := &knownStorage{urls: []string{"https://example.test/legacy/0"}}
	svc := NewScraperService(context.Background(), st, quickProcessor{}, 0, WithFailureThreshold(0.2, 1))
	res, err := svc.ExecuteScraping(context.Background(), "legacy", &fakeLegacyScraper{n: 3}, 0)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("%+v, %v", res, err)
	}
	if got := counts(svc.Statuses()[0]); got != "total=3 saved=2 jobs=2 known=1 non_it=0 failed=0" {
		t.Errorf("counts = %s", got)
	}
}

// A panicking job counts as failed; the run still fails as before.
func TestPanickedJobCountsAsFailed(t *testing.T) {
	svc := NewScraperService(context.Background(), &fakeStorage{}, &sometimesPanickingProcessor{}, 0, WithFailureThreshold(1, 1))
	res, err := svc.ExecuteScraping(context.Background(), "panic-count", &abortingPageScraper{}, 1)
	if !errors.Is(err, errRunPanicked) || res.Status != StatusFailed {
		t.Fatalf("%+v, %v", res, err)
	}
	if res.FailedJobs != 1 || svc.Statuses()[0].Failed != 1 {
		t.Errorf("failed = %d / %d, want 1", res.FailedJobs, svc.Statuses()[0].Failed)
	}
}

// waitForStatus polls until the first status satisfies ok, or fails after 2s.
func waitForStatus(t *testing.T, svc *ScraperService, ok func(RunStatus) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		st := svc.Statuses()[0]
		if ok(st) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("status not reached: %+v", st)
		}
		time.Sleep(time.Millisecond)
	}
}

func repeat(outcome string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = outcome
	}
	return out
}
