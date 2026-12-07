package services

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata/pipelines/*.json")

// goldenStorage records every pipeline and answers the n-th AggregateJobs call with
// results[n] (the last entry once they run out, nil if there are none).
type goldenStorage struct {
	storage.Storage
	results   [][]bson.M
	pipelines []mongo.Pipeline
}

func (g *goldenStorage) AggregateJobs(_ context.Context, p mongo.Pipeline) ([]bson.M, error) {
	g.pipelines = append(g.pipelines, p)
	if len(g.results) == 0 {
		return nil, nil
	}
	n := len(g.pipelines) - 1
	if n >= len(g.results) {
		n = len(g.results) - 1
	}
	return g.results[n], nil
}

// passthrough is a plain aggregation result: methods without post-processing hand it on.
var passthrough = [][]bson.M{{{"_id": "x", "count": int32(1)}}}

type goldenCase struct {
	name    string
	results [][]bson.M
	call    func(ctx context.Context, s *JobStatisticsService) (interface{}, error)
}

func goldenCases() []goldenCase {
	cases := []goldenCase{
		{"top-job-categories", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetTopJobCategories()
		}},
		{"avg-experience-by-category", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetAvgExperienceByCategory()
		}},
		{"remote-vs-onsite", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetRemoteVsOnsite()
		}},
		{"top-skills", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetTopSkills()
		}},
		{"top-optional-skills", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetTopOptionalSkills()
		}},
		{"benefits-by-company-size", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetBenefitsByCompanySize()
		}},
		{"avg-salary-by-education", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetAvgSalaryByEducation()
		}},
		{"job-postings-trend", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobPostingsTrend()
		}},
		{"languages-by-location", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetLanguagesByLocation()
		}},
		{"employment-types", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetEmploymentTypes()
		}},
		{"remote-work-by-category", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetRemoteWorkByCategory()
		}},
		{"technology-trends", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetTechnologyTrends()
		}},
		{"job-requirements-by-location", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobRequirementsByLocation()
		}},
		{"remote-vs-onsite-by-industry", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetRemoteVsOnsiteByIndustry()
		}},
		{"job-categories-by-company-size", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobCategoriesByCompanySize()
		}},
		{"skills-by-experience-level", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetSkillsByExperienceLevel()
		}},
		{"companies-by-size", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetCompaniesBySize()
		}},
		{"company-size-distribution", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetCompanySizeDistribution()
		}},
		{"job-postings-per-day", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobPostingsPerDay()
		}},
		{"job-postings-per-month", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobPostingsPerMonth()
		}},
		{"job-postings-per-company", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobPostingsPerCompany()
		}},
		{"mustskills", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetMustSkillFrequencyPerDay("C++")
		}},
		{"optionalskills", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetOptionalSkillFrequencyPerDay("go")
		}},
		{"job-categories-counts", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobCategoryCounts()
		}},
		{"location-count", [][]bson.M{{{"count": int32(7)}}}, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.CountJobsByLocation(ctx, []string{"Zürich", "a.b"})
		}},

		{"dev-role-mix", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevRoleMix()
		}},
		{"dev-top-skills", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevTopSkills()
		}},
		{"dev-top-optional-skills", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevTopOptionalSkills()
		}},
		{"dev-remote-vs-onsite", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevRemoteVsOnsite()
		}},
		{"dev-remote-by-role", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevRemoteByRole()
		}},
		{"dev-postings-per-month", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevPostingsPerMonth()
		}},
		{"dev-postings-per-day", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevPostingsPerDay()
		}},
		{"dev-employers", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevEmployers()
		}},
		{"dev-by-metro", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevJobsByMetro()
		}},
		{"dev-languages-by-metro", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevLanguagesByMetro()
		}},
		{"dev-skills-by-metro", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevSkillsByMetro()
		}},
		{"dev-mustskills", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevMustSkillFrequencyPerDay("Go")
		}},

		{"dev-skill-share-by-month", skillShareResult, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevSkillShareByMonth()
		}},
		{"dev-skill-share-go", skillShareResult, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevSkillShareForSkill(" Go ")
		}},
		{"dev-skill-movers", [][]bson.M{
			windowResult(100, map[string]int{"go": 10, "java": 30}),
			windowResult(50, map[string]int{"go": 15, "rust": 1}),
		}, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevSkillMovers(ctx, SkillMoverWindows{
				EarlyFrom: day(2024, 1, 1), EarlyTo: day(2024, 7, 1),
				LateFrom: day(2024, 7, 1), LateTo: day(2025, 1, 1),
			})
		}},
		{"dev-role-share-by-month", [][]bson.M{{{
			"totals": bson.A{bson.M{"_id": "2024-02", "total": int32(4)}, bson.M{"_id": "2024-01", "total": int64(10)}},
			"roles": bson.A{
				bson.M{"_id": bson.M{"month": "2024-02", "category": "QA_ENGINEER"}, "count": int32(1)},
				bson.M{"_id": bson.M{"month": "2024-01", "category": "DATA_ENGINEER"}, "count": int32(3)},
				bson.M{"_id": bson.M{"month": "2024-01", "category": "BACKEND_DEVELOPER"}, "count": int32(7)},
				bson.M{"_id": bson.M{"month": "2024-03", "category": "QA_ENGINEER"}, "count": int32(2)},
			},
		}}}, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevRoleShareByMonth()
		}},
		{"dev-remote-share-by-month", [][]bson.M{{
			{"_id": bson.M{"month": "2024-02", "remote": true}, "count": int32(3)},
			{"_id": bson.M{"month": "2024-02", "remote": false}, "count": int64(5)},
			{"_id": bson.M{"month": "2024-01", "remote": nil}, "count": 2.0},
			{"_id": bson.M{"month": "2024-01", "remote": true}, "count": int32(1)},
		}}, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevRemoteShareByMonth()
		}},
		{"dev-contract-share-by-month", [][]bson.M{{
			{"_id": "2024-01", "total": int32(9), "contract": int32(2)},
			{"_id": "2024-02", "total": int32(0), "contract": int32(0)},
		}}, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevContractShareByMonth()
		}},
		{"dev-cohort-invalid", passthrough, func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevCohortRemote("nobody")
		}},
	}

	cohortCalls := []struct {
		name    string
		results [][]bson.M
		call    func(s *JobStatisticsService, cohort string) ([]bson.M, error)
	}{
		{"top-skills", passthrough, (*JobStatisticsService).GetDevCohortTopSkills},
		{"remote", passthrough, (*JobStatisticsService).GetDevCohortRemote},
		{"languages", passthrough, (*JobStatisticsService).GetDevCohortLanguages},
		{"metros", passthrough, (*JobStatisticsService).GetDevCohortMetros},
		{"employers", passthrough, (*JobStatisticsService).GetDevCohortEmployers},
		{"employment-types", passthrough, (*JobStatisticsService).GetDevCohortEmploymentTypes},
		{"experience", passthrough, (*JobStatisticsService).GetDevCohortExperience},
		{"summary", [][]bson.M{{{
			"total":    bson.A{bson.M{"n": int32(12)}},
			"remote":   bson.A{bson.M{"n": int32(5)}},
			"contract": bson.A{},
			"exp":      bson.A{bson.M{"_id": nil, "avg": 4.26, "n": int32(7)}},
		}}}, (*JobStatisticsService).GetDevCohortSummary},
	}
	for _, cohort := range []string{"architect", "senior", "dev"} {
		for _, c := range cohortCalls {
			cohort, c := cohort, c
			cases = append(cases, goldenCase{
				name:    "dev-cohort-" + cohort + "-" + c.name,
				results: c.results,
				call: func(_ context.Context, s *JobStatisticsService) (interface{}, error) {
					return c.call(s, cohort)
				},
			})
		}
	}
	return cases
}

var skillShareResult = [][]bson.M{{{
	"totals": bson.A{bson.M{"_id": "2024-01", "totalJobs": int32(10)}, bson.M{"_id": "2024-02", "totalJobs": int32(3)}},
	"skills": bson.A{
		bson.M{"_id": bson.M{"month": "2024-02", "skill": "go"}, "count": int32(1)},
		bson.M{"_id": bson.M{"month": "2024-01", "skill": "java"}, "count": int32(7)},
		bson.M{"_id": bson.M{"month": "2024-01", "skill": "go"}, "count": int32(3)},
		bson.M{"_id": bson.M{"month": "2024-03", "skill": "rust"}, "count": int32(2)},
	},
}}}

// goldenRecord is what a golden file holds: the pipelines sent to MongoDB, in order, as
// canonical Extended JSON (keeps key order and number types), and the JSON the API
// would send for the canned aggregation results.
type goldenRecord struct {
	Pipelines []json.RawMessage `json:"pipelines"`
	Result    json.RawMessage   `json:"result"`
	Error     string            `json:"error,omitempty"`
}

// TestStatsPipelinesGolden pins the pipeline of every stats endpoint and the
// post-processing of its result. Regenerate with: go test ./internal/services -run Golden -update
func TestStatsPipelinesGolden(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	seen := map[string]bool{}
	for _, tc := range goldenCases() {
		if seen[tc.name] {
			t.Fatalf("duplicate case %s", tc.name)
		}
		seen[tc.name] = true
		t.Run(tc.name, func(t *testing.T) {
			st := &goldenStorage{results: tc.results}
			out, err := tc.call(ctx, NewJobStatisticsService(st))

			rec := goldenRecord{Pipelines: []json.RawMessage{}}
			for _, p := range st.pipelines {
				stages := bson.A{}
				for _, stage := range p {
					stages = append(stages, stage)
				}
				ext, mErr := bson.MarshalExtJSON(bson.D{{Key: "pipeline", Value: stages}}, true, false)
				if mErr != nil {
					t.Fatal(mErr)
				}
				rec.Pipelines = append(rec.Pipelines, ext)
			}
			if err != nil {
				rec.Error = err.Error()
			}
			res, mErr := json.Marshal(out)
			if mErr != nil {
				t.Fatal(mErr)
			}
			rec.Result = res
			got, mErr := json.MarshalIndent(rec, "", "  ")
			if mErr != nil {
				t.Fatal(mErr)
			}
			got = append(got, '\n')

			path := filepath.Join("testdata", "pipelines", tc.name+".json")
			if *updateGolden {
				if wErr := os.MkdirAll(filepath.Dir(path), 0o755); wErr != nil {
					t.Fatal(wErr)
				}
				if wErr := os.WriteFile(path, got, 0o644); wErr != nil {
					t.Fatal(wErr)
				}
				return
			}
			want, rErr := os.ReadFile(path)
			if rErr != nil {
				t.Fatalf("%v (run with -update to create it)", rErr)
			}
			if string(got) != string(want) {
				t.Fatalf("%s differs from the golden file\n got: %s\nwant: %s", tc.name, got, want)
			}
		})
	}
}
