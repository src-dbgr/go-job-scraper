package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"time"

	"job-scraper/internal/config"
	"job-scraper/internal/services"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
)

// shutdownRetryAfter is the Retry-After (seconds) sent when a run is refused because the
// service is shutting down; a restarted instance should be up by then.
const shutdownRetryAfter = "30"

const statusRunning = "Running"

// handleScrape starts a run of one scraper in the background and answers 202 once the
// run is accepted. At most one API-triggered run per scraper runs at a time.
func (a *API) handleScrape(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["scraper"]

	s, ok := a.scrapers[name]
	cfg := a.scraperConfigs[name]
	if !ok || cfg == nil {
		http.Error(w, fmt.Sprintf("scraper %q not found", name), http.StatusNotFound)
		return
	}

	pages, err := parsePages(r.URL.Query().Get("pages"), cfg)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	prev, reserved := a.reserveRun(name, pages)
	if !reserved {
		http.Error(w, fmt.Sprintf("scraper %q is already running", name), http.StatusConflict)
		return
	}

	// The run may outlive the request, but not the process: drop the request's
	// cancellation; the ScraperService cancels the run on shutdown.
	wait, err := a.scraperService.StartScraping(context.WithoutCancel(r.Context()), s, pages)
	if err != nil {
		a.restoreStatus(name, prev)
		if errors.Is(err, services.ErrShuttingDown) {
			w.Header().Set("Retry-After", shutdownRetryAfter)
			http.Error(w, "service is shutting down", http.StatusServiceUnavailable)
			return
		}
		log.Error().Err(err).Str("scraper", name).Msg("Failed to start scraper")
		http.Error(w, "failed to start scraper", http.StatusInternalServerError)
		return
	}
	log.Info().Str("scraper", name).Int("pages", pages).Msg("Started scraper via API")
	go a.recordResult(name, wait)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]string{"message": "Scraping job started", "scraper": name, "pages": strconv.Itoa(pages)})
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

// reserveRun marks the scraper as running unless it already is. It returns the status
// it replaced, so that a refused start can restore it.
func (a *API) reserveRun(name string, pages int) (prev *ScraperStatus, ok bool) {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	if old, exists := a.statuses[name]; exists {
		if old.Status == statusRunning {
			return nil, false
		}
		prev = &old
	}
	a.statuses[name] = ScraperStatus{
		Name:      name,
		Status:    statusRunning,
		Pages:     pages,
		StartedAt: time.Now().UTC(),
	}
	return prev, true
}

// restoreStatus undoes reserveRun after the service refused the run.
func (a *API) restoreStatus(name string, prev *ScraperStatus) {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	if prev == nil {
		delete(a.statuses, name)
		return
	}
	a.statuses[name] = *prev
}

// recordResult waits for the run and keeps its outcome as the scraper's last status.
func (a *API) recordResult(name string, wait func() (*services.ScrapingResult, error)) {
	result, err := wait()
	finished := time.Now().UTC()

	a.statusMu.Lock()
	st := a.statuses[name]
	st.FinishedAt = &finished
	if result != nil {
		st.Status = result.Status
		st.Jobs = result.ProcessedJobs
		st.TotalJobs = result.TotalJobs
	}
	if err != nil {
		st.Error = err.Error()
		if st.Status == "" || st.Status == statusRunning {
			st.Status = "Failed"
		}
	}
	a.statuses[name] = st
	a.statusMu.Unlock()

	event := log.Info()
	if err != nil {
		event = log.Error().Err(err)
	}
	event.Str("scraper", name).
		Str("status", st.Status).
		Int("total_jobs", st.TotalJobs).
		Int("processed_jobs", st.Jobs).
		Msg("API-triggered scraping finished")
}

// handleScrapersStatus lists the last run of every scraper triggered over the API.
func (a *API) handleScrapersStatus(w http.ResponseWriter, r *http.Request) {
	a.statusMu.Lock()
	statuses := make([]ScraperStatus, 0, len(a.statuses))
	for _, st := range a.statuses {
		statuses = append(statuses, st)
	}
	a.statusMu.Unlock()
	sort.Slice(statuses, func(i, j int) bool { return statuses[i].Name < statuses[j].Name })

	respondJSON(w, statuses)
}
