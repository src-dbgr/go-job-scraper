package api

import (
	"net/http"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
)

func (a *API) getDevRoleMix(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevRoleMix(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev role mix")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevTopSkills(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevTopSkills(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev top skills")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevTopOptionalSkills(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevTopOptionalSkills(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev top optional skills")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevRemoteVsOnsite(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevRemoteVsOnsite(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev remote vs onsite")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevRemoteByRole(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevRemoteByRole(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev remote by role")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevPostingsPerMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevPostingsPerMonth(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev postings per month")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevPostingsPerDay(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevPostingsPerDay(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev postings per day")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevEmployers(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevEmployers(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev employers")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevJobsByMetro(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevJobsByMetro(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev jobs by metro")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevLanguagesByMetro(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevLanguagesByMetro(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev languages by metro")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevSkillsByMetro(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetDevSkillsByMetro(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev skills by metro")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevMustSkillFrequencyPerDay(w http.ResponseWriter, r *http.Request) {
	skill := mux.Vars(r)["skill"]
	result, err := a.jobStatsService.GetDevMustSkillFrequencyPerDay(r.Context(), skill)
	if err != nil {
		log.Error().Err(err).Str("skill", skill).Msg("Failed to get dev must skill frequency")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}
