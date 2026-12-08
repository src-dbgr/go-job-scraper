package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"job-scraper/internal/apperrors"
	"job-scraper/internal/models"
	"job-scraper/internal/services"
	"job-scraper/internal/storage"

	"github.com/gorilla/mux"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// fakeStorage implements storage.Storage in memory and records which lookups were made.
type fakeStorage struct {
	urls      map[string]bool
	jobs      map[string]models.Job
	lookedUp  []string
	urlsCalls int

	// ListJobs: list is the page returned, total the reported count, listOpts the calls.
	list     []models.Job
	total    int64
	listErr  error
	listOpts []storage.JobListOptions

	// AggregateJobs: aggResult (or aggErr) is returned, pipelines records the calls.
	aggResult []bson.M
	aggErr    error
	pipelines []mongo.Pipeline
}

func (f *fakeStorage) ListJobs(ctx context.Context, opts storage.JobListOptions) ([]models.Job, int64, error) {
	f.listOpts = append(f.listOpts, opts)
	return f.list, f.total, f.listErr
}

func (f *fakeStorage) GetJobByID(ctx context.Context, id string) (*models.Job, error) {
	f.lookedUp = append(f.lookedUp, id)
	job, ok := f.jobs[id]
	if !ok {
		return nil, apperrors.NewNotFoundError("job", id)
	}
	return &job, nil
}

func (f *fakeStorage) SaveJob(ctx context.Context, job models.Job) error { return nil }

func (f *fakeStorage) GetJobCountByCategory(ctx context.Context) (map[string]int, error) {
	return nil, nil
}

func (f *fakeStorage) GetTotalJobCount(ctx context.Context) (int, error) { return 0, nil }

func (f *fakeStorage) GetExistingURLs(ctx context.Context) (map[string]bool, error) {
	f.urlsCalls++
	return f.urls, nil
}

func (f *fakeStorage) Close(ctx context.Context) error { return nil }

func (f *fakeStorage) AggregateJobs(ctx context.Context, pipeline mongo.Pipeline) ([]bson.M, error) {
	f.pipelines = append(f.pipelines, pipeline)
	return f.aggResult, f.aggErr
}

// testStaleAfter is listing_stale_after in the tests (the shipped default).
const testStaleAfter = 7 * 24 * time.Hour

// testListing are the listing settings of newTestAPI: the shipped defaults.
var testListing = services.ListingOptions{
	StaleAfter: testStaleAfter, SafePageMargin: 1, Pages: map[string]int{"jobsch": 5},
}

// testNow is the clock of newTestAPI.
var testNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func newTestAPI(st *fakeStorage) *API {
	a := NewAPI(nil, st, nil, nil, services.NewStatsServices(st, testListing), Options{})
	a.now = func() time.Time { return testNow }
	return a
}

func TestGetJobUrlsRoute(t *testing.T) {
	st := &fakeStorage{urls: map[string]bool{"https://example.test/job/1": true}}
	a := newTestAPI(st)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs/urls", nil)
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if st.urlsCalls != 1 {
		t.Fatalf("GetExistingURLs called %d times, want 1 (lookups by ID: %v)", st.urlsCalls, st.lookedUp)
	}
	if len(st.lookedUp) != 0 {
		t.Fatalf("GetJobByID unexpectedly called with %v", st.lookedUp)
	}
	var got map[string]bool
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if !got["https://example.test/job/1"] {
		t.Fatalf("body = %v, want the fake URL", got)
	}
}

func TestGetJobByIDRoute(t *testing.T) {
	const known, unknown = "64b7f0c2a1b2c3d4e5f60718", "64b7f0c2a1b2c3d4e5f60719"
	st := &fakeStorage{jobs: map[string]models.Job{known: {}}}
	a := newTestAPI(st)

	for _, tc := range []struct {
		id       string
		want     int
		wantCode string
	}{
		{known, http.StatusOK, ""},
		{unknown, http.StatusNotFound, "NOT_FOUND"},
		{"doesnotexist", http.StatusBadRequest, "VALIDATION_ERROR"},
		{"123", http.StatusBadRequest, "VALIDATION_ERROR"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs/"+tc.id, nil)
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("GET /jobs/%s: status = %d, want %d", tc.id, rec.Code, tc.want)
		}
		if tc.wantCode != "" {
			if got := decodeError(t, rec); got.Code != tc.wantCode {
				t.Errorf("GET /jobs/%s: code = %q, want %q", tc.id, got.Code, tc.wantCode)
			}
		}
	}
	if st.urlsCalls != 0 {
		t.Fatalf("GetExistingURLs unexpectedly called")
	}
	// An invalid ID never reaches the storage.
	if len(st.lookedUp) != 2 {
		t.Fatalf("GetJobByID called with %v, want only the two valid IDs", st.lookedUp)
	}
}

// TestRouteMatching checks that every fixed path resolves to its own route and is not
// swallowed by a sibling route with a {param} segment (gorilla/mux takes the first match).
func TestRouteMatching(t *testing.T) {
	a := newTestAPI(&fakeStorage{})

	cases := []struct {
		method, path, wantTemplate string
	}{
		{http.MethodGet, "/api/v1/jobs", "/api/v1/jobs"},
		{http.MethodGet, "/api/v1/jobs/urls", "/api/v1/jobs/urls"},
		{http.MethodGet, "/api/v1/jobs/123", "/api/v1/jobs/{id}"},
		{http.MethodPost, "/api/v1/scrape/jobsch", "/api/v1/scrape/{scraper}"},
		{http.MethodGet, "/api/v1/scrapers/status", "/api/v1/scrapers/status"},
		{http.MethodGet, "/api/v1/stats/companies-by-size", "/api/v1/stats/companies-by-size"},
		{http.MethodGet, "/api/v1/stats/companies-by-size/small", "/api/v1/stats/companies-by-size/{sizeType}"},
		{http.MethodGet, "/api/v1/stats/mustskills/go", "/api/v1/stats/mustskills/{skill}"},
		{http.MethodGet, "/api/v1/stats/optionalskills/go", "/api/v1/stats/optionalskills/{skill}"},
		{http.MethodGet, "/api/v1/stats/dev/mustskills/go", "/api/v1/stats/dev/mustskills/{skill}"},
		{http.MethodGet, "/api/v1/stats/dev/skill-share-by-month", "/api/v1/stats/dev/skill-share-by-month"},
		{http.MethodGet, "/api/v1/stats/dev/skill-share/go", "/api/v1/stats/dev/skill-share/{skill}"},
		{http.MethodGet, "/api/v1/stats/dev/cohort/senior/summary", "/api/v1/stats/dev/cohort/{cohort}/summary"},
		{http.MethodGet, "/api/v1/stats/dev/cohort/senior/top-skills", "/api/v1/stats/dev/cohort/{cohort}/top-skills"},
		{http.MethodGet, "/api/v1/stats/dev/cohort/senior/remote", "/api/v1/stats/dev/cohort/{cohort}/remote"},
		{http.MethodGet, "/api/v1/stats/dev/cohort/senior/languages", "/api/v1/stats/dev/cohort/{cohort}/languages"},
		{http.MethodGet, "/api/v1/stats/dev/cohort/senior/metros", "/api/v1/stats/dev/cohort/{cohort}/metros"},
		{http.MethodGet, "/api/v1/stats/dev/cohort/senior/employers", "/api/v1/stats/dev/cohort/{cohort}/employers"},
		{http.MethodGet, "/api/v1/stats/dev/cohort/senior/employment-types", "/api/v1/stats/dev/cohort/{cohort}/employment-types"},
		{http.MethodGet, "/api/v1/stats/dev/cohort/senior/experience", "/api/v1/stats/dev/cohort/{cohort}/experience"},
		{http.MethodGet, "/api/v1/stats/new-postings-per-day", "/api/v1/stats/new-postings-per-day"},
		{http.MethodGet, "/api/v1/stats/listing-duration", "/api/v1/stats/listing-duration"},
		{http.MethodGet, "/api/v1/stats/active-jobs", "/api/v1/stats/active-jobs"},
		{http.MethodGet, "/api/v1/stats/salary-bands", "/api/v1/stats/salary-bands"},
		{http.MethodGet, "/api/v1/stats/salary-coverage", "/api/v1/stats/salary-coverage"},
		{http.MethodGet, "/health", "/health"},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			var m mux.RouteMatch
			if !a.router.Match(req, &m) || m.Route == nil {
				t.Fatalf("no route matched (err: %v)", m.MatchErr)
			}
			got, err := m.Route.GetPathTemplate()
			if err != nil {
				t.Fatalf("GetPathTemplate: %v", err)
			}
			if got != tc.wantTemplate {
				t.Fatalf("matched %q, want %q", got, tc.wantTemplate)
			}
		})
	}
}
