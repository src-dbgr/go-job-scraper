package api

import (
	"net/http"
	"strings"

	"job-scraper/internal/services"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
)

func (a *API) getDevSkillMovers(w http.ResponseWriter, r *http.Request) {
	fromA, toA, fromB, toB, err := services.ParseSkillMoverWindows(r.URL.Query())
	if err != nil {
		http.Error(w, "invalid date params (use YYYY-MM-DD: fromA,toA,fromB,toB)", http.StatusBadRequest)
		return
	}
	result, err := a.jobStatsService.GetDevSkillMovers(fromA, toA, fromB, toB)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev skill movers")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevSkillShareByMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevSkillShareByMonth()
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev skill share by month")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevSkillShareForSkill(w http.ResponseWriter, r *http.Request) {
	skill := mux.Vars(r)["skill"]
	result, err := a.jobStatsService.GetDevSkillShareForSkill(skill)
	if err != nil {
		log.Error().Err(err).Str("skill", skill).Msg("Failed to get skill share series")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevRoleShareByMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevRoleShareByMonth()
	if err != nil {
		log.Error().Err(err).Msg("Failed to get role share by month")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevRemoteShareByMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevRemoteShareByMonth()
	if err != nil {
		log.Error().Err(err).Msg("Failed to get remote share by month")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevContractShareByMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevContractShareByMonth()
	if err != nil {
		log.Error().Err(err).Msg("Failed to get contract share by month")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevCohortSummary(w http.ResponseWriter, r *http.Request) {
	a.withCohort(w, mux.Vars(r)["cohort"], a.jobStatsService.GetDevCohortSummary)
}

func (a *API) getDevCohortTopSkills(w http.ResponseWriter, r *http.Request) {
	a.withCohort(w, mux.Vars(r)["cohort"], a.jobStatsService.GetDevCohortTopSkills)
}

func (a *API) getDevCohortRemote(w http.ResponseWriter, r *http.Request) {
	a.withCohort(w, mux.Vars(r)["cohort"], a.jobStatsService.GetDevCohortRemote)
}

func (a *API) getDevCohortLanguages(w http.ResponseWriter, r *http.Request) {
	a.withCohort(w, mux.Vars(r)["cohort"], a.jobStatsService.GetDevCohortLanguages)
}

func (a *API) getDevCohortMetros(w http.ResponseWriter, r *http.Request) {
	a.withCohort(w, mux.Vars(r)["cohort"], a.jobStatsService.GetDevCohortMetros)
}

func (a *API) getDevCohortEmployers(w http.ResponseWriter, r *http.Request) {
	a.withCohort(w, mux.Vars(r)["cohort"], a.jobStatsService.GetDevCohortEmployers)
}

func (a *API) getDevCohortEmploymentTypes(w http.ResponseWriter, r *http.Request) {
	a.withCohort(w, mux.Vars(r)["cohort"], a.jobStatsService.GetDevCohortEmploymentTypes)
}

func (a *API) getDevCohortExperience(w http.ResponseWriter, r *http.Request) {
	a.withCohort(w, mux.Vars(r)["cohort"], a.jobStatsService.GetDevCohortExperience)
}

func (a *API) withCohort(w http.ResponseWriter, cohort string, fetch func(string) ([]bson.M, error)) {
	result, err := fetch(cohort)
	if err != nil {
		if strings.Contains(err.Error(), "unknown cohort") {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		log.Error().Err(err).Str("cohort", cohort).Msg("Failed cohort stats")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}
