package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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
	st := &fakeStorage{aggResult: []bson.M{{
		"classes": bson.A{bson.M{"_id": "counted", "n": int32(2)}, bson.M{"_id": "uncertain", "n": int32(3)}, bson.M{"_id": "seenOnce", "n": int32(1)}},
		"total":   bson.A{bson.M{"_id": 4.0, "n": int32(1)}, bson.M{"_id": 8.0, "n": int32(1)}},
		"byCategory": bson.A{
			bson.M{"_id": bson.M{"category": "SOFTWARE_DEVELOPER", "bucket": 4.0}, "n": int32(1)},
			bson.M{"_id": bson.M{"category": "SOFTWARE_DEVELOPER", "bucket": 8.0}, "n": int32(1)},
			bson.M{"_id": bson.M{"category": "DEVOPS_ENGINEER", "bucket": 8.0}, "n": int32(1)},
		},
	}}}
	rec := getRequest(t, st, "/api/v1/stats/listing-duration")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		StaleAfterDays float64  `json:"staleAfterDays"`
		WindowDays     float64  `json:"windowDays"`
		Count          int      `json:"count"`
		SeenOnce       int      `json:"seenOnce"`
		Uncertain      int      `json:"uncertain"`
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
	if got.StaleAfterDays != 7 || got.WindowDays != 180 || got.Count != 2 || got.SeenOnce != 1 || got.Uncertain != 3 ||
		got.MedianDays == nil || *got.MedianDays != 6 {
		t.Errorf("result = %+v", got)
	}
	if len(got.ByCategory) != 2 || got.ByCategory[0].Category != "SOFTWARE_DEVELOPER" || got.ByCategory[0].Count != 2 {
		t.Errorf("byCategory = %+v", got.ByCategory)
	}
	if len(st.pipelines) != 1 {
		t.Fatalf("pipelines = %d, want 1", len(st.pipelines))
	}
}

func TestListingDurationWindow(t *testing.T) {
	rec := getRequest(t, &fakeStorage{}, "/api/v1/stats/listing-duration?window=30d")
	var got map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || got["windowDays"] != 30.0 || got["since"] != "2026-10-31T12:00:00Z" {
		t.Errorf("window=30d: %d %v", rec.Code, got)
	}
	if got["count"] != 0.0 || got["medianDays"] != nil || got["byCategory"] == nil {
		t.Errorf("empty result = %v, want count 0, null percentiles and byCategory []", got)
	}
	for _, q := range []string{"window=180", "window=0d", "window=12h", "window=3651d", "window=half", "window=", "window=30d&window=60d"} {
		rec := getRequest(t, &fakeStorage{}, "/api/v1/stats/listing-duration?"+q)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", q, rec.Code)
		}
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

func TestActiveJobsEndpoint(t *testing.T) {
	st := &fakeStorage{aggResult: []bson.M{{
		"active":    bson.A{bson.M{"n": int32(412)}},
		"delisted":  bson.A{bson.M{"n": int32(1290)}},
		"uncertain": bson.A{bson.M{"n": int32(57)}},
		"unknown":   bson.A{bson.M{"n": int32(3)}},
	}}}
	rec := getRequest(t, st, "/api/v1/stats/active-jobs")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body: %s", rec.Code, rec.Body.String())
	}
	want := `{"active":412,"delisted":1290,"uncertain":57,"unknown":3,"staleAfterDays":7}` + "\n"
	if body := rec.Body.String(); body != want {
		t.Errorf("body = %s, want %s", body, want)
	}
	if len(st.pipelines) != 1 {
		t.Fatalf("pipelines = %d, want 1", len(st.pipelines))
	}

	// No jobs: all counts 0.
	rec = getRequest(t, &fakeStorage{}, "/api/v1/stats/active-jobs")
	want = `{"active":0,"delisted":0,"uncertain":0,"unknown":0,"staleAfterDays":7}` + "\n"
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("empty: %d %s, want %s", rec.Code, rec.Body.String(), want)
	}

	rec = getRequest(t, &fakeStorage{aggErr: errors.New("mongo down")}, "/api/v1/stats/active-jobs")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "mongo down") {
		t.Errorf("storage error: %d %s, want 500 without details", rec.Code, rec.Body.String())
	}
}
