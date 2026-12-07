package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/rs/zerolog/log"
)

const (
	maxLocationTerms   = 10
	maxLocationTermLen = 100
)

// getLocationCount answers GET /stats/location-count?q=bern[&q=...] with {"count": n}:
// the number of jobs whose location contains any q (case-insensitive, literal).
func (a *API) getLocationCount(w http.ResponseWriter, r *http.Request) {
	terms := r.URL.Query()["q"]
	if len(terms) == 0 || len(terms) > maxLocationTerms {
		respondError(w, fmt.Sprintf("give 1 to %d q parameters", maxLocationTerms), http.StatusBadRequest)
		return
	}
	for i, term := range terms {
		term = strings.TrimSpace(term)
		if term == "" || len(term) > maxLocationTermLen {
			respondError(w, fmt.Sprintf("q must be 1 to %d characters", maxLocationTermLen), http.StatusBadRequest)
			return
		}
		terms[i] = term
	}

	count, err := a.jobStatsService.CountJobsByLocation(r.Context(), terms)
	if err != nil {
		log.Error().Err(err).Msg("Failed to count jobs by location")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, map[string]int64{"count": count})
}
