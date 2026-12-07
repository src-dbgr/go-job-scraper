package middleware

import (
	"encoding/json"
	"errors"
	"job-scraper/internal/apperrors"
	"net/http"

	"github.com/rs/zerolog/log"
)

func ErrorHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				handleError(w, apperrors.NewBaseError("INTERNAL_SERVER_ERROR", "Internal server error", nil))
			}
		}()

		next.ServeHTTP(w, r)
	})
}

func handleError(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")

	var statusCode int
	var response struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}

	var (
		notFound   *apperrors.NotFoundError
		scraping   *apperrors.ScrapingError
		processing *apperrors.ProcessingError
		base       *apperrors.BaseError
	)
	switch {
	case errors.As(err, &notFound):
		statusCode = http.StatusNotFound
		response.Code = notFound.Code
		response.Message = notFound.Message
	case errors.As(err, &scraping):
		statusCode = http.StatusServiceUnavailable
		response.Code = scraping.Code
		response.Message = scraping.Message
	case errors.As(err, &processing):
		statusCode = http.StatusInternalServerError
		response.Code = processing.Code
		response.Message = processing.Message
	case errors.As(err, &base):
		statusCode = http.StatusInternalServerError
		response.Code = base.Code
		response.Message = base.Message
	default:
		statusCode = http.StatusInternalServerError
		response.Code = apperrors.ErrCodeInternal
		response.Message = "An unexpected error occurred"
	}

	w.WriteHeader(statusCode)
	if err := json.NewEncoder(w).Encode(response); err != nil {
		// The status is already sent; the client most likely went away.
		log.Warn().Err(err).Msg("Failed to write error response")
	}
}
