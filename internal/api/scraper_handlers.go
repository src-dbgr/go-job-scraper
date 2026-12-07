package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"job-scraper/internal/config"
	"job-scraper/internal/services"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
)

// shutdownRetryAfter is the Retry-After (seconds) sent when a run is refused because the
// service is shutting down; a restarted instance should be up by then.
const shutdownRetryAfter = "30"

// handleScrape starts a run of one scraper in the background and answers 202 once the
// run is accepted. At most one run per scraper (scheduled or API-triggered) runs at a time.
func (a *API) handleScrape(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["scraper"]

	s, ok := a.scrapers[name]
	cfg := a.scraperConfigs[name]
	if !ok || cfg == nil {
		respondError(w, fmt.Sprintf("scraper %q not found", name), http.StatusNotFound)
		return
	}

	pages, err := parsePages(r.URL.Query().Get("pages"), cfg)
	if err != nil {
		respondError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// The run may outlive the request, but not the process: drop the request's
	// cancellation; the ScraperService cancels the run on shutdown or timeout.
	wait, err := a.scraperService.StartScraping(context.WithoutCancel(r.Context()), name, s, pages)
	switch {
	case errors.Is(err, services.ErrAlreadyRunning):
		respondError(w, fmt.Sprintf("scraper %q is already running", name), http.StatusConflict)
		return
	case errors.Is(err, services.ErrShuttingDown):
		w.Header().Set("Retry-After", shutdownRetryAfter)
		respondError(w, "service is shutting down", http.StatusServiceUnavailable)
		return
	case err != nil:
		log.Error().Err(err).Str("scraper", name).Msg("Failed to start scraper")
		respondError(w, "failed to start scraper", http.StatusInternalServerError)
		return
	}
	log.Info().Str("scraper", name).Int("pages", pages).Msg("Started scraper via API")
	go logResult(name, wait)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	if err := json.NewEncoder(w).Encode(map[string]string{"message": "Scraping job started", "scraper": name, "pages": strconv.Itoa(pages)}); err != nil {
		// The status is already sent; the client most likely went away.
		log.Warn().Err(err).Str("scraper", name).Msg("Failed to write scrape response")
	}
}

// parsePages returns the page count from the query value: default_pages if empty,
// otherwise a number between 1 and max_pages.
func parsePages(raw string, cfg *config.ScraperConfig) (int, error) {
	if raw == "" {
		return cfg.DefaultPages, nil
	}
	p, err := strconv.Atoi(raw)
	if err != nil || p < 1 || p > cfg.MaxPages {
		return 0, fmt.Errorf("pages must be an integer between 1 and %d", cfg.MaxPages)
	}
	return p, nil
}

// logResult waits for an API-triggered run and logs its outcome; the ScraperService
// keeps it as the scraper's last status.
func logResult(name string, wait func() (*services.ScrapingResult, error)) {
	result, err := wait()
	event := log.Info()
	if err != nil {
		event = log.Error().Err(err)
	}
	event.Str("scraper", name).
		Str("status", result.Status).
		Int("total_jobs", result.TotalJobs).
		Int("processed_jobs", result.ProcessedJobs).
		Msg("API-triggered scraping finished")
}

// handleScrapersStatus lists the last run of every scraper, scheduled or API-triggered.
func (a *API) handleScrapersStatus(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, a.scraperService.Statuses())
}
