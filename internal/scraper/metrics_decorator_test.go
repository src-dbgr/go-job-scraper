package scraper

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/models"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
)

// fakePageScraper implements PaginatedScraper and the page-aware ScrapePage method.
type fakePageScraper struct {
	name string
	jobs []models.Job
	hits int
	err  error
}

func (f *fakePageScraper) Name() string { return f.name }
func (f *fakePageScraper) Scrape(ctx context.Context) ([]models.Job, error) {
	return f.jobs, f.err
}
func (f *fakePageScraper) ScrapePages(ctx context.Context, pages int) ([]models.Job, error) {
	return f.jobs, f.err
}
func (f *fakePageScraper) ScrapePage(ctx context.Context, page int, skipURLs map[string]bool) ([]models.Job, int, error) {
	return f.jobs, f.hits, f.err
}

type pageScraper interface {
	ScrapePage(ctx context.Context, page int, skipURLs map[string]bool) ([]models.Job, int, error)
}

var nameSeq atomic.Int64

// uniqueName gives each test run its own scraper label: the Prometheus collectors are
// process-global, so reusing a label would carry counts over with -count>1.
func uniqueName(base string) string {
	return fmt.Sprintf("%s-%d", base, nameSeq.Add(1))
}

// sampleCount returns how many observations the duration histogram holds for the labels.
func sampleCount(t *testing.T, name, status string) uint64 {
	t.Helper()
	m, ok := domains.ScrapingDuration.WithLabelValues(name, status).(prometheus.Metric)
	if !ok {
		t.Fatal("histogram observer is not a prometheus.Metric")
	}
	var out dto.Metric
	if err := m.Write(&out); err != nil {
		t.Fatalf("write histogram: %v", err)
	}
	return out.GetHistogram().GetSampleCount()
}

// displayName is the Name() of the fakes; the metrics must not use it as their label.
const displayName = "Fake Portal.ch"

func TestPaginatedMetricsDecorator_ScrapePage_Success(t *testing.T) {
	name := uniqueName("fake-page-success")
	fake := &fakePageScraper{name: displayName, jobs: []models.Job{{URL: "a"}, {URL: "b"}}, hits: 10}
	d := NewPaginatedMetricsDecorator(name, fake).(pageScraper)

	jobs, hits, err := d.ScrapePage(context.Background(), 1, nil)
	if err != nil || len(jobs) != 2 || hits != 10 {
		t.Fatalf("unexpected result: jobs=%d hits=%d err=%v", len(jobs), hits, err)
	}

	if got := testutil.ToFloat64(domains.ScrapedJobsTotal.WithLabelValues(name, "success")); got != 2 {
		t.Errorf("jobs_total{success} = %v, want 2", got)
	}
	if got := sampleCount(t, name, "success"); got != 1 {
		t.Errorf("duration sample count{success} = %d, want 1", got)
	}
	if got := testutil.ToFloat64(domains.ScraperErrors.WithLabelValues(name, "scrape_page_error")); got != 0 {
		t.Errorf("errors_total = %v, want 0", got)
	}
}

func TestPaginatedMetricsDecorator_ScrapePage_Error(t *testing.T) {
	name := uniqueName("fake-page-error")
	fake := &fakePageScraper{name: displayName, err: errors.New("boom")}
	d := NewPaginatedMetricsDecorator(name, fake).(pageScraper)

	if _, _, err := d.ScrapePage(context.Background(), 1, nil); err == nil {
		t.Fatal("expected error to be passed through")
	}

	if got := testutil.ToFloat64(domains.ScraperErrors.WithLabelValues(name, "scrape_page_error")); got != 1 {
		t.Errorf("errors_total{scrape_page_error} = %v, want 1", got)
	}
	if got := sampleCount(t, name, "error"); got != 1 {
		t.Errorf("duration sample count{error} = %d, want 1", got)
	}
	if got := testutil.ToFloat64(domains.ScrapedJobsTotal.WithLabelValues(name, "error")); got != 0 {
		t.Errorf("jobs_total{error} = %v, want 0", got)
	}
}

// Every metric of the decorator is labelled with the config key, never with Name().
func TestMetricsDecoratorLabelsByConfigKey(t *testing.T) {
	key := uniqueName("jobsch")
	fake := &fakePageScraper{name: displayName, jobs: []models.Job{{URL: "a"}}, err: errors.New("boom")}
	d := NewPaginatedMetricsDecorator(key, fake)
	if d.Name() != displayName {
		t.Errorf("Name() = %q, want the display name %q", d.Name(), displayName)
	}
	_, _ = d.Scrape(context.Background())
	_, _ = d.ScrapePages(context.Background(), 2)
	_, _, _ = d.(pageScraper).ScrapePage(context.Background(), 1, nil)

	for _, errorType := range []string{"scrape_error", "scrape_pages_error", "scrape_page_error"} {
		if got := testutil.ToFloat64(domains.ScraperErrors.WithLabelValues(key, errorType)); got != 1 {
			t.Errorf("errors_total{scraper=%q,error_type=%q} = %v, want 1", key, errorType, got)
		}
	}
	if got := testutil.ToFloat64(domains.ScrapedJobsTotal.WithLabelValues(key, "error")); got != 3 {
		t.Errorf("jobs_total{scraper=%q,status=error} = %v, want 3", key, got)
	}
	if got := sampleCount(t, key, "error"); got != 3 {
		t.Errorf("duration sample count{error} = %d, want 3", got)
	}
	for _, c := range []prometheus.Collector{domains.ScraperErrors, domains.ScrapedJobsTotal, domains.ScrapingDuration} {
		if n := countWithLabel(t, c, displayName); n != 0 {
			t.Errorf("%d series carry the display name as scraper label", n)
		}
	}
}

// countWithLabel returns how many series of c have the scraper label value.
func countWithLabel(t *testing.T, c prometheus.Collector, value string) int {
	t.Helper()
	ch := make(chan prometheus.Metric, 1024)
	c.Collect(ch)
	close(ch)
	n := 0
	for m := range ch {
		var out dto.Metric
		if err := m.Write(&out); err != nil {
			t.Fatalf("write metric: %v", err)
		}
		for _, l := range out.GetLabel() {
			if l.GetName() == "scraper" && l.GetValue() == value {
				n++
			}
		}
	}
	return n
}
