package services

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/storage"
)

// recordingSources is a storage.SourceStore in memory.
type recordingSources struct {
	mu   sync.Mutex
	srcs map[string]models.JobSource
	err  error
}

func (r *recordingSources) SaveJobSource(_ context.Context, src models.JobSource) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	if r.srcs == nil {
		r.srcs = map[string]models.JobSource{}
	}
	r.srcs[src.URL] = src
	return nil
}

// rawScraper is an accountingScraper whose jobs carry raw source data, like the
// JobCloud scraper's detail JSON.
type rawScraper struct{ accountingScraper }

func (r *rawScraper) ScrapePage(ctx context.Context, page int, skip map[string]bool) ([]models.Job, int, error) {
	jobs, hits, err := r.accountingScraper.ScrapePage(ctx, page, skip)
	for i := range jobs {
		jobs[i].Description = `{"title":"compact"}`
		jobs[i].SourceData = `{"title":"raw ` + jobs[i].URL + `"}`
		jobs[i].Link = jobs[i].URL + "/page"
	}
	return jobs, hits, err
}

// summarizingProcessor replaces the description like the LLM processor does.
type summarizingProcessor struct{ scriptedProcessor }

func (p *summarizingProcessor) Process(ctx context.Context, job models.Job) (models.Job, error) {
	out, err := p.scriptedProcessor.Process(ctx, job)
	out.Description = "LLM summary"
	return out, err
}

func TestSavedJobsKeepTheirSourceData(t *testing.T) {
	outcomes := []string{outcomeOK, outcomeOK, outcomeKnown, outcomeNonIT, outcomeFail}
	sources := &recordingSources{}
	svc := NewScraperService(context.Background(), &knownStorage{urls: knownURLs(outcomes)},
		&summarizingProcessor{*newScriptedProcessor()}, 0, WithSourceStore(sources))

	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &rawScraper{accountingScraper{outcomes: outcomes}}, 1)
	if err != nil || res.ProcessedJobs != 2 {
		t.Fatalf("run: %+v, %v", res, err)
	}

	if len(sources.srcs) != 2 {
		t.Fatalf("sources stored for %d jobs, want only the 2 saved ones: %v", len(sources.srcs), sources.srcs)
	}
	for i, o := range outcomes {
		url := accountingURL(o, i)
		src, ok := sources.srcs[url]
		if o != outcomeOK {
			if ok {
				t.Errorf("%s: source stored for a job that was not saved", url)
			}
			continue
		}
		if !ok {
			t.Fatalf("%s: no source stored", url)
		}
		if src.Data != `{"title":"raw `+url+`"}` {
			t.Errorf("%s: data = %q, want the raw source data", url, src.Data)
		}
		if src.Source != "jobsch" || src.Link != url+"/page" || len(src.Hash) != 64 || src.FetchedAt.IsZero() {
			t.Errorf("%s: source = %+v", url, src)
		}
	}
}

func TestFailedSourceSaveKeepsTheJob(t *testing.T) {
	sources := &recordingSources{err: errors.New("disk full")}
	store := &fakeStorage{}
	svc := NewScraperService(context.Background(), store, &summarizingProcessor{*newScriptedProcessor()}, 0,
		WithSourceStore(sources))

	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &rawScraper{accountingScraper{outcomes: []string{outcomeOK}}}, 1)
	if err != nil || res.Status != StatusCompleted || res.ProcessedJobs != 1 || res.FailedJobs != 0 {
		t.Fatalf("a failed source save must not fail the job: %+v, %v", res, err)
	}
	if store.saved.Load() != 1 {
		t.Errorf("saved jobs = %d, want 1", store.saved.Load())
	}
}

// existingStorage reports every job as stored in the meantime.
type existingStorage struct{ fakeStorage }

func (*existingStorage) SaveJob(context.Context, models.Job) error { return storage.ErrJobExists }

func TestJobStoredMeanwhileKeepsItsSource(t *testing.T) {
	sources := &recordingSources{}
	svc := NewScraperService(context.Background(), &existingStorage{}, &summarizingProcessor{*newScriptedProcessor()}, 0,
		WithSourceStore(sources))

	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &rawScraper{accountingScraper{outcomes: []string{outcomeOK, outcomeNonIT}}}, 1)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("a known URL is no failure: %+v, %v", res, err)
	}
	if res.TotalJobs != 2 || res.SkippedKnown != 1 || res.ProcessedJobs != 0 || res.SkippedNonIT != 1 || res.FailedJobs != 0 {
		t.Errorf("result = %+v, want the job stored meanwhile as skipped_known, not saved", res)
	}
	st := svc.Statuses()[0]
	if st.Saved+st.SkippedKnown+st.SkippedNonIT+st.Failed != st.TotalJobs || st.SkippedKnown != 1 || st.Saved != 0 {
		t.Errorf("status counts %+v do not add up to total_jobs", st)
	}
	if len(sources.srcs) != 0 {
		t.Errorf("source of a job not inserted by this run was stored: %v", sources.srcs)
	}
}

func TestSourceIsSavedAfterCancel(t *testing.T) {
	sources := &recordingSources{}
	svc := &ScraperService{sources: sources}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.saveSource(ctx, models.Job{URL: "u", SourceData: "raw"}, "jobsch")
	if sources.srcs["u"].Data != "raw" {
		t.Errorf("source not saved with a cancelled run context: %v", sources.srcs)
	}
}

// fakeLocks is a storage.Locker: a fixed maintenance lock (or read error) and leases
// that are recorded.
type fakeLocks struct {
	maintenance *storage.Lock
	readErr     error
	acquireErr  error

	mu       sync.Mutex
	leases   map[string]string // held leases: id -> owner
	acquired []string
}

func (f *fakeLocks) ActiveLocks(_ context.Context, id string) ([]storage.Lock, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	if id == storage.MaintenanceLockID && f.maintenance != nil {
		return []storage.Lock{*f.maintenance}, nil
	}
	return nil, nil
}

func (f *fakeLocks) AcquireLock(_ context.Context, id, owner string, _ time.Duration) (bool, *storage.Lock, error) {
	if f.acquireErr != nil {
		return false, nil, f.acquireErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leases == nil {
		f.leases = map[string]string{}
	}
	f.leases[id] = owner
	f.acquired = append(f.acquired, id)
	return true, nil, nil
}

func (f *fakeLocks) RenewLock(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}

func (f *fakeLocks) ReleaseLock(_ context.Context, id, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leases[id] == owner {
		delete(f.leases, id)
	}
	return nil
}

func (f *fakeLocks) held() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.leases)
}

func heldMaintenance() *fakeLocks {
	return &fakeLocks{maintenance: &storage.Lock{ID: storage.MaintenanceLockID,
		Owner: "job-scraper reprocess on host", ExpiresAt: time.Now().Add(time.Minute)}}
}

func TestRunsDoNotStartDuringMaintenance(t *testing.T) {
	locks := heldMaintenance()
	store := &fakeStorage{}
	svc := NewScraperService(context.Background(), store, &summarizingProcessor{*newScriptedProcessor()}, 0,
		WithLocks(locks))
	scr := &rawScraper{accountingScraper{outcomes: []string{outcomeOK}}}

	_, err := svc.ExecuteScraping(context.Background(), "jobsch", scr, 1)
	if !errors.Is(err, ErrMaintenanceRunning) || !strings.Contains(err.Error(), "reprocess on host") {
		t.Fatalf("ExecuteScraping: err = %v, want ErrMaintenanceRunning naming the holder", err)
	}
	if _, err := svc.StartScraping(context.Background(), "jobsch", scr, 1); !errors.Is(err, ErrMaintenanceRunning) {
		t.Fatalf("StartScraping: err = %v, want ErrMaintenanceRunning", err)
	}
	if store.saved.Load() != 0 || len(svc.Statuses()) != 0 {
		t.Errorf("a run started during maintenance: saved %d, statuses %v", store.saved.Load(), svc.Statuses())
	}
	if locks.held() != 0 {
		t.Errorf("a refused run kept its lease: %v", locks.leases)
	}

	// Unreadable or unwritable locks do not block scraping (fail-open).
	for _, l := range []*fakeLocks{{readErr: errors.New("mongo down")}, {acquireErr: errors.New("mongo down")}, {}} {
		svc = NewScraperService(context.Background(), store, &summarizingProcessor{*newScriptedProcessor()}, 0, WithLocks(l))
		if _, err := svc.ExecuteScraping(context.Background(), "jobsch", scr, 1); err != nil {
			t.Fatalf("locks %+v: %v", l, err)
		}
	}
}

// Shutdown wins over maintenance: the API must answer 503, not 409.
func TestShutdownIsReportedBeforeMaintenance(t *testing.T) {
	svc := NewScraperService(context.Background(), &fakeStorage{}, &summarizingProcessor{*newScriptedProcessor()}, 0,
		WithLocks(heldMaintenance()))
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := svc.StartScraping(context.Background(), "jobsch", &rawScraper{accountingScraper{outcomes: []string{outcomeOK}}}, 1)
	if !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("err = %v, want ErrShuttingDown", err)
	}
}

// A run holds the lease scrape:<key> while it goes on and gives it back at its end,
// also when it panics.
func TestRunHoldsScrapeLease(t *testing.T) {
	locks := &fakeLocks{}
	proc := newScriptedProcessor()
	svc := NewScraperService(context.Background(), &fakeStorage{}, proc, 0, WithLocks(locks))

	wait, err := svc.StartScraping(context.Background(), "jobsch", &accountingScraper{outcomes: []string{outcomeBlocked}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	<-proc.blocked
	locks.mu.Lock()
	owner := locks.leases[storage.ScrapeLockPrefix+"jobsch"]
	locks.mu.Unlock()
	if !strings.Contains(owner, "scrape jobsch") {
		t.Fatalf("no lease while the run goes on: %v", locks.leases)
	}
	close(proc.gate)
	if _, err := wait(); err != nil {
		t.Fatal(err)
	}
	if locks.held() != 0 {
		t.Errorf("lease kept after the run: %v", locks.leases)
	}

	svc = NewScraperService(context.Background(), &fakeStorage{}, panicProcessor{}, 0, WithLocks(locks))
	_, _ = svc.ExecuteScraping(context.Background(), "jobsch", &accountingScraper{outcomes: []string{outcomeOK}}, 1)
	if locks.held() != 0 {
		t.Errorf("lease kept after a panic: %v", locks.leases)
	}
}

type panicProcessor struct{}

func (panicProcessor) Process(context.Context, models.Job) (models.Job, error) { panic("boom") }

// blockingLocks blocks AcquireLock until gate closes, like a slow MongoDB.
type blockingLocks struct {
	fakeLocks
	entered chan struct{}
	gate    chan struct{}
}

func (b *blockingLocks) AcquireLock(ctx context.Context, id, owner string, ttl time.Duration) (bool, *storage.Lock, error) {
	b.entered <- struct{}{}
	<-b.gate
	return b.fakeLocks.AcquireLock(ctx, id, owner, ttl)
}

// Shutdown during the setup of a run waits for it: the run is refused and its lease
// given back before Shutdown returns.
func TestShutdownWaitsForRunSetup(t *testing.T) {
	locks := &blockingLocks{entered: make(chan struct{}, 1), gate: make(chan struct{})}
	svc := NewScraperService(context.Background(), &fakeStorage{}, &summarizingProcessor{*newScriptedProcessor()}, 0,
		WithLocks(locks))

	startErr := make(chan error, 1)
	go func() {
		_, err := svc.StartScraping(context.Background(), "jobsch", &rawScraper{accountingScraper{outcomes: []string{outcomeOK}}}, 1)
		startErr <- err
	}()
	<-locks.entered

	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- svc.Shutdown(context.Background()) }()
	select {
	case err := <-shutdownDone:
		t.Fatalf("Shutdown returned (%v) while a run was being set up", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(locks.gate)
	if err := <-startErr; !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("StartScraping: err = %v, want ErrShuttingDown", err)
	}
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown did not return after the setup ended")
	}
	if locks.held() != 0 {
		t.Errorf("lease kept after the refused run: %v", locks.leases)
	}
	if len(svc.Statuses()) != 0 {
		t.Errorf("refused run left a status: %v", svc.Statuses())
	}
}
