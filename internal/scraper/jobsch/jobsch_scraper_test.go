package jobsch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"job-scraper/internal/httpx"
	"job-scraper/internal/models"
	"job-scraper/internal/scraper"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type MockHTTPClient struct {
	mock.Mock
}

func (m *MockHTTPClient) Do(req *http.Request) (*http.Response, error) {
	args := m.Called(req)
	return args.Get(0).(*http.Response), args.Error(1)
}

type MockJobFetcher struct {
	mock.Mock
}

func (m *MockJobFetcher) FetchJob(ctx context.Context, jobID string) (*models.Job, error) {
	args := m.Called(ctx, jobID)
	return args.Get(0).(*models.Job), args.Error(1)
}

func (m *MockJobFetcher) JobURL(jobID string) string {
	return "http://example.test/public/search/job/" + jobID
}

func TestJobsChScraper_Scrape(t *testing.T) {
	// Create a mock HTTP client
	mockClient := new(MockHTTPClient)
	mockFetcher := new(MockJobFetcher)

	// Create a test server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"documents": [{"job_id": "123"}]}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer ts.Close()

	// Create a JobsChScraper instance with the mock client
	scraper := NewJobsChScraper(Config{
		BaseURL:    ts.URL,
		MaxPages:   1,
		PageSize:   10,
		JobFetcher: mockFetcher,
	})
	scraper.client = mockClient

	// Set up expectations
	mockClient.On("Do", mock.Anything).Return(&http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(bytes.NewReader([]byte(`{"documents": [{"job_id": "123"}]}`))),
	}, nil)

	objectID := primitive.NewObjectID()
	mockFetcher.On("FetchJob", mock.Anything, "123").Return(&models.Job{
		ID:    objectID,
		Title: "Test Job",
	}, nil)

	// Call the Scrape method
	ctx := context.Background()
	jobs, err := scraper.Scrape(ctx)

	// Assert the results
	assert.NoError(t, err)
	assert.Len(t, jobs, 1)
	assert.Equal(t, objectID, jobs[0].ID)
	assert.Equal(t, "Test Job", jobs[0].Title)

	// Verify that the expectations were met
	mockClient.AssertExpectations(t)
	mockFetcher.AssertExpectations(t)
}

// Search and detail requests both go through the shared httpx client.
func TestJobsChScraperSendsUserAgentOnSearchAndDetail(t *testing.T) {
	var mu sync.Mutex
	agents := map[string]string{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		agents[r.URL.Path] = r.Header.Get("User-Agent")
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/public/search/job/") {
			_, _ = w.Write([]byte(`{"title":"Go Dev"}`))
			return
		}
		_, _ = w.Write([]byte(`{"documents": [{"job_id": "123"}]}`))
	}))
	defer ts.Close()

	client := httpx.New(httpx.Options{UserAgent: "job-scraper/test"})
	s := NewJobsChScraper(Config{
		BaseURL:    ts.URL,
		MaxPages:   1,
		JobFetcher: NewJobsChFetcher(client, ts.URL),
		Client:     client,
	})

	jobs, err := s.Scrape(context.Background())
	assert.NoError(t, err)
	assert.Len(t, jobs, 1)
	assert.Equal(t, "job-scraper/test", agents["/public/search"])
	assert.Equal(t, "job-scraper/test", agents["/public/search/job/123"])
}

// failingPortal serves a search page with n hits; detail requests always get 503
// (or searches too, if searchFails).
func failingPortal(t *testing.T, n int, searchFails bool) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var searches, details atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/public/search/job/") {
			details.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		searches.Add(1)
		if searchFails {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		docs := make([]string, n)
		for i := range docs {
			docs[i] = fmt.Sprintf(`{"job_id": "%d"}`, i)
		}
		_, _ = fmt.Fprintf(w, `{"documents": [%s]}`, strings.Join(docs, ","))
	}))
	t.Cleanup(srv.Close)
	return srv, &searches, &details
}

func newTestScraper(srv *httptest.Server, client HTTPClient, maxPages, maxFailures int) *JobsChScraper {
	return NewJobsChScraper(Config{
		BaseURL:                srv.URL,
		MaxPages:               maxPages,
		JobFetcher:             NewJobsChFetcher(client, srv.URL),
		Client:                 client,
		MaxConsecutiveFailures: maxFailures,
	})
}

func TestScrapeStopsAfterConsecutiveDetailFailures(t *testing.T) {
	srv, searches, details := failingPortal(t, 20, false)
	client := httpx.New(httpx.Options{MaxAttempts: 1})

	_, err := newTestScraper(srv, client, 3, 3).Scrape(context.Background())
	if !errors.Is(err, ErrTooManyFailures) {
		t.Fatalf("err = %v, want ErrTooManyFailures", err)
	}
	if got := details.Load(); got != 3 {
		t.Errorf("detail requests = %d, want 3 (not all 20)", got)
	}
	if got := searches.Load(); got != 1 {
		t.Errorf("search requests = %d, want 1", got)
	}
}

func TestScrapeStopsAfterConsecutiveSearchFailures(t *testing.T) {
	srv, searches, _ := failingPortal(t, 0, true)
	client := httpx.New(httpx.Options{MaxAttempts: 1})
	s := newTestScraper(srv, client, 10, 2)

	_, err := s.Scrape(context.Background())
	if !errors.Is(err, ErrTooManyFailures) {
		t.Fatalf("err = %v, want ErrTooManyFailures", err)
	}
	if got := searches.Load(); got != 2 {
		t.Errorf("search requests = %d, want 2 (not all 10 pages)", got)
	}

	// Page-by-page callers (ScraperService) get the error without new requests ...
	if _, _, err := s.ScrapePage(context.Background(), 2, nil); !errors.Is(err, ErrTooManyFailures) {
		t.Errorf("page 2 err = %v, want ErrTooManyFailures", err)
	}
	if got := searches.Load(); got != 2 {
		t.Errorf("search requests = %d, want still 2", got)
	}
	// ... until a new run starts at page 1.
	_, _, _ = s.ScrapePage(context.Background(), 1, nil)
	if got := searches.Load(); got != 3 {
		t.Errorf("search requests = %d, want 3 after a new run", got)
	}
}

// Search and detail requests of one scraper share its request delay.
func TestSearchAndDetailShareRequestDelay(t *testing.T) {
	var mu sync.Mutex
	var stamps []time.Time
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		stamps = append(stamps, time.Now())
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/public/search/job/") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(`{"documents": [{"job_id": "1"}, {"job_id": "2"}, {"job_id": "3"}]}`))
	}))
	defer ts.Close()

	const delay = 100 * time.Millisecond
	client := httpx.New(httpx.Options{RequestDelay: delay})
	start := time.Now()
	if _, _, err := newTestScraper(ts, client, 1, 0).ScrapePage(context.Background(), 1, nil); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if len(stamps) != 4 {
		t.Fatalf("requests = %d, want 4", len(stamps))
	}
	// Measured by the client, the 3 gaps between 4 requests take at least 3 delays; this
	// bound does not depend on scheduling.
	if elapsed < 3*delay {
		t.Errorf("4 requests took %v, want >= %v", elapsed, 3*delay)
	}
	// Seen by the server, each gap may shrink by delivery jitter, but not to half.
	for i := 1; i < len(stamps); i++ {
		if gap := stamps[i].Sub(stamps[i-1]); gap < delay/2 {
			t.Errorf("gap %d = %v, want about %v (>= %v)", i, gap, delay, delay/2)
		}
	}
}

func TestErrTooManyFailuresAbortsRun(t *testing.T) {
	if !errors.Is(fmt.Errorf("Jobs.ch: %w", ErrTooManyFailures), scraper.ErrAbortRun) {
		t.Fatal("ErrTooManyFailures must wrap scraper.ErrAbortRun")
	}
}

func TestJobLink(t *testing.T) {
	// IDs in the format of real JobCloud job IDs (see README log sample).
	const id = "3b711e5a-f0e6-40b8-a8c8-df1c5bea1458"
	tests := []struct {
		name, baseURL, want string
	}{
		{"jobs.ch", "https://www.jobs.ch/api/v1", "https://www.jobs.ch/de/stellenangebote/detail/" + id + "/"},
		{"jobup.ch", "https://www.jobup.ch/api/v1", "https://www.jobup.ch/fr/emplois/detail/" + id + "/"},
		{"jobup.ch without www", "https://jobup.ch/api/v1", "https://jobup.ch/fr/emplois/detail/" + id + "/"},
		{"other host keeps scheme and port", "http://127.0.0.1:8080/api/v1", "http://127.0.0.1:8080/de/stellenangebote/detail/" + id + "/"},
		{"no host", "not a url", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, JobLink(tt.baseURL, id))
		})
	}
	assert.Empty(t, JobLink("https://www.jobs.ch/api/v1", ""), "empty job ID")
}

func TestFetchJobSetsLinkAndKeepsAPIURL(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"title":"Go Dev","job_id":"abc-1"}`))
	}))
	defer ts.Close()

	job, err := NewJobsChFetcher(httpx.New(httpx.Options{}), ts.URL+"/api/v1").FetchJob(context.Background(), "abc-1")
	if !assert.NoError(t, err) {
		return
	}
	assert.Equal(t, ts.URL+"/api/v1/public/search/job/abc-1", job.URL, "URL stays the API URL (dedup key)")
	assert.Equal(t, ts.URL+"/de/stellenangebote/detail/abc-1/", job.Link)
}

// countingObserver counts what a scraper reports through scraper.RunObserver and keeps
// the URLs of the known hits.
type countingObserver struct {
	known, failed atomic.Int32
	mu            sync.Mutex
	knownURLs     []string
}

func (o *countingObserver) KnownSkipped(url string) {
	o.known.Add(1)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.knownURLs = append(o.knownURLs, url)
}
func (o *countingObserver) FetchFailed() { o.failed.Add(1) }

// Hits that are not returned as jobs are reported: known ones and failed detail fetches.
func TestScrapePageReportsKnownAndFailedHits(t *testing.T) {
	srv, _, details := failingPortal(t, 4, false)
	client := httpx.New(httpx.Options{MaxAttempts: 1})
	s := newTestScraper(srv, client, 1, 10)
	skip := map[string]bool{s.jobFetcher.JobURL("0"): true}

	obs := &countingObserver{}
	jobs, hits, err := s.ScrapePage(scraper.WithRunObserver(context.Background(), obs), 1, skip)
	if err != nil || hits != 4 || len(jobs) != 0 {
		t.Fatalf("jobs/hits/err = %d/%d/%v, want 0/4/nil", len(jobs), hits, err)
	}
	if got := details.Load(); got != 3 {
		t.Errorf("detail requests = %d, want 3", got)
	}
	if k, f := obs.known.Load(), obs.failed.Load(); k != 1 || f != 3 {
		t.Errorf("known/failed = %d/%d, want 1/3", k, f)
	}
	// The known hit is reported with its detail URL, so the run can mark it as seen.
	if want := []string{s.jobFetcher.JobURL("0")}; !slices.Equal(obs.knownURLs, want) {
		t.Errorf("known URLs = %v, want %v", obs.knownURLs, want)
	}

	// Without an observer in the context nothing breaks.
	if _, _, err := s.ScrapePage(context.Background(), 1, skip); err != nil {
		t.Fatalf("without observer: %v", err)
	}
}
