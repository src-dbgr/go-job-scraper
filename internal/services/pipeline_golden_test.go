package services

import (
	"context"
	"encoding/json"
	"errors"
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
	ctxs      []context.Context
}

func (g *goldenStorage) AggregateJobs(ctx context.Context, p mongo.Pipeline) ([]bson.M, error) {
	g.ctxs = append(g.ctxs, ctx)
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
		{"top-job-categories", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetTopJobCategories(ctx)
		}},
		{"avg-experience-by-category", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetAvgExperienceByCategory(ctx)
		}},
		{"remote-vs-onsite", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetRemoteVsOnsite(ctx)
		}},
		{"top-skills", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetTopSkills(ctx)
		}},
		{"top-optional-skills", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetTopOptionalSkills(ctx)
		}},
		{"benefits-by-company-size", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetBenefitsByCompanySize(ctx)
		}},
		{"avg-salary-by-education", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetAvgSalaryByEducation(ctx)
		}},
		{"job-postings-trend", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobPostingsTrend(ctx)
		}},
		{"languages-by-location", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetLanguagesByLocation(ctx)
		}},
		{"employment-types", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetEmploymentTypes(ctx)
		}},
		{"remote-work-by-category", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetRemoteWorkByCategory(ctx)
		}},
		{"technology-trends", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetTechnologyTrends(ctx)
		}},
		{"job-requirements-by-location", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobRequirementsByLocation(ctx)
		}},
		{"remote-vs-onsite-by-industry", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetRemoteVsOnsiteByIndustry(ctx)
		}},
		{"job-categories-by-company-size", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobCategoriesByCompanySize(ctx)
		}},
		{"skills-by-experience-level", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetSkillsByExperienceLevel(ctx)
		}},
		{"companies-by-size", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetCompaniesBySize(ctx)
		}},
		{"company-size-distribution", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetCompanySizeDistribution(ctx)
		}},
		{"job-postings-per-day", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobPostingsPerDay(ctx)
		}},
		{"job-postings-per-month", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobPostingsPerMonth(ctx)
		}},
		{"job-postings-per-company", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobPostingsPerCompany(ctx)
		}},
		{"mustskills", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetMustSkillFrequencyPerDay(ctx, "C++")
		}},
		{"optionalskills", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetOptionalSkillFrequencyPerDay(ctx, "go")
		}},
		{"job-categories-counts", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetJobCategoryCounts(ctx)
		}},
		{"location-count", [][]bson.M{{{"count": int32(7)}}}, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.CountJobsByLocation(ctx, []string{"Zürich", "a.b"})
		}},

		{"dev-role-mix", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevRoleMix(ctx)
		}},
		{"dev-top-skills", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevTopSkills(ctx)
		}},
		{"dev-top-optional-skills", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevTopOptionalSkills(ctx)
		}},
		{"dev-remote-vs-onsite", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevRemoteVsOnsite(ctx)
		}},
		{"dev-remote-by-role", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevRemoteByRole(ctx)
		}},
		{"dev-postings-per-month", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevPostingsPerMonth(ctx)
		}},
		{"dev-postings-per-day", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevPostingsPerDay(ctx)
		}},
		{"dev-employers", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevEmployers(ctx)
		}},
		{"dev-by-metro", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevJobsByMetro(ctx)
		}},
		{"dev-languages-by-metro", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevLanguagesByMetro(ctx)
		}},
		{"dev-skills-by-metro", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevSkillsByMetro(ctx)
		}},
		{"dev-mustskills", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevMustSkillFrequencyPerDay(ctx, "Go")
		}},

		{"dev-skill-share-by-month", skillShareResult, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevSkillShareByMonth(ctx)
		}},
		{"dev-skill-share-go", skillShareResult, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevSkillShareForSkill(ctx, " Go ")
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
		}}}, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevRoleShareByMonth(ctx)
		}},
		{"dev-remote-share-by-month", [][]bson.M{{
			{"_id": bson.M{"month": "2024-02", "remote": true}, "count": int32(3)},
			{"_id": bson.M{"month": "2024-02", "remote": false}, "count": int64(5)},
			{"_id": bson.M{"month": "2024-01", "remote": nil}, "count": 2.0},
			{"_id": bson.M{"month": "2024-01", "remote": true}, "count": int32(1)},
		}}, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevRemoteShareByMonth(ctx)
		}},
		{"dev-contract-share-by-month", [][]bson.M{{
			{"_id": "2024-01", "total": int32(9), "contract": int32(2)},
			{"_id": "2024-02", "total": int32(0), "contract": int32(0)},
		}}, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevContractShareByMonth(ctx)
		}},
		{"dev-cohort-invalid", passthrough, func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
			return s.GetDevCohortRemote(ctx, "nobody")
		}},
	}

	cohortCalls := []struct {
		name    string
		results [][]bson.M
		call    func(s *JobStatisticsService, ctx context.Context, cohort string) ([]bson.M, error)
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
				call: func(ctx context.Context, s *JobStatisticsService) (interface{}, error) {
					return c.call(s, ctx, cohort)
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

// TestStatsQueriesUseCallerContext checks that every stats query runs on the caller's
// ctx (cancelled with it) and with a timeout of its own.
func TestStatsQueriesUseCallerContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range goldenCases() {
		t.Run(tc.name, func(t *testing.T) {
			st := &goldenStorage{results: tc.results}
			_, _ = tc.call(ctx, NewJobStatisticsService(st))
			for i, qctx := range st.ctxs {
				if !errors.Is(qctx.Err(), context.Canceled) {
					t.Fatalf("query %d does not run on the caller's ctx (Err = %v)", i, qctx.Err())
				}
				if _, ok := qctx.Deadline(); !ok {
					t.Fatalf("query %d has no timeout", i)
				}
			}
		})
	}
}
