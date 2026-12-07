package scraper

import (
	"context"
	"errors"
	"job-scraper/internal/models"
)

// ErrAbortRun marks an error that ends the whole run, not just one page: the caller
// keeps the jobs returned with it but requests no further pages and reports the run as
// failed. Scraper-specific errors wrap it (e.g. jobsch.ErrTooManyFailures).
var ErrAbortRun = errors.New("scrape run aborted")

// Scraper ist das Basis-Interface für alle Scraper
type Scraper interface {
	Scrape(ctx context.Context) ([]models.Job, error)
	Name() string
}

// PaginatedScraper ist ein erweitertes Interface für Scraper mit Paging-Unterstützung
type PaginatedScraper interface {
	Scraper
	ScrapePages(ctx context.Context, pages int) ([]models.Job, error)
}
