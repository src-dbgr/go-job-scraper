package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

func TestSalaryBandsEndpoint(t *testing.T) {
	st := &fakeStorage{aggResult: []bson.M{{
		"total":               bson.A{bson.M{"_id": 100000.0, "n": int32(3)}, bson.M{"_id": 120000.0, "n": int32(2)}},
		"companies":           bson.A{bson.M{"n": int32(4)}},
		"byCategoryCompanies": bson.A{bson.M{"_id": "SOFTWARE_DEVELOPER", "n": int32(3)}, bson.M{"_id": "DEVOPS_ENGINEER", "n": int32(1)}},
		"byCategory": bson.A{
			bson.M{"_id": bson.M{"category": "SOFTWARE_DEVELOPER", "bucket": 100000.0}, "n": int32(3)},
			bson.M{"_id": bson.M{"category": "SOFTWARE_DEVELOPER", "bucket": 120000.0}, "n": int32(2)},
			bson.M{"_id": bson.M{"category": "DEVOPS_ENGINEER", "bucket": 120000.0}, "n": int32(1)},
		},
	}}}
	rec := getRequest(t, st, "/api/v1/stats/salary-bands?category=software_developer&experienceMin=3&location=Z%C3%BCrich&location=Bern")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Currency         string `json:"currency"`
		Count            int    `json:"count"`
		Median           *int   `json:"median"`
		HiddenCategories int    `json:"hiddenCategories"`
		ByCategory       []struct {
			Category string `json:"category"`
			Count    int    `json:"count"`
		} `json:"byCategory"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Currency != "CHF" || got.Count != 5 || got.Median == nil || *got.Median != 100000 || got.HiddenCategories != 1 {
		t.Errorf("result = %+v", got)
	}
	if len(got.ByCategory) != 1 || got.ByCategory[0].Category != "SOFTWARE_DEVELOPER" {
		t.Errorf("byCategory = %+v, want only SOFTWARE_DEVELOPER (DEVOPS_ENGINEER has fewer than 5 jobs)", got.ByCategory)
	}
	if len(st.pipelines) != 1 {
		t.Fatalf("pipelines = %d, want 1", len(st.pipelines))
	}
	match, _ := json.Marshal(st.pipelines[0][0])
	for _, want := range []string{`"SOFTWARE_DEVELOPER"`, `{"Key":"$gte","Value":3}`, `"Zürich"`, `"Bern"`, `"year","month"`} {
		if !strings.Contains(string(match), want) {
			t.Errorf("$match %s lacks %s", match, want)
		}
	}
}

func TestSalaryBandsInvalidParameters(t *testing.T) {
	for _, q := range []string{
		"category=NO_SUCH_ROLE",
		"category=QA_ENGINEER&category=DATA_ENGINEER",
		"experienceMin=-1",
		"experienceMin=51",
		"experienceMin=three",
		"experienceMin=1&experienceMin=2",
		"location=",
		"location=" + strings.Repeat("x", 101),
		"location=a&location=b&location=c&location=d&location=e&location=f&location=g&location=h&location=i&location=j&location=k",
	} {
		st := &fakeStorage{}
		rec := getRequest(t, st, "/api/v1/stats/salary-bands?"+q)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", q, rec.Code)
		}
		if got := decodeError(t, rec); got.Code != "VALIDATION_ERROR" {
			t.Errorf("%s: code = %q", q, got.Code)
		}
		if len(st.pipelines) != 0 {
			t.Errorf("%s: invalid input reached the storage", q)
		}
	}
}

func TestSalaryCoverageEndpoint(t *testing.T) {
	st := &fakeStorage{aggResult: []bson.M{{
		"total":      bson.A{bson.M{"_id": nil, "total": int32(4), "withSalary": int32(1), "withText": int32(2)}},
		"byCategory": bson.A{},
		"byMonth":    bson.A{bson.M{"_id": "2026-12", "total": int32(4), "withSalary": int32(1), "withText": int32(2)}},
	}}}
	rec := getRequest(t, st, "/api/v1/stats/salary-coverage")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{`"total":4`, `"withSalary":1`, `"percentage":25`, `"byCategory":[]`, `"month":"2026-12"`} {
		if !strings.Contains(body, want) {
			t.Errorf("body %s lacks %s", body, want)
		}
	}
}
