package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"job-scraper/internal/models"
	"job-scraper/internal/services"
	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
)

func getJobsRequest(t *testing.T, st *fakeStorage, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs"+query, nil)
	rec := httptest.NewRecorder()
	newTestAPI(st).ServeHTTP(rec, req)
	return rec
}

func TestGetJobsPagination(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  storage.JobListOptions
	}{
		{"defaults", "", storage.JobListOptions{Limit: 50}},
		{"explicit limit", "?limit=5", storage.JobListOptions{Limit: 5}},
		{"max limit", "?limit=500", storage.JobListOptions{Limit: 500}},
		{"skip", "?limit=10&skip=20", storage.JobListOptions{Limit: 10, Skip: 20}},
		{"offset alias", "?offset=7", storage.JobListOptions{Limit: 50, Skip: 7}},
		{"newest first", "?sort=-postingDate", storage.JobListOptions{Limit: 50}},
		{"oldest first", "?sort=postingDate", storage.JobListOptions{Limit: 50, Ascending: true}},
		{"last seen first", "?sort=-lastSeen", storage.JobListOptions{Limit: 50, SortBy: storage.SortLastSeen}},
		{"last seen oldest first", "?sort=lastSeen", storage.JobListOptions{Limit: 50, SortBy: storage.SortLastSeen, Ascending: true}},
		{"first seen", "?sort=-firstSeen", storage.JobListOptions{Limit: 50, SortBy: storage.SortFirstSeen}},
		{"first seen oldest first", "?sort=firstSeen", storage.JobListOptions{Limit: 50, SortBy: storage.SortFirstSeen, Ascending: true}},
		// The filters of the listing service at testNow (see services.ListingFilter).
		{"active", "?active=true", storage.JobListOptions{Limit: 50,
			Filter: testListingFilter(services.ListingActive)}},
		{"delisted", "?active=false&sort=-lastSeen", storage.JobListOptions{Limit: 50, SortBy: storage.SortLastSeen,
			Filter: testListingFilter(services.ListingDelisted)}},
		{"uncertain", "?active=uncertain", storage.JobListOptions{Limit: 50,
			Filter: testListingFilter(services.ListingUncertain)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &fakeStorage{}
			rec := getJobsRequest(t, st, tt.query)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
			}
			if len(st.listOpts) != 1 || !reflect.DeepEqual(st.listOpts[0], tt.want) {
				t.Fatalf("ListJobs options = %+v, want [%+v]", st.listOpts, tt.want)
			}
		})
	}
}

func testListingFilter(status services.ListingStatus) bson.D {
	return services.NewListingStatsService(nil, testListing).ListingFilter(status, testNow)
}

// The active filter is the listing service's: active=true is lastSeen within
// listing_stale_after (and not verified as delisted); false the safely or verified
// delisted.
func TestGetJobsActiveFilterContent(t *testing.T) {
	cutoff := testNow.Add(-testStaleAfter)
	if got := testListingFilter(services.ListingActive); len(got) != 2 || !reflect.DeepEqual(got[0],
		bson.E{Key: "lastSeen", Value: bson.D{{Key: "$gte", Value: cutoff}}}) || got[1].Key != "$expr" {
		t.Errorf("active filter = %v", got)
	}
	if got := testListingFilter(services.ListingDelisted); len(got) != 1 || got[0].Key != "$or" {
		t.Errorf("delisted filter = %v, want verified or (lastSeen < cutoff and a safe page)", got)
	}
}

func TestGetJobsInvalidParams(t *testing.T) {
	for _, query := range []string{
		"?limit=0",
		"?limit=-1",
		"?limit=501",
		"?limit=abc",
		"?limit=",
		"?skip=-1",
		"?skip=x",
		"?offset=-3",
		"?skip=1&offset=2",
		"?sort=title",
		"?sort=--lastSeen",
		"?sort=LastSeen",
		"?sort=-postingDate&sort=lastSeen",
		"?limit=1&limit=2",
		"?active=yes",
		"?active=Uncertain",
		"?active=",
		"?active=1",
		"?active=true&active=false",
	} {
		t.Run(query, func(t *testing.T) {
			st := &fakeStorage{}
			rec := getJobsRequest(t, st, query)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
			}
			if len(st.listOpts) != 0 {
				t.Fatalf("ListJobs called with %+v despite invalid query", st.listOpts)
			}
		})
	}
}

func TestGetJobsBodyAndTotal(t *testing.T) {
	st := &fakeStorage{
		list:  []models.Job{{Title: "Go Developer", Company: "ACME", Location: "Bern"}},
		total: 1234,
	}
	rec := getJobsRequest(t, st, "?limit=1")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("X-Total-Count"); got != "1234" {
		t.Fatalf("X-Total-Count = %q, want 1234", got)
	}
	// The body stays a plain array (backward compatible); description is not projected.
	var jobs []map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&jobs); err != nil {
		t.Fatalf("body is not a JSON array: %v", err)
	}
	if len(jobs) != 1 || jobs[0]["title"] != "Go Developer" {
		t.Fatalf("body = %+v", jobs)
	}
}

func TestGetJobsEmptyIsArray(t *testing.T) {
	rec := getJobsRequest(t, &fakeStorage{}, "")
	if body := rec.Body.String(); body != "[]\n" {
		t.Fatalf("body = %q, want []", body)
	}
	if got := rec.Header().Get("X-Total-Count"); got != "0" {
		t.Fatalf("X-Total-Count = %q, want 0", got)
	}
}

func TestGetJobsStorageError(t *testing.T) {
	rec := getJobsRequest(t, &fakeStorage{listErr: errors.New("boom")}, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}
