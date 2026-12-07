package api

import (
	"context"
	"net/http"
	"strings"

	"job-scraper/internal/services"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
)

// getDevSkillMovers compares skill shares of two windows. Query: months=N (default
// services.DefaultSkillMoverMonths; last N months vs the N before) or all of
// fromA, toA, fromB, toB (YYYY-MM-DD, to exclusive).
func (a *API) getDevSkillMovers(w http.ResponseWriter, r *http.Request) {
	windows, err := services.ParseSkillMoverWindows(r.URL.Query(), a.now())
	if err != nil {
		respondError(w, err.Error(), http.StatusBadRequest)
		return
	}
	result, err := a.devTrends.GetDevSkillMovers(r.Context(), windows)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev skill movers")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevSkillShareByMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.devTrends.GetDevSkillShareByMonth(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev skill share by month")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevSkillShareForSkill(w http.ResponseWriter, r *http.Request) {
	skill := mux.Vars(r)["skill"]
	result, err := a.devTrends.GetDevSkillShareForSkill(r.Context(), skill)
	if err != nil {
		log.Error().Err(err).Str("skill", skill).Msg("Failed to get skill share series")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevRoleShareByMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.devTrends.GetDevRoleShareByMonth(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get role share by month")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevRemoteShareByMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.devTrends.GetDevRemoteShareByMonth(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get remote share by month")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevContractShareByMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.devTrends.GetDevContractShareByMonth(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get contract share by month")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevCohortSummary(w http.ResponseWriter, r *http.Request) {
	a.withCohort(r.Context(), w, mux.Vars(r)["cohort"], a.devTrends.GetDevCohortSummary)
}

func (a *API) getDevCohortTopSkills(w http.ResponseWriter, r *http.Request) {
	a.withCohort(r.Context(), w, mux.Vars(r)["cohort"], a.devTrends.GetDevCohortTopSkills)
}

func (a *API) getDevCohortRemote(w http.ResponseWriter, r *http.Request) {
	a.withCohort(r.Context(), w, mux.Vars(r)["cohort"], a.devTrends.GetDevCohortRemote)
}

func (a *API) getDevCohortLanguages(w http.ResponseWriter, r *http.Request) {
	a.withCohort(r.Context(), w, mux.Vars(r)["cohort"], a.devTrends.GetDevCohortLanguages)
}

func (a *API) getDevCohortMetros(w http.ResponseWriter, r *http.Request) {
	a.withCohort(r.Context(), w, mux.Vars(r)["cohort"], a.devTrends.GetDevCohortMetros)
}

func (a *API) getDevCohortEmployers(w http.ResponseWriter, r *http.Request) {
	a.withCohort(r.Context(), w, mux.Vars(r)["cohort"], a.devTrends.GetDevCohortEmployers)
}

func (a *API) getDevCohortEmploymentTypes(w http.ResponseWriter, r *http.Request) {
	a.withCohort(r.Context(), w, mux.Vars(r)["cohort"], a.devTrends.GetDevCohortEmploymentTypes)
}

func (a *API) getDevCohortExperience(w http.ResponseWriter, r *http.Request) {
	a.withCohort(r.Context(), w, mux.Vars(r)["cohort"], a.devTrends.GetDevCohortExperience)
}

func (a *API) withCohort(ctx context.Context, w http.ResponseWriter, cohort string, fetch func(context.Context, string) ([]bson.M, error)) {
	result, err := fetch(ctx, cohort)
	if err != nil {
		if strings.Contains(err.Error(), "unknown cohort") {
			respondError(w, err.Error(), http.StatusBadRequest)
			return
		}
		log.Error().Err(err).Str("cohort", cohort).Msg("Failed cohort stats")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}
