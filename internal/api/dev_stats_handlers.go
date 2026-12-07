package api

import (
	"net/http"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
)

func (a *API) getDevRoleMix(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevRoleMix(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev role mix")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevTopSkills(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevTopSkills(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev top skills")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevTopOptionalSkills(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevTopOptionalSkills(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev top optional skills")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevRemoteVsOnsite(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevRemoteVsOnsite(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev remote vs onsite")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevRemoteByRole(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevRemoteByRole(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev remote by role")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevPostingsPerMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevPostingsPerMonth(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev postings per month")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevPostingsPerDay(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevPostingsPerDay(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev postings per day")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevEmployers(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevEmployers(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev employers")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevJobsByMetro(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevJobsByMetro(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev jobs by metro")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevLanguagesByMetro(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevLanguagesByMetro(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev languages by metro")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevSkillsByMetro(w http.ResponseWriter, r *http.Request) {
	result, err := a.devStats.GetDevSkillsByMetro(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get dev skills by metro")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getDevMustSkillFrequencyPerDay(w http.ResponseWriter, r *http.Request) {
	skill := mux.Vars(r)["skill"]
	result, err := a.devStats.GetDevMustSkillFrequencyPerDay(r.Context(), skill)
	if err != nil {
		log.Error().Err(err).Str("skill", skill).Msg("Failed to get dev must skill frequency")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}
