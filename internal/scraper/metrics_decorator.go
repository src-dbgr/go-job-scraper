package scraper

import (
	"context"
	"time"

	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/models"

	"github.com/rs/zerolog/log"
)

type MetricsDecorator struct {
	scraper Scraper
}

func NewMetricsDecorator(scraper Scraper) Scraper {
	return &MetricsDecorator{scraper: scraper}
}

func (d *MetricsDecorator) Scrape(ctx context.Context) ([]models.Job, error) {
	start := time.Now()
	log.Info().Msg("Scraper started successfully")
	jobs, err := d.scraper.Scrape(ctx)
	recordScrape(d.scraper.Name(), "scrape_error", start, len(jobs), err)
	return jobs, err
}

// recordScrape records duration, job count and errors for one scrape operation.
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

func NewPaginatedMetricsDecorator(scraper PaginatedScraper) PaginatedScraper {
	return &PaginatedMetricsDecorator{
		MetricsDecorator: MetricsDecorator{scraper: scraper},
		scraper:          scraper,
	}
}

func (d *PaginatedMetricsDecorator) ScrapePages(ctx context.Context, pages int) ([]models.Job, error) {
	start := time.Now()
	jobs, err := d.scraper.ScrapePages(ctx, pages)
	recordScrape(d.scraper.Name(), "scrape_pages_error", start, len(jobs), err)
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
	recordScrape(d.scraper.Name(), "scrape_page_error", start, len(jobs), err)
	return jobs, hitCount, err
}
