package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"job-scraper/internal/api/middleware"
	"job-scraper/internal/services"

	"github.com/gorilla/mux"
	"go.mongodb.org/mongo-driver/bson"
)

// newStatsTestAPI wires the real statistics services over the fake storage.
func newStatsTestAPI(st *fakeStorage) *API {
	return NewAPI(nil, st, nil, nil, services.NewStatsServices(st, testStaleAfter), Options{})
}

// decodeError checks that rec holds a JSON error body and returns it.
func decodeError(t *testing.T, rec *httptest.ResponseRecorder) middleware.ErrorResponse {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json; body: %s", ct, rec.Body.String())
	}
	var body middleware.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not JSON: %v; body: %s", err, rec.Body.String())
	}
	if body.Error == "" || body.Code == "" {
		t.Fatalf("error body = %+v, want error and code set", body)
	}
	return body
}

func TestErrorResponsesAreJSON(t *testing.T) {
	cases := []struct {
		name, method, path, token string
		wantStatus                int
		wantCode                  string
	}{
		{"invalid query", http.MethodGet, "/api/v1/jobs?limit=0", "", http.StatusBadRequest, "VALIDATION_ERROR"},
		{"invalid job id", http.MethodGet, "/api/v1/jobs/doesnotexist", "", http.StatusBadRequest, "VALIDATION_ERROR"},
		{"unknown cohort", http.MethodGet, "/api/v1/stats/dev/cohort/nobody/summary", "", http.StatusBadRequest, "VALIDATION_ERROR"},
		{"invalid size type", http.MethodGet, "/api/v1/stats/companies-by-size/huge", "", http.StatusBadRequest, "VALIDATION_ERROR"},
		{"invalid skill-movers window", http.MethodGet, "/api/v1/stats/dev/skill-movers?months=0", "", http.StatusBadRequest, "VALIDATION_ERROR"},
		{"location-count without q", http.MethodGet, "/api/v1/stats/location-count", "", http.StatusBadRequest, "VALIDATION_ERROR"},
		{"unknown route", http.MethodGet, "/api/v1/nope", "", http.StatusNotFound, "NOT_FOUND"},
		{"missing token", http.MethodPost, "/api/v1/scrape/jobsch", "secret", http.StatusUnauthorized, "UNAUTHORIZED"},
		{"unknown scraper", http.MethodPost, "/api/v1/scrape/nope", "", http.StatusNotFound, "NOT_FOUND"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeStorage{}
			a := NewAPI(nil, st, nil, nil, services.NewStatsServices(st, testStaleAfter), Options{Token: tc.token})
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if got := decodeError(t, rec); got.Code != tc.wantCode {
				t.Fatalf("code = %q, want %q", got.Code, tc.wantCode)
			}
		})
	}
}

// TestEmptyStatsAreArrays requests every GET stats route against an empty database and
// expects [] (or an object), never null.
func TestEmptyStatsAreArrays(t *testing.T) {
	a := newStatsTestAPI(&fakeStorage{})
	params := strings.NewReplacer("{skill}", "go", "{sizeType}", "small", "{cohort}", "senior")

	var paths []string
	err := a.router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := route.GetPathTemplate()
		if err != nil || !strings.HasPrefix(tpl, "/api/v1/stats/") {
			return nil
		}
		if methods, _ := route.GetMethods(); len(methods) != 1 || methods[0] != http.MethodGet {
			return nil
		}
		paths = append(paths, params.Replace(tpl))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) < 40 {
		t.Fatalf("found only %d stats routes: %v", len(paths), paths)
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			if strings.HasSuffix(path, "/location-count") {
				path += "?q=bern"
			}
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d; body: %s", rec.Code, rec.Body.String())
			}
			body := strings.TrimSpace(rec.Body.String())
			if body == "null" || !json.Valid([]byte(body)) {
				t.Fatalf("body = %q, want [] or an object", body)
			}
			if strings.HasPrefix(body, "[") && body != "[]" {
				t.Fatalf("body = %q, want [] for an empty database", body)
			}
		})
	}
}

func TestEmptyIfNil(t *testing.T) {
	var nilSlice []bson.M
	var nilMap map[string]bool
	for _, tc := range []struct {
		in   interface{}
		want string
	}{
		{nilSlice, "[]"},
		{nilMap, "{}"},
		{[]int{1}, "[1]"},
		{map[string]int{"a": 1}, `{"a":1}`},
		{struct{}{}, "{}"},
	} {
		rec := httptest.NewRecorder()
		respondJSON(rec, tc.in)
		if got := strings.TrimSpace(rec.Body.String()); got != tc.want {
			t.Errorf("respondJSON(%#v) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestSkillMoversUsesRequestWindows(t *testing.T) {
	st := &fakeStorage{}
	a := newStatsTestAPI(st)
	a.now = func() time.Time { return time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC) }

	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/stats/dev/skill-movers?months=3", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body: %s", rec.Code, rec.Body.String())
	}
	if len(st.pipelines) != 2 {
		t.Fatalf("got %d aggregations, want 2 (early and late window)", len(st.pipelines))
	}
	window := func(i int) (time.Time, time.Time) {
		date := st.pipelines[i][0][0].Value.(bson.D)[1].Value.(bson.D)
		return date[0].Value.(time.Time), date[1].Value.(time.Time)
	}
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	if from, to := window(0); !from.Equal(day(2026, 6, 8)) || !to.Equal(day(2026, 9, 8)) {
		t.Errorf("early window = %s..%s, want 2026-06-08..2026-09-08", from, to)
	}
	if from, to := window(1); !from.Equal(day(2026, 9, 8)) || !to.Equal(day(2026, 12, 8)) {
		t.Errorf("late window = %s..%s, want 2026-09-08..2026-12-08", from, to)
	}
}
