package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/config"
	"job-scraper/internal/models"
	"job-scraper/internal/scraper"
	"job-scraper/internal/services"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog"
)

// runStorage is a fakeStorage that is safe for concurrent runs.
type runStorage struct{ fakeStorage }

func (*runStorage) GetExistingURLs(context.Context) (map[string]bool, error) {
	return map[string]bool{}, nil
}

type passProcessor struct{}

func (passProcessor) Process(_ context.Context, job models.Job) (models.Job, error) { return job, nil }

// gateScraper blocks in Scrape until release is closed (or the run is cancelled), then
// returns n jobs, or err if set.
type gateScraper struct {
	name    string
	n       int
	err     error
	started chan struct{}
	release chan struct{}
}

func newGateScraper(name string, n int) *gateScraper {
	return &gateScraper{name: name, n: n, started: make(chan struct{}, 1), release: make(chan struct{})}
}

func (g *gateScraper) Name() string { return g.name }

func (g *gateScraper) Scrape(ctx context.Context) ([]models.Job, error) {
	select {
	case g.started <- struct{}{}:
	default:
	}
	select {
	case <-g.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if g.err != nil {
		return nil, g.err
	}
	jobs := make([]models.Job, g.n)
	for i := range jobs {
		jobs[i] = models.Job{URL: fmt.Sprintf("https://example.test/%s/%d", g.name, i)}
	}
	return jobs, nil
}

type scrapeEnv struct {
	api *API
	svc *services.ScraperService
}

func newScrapeEnv(t *testing.T, token string, scrapers ...*gateScraper) *scrapeEnv {
	t.Helper()
	return newScrapeEnvTimeout(t, token, 0, scrapers...)
}

func newScrapeEnvTimeout(t *testing.T, token string, runTimeout time.Duration, scrapers ...*gateScraper) *scrapeEnv {
	t.Helper()
	svc := services.NewScraperService(context.Background(), &runStorage{}, passProcessor{}, runTimeout)
	byName := map[string]scraper.Scraper{}
	cfgs := map[string]*config.ScraperConfig{}
	for _, s := range scrapers {
		byName[s.name] = s
		cfgs[s.name] = &config.ScraperConfig{DefaultPages: 2, MaxPages: 5}
	}
	a := NewAPI(byName, &runStorage{}, passProcessor{}, svc, nil, Options{Token: token, ScraperConfigs: cfgs})
	t.Cleanup(func() {
		// Releases blocked runs, so that no goroutine outlives the test.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := svc.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	return &scrapeEnv{api: a, svc: svc}
}

func (e *scrapeEnv) post(path, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	e.api.ServeHTTP(rec, req)
	return rec
}

func (e *scrapeEnv) statuses(t *testing.T) map[string]ScraperStatus {
	t.Helper()
	rec := httptest.NewRecorder()
	e.api.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/scrapers/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status endpoint: %d", rec.Code)
	}
	var list []ScraperStatus
	if err := json.NewDecoder(rec.Body).Decode(&list); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	out := map[string]ScraperStatus{}
	for _, st := range list {
		out[st.Name] = st
	}
	return out
}

// waitStatus polls the status endpoint until the scraper's status is want.
func (e *scrapeEnv) waitStatus(t *testing.T, name, want string) ScraperStatus {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		st, ok := e.statuses(t)[name]
		if ok && st.Status == want {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("status of %s = %+v (present %v), want %s", name, st, ok, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func wantCode(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, want, rec.Body.String())
	}
}

func TestScrapeConflictWhileRunning(t *testing.T) {
	a, b := newGateScraper("a", 3), newGateScraper("b", 1)
	env := newScrapeEnv(t, "", a, b)

	rec := env.post("/api/v1/scrape/a", "")
	wantCode(t, rec, http.StatusAccepted)
	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil || body["pages"] != "2" {
		t.Fatalf("want default_pages 2 in body, got %v (%v)", body, err)
	}
	<-a.started

	wantCode(t, env.post("/api/v1/scrape/a?pages=1", ""), http.StatusConflict)
	// Another scraper may run in parallel.
	wantCode(t, env.post("/api/v1/scrape/b", ""), http.StatusAccepted)
	env.waitStatus(t, "a", "Running")

	close(a.release)
	st := env.waitStatus(t, "a", "Completed")
	if st.Jobs != 3 || st.TotalJobs != 3 || st.Pages != 2 || st.FinishedAt == nil ||
		st.StartedAt.IsZero() || st.FinishedAt.Before(st.StartedAt) || st.Error != "" {
		t.Fatalf("unexpected final status %+v", st)
	}

	// Once finished, the scraper can be started again; the new run replaces the status.
	a.release = make(chan struct{})
	wantCode(t, env.post("/api/v1/scrape/a?pages=5", ""), http.StatusAccepted)
	if st := env.waitStatus(t, "a", "Running"); st.Pages != 5 || st.FinishedAt != nil {
		t.Fatalf("new run status %+v", st)
	}
	close(b.release)
	env.waitStatus(t, "b", "Completed")
	close(a.release)
	env.waitStatus(t, "a", "Completed")
}

func TestScrapeParallelPostsStartOneRun(t *testing.T) {
	a := newGateScraper("a", 1)
	env := newScrapeEnv(t, "", a)

	const n = 20
	codes := make(chan int, n)
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			codes <- env.post("/api/v1/scrape/a", "").Code
		}()
	}
	close(gate)
	wg.Wait()
	close(codes)

	count := map[int]int{}
	for c := range codes {
		count[c]++
	}
	if count[http.StatusAccepted] != 1 || count[http.StatusConflict] != n-1 {
		t.Fatalf("want 1x 202 and %dx 409, got %v", n-1, count)
	}
	close(a.release)
	env.waitStatus(t, "a", "Completed")
}

// A scheduled run (ExecuteScraping, as the scheduler calls it) and an API run of the same
// scraper exclude each other, in both orders.
func TestScrapeConflictsWithScheduledRun(t *testing.T) {
	a := newGateScraper("a", 1)
	env := newScrapeEnv(t, "", a)

	cronDone := make(chan error, 1)
	go func() {
		_, err := env.svc.ExecuteScraping(context.Background(), "a", a, 1)
		cronDone <- err
	}()
	<-a.started
	wantCode(t, env.post("/api/v1/scrape/a", ""), http.StatusConflict)
	close(a.release)
	if err := <-cronDone; err != nil {
		t.Fatalf("scheduled run: %v", err)
	}
	env.waitStatus(t, "a", "Completed") // scheduled runs show up in the status too

	a.release = make(chan struct{})
	wantCode(t, env.post("/api/v1/scrape/a", ""), http.StatusAccepted)
	<-a.started
	if _, err := env.svc.ExecuteScraping(context.Background(), "a", a, 1); !errors.Is(err, services.ErrAlreadyRunning) {
		t.Fatalf("scheduled run during API run: want ErrAlreadyRunning, got %v", err)
	}
	close(a.release)
	env.waitStatus(t, "a", "Completed")
}

func TestScrapeSafeMethodsStartNoRun(t *testing.T) {
	for _, token := range []string{"", "s3cret"} {
		a := newGateScraper("a", 0)
		close(a.release)
		env := newScrapeEnv(t, token, a)
		for _, method := range []string{http.MethodHead, http.MethodOptions, http.MethodGet} {
			rec := httptest.NewRecorder()
			env.api.ServeHTTP(rec, httptest.NewRequest(method, "/api/v1/scrape/a", nil))
			if rec.Code == http.StatusAccepted {
				t.Errorf("token set=%v: %s answered 202", token != "", method)
			}
		}
		if len(env.statuses(t)) != 0 {
			t.Errorf("token set=%v: safe methods started a run", token != "")
		}
	}
}

func TestScrapeRunTimeout(t *testing.T) {
	a := newGateScraper("a", 0) // never released: only the timeout ends the run
	env := newScrapeEnvTimeout(t, "", 50*time.Millisecond, a)

	wantCode(t, env.post("/api/v1/scrape/a", ""), http.StatusAccepted)
	st := env.waitStatus(t, "a", "Cancelled")
	if st.Error != "timeout" {
		t.Fatalf("want error category timeout, got %+v", st)
	}
	// The timed-out run no longer blocks the scraper.
	wantCode(t, env.post("/api/v1/scrape/a", ""), http.StatusAccepted)
	env.waitStatus(t, "a", "Cancelled")
}

func TestScrapeStatusKeepsFailure(t *testing.T) {
	s := newGateScraper("a", 0)
	s.err = errors.New("portal down at 10.0.0.7")
	close(s.release)
	env := newScrapeEnv(t, "", s)

	wantCode(t, env.post("/api/v1/scrape/a", ""), http.StatusAccepted)
	st := env.waitStatus(t, "a", "Failed")
	// Only the category is public; details stay in the log.
	if st.Error != "scrape failed" || st.FinishedAt == nil {
		t.Fatalf("unexpected failed status %+v", st)
	}
}

func TestScrapeRejectsInvalidPages(t *testing.T) {
	env := newScrapeEnv(t, "", newGateScraper("a", 0))
	for _, q := range []string{"0", "-1", "6", "abc", "1.5"} {
		rec := env.post("/api/v1/scrape/a?pages="+q, "")
		wantCode(t, rec, http.StatusBadRequest)
		if !strings.Contains(rec.Body.String(), "between 1 and 5") {
			t.Errorf("pages=%s: body %q does not name the range", q, rec.Body.String())
		}
	}
	if len(env.statuses(t)) != 0 {
		t.Fatal("rejected requests must not leave a status")
	}
}

func TestScrapeUnknownScraper(t *testing.T) {
	env := newScrapeEnv(t, "", newGateScraper("a", 0))
	wantCode(t, env.post("/api/v1/scrape/nope", ""), http.StatusNotFound)
}

func TestScrapeRequiresTokenWhenConfigured(t *testing.T) {
	s := newGateScraper("a", 0)
	close(s.release)
	env := newScrapeEnv(t, "s3cret", s)

	for _, auth := range []string{"", "Bearer wrong", "Bearer s3cret2", "Basic s3cret", "s3cret", "Bearer "} {
		rec := env.post("/api/v1/scrape/a", auth)
		wantCode(t, rec, http.StatusUnauthorized)
		if rec.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("auth %q: 401 without WWW-Authenticate", auth)
		}
	}
	// Auth comes before the scraper lookup: unknown names are not revealed.
	wantCode(t, env.post("/api/v1/scrape/nope", ""), http.StatusUnauthorized)

	// Reads stay open.
	if len(env.statuses(t)) != 0 {
		t.Fatal("unauthorized requests must not start a run")
	}

	wantCode(t, env.post("/api/v1/scrape/a", "Bearer s3cret"), http.StatusAccepted)
	env.waitStatus(t, "a", "Completed")
	wantCode(t, env.post("/api/v1/scrape/a", "bearer  s3cret "), http.StatusAccepted)
	env.waitStatus(t, "a", "Completed")
}

func TestScrapeOpenWithoutToken(t *testing.T) {
	s := newGateScraper("a", 0)
	close(s.release)
	env := newScrapeEnv(t, "", s)
	wantCode(t, env.post("/api/v1/scrape/a", ""), http.StatusAccepted)
	env.waitStatus(t, "a", "Completed")
}

func TestScrapeDuringShutdown(t *testing.T) {
	a := newGateScraper("a", 0)
	close(a.release)
	env := newScrapeEnv(t, "", a)

	// A finished run before the shutdown; its status must survive the refused start.
	wantCode(t, env.post("/api/v1/scrape/a", ""), http.StatusAccepted)
	env.waitStatus(t, "a", "Completed")

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := env.svc.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	rec := env.post("/api/v1/scrape/a", "")
	wantCode(t, rec, http.StatusServiceUnavailable)
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("503 without Retry-After")
	}
	if st := env.statuses(t)["a"]; st.Status != "Completed" {
		t.Fatalf("refused start changed the status to %+v", st)
	}
}

func TestScrapeCancelledByShutdownIsRecorded(t *testing.T) {
	a := newGateScraper("a", 0)
	env := newScrapeEnv(t, "", a)

	wantCode(t, env.post("/api/v1/scrape/a", ""), http.StatusAccepted)
	<-a.started
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := env.svc.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if st := env.waitStatus(t, "a", "Cancelled"); st.Error != "cancelled: shutdown" {
		t.Fatalf("want error category cancelled: shutdown, got %+v", st)
	}
}

// Only a failed run is logged as an error.
func TestRunResultLogLevel(t *testing.T) {
	for _, tc := range []struct {
		status string
		err    error
		want   zerolog.Level
	}{
		{services.StatusCompleted, nil, zerolog.InfoLevel},
		{services.StatusCompletedWithErrors, services.ErrTooManyJobsFailed, zerolog.WarnLevel},
		{services.StatusFailed, errors.New("portal down"), zerolog.ErrorLevel},
		{services.StatusFailed, services.ErrTooManyJobsFailed, zerolog.ErrorLevel},
		{services.StatusCancelled, context.DeadlineExceeded, zerolog.WarnLevel},
		{services.StatusCancelled, fmt.Errorf("%w: %w", context.Canceled, services.ErrShuttingDown), zerolog.InfoLevel},
	} {
		if level, _ := runResultLog(tc.status, tc.err); level != tc.want {
			t.Errorf("%s/%v: level %v, want %v", tc.status, tc.err, level, tc.want)
		}
	}
	if _, msg := runResultLog(services.StatusCompletedWithErrors, services.ErrTooManyJobsFailed); msg != "API-triggered scraping completed with errors" {
		t.Errorf("message = %q", msg)
	}
}

// maintenanceLock is a storage.Locker whose maintenance lock is held by reprocess.
type maintenanceLock struct{}

func (maintenanceLock) ActiveLocks(_ context.Context, id string) ([]storage.Lock, error) {
	if id != storage.MaintenanceLockID {
		return nil, nil
	}
	return []storage.Lock{{ID: id, Owner: "job-scraper reprocess on host", ExpiresAt: time.Now().Add(time.Minute)}}, nil
}
func (maintenanceLock) AcquireLock(context.Context, string, string, time.Duration) (bool, *storage.Lock, error) {
	return true, nil, nil
}
func (maintenanceLock) RenewLock(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}
func (maintenanceLock) ReleaseLock(context.Context, string, string) error { return nil }

func TestScrapeConflictDuringMaintenance(t *testing.T) {
	a := newGateScraper("a", 1)
	svc := services.NewScraperService(context.Background(), &runStorage{}, passProcessor{}, 0,
		services.WithLocks(maintenanceLock{}))
	api := NewAPI(map[string]scraper.Scraper{"a": a}, &runStorage{}, passProcessor{}, svc, nil,
		Options{ScraperConfigs: map[string]*config.ScraperConfig{"a": {DefaultPages: 1, MaxPages: 1}}})
	env := &scrapeEnv{api: api, svc: svc}

	rec := env.post("/api/v1/scrape/a", "")
	wantCode(t, rec, http.StatusConflict)
	var body struct{ Error, Code string }
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body.Error, "maintenance") || !strings.Contains(body.Error, "reprocess on host") {
		t.Errorf("error = %q, want a clear maintenance message naming the holder", body.Error)
	}
	select {
	case <-a.started:
		t.Fatal("the scraper ran during maintenance")
	default:
	}
}
