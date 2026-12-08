package jobsch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"job-scraper/internal/httpx"
	"job-scraper/internal/scraper"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkServer answers every detail request with status and body and counts requests.
func checkServer(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	return ts, &n
}

// checkClient is an httpx client like the one of verify-listings: no retry of 429, no
// redirects.
func checkClient() *httpx.Client {
	return httpx.New(httpx.Options{
		Name:        "test",
		MaxAttempts: 2,
		BackoffBase: 10 * time.Millisecond,
		NoRedirects: true,
		RetryStatus: func(code int) bool { return code == http.StatusServiceUnavailable },
	})
}

func TestCheckListing(t *testing.T) {
	// publication_end_date is the last day of the publication in Europe/Zurich: it
	// ends at the next midnight there (CEST in summer, CET in winter).
	summerEnd := time.Date(2026, 8, 30, 22, 0, 0, 0, time.UTC)
	winterEnd := time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		want    scraper.ListingCheck
		wantErr error // nil: no error; errAny: some error
	}{
		{"listed", http.StatusOK, `{"job_id":"x","title":"Dev"}`, scraper.ListingCheck{State: scraper.ListingListed}, nil},
		{"listed, id field and other case", http.StatusOK, `{"id":"X"}`, scraper.ListingCheck{State: scraper.ListingListed}, nil},
		{"200 with another job", http.StatusOK, `{"job_id":"y"}`, scraper.ListingCheck{}, errAny},
		{"200 without job id", http.StatusOK, `{"title":"Dev"}`, scraper.ListingCheck{}, errAny},
		{"200 block page", http.StatusOK, `<html>Please verify you are a human</html>`, scraper.ListingCheck{}, errAny},
		{"200 with a numeric id", http.StatusOK, `{"job_id":1}`, scraper.ListingCheck{}, errAny},
		{"gone", http.StatusNotFound, `{"error":"Could not find job with id x for job detail view."}`,
			scraper.ListingCheck{State: scraper.ListingGone}, nil},
		{"404 without the portal error", http.StatusNotFound, `<html>Not Found</html>`, scraper.ListingCheck{}, errAny},
		{"expired", http.StatusGone, `{"job_id":"x","publication_end_date":"2026-08-30"}`,
			scraper.ListingCheck{State: scraper.ListingExpired, EndDate: summerEnd}, nil},
		{"expired in winter", http.StatusGone, `{"publication_end_date":"2026-12-01"}`,
			scraper.ListingCheck{State: scraper.ListingExpired, EndDate: winterEnd}, nil},
		{"expired, RFC 3339 end", http.StatusGone, `{"publication_end_date":"2026-08-30T23:30:00+02:00"}`,
			scraper.ListingCheck{State: scraper.ListingExpired, EndDate: time.Date(2026, 8, 30, 21, 30, 0, 0, time.UTC)}, nil},
		{"expired without end date", http.StatusGone, `{"job_id":"x"}`,
			scraper.ListingCheck{State: scraper.ListingExpired}, nil},
		{"expired, unreadable end date", http.StatusGone, `{"publication_end_date":"30.08.2026"}`,
			scraper.ListingCheck{State: scraper.ListingExpired}, nil},
		{"rate limited", http.StatusTooManyRequests, ``, scraper.ListingCheck{}, scraper.ErrRateLimited},
		{"server error", http.StatusInternalServerError, ``, scraper.ListingCheck{}, errAny},
		{"redirect", http.StatusFound, ``, scraper.ListingCheck{}, errAny},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, n := checkServer(t, tc.status, tc.body)
			f := NewJobsChFetcher(checkClient(), ts.URL+"/api/v1")
			got, err := f.CheckListing(context.Background(), f.JobURL("x"))
			assert.Equal(t, int64(1), n.Load(), "one request")
			switch {
			case errors.Is(tc.wantErr, errAny):
				require.Error(t, err)
				assert.NotErrorIs(t, err, scraper.ErrRateLimited)
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
			default:
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

var errAny = errors.New("any error")

// A 429 that the client retried until it gave up is reported as rate limit too.
func TestCheckListingRateLimitAfterRetries(t *testing.T) {
	ts, n := checkServer(t, http.StatusTooManyRequests, ``)
	f := NewJobsChFetcher(httpx.New(httpx.Options{Name: "test", MaxAttempts: 2, BackoffBase: 10 * time.Millisecond}), ts.URL)
	_, err := f.CheckListing(context.Background(), f.JobURL("x"))
	require.ErrorIs(t, err, scraper.ErrRateLimited)
	assert.Equal(t, int64(2), n.Load())
}

func TestCheckListingTransportError(t *testing.T) {
	ts, _ := checkServer(t, http.StatusOK, ``)
	f := NewJobsChFetcher(checkClient(), ts.URL)
	url := f.JobURL("x")
	ts.Close() // connection refused
	_, err := f.CheckListing(context.Background(), url)
	require.Error(t, err)
	assert.NotErrorIs(t, err, scraper.ErrRateLimited)
}

// A trailing slash in base_url changes neither JobURL nor the check of the URLs it
// built.
func TestCheckListingTrailingSlash(t *testing.T) {
	ts, n := checkServer(t, http.StatusOK, `{"job_id":"x"}`)
	f := NewJobsChFetcher(checkClient(), ts.URL+"/api/v1/")
	got, err := f.CheckListing(context.Background(), f.JobURL("x"))
	require.NoError(t, err)
	assert.Equal(t, scraper.ListingListed, got.State)
	assert.Equal(t, int64(1), n.Load())
}

func TestCheckListingRejectsForeignURL(t *testing.T) {
	ts, n := checkServer(t, http.StatusOK, ``)
	f := NewJobsChFetcher(checkClient(), ts.URL+"/api/v1")
	for _, u := range []string{
		"https://elsewhere.test/api/v1/public/search/job/x",
		ts.URL + "/api/v1/public/search/job/",
		ts.URL + "/other/x",
		ts.URL + "/api/v1/public/search/job/x/extra",
		ts.URL + "/api/v1/public/search/job/x?y=1",
		"",
	} {
		_, err := f.CheckListing(context.Background(), u)
		assert.ErrorIs(t, err, scraper.ErrNotPortalURL, u)
	}
	assert.Equal(t, int64(0), n.Load(), "no request for a foreign URL")
}
