package api

import (
	"errors"
	"job-scraper/internal/apperrors"
	"net/http"
	"strconv"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
)

func (a *API) getJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 0 {
		limit = 50 // Default limit
	}

	jobs, err := a.storage.GetJobs(ctx)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get jobs")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	if len(jobs) > limit && limit > 0 {
		jobs = jobs[:limit]
	}

	respondJSON(w, jobs)
}

func (a *API) getJobByID(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	id := vars["id"]

	job, err := a.storage.GetJobByID(ctx, id)
	if err != nil {
		var notFoundErr *apperrors.NotFoundError
		if errors.As(err, &notFoundErr) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		log.Error().Err(err).Str("id", id).Msg("Failed to get job")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	respondJSON(w, job)
}

func (a *API) getJobUrls(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	urls, err := a.storage.GetExistingURLs(ctx)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get job URLs")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	respondJSON(w, urls)
}
