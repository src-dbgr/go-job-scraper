package api

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"job-scraper/internal/config"

	"github.com/rs/zerolog/log"
)

// getNewPostingsPerDay counts the jobs per day on which a scrape run first found them
// (firstSeen), as [{day, count}].
func (a *API) getNewPostingsPerDay(w http.ResponseWriter, r *http.Request) {
	result, err := a.listing.GetNewPostingsPerDay(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get new postings per day")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

// Bounds of the window parameter of GET /stats/listing-duration (API contract).
const (
	defaultListingWindow = 180 * 24 * time.Hour
	minListingWindow     = 24 * time.Hour
	maxListingWindow     = 3650 * 24 * time.Hour
)

// parseListingWindow reads the optional window parameter: whole days (180d) or a
// duration with unit, 1d..3650d.
func parseListingWindow(q url.Values) (time.Duration, error) {
	vals, ok := q["window"]
	if !ok {
		return defaultListingWindow, nil
	}
	if len(vals) != 1 {
		return 0, errors.New("window must be given once")
	}
	d, err := config.ParseDaysOrDuration(vals[0])
	if err != nil || d < minListingWindow || d > maxListingWindow {
		return 0, errors.New("window must be whole days (e.g. 180d) or a duration with unit, between 1d and 3650d")
	}
	return d, nil
}

// getListingDuration returns median, p75 and p90 of the days delisted jobs were listed
// (lastSeen - firstSeen), over all of them and per category, for the jobs last seen
// within window (default 180d) before the cutoff.
func (a *API) getListingDuration(w http.ResponseWriter, r *http.Request) {
	window, err := parseListingWindow(r.URL.Query())
	if err != nil {
		respondError(w, err.Error(), http.StatusBadRequest)
		return
	}
	result, err := a.listing.GetListingDuration(r.Context(), a.now(), window)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get listing duration")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

// getActiveJobs counts the jobs per listing state (active, delisted, uncertain, unknown)
// with the rules of GET /jobs?active=.
func (a *API) getActiveJobs(w http.ResponseWriter, r *http.Request) {
	result, err := a.listing.GetActiveJobCounts(r.Context(), a.now())
	if err != nil {
		log.Error().Err(err).Msg("Failed to count active jobs")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}
