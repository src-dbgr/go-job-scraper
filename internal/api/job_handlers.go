package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"job-scraper/internal/apperrors"
	"job-scraper/internal/models"
	"job-scraper/internal/storage"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Page bounds of GET /api/v1/jobs. They are part of the API contract (README), not
// deployment configuration.
const (
	defaultJobsLimit = 50
	maxJobsLimit     = 500
)

// getJobs returns one page of jobs (newest first by default) as a JSON array without the
// description field; X-Total-Count carries the number of all jobs.
//
// Query: limit (1..500, default 50), skip or offset (>= 0), sort (-postingDate | postingDate).
func (a *API) getJobs(w http.ResponseWriter, r *http.Request) {
	opts, err := parseJobListOptions(r.URL.Query())
	if err != nil {
		respondError(w, err.Error(), http.StatusBadRequest)
		return
	}

	jobs, total, err := a.storage.ListJobs(r.Context(), opts)
	if err != nil {
		log.Error().Err(err).Msg("Failed to list jobs")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if jobs == nil {
		jobs = []models.Job{}
	}

	w.Header().Set("X-Total-Count", strconv.FormatInt(total, 10))
	respondJSON(w, jobs)
}

func parseJobListOptions(q url.Values) (storage.JobListOptions, error) {
	opts := storage.JobListOptions{Limit: defaultJobsLimit}

	limit, ok, err := intParam(q, "limit")
	if err != nil {
		return opts, err
	}
	if ok {
		if limit < 1 || limit > maxJobsLimit {
			return opts, fmt.Errorf("limit must be between 1 and %d", maxJobsLimit)
		}
		opts.Limit = limit
	}

	skip, hasSkip, err := intParam(q, "skip")
	if err != nil {
		return opts, err
	}
	offset, hasOffset, err := intParam(q, "offset")
	if err != nil {
		return opts, err
	}
	if hasSkip && hasOffset {
		return opts, errors.New("use either skip or offset, not both")
	}
	if hasOffset {
		skip = offset
	}
	if skip < 0 {
		return opts, errors.New("skip/offset must not be negative")
	}
	opts.Skip = skip

	if vals, ok := q["sort"]; ok {
		if len(vals) != 1 {
			return opts, errors.New("sort must be given once")
		}
		switch vals[0] {
		case "-postingDate":
		case "postingDate":
			opts.Ascending = true
		default:
			return opts, errors.New("sort must be -postingDate or postingDate")
		}
	}
	return opts, nil
}

// intParam reads an optional integer query parameter that may appear at most once.
func intParam(q url.Values, name string) (int64, bool, error) {
	vals, ok := q[name]
	if !ok {
		return 0, false, nil
	}
	if len(vals) != 1 {
		return 0, false, fmt.Errorf("%s must be given once", name)
	}
	v, err := strconv.ParseInt(vals[0], 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("%s must be an integer", name)
	}
	return v, true, nil
}

func (a *API) getJobByID(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	id := vars["id"]
	if _, err := primitive.ObjectIDFromHex(id); err != nil {
		respondError(w, "invalid job id: want a 24-character hex ObjectID", http.StatusBadRequest)
		return
	}

	job, err := a.storage.GetJobByID(ctx, id)
	if err != nil {
		var notFoundErr *apperrors.NotFoundError
		if errors.As(err, &notFoundErr) {
			respondError(w, notFoundErr.Message, http.StatusNotFound)
			return
		}
		log.Error().Err(err).Str("id", id).Msg("Failed to get job")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	respondJSON(w, job)
}

func (a *API) getJobUrls(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	urls, err := a.storage.GetExistingURLs(ctx)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get job URLs")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	respondJSON(w, urls)
}
