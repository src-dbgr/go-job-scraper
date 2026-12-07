package scheduler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/scraper"
	"job-scraper/internal/services"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// fakeStorage is an in-memory storage.Storage with only GetExistingURLs doing work.
type fakeStorage struct{}

func (fakeStorage) ListJobs(context.Context, storage.JobListOptions) ([]models.Job, int64, error) {
	return nil, 0, nil
}
func (fakeStorage) GetJobByID(context.Context, string) (*models.Job, error)       { return nil, nil }
func (fakeStorage) SaveJob(context.Context, models.Job) error                     { return nil }
func (fakeStorage) GetJobCountByCategory(context.Context) (map[string]int, error) { return nil, nil }
func (fakeStorage) GetTotalJobCount(context.Context) (int, error)                 { return 0, nil }
func (fakeStorage) GetExistingURLs(context.Context) (map[string]bool, error) {
	return map[string]bool{}, nil
}
func (fakeStorage) Close(context.Context) error { return nil }
func (fakeStorage) AggregateJobs(context.Context, mongo.Pipeline) ([]bson.M, error) {
	return nil, nil
}

// blockingScraper blocks in ScrapePage until its ctx ends and reports that ctx's error.
type blockingScraper struct {
	started chan struct{}
	ended   chan error
}

func (b *blockingScraper) Name() string                                 { return "blocking" }
func (b *blockingScraper) Scrape(context.Context) ([]models.Job, error) { return nil, nil }
func (b *blockingScraper) ScrapePage(ctx context.Context, _ int, _ map[string]bool) ([]models.Job, int, error) {
	b.started <- struct{}{}
	<-ctx.Done()
	b.ended <- ctx.Err()
	return nil, 0, ctx.Err()
}

// onceSchedule fires once, shortly after the scheduler starts.
type onceSchedule struct{ fired atomic.Bool }

func (o *onceSchedule) Next(t time.Time) time.Time {
	if o.fired.Swap(true) {
		return time.Time{} // never again
	}
	return t.Add(10 * time.Millisecond)
}

func newTestScheduler(svc *services.ScraperService, scr *blockingScraper) *Scheduler {
	return NewScheduler(svc,
		map[string]scraper.Scraper{"blocking": scr},
		[]ScraperConfig{{Type: "blocking", Schedule: &onceSchedule{}, Pages: 1}},
	)
}

// On SIGINT/SIGTERM the app context ends; it is both the scheduler's start context and
// the service's base context. A scheduled run then ends as cancelled by shutdown, not as
// a plain cancellation.
func TestScheduledRunStopsOnAppShutdown(t *testing.T) {
	appCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := services.NewScraperService(appCtx, fakeStorage{}, nil, 0)
	scr := &blockingScraper{started: make(chan struct{}, 1), ended: make(chan error, 1)}
	s := newTestScheduler(svc, scr)

	s.Start(appCtx) // must not block
	defer s.Stop()

	select {
	case <-scr.started:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduled run did not start")
	}

	cancel()
	select {
	case err := <-scr.ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled in the run, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("scheduled run did not stop after the app context ended")
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), time.Second)
	defer cancelShutdown()
	if err := svc.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	st := svc.Statuses()
	if len(st) != 1 || st[0].Status != services.StatusCancelled || st[0].Error != "cancelled: shutdown" {
		t.Fatalf("statuses = %+v, want Cancelled with cancelled: shutdown", st)
	}
}

// pageScraper returns no hits (end of results) or, if err is set, that error; with jobs
// set, it returns that many jobs on page 1.
type pageScraper struct {
	err  error
	jobs int
}

func (p pageScraper) Name() string                                 { return "page" }
func (p pageScraper) Scrape(context.Context) ([]models.Job, error) { return nil, nil }
func (p pageScraper) ScrapePage(_ context.Context, page int, _ map[string]bool) ([]models.Job, int, error) {
	if page == 1 && p.jobs > 0 {
		jobs := make([]models.Job, p.jobs)
		for i := range jobs {
			jobs[i] = models.Job{URL: fmt.Sprintf("https://example.test/%d", i)}
		}
		return jobs, len(jobs), nil
	}
	return nil, 0, p.err
}

// failOddProcessor fails every job whose URL ends in an odd digit.
type failOddProcessor struct{}

func (failOddProcessor) Process(_ context.Context, job models.Job) (models.Job, error) {
	if strings.IndexAny(job.URL[len(job.URL)-1:], "13579") == 0 {
		return job, errors.New("LLM timeout")
	}
	return job, nil
}

// Scheduled runs show up in the service's status like API-triggered ones.
func TestScheduledRunStatus(t *testing.T) {
	for _, tc := range []struct {
		name       string
		scr        pageScraper
		wantStatus string
		wantError  string
	}{
		{"completed", pageScraper{}, services.StatusCompleted, ""},
		{"failed", pageScraper{err: fmt.Errorf("portal down: %w", scraper.ErrAbortRun)}, services.StatusFailed, "scrape failed"},
		{"completed with errors", pageScraper{jobs: 4}, services.StatusCompletedWithErrors, "partial failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := services.NewScraperService(context.Background(), fakeStorage{}, failOddProcessor{}, 0,
				services.WithFailureThreshold(0.2, 1))
			s := NewScheduler(svc, map[string]scraper.Scraper{"page": tc.scr},
				[]ScraperConfig{{Type: "page", Schedule: &onceSchedule{}, Pages: 2}})
			s.runScraper(context.Background(), tc.scr, "page")

			st := svc.Statuses()
			if len(st) != 1 || st[0].Name != "page" || st[0].Status != tc.wantStatus ||
				st[0].Error != tc.wantError || st[0].FinishedAt == nil {
				t.Fatalf("statuses = %+v, want %s/%q", st, tc.wantStatus, tc.wantError)
			}
		})
	}
}

// Only a failed run is logged as an error.
func TestFailedRunLogLevel(t *testing.T) {
	for status, want := range map[string]zerolog.Level{
		services.StatusFailed:              zerolog.ErrorLevel,
		services.StatusCompletedWithErrors: zerolog.WarnLevel,
		services.StatusCancelled:           zerolog.WarnLevel,
	} {
		level, msg := failedRunLog(status)
		if level != want {
			t.Errorf("%s: level %v, want %v", status, level, want)
		}
		if status == services.StatusCompletedWithErrors && msg != "Scheduled scraping completed with errors" {
			t.Errorf("%s: message %q", status, msg)
		}
	}
}

func TestStartAfterStopDoesNothing(t *testing.T) {
	svc := services.NewScraperService(context.Background(), fakeStorage{}, nil, 0)
	scr := &blockingScraper{started: make(chan struct{}, 1), ended: make(chan error, 1)}
	s := newTestScheduler(svc, scr)

	s.Stop()
	s.Start(context.Background())

	select {
	case <-scr.started:
		t.Fatal("scheduler ran a job after Stop")
	case <-time.After(100 * time.Millisecond):
	}
}

// A scheduled run is skipped (not failed) while a run of the same scraper is going on.
func TestScheduledRunSkippedWhileRunning(t *testing.T) {
	svc := services.NewScraperService(context.Background(), fakeStorage{}, nil, 0)
	scr := &blockingScraper{started: make(chan struct{}, 1), ended: make(chan error, 1)}
	s := newTestScheduler(svc, scr)

	// An API-triggered run holds the scraper.
	if _, err := svc.StartScraping(context.Background(), "blocking", scr, 1); err != nil {
		t.Fatalf("StartScraping: %v", err)
	}
	<-scr.started

	done := make(chan struct{})
	go func() {
		s.runScraper(context.Background(), scr, "blocking")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduled run did not return while the scraper was busy")
	}
	select {
	case <-scr.started:
		t.Fatal("scheduled run scraped although the scraper was busy")
	default:
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := svc.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// heldLock is a storage.Locker whose maintenance lock is held by a reprocess command.
type heldLock struct{}

func (heldLock) ActiveLocks(_ context.Context, id string) ([]storage.Lock, error) {
	if id != storage.MaintenanceLockID {
		return nil, nil
	}
	return []storage.Lock{{ID: id, Owner: "job-scraper reprocess", ExpiresAt: time.Now().Add(time.Minute)}}, nil
}
func (heldLock) AcquireLock(context.Context, string, string, time.Duration) (bool, *storage.Lock, error) {
	return true, nil, nil
}
func (heldLock) RenewLock(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}
func (heldLock) ReleaseLock(context.Context, string, string) error { return nil }

// A scheduled run is skipped (not failed) while a maintenance command holds the lock.
func TestScheduledRunSkippedDuringMaintenance(t *testing.T) {
	svc := services.NewScraperService(context.Background(), fakeStorage{}, nil, 0, services.WithLocks(heldLock{}))
	scr := &blockingScraper{started: make(chan struct{}, 1), ended: make(chan error, 1)}
	s := newTestScheduler(svc, scr)

	var buf strings.Builder
	oldLogger := log.Logger
	log.Logger = zerolog.New(&buf)
	defer func() { log.Logger = oldLogger }()

	s.runScraper(context.Background(), scr, "blocking")
	select {
	case <-scr.started:
		t.Fatal("scheduled run scraped during maintenance")
	default:
	}
	if !strings.Contains(buf.String(), "Scheduled scraping skipped, maintenance running") ||
		!strings.Contains(buf.String(), `"level":"info"`) {
		t.Errorf("log = %s, want an info line about the skipped run", buf.String())
	}
	if len(svc.Statuses()) != 0 {
		t.Errorf("a skipped run left a status: %v", svc.Statuses())
	}
}
