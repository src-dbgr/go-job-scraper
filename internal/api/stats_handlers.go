package api

import (
	"errors"
	"net/http"

	"job-scraper/internal/services"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
)

func (a *API) getTopJobCategories(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetTopJobCategories(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get top job categories")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getAvgExperienceByCategory(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetAvgExperienceByCategory(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get average experience by category")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getRemoteVsOnsite(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetRemoteVsOnsite(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get remote vs onsite data")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getTopSkills(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetTopSkills(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get top skills")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getTopOptionalSkills(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetTopOptionalSkills(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get top optional skills")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getBenefitsByCompanySize(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetBenefitsByCompanySize(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get benefits by company size")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getAvgSalaryByEducation(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetAvgSalaryByEducation(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get average salary by education")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getJobPostingsTrend(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetJobPostingsTrend(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get job postings trend")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getLanguagesByLocation(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetLanguagesByLocation(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get languages by location")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getEmploymentTypes(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetEmploymentTypes(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get employment types")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getRemoteWorkByCategory(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetRemoteWorkByCategory(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get remote work by category")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getTechnologyTrends(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetTechnologyTrends(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get technology trends")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getJobRequirementsByLocation(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetJobRequirementsByLocation(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get job requirements by location")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getRemoteVsOnsiteByIndustry(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetRemoteVsOnsiteByIndustry(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get remote vs onsite by industry")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getJobCategoriesByCompanySize(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetJobCategoriesByCompanySize(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get job categories by company size")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getSkillsByExperienceLevel(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetSkillsByExperienceLevel(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get skills by experience level")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getCompaniesBySize(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetCompaniesBySize(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get companies by size")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getCompaniesBySizeAndType(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	sizeType := vars["sizeType"]
	result, err := a.jobStatsService.GetCompaniesBySizeAndType(r.Context(), sizeType)
	if errors.Is(err, services.ErrInvalidSizeType) {
		respondError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Error().Err(err).Str("sizeType", sizeType).Msg("Failed to get companies by size and type")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getCompanySizeDistribution(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetCompanySizeDistribution(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get company size distribution")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getJobPostingsPerDay(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetJobPostingsPerDay(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get job postings per day")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getJobPostingsPerMonth(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetJobPostingsPerMonth(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get job postings per month")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getJobPostingsPerCompany(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetJobPostingsPerCompany(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get job postings per company")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getMustSkillFrequencyPerDay(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	skill := vars["skill"]
	result, err := a.jobStatsService.GetMustSkillFrequencyPerDay(r.Context(), skill)
	if err != nil {
		log.Error().Err(err).Str("skill", skill).Msg("Failed to get must skill frequency per day")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getOptionalSkillFrequencyPerDay(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	skill := vars["skill"]
	result, err := a.jobStatsService.GetOptionalSkillFrequencyPerDay(r.Context(), skill)
	if err != nil {
		log.Error().Err(err).Str("skill", skill).Msg("Failed to get optional skill frequency per day")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}

func (a *API) getJobCategoryCounts(w http.ResponseWriter, r *http.Request) {
	result, err := a.jobStatsService.GetJobCategoryCounts(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to get job category counts")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	respondJSON(w, result)
}
