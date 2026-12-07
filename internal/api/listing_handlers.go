package api

import (
	"net/http"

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

// getListingDuration returns median, p75 and p90 of the days delisted jobs were listed
// (lastSeen - firstSeen), over all of them and per category.
func (a *API) getListingDuration(w http.ResponseWriter, r *http.Request) {
	result, err := a.listing.GetListingDuration(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get listing duration")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}
