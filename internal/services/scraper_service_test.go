package services

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"job-scraper/internal/models"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// fakeStorage is an in-memory storage.Storage; only the methods used by ScraperService do work.
type fakeStorage struct{ saved atomic.Int64 }

func (f *fakeStorage) GetJobs(context.Context) ([]models.Job, error)           { return nil, nil }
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
	return NewScraperService(ctx, &fakeStorage{}, proc), proc
}

func TestExecuteScrapingReturnsPromptlyOnCancel(t *testing.T) {
	before := runtime.NumGoroutine()

	svc, proc := newTestService(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := svc.ExecuteScraping(ctx, &fakePageScraper{perPage: 500}, 3)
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

	done := make(chan error, 1)
	go func() {
		// A run whose own ctx never ends (like an API-triggered run that outlives its request).
		_, err := svc.ExecuteScraping(context.WithoutCancel(context.Background()), &fakePageScraper{perPage: 500}, 3)
		done <- err
	}()
	<-proc.started

	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := svc.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("running scrape did not return after Shutdown")
	}

	if _, err := svc.ExecuteScraping(context.Background(), &fakePageScraper{perPage: 1}, 1); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("want ErrShuttingDown after Shutdown, got %v", err)
	}
	waitForGoroutines(t, before)
}

func TestBaseContextCancelStopsRuns(t *testing.T) {
	base, cancelBase := context.WithCancel(context.Background())
	svc, proc := newTestService(base)

	done := make(chan error, 1)
	go func() {
		_, err := svc.ExecuteScraping(context.WithoutCancel(context.Background()), &fakePageScraper{perPage: 500}, 3)
		done <- err
	}()
	<-proc.started
	cancelBase()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not stop within 1s after the base context was cancelled")
	}
}
