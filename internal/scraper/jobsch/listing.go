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

	_ "time/tzdata" // the alpine runtime image ships no zoneinfo

	"job-scraper/internal/httpx"
	"job-scraper/internal/scraper"
)

// maxCheckBody bounds the part of a detail response CheckListing reads.
const maxCheckBody = 1 << 20

// portalLocation is the time zone of the dates the JobCloud portals state.
var portalLocation = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		panic(err) // cannot happen: time/tzdata is embedded
	}
	return loc
}()

// CheckListing asks the portal once for detailURL, the detail URL of a stored job (see
// JobURL), and reports whether it still serves the job (see scraper.ListingChecker):
//   - 200 with a JSON body whose job_id (or id) is the job ID at the end of the URL:
//     listed. Any other 200 (e.g. a CDN or block page) is an error, so a wrong answer
//     cannot mark jobs as listed;
//   - 404 with the portal's "Could not find job" error: gone. A 404 without it (e.g. a
//     changed API path) is an error, so a wrong URL cannot mark jobs as delisted;
//   - 410: expired, with the end of publication_end_date as EndDate if readable;
//   - 429: scraper.ErrRateLimited;
//   - any other status, a redirect or a network error: an error.
//
// A URL that JobURL does not build for this fetcher's base URL returns
// scraper.ErrNotPortalURL without a request.
func (f *JobsChFetcher) CheckListing(ctx context.Context, detailURL string) (scraper.ListingCheck, error) {
	// The prefix is built exactly like JobURL builds the stored URLs (also with a
	// trailing slash in base_url), so every URL this fetcher stored matches.
	prefix := f.JobURL("")
	id := strings.TrimPrefix(detailURL, prefix)
	if f.baseURL == "" || !strings.HasPrefix(detailURL, prefix) || id == "" || strings.ContainsAny(id, "/?#") {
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
	case http.StatusOK, http.StatusNotFound, http.StatusGone:
	case http.StatusTooManyRequests:
		discard(resp.Body)
		return scraper.ListingCheck{}, scraper.ErrRateLimited
	default:
		discard(resp.Body)
		return scraper.ListingCheck{}, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCheckBody))
	if err != nil {
		return scraper.ListingCheck{}, fmt.Errorf("error reading response body: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		if !isJobDetail(body, id) {
			return scraper.ListingCheck{}, errors.New("status 200 without the job's detail JSON (job_id does not match)")
		}
		return scraper.ListingCheck{State: scraper.ListingListed}, nil
	case http.StatusGone:
		return scraper.ListingCheck{State: scraper.ListingExpired, EndDate: publicationEnd(body)}, nil
	}
	if !jobNotFound(body) {
		return scraper.ListingCheck{}, errors.New("status 404 without the portal's job-not-found error")
	}
	return scraper.ListingCheck{State: scraper.ListingGone}, nil
}

// isJobDetail reports whether body is a JSON object whose job_id or id is id (case
// insensitive: UUIDs may differ in case).
func isJobDetail(body []byte, id string) bool {
	var d struct {
		JobID json.RawMessage `json:"job_id"`
		ID    json.RawMessage `json:"id"`
	}
	if json.Unmarshal(body, &d) != nil {
		return false
	}
	for _, raw := range []json.RawMessage{d.JobID, d.ID} {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.EqualFold(strings.TrimSpace(s), id) {
			return true
		}
	}
	return false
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

// publicationEnd returns when the publication of a detail body ends: for
// publication_end_date "2026-08-30" (the last day it is published) the end of that day
// in Europe/Zurich, i.e. the next midnight there, in UTC; for an RFC 3339 time that
// time in UTC. Zero if the field is missing or cannot be read.
func publicationEnd(body []byte) time.Time {
	var d struct {
		End string `json:"publication_end_date"`
	}
	if json.Unmarshal(body, &d) != nil {
		return time.Time{}
	}
	s := strings.TrimSpace(d.End)
	if day, err := time.ParseInLocation(time.DateOnly, s, portalLocation); err == nil {
		return day.AddDate(0, 0, 1).UTC()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}
