package services

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/models"
	"job-scraper/internal/scraper"
	"job-scraper/internal/storage"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// fakeStorage is an in-memory storage.Storage; only the methods used by ScraperService do work.
type fakeStorage struct{ saved atomic.Int64 }

func (f *fakeStorage) ListJobs(context.Context, storage.JobListOptions) ([]models.Job, int64, error) {
	return nil, 0, nil
}
func (f *fakeStorage) GetJobByID(context.Context, string) (*models.Job, error) { return nil, nil }
func (f *fakeStorage) GetJobCountByCategory(context.Context) (map[string]int, error) {
	return nil, nil
}
func (f *fakeStorage) GetTotalJobCount(context.Context) (int, error) { return 0, nil }
func (f *fakeStorage) GetExistingURLs(context.Context) (map[string]bool, error) {
	return map[string]bool{}, nil
}
func (f *fakeStorage) Close(context.Context) error { return nil }
func (f *fakeStorage) AggregateJobs(context.Context, mongo.Pipeline) ([]bson.M, error) {
	return nil, nil
}
func (f *fakeStorage) SaveJob(ctx context.Context, _ models.Job) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.saved.Add(1)
	return nil
}

// blockingProcessor blocks every job until ctx is cancelled, like a slow LLM call.
type blockingProcessor struct{ started chan struct{} }

func (p *blockingProcessor) Process(ctx context.Context, job models.Job) (models.Job, error) {
	select {
	case p.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return job, ctx.Err()
}

// fakePageScraper returns more jobs per page than the internal channel buffers,
// so the producer would block on a full channel once the workers stop.
type fakePageScraper struct{ perPage int }

func (f *fakePageScraper) Name() string                                 { return "fake" }
func (f *fakePageScraper) Scrape(context.Context) ([]models.Job, error) { return nil, nil }
func (f *fakePageScraper) ScrapePage(ctx context.Context, page int, _ map[string]bool) ([]models.Job, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	jobs := make([]models.Job, f.perPage)
	for i := range jobs {
		jobs[i] = models.Job{URL: fmt.Sprintf("https://example.test/%d/%d", page, i)}
	}
	return jobs, len(jobs), nil
}

func waitForGoroutines(t *testing.T, limit int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > limit {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			n := runtime.Stack(buf, true)
			t.Fatalf("goroutines leaked: %d > %d\n%s", runtime.NumGoroutine(), limit, buf[:n])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newTestService(ctx context.Context) (*ScraperService, *blockingProcessor) {
	proc := &blockingProcessor{started: make(chan struct{}, 1)}
	return NewScraperService(ctx, &fakeStorage{}, proc, 0), proc
}

func TestExecuteScrapingReturnsPromptlyOnCancel(t *testing.T) {
	before := runtime.NumGoroutine()

	svc, proc := newTestService(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := svc.ExecuteScraping(ctx, "k", &fakePageScraper{perPage: 500}, 3)
		done <- err
	}()

	<-proc.started
	cancel()
	start := time.Now()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
		if errors.Is(err, ErrShuttingDown) {
			t.Fatalf("caller cancel must not look like a shutdown: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("ExecuteScraping did not return within 1s after cancel")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("ExecuteScraping took %v after cancel", d)
	}
	waitForGoroutines(t, before)
}

func TestShutdownCancelsRunsAndRejectsNewOnes(t *testing.T) {
	before := runtime.NumGoroutine()

	svc, proc := newTestService(context.Background())

	type runResult struct {
		res *ScrapingResult
		err error
	}
	done := make(chan runResult, 1)
	go func() {
		// A run whose own ctx never ends (like an API-triggered run that outlives its request).
		res, err := svc.ExecuteScraping(context.WithoutCancel(context.Background()), "k", &fakePageScraper{perPage: 500}, 3)
		done <- runResult{res, err}
	}()
	<-proc.started

	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := svc.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	select {
	case r := <-done:
		if !errors.Is(r.err, context.Canceled) || !errors.Is(r.err, ErrShuttingDown) {
			t.Fatalf("want context.Canceled wrapping ErrShuttingDown, got %v", r.err)
		}
		if r.res.Status != "Cancelled" {
			t.Fatalf("want status Cancelled, got %q", r.res.Status)
		}
	case <-time.After(time.Second):
		t.Fatal("running scrape did not return after Shutdown")
	}

	if _, err := svc.ExecuteScraping(context.Background(), "k", &fakePageScraper{perPage: 1}, 1); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("want ErrShuttingDown after Shutdown, got %v", err)
	}
	waitForGoroutines(t, before)
}

func TestBaseContextCancelStopsRuns(t *testing.T) {
	base, cancelBase := context.WithCancel(context.Background())
	svc, proc := newTestService(base)

	done := make(chan error, 1)
	go func() {
		_, err := svc.ExecuteScraping(context.WithoutCancel(context.Background()), "k", &fakePageScraper{perPage: 500}, 3)
		done <- err
	}()
	<-proc.started
	cancelBase()

	select {
	case err := <-done:
		// The base context ends on SIGINT/SIGTERM, before Shutdown: that is a shutdown too.
		if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrShuttingDown) {
			t.Fatalf("want context.Canceled wrapping ErrShuttingDown, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not stop within 1s after the base context was cancelled")
	}
}

// stubbornProcessor ignores ctx and blocks until release is closed, like a call that
// does not honour cancellation.
type stubbornProcessor struct {
	started chan struct{}
	release chan struct{}
}

func (p *stubbornProcessor) Process(_ context.Context, job models.Job) (models.Job, error) {
	select {
	case p.started <- struct{}{}:
	default:
	}
	<-p.release
	return job, nil
}

func TestShutdownTimesOutOnRunIgnoringContext(t *testing.T) {
	before := runtime.NumGoroutine()

	proc := &stubbornProcessor{started: make(chan struct{}, 1), release: make(chan struct{})}
	svc := NewScraperService(context.Background(), &fakeStorage{}, proc, 0)

	done := make(chan error, 1)
	go func() {
		_, err := svc.ExecuteScraping(context.Background(), "k", &fakePageScraper{perPage: 500}, 3)
		done <- err
	}()
	<-proc.started

	const timeout = 100 * time.Millisecond
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	start := time.Now()
	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- svc.Shutdown(shutdownCtx) }()

	select {
	case err := <-shutdownErr:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want context.DeadlineExceeded, got %v", err)
		}
		if d := time.Since(start); d > timeout+time.Second {
			t.Fatalf("Shutdown took %v with a %v timeout", d, timeout)
		}
	case <-time.After(timeout + 2*time.Second):
		t.Fatal("Shutdown hung past its timeout")
	}

	// The run is still blocked; once released it ends as cancelled by shutdown.
	select {
	case err := <-done:
		t.Fatalf("run returned before release: %v", err)
	default:
	}
	close(proc.release)
	select {
	case err := <-done:
		if !errors.Is(err, ErrShuttingDown) {
			t.Fatalf("want ErrShuttingDown, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run did not return after release")
	}
	waitForGoroutines(t, before)
}

// quickProcessor returns after a short pause or when ctx ends.
type quickProcessor struct{}

func (quickProcessor) Process(ctx context.Context, job models.Job) (models.Job, error) {
	select {
	case <-time.After(time.Millisecond):
		return job, nil
	case <-ctx.Done():
		return job, ctx.Err()
	}
}

func TestConcurrentRunsAndShutdown(t *testing.T) {
	before := runtime.NumGoroutine()

	svc := NewScraperService(context.Background(), &fakeStorage{}, quickProcessor{}, 0)

	const runs = 50
	errs := make(chan error, runs)
	startGate := make(chan struct{})
	for i := 0; i < runs; i++ {
		go func() {
			<-startGate
			res, err := svc.ExecuteScraping(context.Background(), fmt.Sprint(i), &fakePageScraper{perPage: 20}, 5)
			if err == nil && res.Status != "Completed" {
				err = fmt.Errorf("nil error with status %q", res.Status)
			}
			errs <- err
		}()
	}

	close(startGate)
	time.Sleep(5 * time.Millisecond)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := svc.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	timeout := time.After(5 * time.Second)
	for i := 0; i < runs; i++ {
		select {
		case err := <-errs:
			// A run either completed before Shutdown, was rejected, or was cancelled by it.
			if err != nil && !errors.Is(err, ErrShuttingDown) {
				t.Errorf("unexpected run error: %v", err)
			}
		case <-timeout:
			t.Fatalf("only %d of %d runs returned", i, runs)
		}
	}
	waitForGoroutines(t, before)
}

// fakeLegacyScraper has no ScrapePage, so ExecuteScraping takes the fallback path.
type fakeLegacyScraper struct{ n int }

func (f *fakeLegacyScraper) Name() string { return "legacy" }
func (f *fakeLegacyScraper) Scrape(context.Context) ([]models.Job, error) {
	jobs := make([]models.Job, f.n)
	for i := range jobs {
		jobs[i] = models.Job{URL: fmt.Sprintf("https://example.test/legacy/%d", i)}
	}
	return jobs, nil
}

func TestFallbackPathReportsCancelled(t *testing.T) {
	svc, proc := newTestService(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type runResult struct {
		res *ScrapingResult
		err error
	}
	done := make(chan runResult, 1)
	go func() {
		res, err := svc.ExecuteScraping(ctx, "k", &fakeLegacyScraper{n: 10}, 0)
		done <- runResult{res, err}
	}()
	<-proc.started
	cancel()

	select {
	case r := <-done:
		if !errors.Is(r.err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", r.err)
		}
		if r.res.Status != "Cancelled" {
			t.Fatalf("want status Cancelled, got %q", r.res.Status)
		}
	case <-time.After(time.Second):
		t.Fatal("fallback run did not return within 1s after cancel")
	}
}

// blockingPageScraper blocks in ScrapePage until ctx ends, then returns ctx's error.
type blockingPageScraper struct{ started chan struct{} }

func (b *blockingPageScraper) Name() string                                 { return "blocking" }
func (b *blockingPageScraper) Scrape(context.Context) ([]models.Job, error) { return nil, nil }
func (b *blockingPageScraper) ScrapePage(ctx context.Context, _ int, _ map[string]bool) ([]models.Job, int, error) {
	close(b.started)
	<-ctx.Done()
	return nil, 0, ctx.Err()
}

func TestCancelDuringLastPageReportsCancelled(t *testing.T) {
	svc, _ := newTestService(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	scr := &blockingPageScraper{started: make(chan struct{})}
	type runResult struct {
		res *ScrapingResult
		err error
	}
	done := make(chan runResult, 1)
	go func() {
		res, err := svc.ExecuteScraping(ctx, "k", scr, 1)
		done <- runResult{res, err}
	}()
	<-scr.started
	cancel()

	select {
	case r := <-done:
		if !errors.Is(r.err, context.Canceled) || r.res.Status != "Cancelled" {
			t.Fatalf("want Cancelled with context.Canceled, got %q, %v", r.res.Status, r.err)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not return within 1s after cancel")
	}
}

func TestStartScrapingRunsInBackground(t *testing.T) {
	before := runtime.NumGoroutine()

	svc := NewScraperService(context.Background(), &fakeStorage{}, quickProcessor{}, 0)
	wait, err := svc.StartScraping(context.Background(), "k", &fakePageScraper{perPage: 3}, 2)
	if err != nil {
		t.Fatalf("StartScraping: %v", err)
	}
	res, err := wait()
	if err != nil || res.Status != "Completed" || res.ProcessedJobs != 6 {
		t.Fatalf("want Completed with 6 jobs, got %+v, %v", res, err)
	}
	// wait may be called again and returns the same result.
	if again, _ := wait(); again != res {
		t.Fatalf("second wait returned %+v, want %+v", again, res)
	}
	waitForGoroutines(t, before)
}

func TestStartScrapingShutdown(t *testing.T) {
	before := runtime.NumGoroutine()

	svc, proc := newTestService(context.Background())
	wait, err := svc.StartScraping(context.WithoutCancel(context.Background()), "k", &fakePageScraper{perPage: 500}, 3)
	if err != nil {
		t.Fatalf("StartScraping: %v", err)
	}
	<-proc.started

	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// Shutdown waits for the background run too.
	if err := svc.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	res, err := wait()
	if !errors.Is(err, ErrShuttingDown) || res.Status != "Cancelled" {
		t.Fatalf("want Cancelled with ErrShuttingDown, got %+v, %v", res, err)
	}

	wait, err = svc.StartScraping(context.Background(), "k", &fakePageScraper{perPage: 1}, 1)
	if !errors.Is(err, ErrShuttingDown) || wait != nil {
		t.Fatalf("want ErrShuttingDown and no wait func after Shutdown, got %v", err)
	}
	waitForGoroutines(t, before)
}

// failingStorage fails GetExistingURLs with a detailed error.
type failingStorage struct{ fakeStorage }

func (*failingStorage) GetExistingURLs(context.Context) (map[string]bool, error) {
	return nil, errors.New("dial tcp 10.0.0.7:27017: connection refused")
}

func TestOneRunPerKey(t *testing.T) {
	before := runtime.NumGoroutine()

	svc, proc := newTestService(context.Background())
	wait, err := svc.StartScraping(context.Background(), "a", &fakePageScraper{perPage: 500}, 3)
	if err != nil {
		t.Fatalf("StartScraping: %v", err)
	}
	<-proc.started

	if _, err := svc.StartScraping(context.Background(), "a", &fakePageScraper{perPage: 1}, 1); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("StartScraping same key: want ErrAlreadyRunning, got %v", err)
	}
	if _, err := svc.ExecuteScraping(context.Background(), "a", &fakePageScraper{perPage: 1}, 1); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("ExecuteScraping same key: want ErrAlreadyRunning, got %v", err)
	}
	// Another key runs in parallel.
	ctx, cancel := context.WithCancel(context.Background())
	otherDone := make(chan error, 1)
	go func() {
		_, err := svc.ExecuteScraping(ctx, "b", &fakePageScraper{perPage: 1}, 1)
		otherDone <- err
	}()
	cancel() // the blocking processor only returns on cancel
	if err := <-otherDone; errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("key b was blocked by key a: %v", err)
	}

	if st := svc.Statuses(); len(st) != 2 || st[0].Name != "a" || st[0].Status != StatusRunning || st[1].Name != "b" {
		t.Fatalf("statuses = %+v", st)
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), time.Second)
	defer cancelShutdown()
	if err := svc.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, err := wait(); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("wait after shutdown: want ErrShuttingDown, got %v", err)
	}
	st := svc.Statuses()[0]
	if st.Status != StatusCancelled || st.Error != "cancelled: shutdown" || st.FinishedAt == nil {
		t.Fatalf("status after shutdown = %+v", st)
	}
	waitForGoroutines(t, before)
}

func TestRunTimeoutFreesKey(t *testing.T) {
	proc := &blockingProcessor{started: make(chan struct{}, 1)}
	svc := NewScraperService(context.Background(), &fakeStorage{}, proc, 50*time.Millisecond)

	start := time.Now()
	res, err := svc.ExecuteScraping(context.Background(), "a", &fakePageScraper{perPage: 5}, 1)
	if !errors.Is(err, context.DeadlineExceeded) || res.Status != StatusCancelled {
		t.Fatalf("want Cancelled with DeadlineExceeded, got %+v, %v", res, err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("run took %v with a 50ms timeout", d)
	}
	if st := svc.Statuses()[0]; st.Error != "timeout" {
		t.Fatalf("want error category timeout, got %+v", st)
	}
	// The key is free again.
	if _, err := svc.ExecuteScraping(context.Background(), "a", &fakePageScraper{perPage: 1}, 1); errors.Is(err, ErrAlreadyRunning) {
		t.Fatal("key still locked after the timeout")
	}
}

func TestStatusShowsErrorCategoryOnly(t *testing.T) {
	svc := NewScraperService(context.Background(), &failingStorage{}, quickProcessor{}, 0)
	_, err := svc.ExecuteScraping(context.Background(), "a", &fakePageScraper{perPage: 1}, 1)
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("want ErrStorage, got %v", err)
	}
	st := svc.Statuses()[0]
	if st.Status != StatusFailed || st.Error != "storage error" {
		t.Fatalf("status = %+v, want Failed with category only", st)
	}
}

// abortingPageScraper returns 2 jobs per page; on page abortPage it returns them together
// with an error that aborts the run.
type abortingPageScraper struct{ abortPage int }

func (a *abortingPageScraper) Name() string                                 { return "aborting" }
func (a *abortingPageScraper) Scrape(context.Context) ([]models.Job, error) { return nil, nil }
func (a *abortingPageScraper) ScrapePage(_ context.Context, page int, _ map[string]bool) ([]models.Job, int, error) {
	jobs := []models.Job{
		{URL: fmt.Sprintf("https://example.test/abort/%d/a", page)},
		{URL: fmt.Sprintf("https://example.test/abort/%d/b", page)},
	}
	if page == a.abortPage {
		return jobs, 20, fmt.Errorf("portal: %w", scraper.ErrAbortRun)
	}
	return jobs, 20, nil
}

func TestAbortedPageKeepsJobsAndFailsRun(t *testing.T) {
	st := &fakeStorage{}
	svc := NewScraperService(context.Background(), st, quickProcessor{}, 0)

	res, err := svc.ExecuteScraping(context.Background(), "a", &abortingPageScraper{abortPage: 2}, 5)
	if !errors.Is(err, scraper.ErrAbortRun) || res.Status != StatusFailed {
		t.Fatalf("want Failed with ErrAbortRun, got %+v, %v", res, err)
	}
	// Pages 1 and 2 were processed, including the jobs returned with the abort; page 3
	// was never requested.
	if res.TotalJobs != 4 || res.ProcessedJobs != 4 || st.saved.Load() != 4 {
		t.Fatalf("total/processed/saved = %d/%d/%d, want 4/4/4", res.TotalJobs, res.ProcessedJobs, st.saved.Load())
	}
	if s := svc.Statuses()[0]; s.Status != StatusFailed || s.Error != "scrape failed" || s.Jobs != 4 {
		t.Fatalf("status = %+v", s)
	}
}

// timeoutStorage fails like a Mongo call that hit its own timeout inside a live run.
type timeoutStorage struct{ fakeStorage }

func (*timeoutStorage) GetExistingURLs(context.Context) (map[string]bool, error) {
	return nil, fmt.Errorf("server selection error: %w", context.DeadlineExceeded)
}

// timeoutScraper fails like an HTTP request that hit the client timeout.
type timeoutScraper struct{}

func (timeoutScraper) Name() string { return "timeout" }
func (timeoutScraper) Scrape(context.Context) ([]models.Job, error) {
	return nil, fmt.Errorf("Get \"https://example.test\": %w", context.DeadlineExceeded)
}

// A timeout of a single call is not a run timeout: the category comes from the run's
// context, not from the error chain.
func TestInnerTimeoutIsNotRunTimeout(t *testing.T) {
	svc := NewScraperService(context.Background(), &timeoutStorage{}, quickProcessor{}, time.Hour)
	if _, err := svc.ExecuteScraping(context.Background(), "a", &fakePageScraper{perPage: 1}, 1); err == nil {
		t.Fatal("want storage error")
	}
	if s := svc.Statuses()[0]; s.Status != StatusFailed || s.Error != "storage error" {
		t.Fatalf("Mongo timeout: status = %+v, want Failed/storage error", s)
	}

	svc = NewScraperService(context.Background(), &fakeStorage{}, quickProcessor{}, time.Hour)
	if _, err := svc.ExecuteScraping(context.Background(), "a", timeoutScraper{}, 0); err == nil {
		t.Fatal("want scrape error")
	}
	if s := svc.Statuses()[0]; s.Status != StatusFailed || s.Error != "scrape failed" {
		t.Fatalf("HTTP timeout: status = %+v, want Failed/scrape failed", s)
	}
}

// Shutdown wins over a pending run timeout.
func TestShutdownBeforeRunTimeout(t *testing.T) {
	proc := &blockingProcessor{started: make(chan struct{}, 1)}
	svc := NewScraperService(context.Background(), &fakeStorage{}, proc, 500*time.Millisecond)
	wait, err := svc.StartScraping(context.Background(), "a", &fakePageScraper{perPage: 5}, 1)
	if err != nil {
		t.Fatalf("StartScraping: %v", err)
	}
	<-proc.started
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := svc.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	_, _ = wait() // the run is expected to fail; the status is checked instead
	if s := svc.Statuses()[0]; s.Status != StatusCancelled || s.Error != "cancelled: shutdown" {
		t.Fatalf("status = %+v, want Cancelled/cancelled: shutdown", s)
	}
}

// Between SIGINT/SIGTERM (base context ends) and Shutdown, no run is accepted.
func TestNoRunAfterBaseContextEnded(t *testing.T) {
	base, cancel := context.WithCancel(context.Background())
	svc := NewScraperService(base, &fakeStorage{}, quickProcessor{}, 0)
	cancel()
	deadline := time.Now().Add(time.Second)
	for svc.base.Err() == nil { // the base is cancelled by an AfterFunc goroutine
		if time.Now().After(deadline) {
			t.Fatal("base context not cancelled")
		}
		time.Sleep(time.Millisecond)
	}

	if _, err := svc.StartScraping(context.Background(), "a", &fakePageScraper{perPage: 1}, 1); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("StartScraping: want ErrShuttingDown, got %v", err)
	}
	if _, err := svc.ExecuteScraping(context.Background(), "a", &fakePageScraper{perPage: 1}, 1); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("ExecuteScraping: want ErrShuttingDown, got %v", err)
	}
	if len(svc.Statuses()) != 0 {
		t.Fatal("refused runs must not leave a status")
	}
}

type panickingScraper struct{}

func (panickingScraper) Name() string                                 { return "panic" }
func (panickingScraper) Scrape(context.Context) ([]models.Job, error) { panic("boom") }

func TestPanicFailsRunAndFreesKey(t *testing.T) {
	svc := NewScraperService(context.Background(), &fakeStorage{}, quickProcessor{}, 0)

	res, err := svc.ExecuteScraping(context.Background(), "a", panickingScraper{}, 0)
	if !errors.Is(err, errRunPanicked) || res.Status != StatusFailed {
		t.Fatalf("ExecuteScraping: want Failed with errRunPanicked, got %+v, %v", res, err)
	}
	wait, err := svc.StartScraping(context.Background(), "a", panickingScraper{}, 0)
	if err != nil {
		t.Fatalf("key not freed after panic: %v", err)
	}
	if res, err := wait(); !errors.Is(err, errRunPanicked) || res.Status != StatusFailed {
		t.Fatalf("StartScraping: want Failed with errRunPanicked, got %+v, %v", res, err)
	}
	if s := svc.Statuses()[0]; s.Status != StatusFailed || s.Error != "scrape failed" {
		t.Fatalf("status = %+v", s)
	}
	wait, err = svc.StartScraping(context.Background(), "a", panickingScraper{}, 0)
	if err != nil {
		t.Fatalf("key not freed after panic in StartScraping: %v", err)
	}
	_, _ = wait() // the run is expected to fail; the status is checked instead
}

// A panic while processing one job is logged; the workers and the run carry on.
// A panic while processing one job is logged and counted; the workers carry on with the
// other jobs, but the run ends as failed, so that a processor bug is not hidden.
func TestPanicInJobProcessingFailsRun(t *testing.T) {
	st := &fakeStorage{}
	proc := &sometimesPanickingProcessor{}
	svc := NewScraperService(context.Background(), st, proc, 0)
	// Labelled with the run's key, not with the scraper's Name() ("aborting").
	panics := domains.ScraperErrors.WithLabelValues("panic-in-job", "panic")
	before := testutil.ToFloat64(panics)

	res, err := svc.ExecuteScraping(context.Background(), "panic-in-job", &abortingPageScraper{}, 2)
	if !errors.Is(err, errRunPanicked) || res.Status != StatusFailed {
		t.Fatalf("want Failed with errRunPanicked, got %+v, %v", res, err)
	}
	// Jobs ending in /a panic (one per page); the jobs ending in /b are saved.
	if res.TotalJobs != 4 || res.ProcessedJobs != 2 || st.saved.Load() != 2 || proc.calls.Load() != 4 {
		t.Fatalf("total/processed/saved/calls = %d/%d/%d/%d, want 4/2/2/4",
			res.TotalJobs, res.ProcessedJobs, st.saved.Load(), proc.calls.Load())
	}
	if s := svc.Statuses()[0]; s.Status != StatusFailed || s.Error != "scrape failed" || s.Jobs != 2 {
		t.Fatalf("status = %+v", s)
	}
	if got := testutil.ToFloat64(panics) - before; got != 2 {
		t.Fatalf("panic metric rose by %v, want 2", got)
	}
}

// sometimesPanickingProcessor panics for job URLs ending in /a.
type sometimesPanickingProcessor struct{ calls atomic.Int64 }

func (p *sometimesPanickingProcessor) Process(_ context.Context, job models.Job) (models.Job, error) {
	p.calls.Add(1)
	if strings.HasSuffix(job.URL, "/a") {
		panic("boom")
	}
	return job, nil
}

// panicOnPage2Scraper returns two jobs on page 1 and panics on page 2.
type panicOnPage2Scraper struct{}

func (panicOnPage2Scraper) Name() string                                 { return "panic-page" }
func (panicOnPage2Scraper) Scrape(context.Context) ([]models.Job, error) { return nil, nil }
func (panicOnPage2Scraper) ScrapePage(_ context.Context, page int, _ map[string]bool) ([]models.Job, int, error) {
	if page == 2 {
		panic("boom in ScrapePage")
	}
	return []models.Job{{URL: "https://example.test/p/1"}, {URL: "https://example.test/p/2"}}, 20, nil
}

// A panic in the page producer must not leave the workers behind, and the counts reached
// before it stay in the result and the status.
func TestPanicInScrapePageStopsWorkers(t *testing.T) {
	before := runtime.NumGoroutine()
	// Labelled with the run's key, not with the scraper's Name().
	panics := domains.ScraperErrors.WithLabelValues("panic-on-page", "panic")
	metricBefore := testutil.ToFloat64(panics)

	svc := NewScraperService(context.Background(), &fakeStorage{}, quickProcessor{}, 0)
	res, err := svc.ExecuteScraping(context.Background(), "panic-on-page", panicOnPage2Scraper{}, 3)
	if !errors.Is(err, errRunPanicked) || res.Status != StatusFailed {
		t.Fatalf("ExecuteScraping: want Failed with errRunPanicked, got %+v, %v", res, err)
	}
	if res.TotalJobs != 2 || res.ProcessedJobs != 2 {
		t.Fatalf("total/processed = %d/%d, want 2/2", res.TotalJobs, res.ProcessedJobs)
	}
	if s := svc.Statuses()[0]; s.TotalJobs != 2 || s.Jobs != 2 || s.Error != "scrape failed" {
		t.Fatalf("status = %+v", s)
	}

	wait, err := svc.StartScraping(context.Background(), "panic-on-page", panicOnPage2Scraper{}, 3)
	if err != nil {
		t.Fatalf("StartScraping: %v", err)
	}
	if res, err := wait(); !errors.Is(err, errRunPanicked) || res.TotalJobs != 2 {
		t.Fatalf("StartScraping: want errRunPanicked with 2 jobs, got %+v, %v", res, err)
	}

	if got := testutil.ToFloat64(panics) - metricBefore; got != 2 {
		t.Fatalf("panic metric rose by %v, want 2", got)
	}
	waitForGoroutines(t, before)
}

type limitedProcessor struct {
	quickProcessor
	limit int
}

func (p limitedProcessor) Concurrency() int { return p.limit }

// Workers follow a processor allowing more requests in flight than the default, so
// none of its slots stays idle; a lower limit keeps the default (jobs wait for a slot).
func TestWorkersFollowProcessorConcurrency(t *testing.T) {
	for _, tc := range []struct{ limit, want int }{{1, defaultProcessWorkers}, {8, 8}} {
		svc := NewScraperService(context.Background(), &fakeStorage{}, limitedProcessor{limit: tc.limit}, 0)
		if svc.workers != tc.want {
			t.Errorf("limit %d: workers = %d, want %d", tc.limit, svc.workers, tc.want)
		}
	}
	if svc := NewScraperService(context.Background(), &fakeStorage{}, quickProcessor{}, 0); svc.workers != defaultProcessWorkers {
		t.Errorf("without limit: workers = %d, want %d", svc.workers, defaultProcessWorkers)
	}
}
