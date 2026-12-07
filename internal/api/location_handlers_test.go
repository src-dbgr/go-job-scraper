package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"job-scraper/internal/services"

	"go.mongodb.org/mongo-driver/bson"
)

func locationCountRequest(st *fakeStorage, query string) *httptest.ResponseRecorder {
	a := NewAPI(nil, st, nil, nil, services.NewStatsServices(st, testStaleAfter), Options{})
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/stats/location-count"+query, nil))
	return rec
}

func TestGetLocationCount(t *testing.T) {
	st := &fakeStorage{aggResult: []bson.M{{"count": int32(12)}}}
	rec := locationCountRequest(st, "?q=zurich&q=z%C3%BCrich")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"count":12}` {
		t.Fatalf("body = %s", got)
	}
	if len(st.pipelines) != 1 {
		t.Fatalf("AggregateJobs called %d times, want 1", len(st.pipelines))
	}
}

func TestGetLocationCountInvalid(t *testing.T) {
	long := strings.Repeat("x", maxLocationTermLen+1)
	for _, query := range []string{"", "?q=", "?q=%20", "?q=" + long, "?" + strings.Repeat("q=a&", maxLocationTerms+1)} {
		st := &fakeStorage{}
		rec := locationCountRequest(st, query)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%q: status = %d, want 400", query, rec.Code)
		}
		if len(st.pipelines) != 0 {
			t.Errorf("%q: AggregateJobs called despite invalid query", query)
		}
	}
}
