package services

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"job-scraper/internal/models"
)

// errPortalDown stands for a search page that could not be fetched (DNS error, 5xx
// after retries, ...).
var errPortalDown = errors.New("search page: unexpected status code: 503")

// pageFailScraper serves perPage new jobs on every page except the pages in fail, whose
// search request fails without any hit, as the JobCloud scraper reports it.
type pageFailScraper struct {
	perPage int
	fail    map[int]bool
}

func (f *pageFailScraper) Name() string                                 { return "Page Fail" }
func (f *pageFailScraper) Scrape(context.Context) ([]models.Job, error) { return nil, nil }
func (f *pageFailScraper) ScrapePage(_ context.Context, page int, _ map[string]bool) ([]models.Job, int, error) {
	if f.fail[page] {
		return nil, 0, errPortalDown
	}
	jobs := make([]models.Job, f.perPage)
	for i := range jobs {
		jobs[i] = models.Job{URL: fmt.Sprintf("https://example.test/pages/%d/%d", page, i)}
	}
	return jobs, len(jobs), nil
}

func TestFailedSearchPages(t *testing.T) {
	cases := []struct {
		name        string
		fail        map[int]bool
		status      string
		category    string
		failedPages int
		saved       int
	}{
		{"all pages fail", map[int]bool{1: true, 2: true, 3: true}, StatusFailed, "scrape failed", 3, 0},
		// Job failures decide the end state as before; a lost page alone does not.
		{"one of three fails", map[int]bool{2: true}, StatusCompleted, "", 1, 4},
		{"no page fails", nil, StatusCompleted, "", 0, 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := fmt.Sprintf("pages-%d", runKeySeq.Add(1))
			svc := NewScraperService(context.Background(), &fakeStorage{}, quickProcessor{}, 0,
				WithFailureThreshold(0.2, 5))

			res, err := svc.ExecuteScraping(context.Background(), key, &pageFailScraper{perPage: 2, fail: tc.fail}, 3)
			if res.Status != tc.status || (tc.category == "") != (err == nil) {
				t.Fatalf("result = %+v, err = %v, want status %q", res, err, tc.status)
			}
			if tc.category != "" && !errors.Is(err, errPortalDown) {
				t.Errorf("err = %v, want it to wrap the page error", err)
			}
			if res.FailedPages != tc.failedPages {
				t.Errorf("result failed pages = %d, want %d", res.FailedPages, tc.failedPages)
			}
			st := svc.Statuses()[0]
			if st.Status != tc.status || st.Error != tc.category || st.FailedPages != tc.failedPages || st.Saved != tc.saved {
				t.Errorf("RunStatus = %+v, want %s/%q failed_pages=%d saved=%d",
					st, tc.status, tc.category, tc.failedPages, tc.saved)
			}
			if got := runDurationCount(t, key, statusLabel(tc.status)); got != 1 {
				t.Errorf("run duration samples (%s) = %d, want 1", statusLabel(tc.status), got)
			}
		})
	}
}

// A run whose first search page is empty found nothing, but reached the portal.
func TestEmptyFirstPageCompletes(t *testing.T) {
	svc := NewScraperService(context.Background(), &fakeStorage{}, quickProcessor{}, 0)
	res, err := svc.ExecuteScraping(context.Background(), "empty-first-page", &pageFailScraper{perPage: 0}, 3)
	if err != nil || res.Status != StatusCompleted || res.FailedPages != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
}
