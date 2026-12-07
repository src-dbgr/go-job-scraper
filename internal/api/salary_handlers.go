package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"job-scraper/internal/models"
	"job-scraper/internal/services"

	"github.com/rs/zerolog/log"
)

// maxExperienceMin bounds the experienceMin parameter of GET /stats/salary-bands.
const maxExperienceMin = 50

// parseSalaryBandFilter reads the optional parameters category (a job category,
// case-insensitive), experienceMin (0..50) and location (1 to 10 values of 1 to 100
// characters, matched like location-count).
func parseSalaryBandFilter(q url.Values) (services.SalaryBandFilter, error) {
	var f services.SalaryBandFilter
	if vals, ok := q["category"]; ok {
		if len(vals) != 1 {
			return f, errors.New("category must be given once")
		}
		f.Category = strings.ToUpper(strings.TrimSpace(vals[0]))
		if !models.IsValidJobCategory(f.Category) {
			return f, fmt.Errorf("unknown category %q", vals[0])
		}
	}
	if vals, ok := q["experienceMin"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(vals[0]))
		if len(vals) != 1 || err != nil || n < 0 || n > maxExperienceMin {
			return f, fmt.Errorf("experienceMin must be given once, as a whole number between 0 and %d", maxExperienceMin)
		}
		f.ExperienceMin = n
	}
	if vals, ok := q["location"]; ok {
		if len(vals) > maxLocationTerms {
			return f, fmt.Errorf("give at most %d location parameters", maxLocationTerms)
		}
		for _, v := range vals {
			v = strings.TrimSpace(v)
			if v == "" || len(v) > maxLocationTermLen {
				return f, fmt.Errorf("location must be 1 to %d characters", maxLocationTermLen)
			}
			f.Locations = append(f.Locations, v)
		}
	}
	return f, nil
}

// getSalaryBands answers GET /stats/salary-bands: p25, median and p75 of the yearly CHF
// salary midpoints, overall and per category, for groups of at least
// services.MinSalaryGroupSize jobs.
func (a *API) getSalaryBands(w http.ResponseWriter, r *http.Request) {
	f, err := parseSalaryBandFilter(r.URL.Query())
	if err != nil {
		respondError(w, err.Error(), http.StatusBadRequest)
		return
	}
	result, err := a.jobStats.GetSalaryBands(r.Context(), f)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get salary bands")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

// getSalaryCoverage answers GET /stats/salary-coverage: the share of jobs with a
// structured salary, overall, per category and per month.
func (a *API) getSalaryCoverage(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStats.GetSalaryCoverage(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get salary coverage")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}
