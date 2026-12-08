package scraper

import (
	"context"
	"time"

	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/models"

	"github.com/rs/zerolog/log"
)

// MetricsDecorator records the scraper metrics of every fetch operation. Their scraper
// label is the scraper's config key (e.g. "jobsch"), as in the run metrics of the
// ScraperService, not its display name.
type MetricsDecorator struct {
	scraper Scraper
	key     string // scraper label of the metrics
}

// NewMetricsDecorator wraps scraper; key is its config key, the scraper label.
func NewMetricsDecorator(key string, scraper Scraper) Scraper {
	return &MetricsDecorator{scraper: scraper, key: key}
}

func (d *MetricsDecorator) Scrape(ctx context.Context) ([]models.Job, error) {
	start := time.Now()
	log.Info().Msg("Scraper started successfully")
	jobs, err := d.scraper.Scrape(ctx)
	recordScrape(d.key, "scrape_error", start, len(jobs), err)
	return jobs, err
}

// recordScrape records duration, job count and errors for one scrape operation of the
// scraper with config key name.
func recordScrape(name, errorType string, start time.Time, jobCount int, err error) {
	duration := time.Since(start).Seconds()

	status := "success"
	if err != nil {
		status = "error"
		domains.ScraperErrors.WithLabelValues(name, errorType).Inc()
	}

	domains.ScrapingDuration.WithLabelValues(name, status).Observe(duration)
	domains.ScrapedJobsTotal.WithLabelValues(name, status).Add(float64(jobCount))
}

func (d *MetricsDecorator) Name() string {
	return d.scraper.Name()
}

// PaginatedMetricsDecorator implementiert auch das PaginatedScraper Interface
type PaginatedMetricsDecorator struct {
	MetricsDecorator
	scraper PaginatedScraper
}

// NewPaginatedMetricsDecorator wraps scraper; key is its config key, the scraper label.
func NewPaginatedMetricsDecorator(key string, scraper PaginatedScraper) PaginatedScraper {
	return &PaginatedMetricsDecorator{
		MetricsDecorator: MetricsDecorator{scraper: scraper, key: key},
		scraper:          scraper,
	}
}

func (d *PaginatedMetricsDecorator) ScrapePages(ctx context.Context, pages int) ([]models.Job, error) {
	start := time.Now()
	jobs, err := d.scraper.ScrapePages(ctx, pages)
	recordScrape(d.key, "scrape_pages_error", start, len(jobs), err)
	return jobs, err
}

// ScrapePage delegates to the underlying scraper when supported (JobCloud scrapers)
// and records the same metrics as Scrape and ScrapePages, once per page.
func (d *PaginatedMetricsDecorator) ScrapePage(ctx context.Context, page int, skipURLs map[string]bool) ([]models.Job, int, error) {
	type pageAware interface {
		ScrapePage(ctx context.Context, page int, skipURLs map[string]bool) ([]models.Job, int, error)
	}
	ps, ok := d.scraper.(pageAware)
	if !ok {
		return nil, 0, nil
	}
	start := time.Now()
	jobs, hitCount, err := ps.ScrapePage(ctx, page, skipURLs)
	recordScrape(d.key, "scrape_page_error", start, len(jobs), err)
	return jobs, hitCount, err
}
