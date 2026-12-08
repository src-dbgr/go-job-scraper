package jobsch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"job-scraper/internal/httpx"
	"job-scraper/internal/scraper"
)

// maxCheckBody bounds the part of a detail response CheckListing reads.
const maxCheckBody = 1 << 20

// CheckListing asks the portal once for detailURL, the detail URL of a stored job (see
// JobURL), and reports whether it still serves the job (see scraper.ListingChecker):
//   - 200: listed;
//   - 404 with the portal's "Could not find job" error: gone. A 404 without it (e.g. a
//     changed API path) is an error, so a wrong URL cannot mark jobs as delisted;
//   - 410: expired, with publication_end_date of the body as EndDate if readable;
//   - 429: scraper.ErrRateLimited;
//   - any other status, a redirect or a network error: an error.
//
// A URL outside this fetcher's base URL returns scraper.ErrNotPortalURL without a
// request.
func (f *JobsChFetcher) CheckListing(ctx context.Context, detailURL string) (scraper.ListingCheck, error) {
	prefix := strings.TrimRight(f.baseURL, "/") + "/public/search/job/"
	if f.baseURL == "" || !strings.HasPrefix(detailURL, prefix) || len(detailURL) == len(prefix) {
		return scraper.ListingCheck{}, scraper.ErrNotPortalURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, detailURL, nil)
	if err != nil {
		return scraper.ListingCheck{}, fmt.Errorf("error creating request: %w", err)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		var se *httpx.StatusError
		if errors.As(err, &se) && se.StatusCode == http.StatusTooManyRequests {
			return scraper.ListingCheck{}, fmt.Errorf("%w: %w", scraper.ErrRateLimited, err)
		}
		return scraper.ListingCheck{}, fmt.Errorf("error making request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() // a Close error on a client response body is not actionable

	switch resp.StatusCode {
	case http.StatusOK:
		discard(resp.Body)
		return scraper.ListingCheck{State: scraper.ListingListed}, nil
	case http.StatusTooManyRequests:
		discard(resp.Body)
		return scraper.ListingCheck{}, scraper.ErrRateLimited
	case http.StatusNotFound, http.StatusGone:
	default:
		discard(resp.Body)
		return scraper.ListingCheck{}, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCheckBody))
	if err != nil {
		return scraper.ListingCheck{}, fmt.Errorf("error reading response body: %w", err)
	}
	if resp.StatusCode == http.StatusGone {
		return scraper.ListingCheck{State: scraper.ListingExpired, EndDate: publicationEnd(body)}, nil
	}
	if !jobNotFound(body) {
		return scraper.ListingCheck{}, errors.New("status 404 without the portal's job-not-found error")
	}
	return scraper.ListingCheck{State: scraper.ListingGone}, nil
}

// jobNotFound reports whether body is the portal's error for an unknown job ID, e.g.
// {"error":"Could not find job with id ... for job detail view."}.
func jobNotFound(body []byte) bool {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil {
		return false
	}
	return strings.Contains(strings.ToLower(e.Error), "could not find job")
}

// publicationEnd returns publication_end_date of a detail body ("2026-08-30" or an RFC
// 3339 time) as midnight UTC of that day (the UTC day for a time); zero if it is
// missing or cannot be read.
func publicationEnd(body []byte) time.Time {
	var d struct {
		End string `json:"publication_end_date"`
	}
	if json.Unmarshal(body, &d) != nil {
		return time.Time{}
	}
	s := strings.TrimSpace(d.End)
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		if t, err = time.Parse(time.RFC3339, s); err != nil {
			return time.Time{}
		}
	}
	y, m, day := t.UTC().Date()
	return time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
}
