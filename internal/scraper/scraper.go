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

// RunObserver learns about the search hits a scraper does not return as jobs, so that a
// run can account for every hit it found. Implementations must be safe for concurrent
// use.
type RunObserver interface {
	// KnownSkipped is called with the detail URL of a hit whose details were not
	// fetched because the URL is already stored. The run records that the job is still
	// listed (lastSeen) from these calls.
	KnownSkipped(url string)
	// FetchFailed is called for a hit whose details could not be fetched; a fetch ended
	// by the cancellation of the run is not reported.
	FetchFailed()
}

type runObserverKey struct{}

// WithRunObserver returns a context whose scrape calls report to o.
func WithRunObserver(ctx context.Context, o RunObserver) context.Context {
	return context.WithValue(ctx, runObserverKey{}, o)
}

// RunObserverFrom returns the RunObserver of ctx; without one, an observer that ignores
// all reports.
func RunObserverFrom(ctx context.Context) RunObserver {
	if o, ok := ctx.Value(runObserverKey{}).(RunObserver); ok {
		return o
	}
	return nopObserver{}
}

type nopObserver struct{}

func (nopObserver) KnownSkipped(string) {}
func (nopObserver) FetchFailed()        {}
