package api

import (
	"encoding/json"
	"net/http"
	"reflect"

	"job-scraper/internal/api/middleware"

	"github.com/rs/zerolog/log"
)

// respondJSON sends data as JSON. A nil slice is sent as [] and a nil map as {}, so
// clients never get null for an empty result.
func respondJSON(w http.ResponseWriter, data interface{}) {
	data = emptyIfNil(data)
	body, err := json.Marshal(data)
	if err != nil {
		log.Error().Err(err).Msg("Failed to encode response")
		respondError(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(append(body, '\n')); err != nil {
		// The status is already sent; the client most likely went away.
		log.Warn().Err(err).Msg("Failed to write response")
	}
}

// emptyIfNil replaces a nil slice or map by an empty one of the same type.
func emptyIfNil(data interface{}) interface{} {
	v := reflect.ValueOf(data)
	switch v.Kind() {
	case reflect.Slice:
		if v.IsNil() {
			return reflect.MakeSlice(v.Type(), 0, 0).Interface()
		}
	case reflect.Map:
		if v.IsNil() {
			return reflect.MakeMap(v.Type()).Interface()
		}
	}
	return data
}

// respondError sends an error as JSON {"error": message, "code": ...}; the code follows
// from the status (see middleware.CodeForStatus). Same argument order as http.Error.
func respondError(w http.ResponseWriter, message string, status int) {
	middleware.WriteError(w, status, middleware.CodeForStatus(status), message)
}
