package middleware

import (
	"encoding/json"
	"errors"
	"job-scraper/internal/apperrors"
	"net/http"

	"github.com/rs/zerolog/log"
)

// ErrorResponse is the body of every API error response.
type ErrorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

// WriteError sends status with the JSON body {"error": message, "code": code}.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(ErrorResponse{Error: message, Code: code}); err != nil {
		// The status is already sent; the client most likely went away.
		log.Warn().Err(err).Msg("Failed to write error response")
	}
}

// CodeForStatus returns the error code that API responses use for an HTTP status.
func CodeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return apperrors.ErrCodeValidation
	case http.StatusUnauthorized:
		return apperrors.ErrCodeUnauthorized
	case http.StatusNotFound:
		return apperrors.ErrCodeNotFound
	case http.StatusMethodNotAllowed:
		return apperrors.ErrCodeMethodNotAllowed
	case http.StatusConflict:
		return apperrors.ErrCodeConflict
	case http.StatusServiceUnavailable:
		return apperrors.ErrCodeUnavailable
	default:
		return apperrors.ErrCodeInternal
	}
}

func ErrorHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				log.Error().Interface("panic", err).Str("path", r.URL.Path).Msg("Recovered from panic in handler")
				handleError(w, apperrors.NewBaseError(apperrors.ErrCodeInternal, "Internal server error", nil))
			}
		}()

		next.ServeHTTP(w, r)
	})
}

func handleError(w http.ResponseWriter, err error) {
	var (
		notFound   *apperrors.NotFoundError
		scraping   *apperrors.ScrapingError
		processing *apperrors.ProcessingError
		base       *apperrors.BaseError
	)
	switch {
	case errors.As(err, &notFound):
		WriteError(w, http.StatusNotFound, notFound.Code, notFound.Message)
	case errors.As(err, &scraping):
		WriteError(w, http.StatusServiceUnavailable, scraping.Code, scraping.Message)
	case errors.As(err, &processing):
		WriteError(w, http.StatusInternalServerError, processing.Code, processing.Message)
	case errors.As(err, &base):
		WriteError(w, http.StatusInternalServerError, base.Code, base.Message)
	default:
		WriteError(w, http.StatusInternalServerError, apperrors.ErrCodeInternal, "An unexpected error occurred")
	}
}
