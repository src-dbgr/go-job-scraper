package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

func getRequest(t *testing.T, st *fakeStorage, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	newTestAPI(st).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestListingDurationEndpoint(t *testing.T) {
	st := &fakeStorage{aggResult: []bson.M{
		{"days": 4.0, "jobCategories": bson.A{"SOFTWARE_DEVELOPER"}},
		{"days": 8.0, "jobCategories": bson.A{"SOFTWARE_DEVELOPER", "DEVOPS_ENGINEER"}},
		{"days": 0.0},
	}}
	rec := getRequest(t, st, "/api/v1/stats/listing-duration")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		StaleAfterDays float64  `json:"staleAfterDays"`
		Count          int      `json:"count"`
		SeenOnce       int      `json:"seenOnce"`
		MedianDays     *float64 `json:"medianDays"`
		ByCategory     []struct {
			Category   string   `json:"category"`
			Count      int      `json:"count"`
			MedianDays *float64 `json:"medianDays"`
		} `json:"byCategory"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.StaleAfterDays != 7 || got.Count != 2 || got.SeenOnce != 1 || got.MedianDays == nil || *got.MedianDays != 6 {
		t.Errorf("result = %+v", got)
	}
	if len(got.ByCategory) != 2 || got.ByCategory[0].Category != "SOFTWARE_DEVELOPER" || got.ByCategory[0].Count != 2 {
		t.Errorf("byCategory = %+v", got.ByCategory)
	}
	if len(st.pipelines) != 1 {
		t.Fatalf("pipelines = %d, want 1", len(st.pipelines))
	}
}

func TestListingDurationWithoutJobsHasNullPercentiles(t *testing.T) {
	rec := getRequest(t, &fakeStorage{}, "/api/v1/stats/listing-duration")
	var got map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["count"] != 0.0 || got["medianDays"] != nil || got["byCategory"] == nil {
		t.Errorf("empty result = %v, want count 0, null percentiles and byCategory []", got)
	}
}

func TestNewPostingsPerDayEndpoint(t *testing.T) {
	st := &fakeStorage{aggResult: []bson.M{{"day": "2026-12-01", "count": int32(3)}}}
	rec := getRequest(t, st, "/api/v1/stats/new-postings-per-day")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if body := rec.Body.String(); body != `[{"count":3,"day":"2026-12-01"}]`+"\n" {
		t.Errorf("body = %s", body)
	}
	rec = getRequest(t, &fakeStorage{}, "/api/v1/stats/new-postings-per-day")
	if body := rec.Body.String(); body != "[]\n" {
		t.Errorf("empty body = %q, want []", body)
	}
}
