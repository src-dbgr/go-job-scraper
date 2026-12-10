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

// testListing are the listing settings in the tests: the shipped defaults (7d, margin
// 1, 5 pages per scraper), so a job counts as safely delisted up to page 3.
var testListing = ListingOptions{
	StaleAfter:     7 * 24 * time.Hour,
	SafePageMargin: 1,
	Pages:          map[string]int{"jobup": 5, "jobsch": 5},
}

// listingNow is the clock of the listing statistics in the golden tests.
var listingNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// listingWindow is the default window of GET /stats/listing-duration.
const listingWindow = 180 * 24 * time.Hour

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
	call    func(ctx context.Context, s *StatsServices) (interface{}, error)
}

func goldenCases() []goldenCase {
	cases := []goldenCase{
		{"top-job-categories", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetTopJobCategories(ctx)
		}},
		{"avg-experience-by-category", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetAvgExperienceByCategory(ctx)
		}},
		{"remote-vs-onsite", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetRemoteVsOnsite(ctx)
		}},
		{"top-skills", topSkillsResult, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetTopSkills(ctx)
		}},
		{"top-optional-skills", topSkillsResult, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetTopOptionalSkills(ctx)
		}},
		{"benefits-by-company-size", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetBenefitsByCompanySize(ctx)
		}},
		{"avg-salary-by-education", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetAvgSalaryByEducation(ctx)
		}},
		{"job-postings-trend", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetJobPostingsTrend(ctx)
		}},
		{"languages-by-location", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetLanguagesByLocation(ctx)
		}},
		{"employment-types", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetEmploymentTypes(ctx)
		}},
		{"remote-work-by-category", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetRemoteWorkByCategory(ctx)
		}},
		{"technology-trends", skillsByResult("monthYear", "2024-01", "2024-02"), func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetTechnologyTrends(ctx)
		}},
		{"job-requirements-by-location", skillsByResult("location", "Zürich", "Bern"), func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetJobRequirementsByLocation(ctx)
		}},
		{"remote-vs-onsite-by-industry", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetRemoteVsOnsiteByIndustry(ctx)
		}},
		{"job-categories-by-company-size", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetJobCategoriesByCompanySize(ctx)
		}},
		{"skills-by-experience-level", skillsByResult("experienceLevel", "Senior", "Junior"), func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetSkillsByExperienceLevel(ctx)
		}},
		{"companies-by-size", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetCompaniesBySize(ctx)
		}},
		{"company-size-distribution", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetCompanySizeDistribution(ctx)
		}},
		{"job-postings-per-day", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetJobPostingsPerDay(ctx)
		}},
		{"job-postings-per-month", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetJobPostingsPerMonth(ctx)
		}},
		{"job-postings-per-company", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetJobPostingsPerCompany(ctx)
		}},
		{"mustskills", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetMustSkillFrequencyPerDay(ctx, "C++")
		}},
		{"optionalskills", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetOptionalSkillFrequencyPerDay(ctx, "go")
		}},
		{"job-categories-counts", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetJobCategoryCounts(ctx)
		}},
		{"location-count", [][]bson.M{{{"count": int32(7)}}}, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.CountJobsByLocation(ctx, []string{"Zürich", "a.b"})
		}},

		{"salary-bands", salaryBandsResult, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetSalaryBands(ctx, SalaryBandFilter{
				Category: "SOFTWARE_DEVELOPER", ExperienceMin: 3, Locations: []string{"Zürich", "a.b"},
			})
		}},
		{"salary-bands-unfiltered", salaryBandsResult, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetSalaryBands(ctx, SalaryBandFilter{})
		}},
		// Fewer than MinSalaryGroupSize jobs: counted, but no percentiles.
		{"salary-bands-small", [][]bson.M{{{
			"total":               bson.A{bson.M{"_id": 100000.0, "n": int32(4)}},
			"companies":           bson.A{bson.M{"n": int32(4)}},
			"byCategory":          bson.A{bson.M{"_id": bson.M{"category": "QA_ENGINEER", "bucket": 100000.0}, "n": int32(4)}},
			"byCategoryCompanies": bson.A{bson.M{"_id": "QA_ENGINEER", "n": int32(4)}},
		}}}, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetSalaryBands(ctx, SalaryBandFilter{ExperienceMin: 10})
		}},
		// Six jobs of two companies: fewer than MinSalaryGroupCompanies, no percentiles.
		{"salary-bands-few-companies", [][]bson.M{{{
			"total":               bson.A{bson.M{"_id": 100000.0, "n": int32(6)}},
			"companies":           bson.A{bson.M{"n": int32(2)}},
			"byCategory":          bson.A{bson.M{"_id": bson.M{"category": "QA_ENGINEER", "bucket": 100000.0}, "n": int32(6)}},
			"byCategoryCompanies": bson.A{bson.M{"_id": "QA_ENGINEER", "n": int32(2)}},
		}}}, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetSalaryBands(ctx, SalaryBandFilter{Locations: []string{"Lugano"}})
		}},
		{"salary-coverage", [][]bson.M{{{
			"total": bson.A{bson.M{"_id": nil, "total": int32(40), "withSalary": int32(9), "withText": int32(14), "withRate": int32(2)}},
			"byCategory": bson.A{
				bson.M{"_id": "DEVOPS_ENGINEER", "total": int32(10), "withSalary": int32(1), "withText": int32(2), "withRate": int32(0)},
				bson.M{"_id": "SOFTWARE_DEVELOPER", "total": int64(30), "withSalary": int32(8), "withText": int32(12), "withRate": int32(2)},
			},
			"byMonth": bson.A{
				bson.M{"_id": "2026-12", "total": int32(15), "withSalary": int32(5), "withText": int32(6), "withRate": int32(1)},
				bson.M{"_id": "2026-11", "total": int32(25), "withSalary": int32(4), "withText": int32(8), "withRate": int32(1)},
			},
		}}}, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Jobs.GetSalaryCoverage(ctx)
		}},

		{"new-postings-per-day", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Listing.GetNewPostingsPerDay(ctx)
		}},
		{"listing-duration", [][]bson.M{{{
			"classes": bson.A{
				bson.M{"_id": "counted", "n": int32(5)},
				bson.M{"_id": "uncertain", "n": int32(4)},
				bson.M{"_id": "seenOnce", "n": int32(2)},
				bson.M{"_id": "leftCensored", "n": int64(1)},
			},
			// Durations 2.5, 10, 10, 20, 30 days.
			"total": bson.A{
				bson.M{"_id": 10.0, "n": int32(2)},
				bson.M{"_id": 2.5, "n": int32(1)},
				bson.M{"_id": int32(30), "n": int32(1)},
				bson.M{"_id": 20.0, "n": int32(1)},
			},
			"byCategory": bson.A{
				bson.M{"_id": bson.M{"category": "SOFTWARE_DEVELOPER", "bucket": 10.0}, "n": int32(1)},
				bson.M{"_id": bson.M{"category": "SOFTWARE_DEVELOPER", "bucket": 20.0}, "n": int32(1)},
				bson.M{"_id": bson.M{"category": "DEVOPS_ENGINEER", "bucket": 10.0}, "n": int32(1)},
			},
		}}}, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Listing.GetListingDuration(ctx, listingNow, listingWindow)
		}},
		{"listing-duration-empty", [][]bson.M{{{"classes": bson.A{}, "total": bson.A{}, "byCategory": bson.A{}}}},
			func(ctx context.Context, s *StatsServices) (interface{}, error) {
				return s.Listing.GetListingDuration(ctx, listingNow, 30*24*time.Hour)
			}},

		{"active-jobs", [][]bson.M{{{
			"active":    bson.A{bson.M{"n": int32(412)}},
			"delisted":  bson.A{bson.M{"n": int32(1290)}},
			"uncertain": bson.A{bson.M{"n": int64(57)}},
			"unknown":   bson.A{}, // $count emits no document for 0 jobs
		}}}, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Listing.GetActiveJobCounts(ctx, listingNow)
		}},
		{"active-jobs-empty", nil, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Listing.GetActiveJobCounts(ctx, listingNow)
		}},

		{"dev-role-mix", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevRoleMix(ctx)
		}},
		{"dev-top-skills", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevTopSkills(ctx)
		}},
		{"dev-top-optional-skills", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevTopOptionalSkills(ctx)
		}},
		{"dev-remote-vs-onsite", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevRemoteVsOnsite(ctx)
		}},
		{"dev-remote-by-role", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevRemoteByRole(ctx)
		}},
		{"dev-postings-per-month", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevPostingsPerMonth(ctx)
		}},
		{"dev-postings-per-day", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevPostingsPerDay(ctx)
		}},
		{"dev-employers", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevEmployers(ctx)
		}},
		{"dev-by-metro", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevJobsByMetro(ctx)
		}},
		{"dev-languages-by-metro", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevLanguagesByMetro(ctx)
		}},
		{"dev-skills-by-metro", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevSkillsByMetro(ctx)
		}},
		{"dev-mustskills", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Dev.GetDevMustSkillFrequencyPerDay(ctx, "Go")
		}},

		{"dev-skill-share-by-month", skillShareResult, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Trends.GetDevSkillShareByMonth(ctx)
		}},
		{"dev-skill-share-go", skillShareResult, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Trends.GetDevSkillShareForSkill(ctx, " Go ")
		}},
		{"dev-skill-movers", [][]bson.M{
			windowResult(100, map[string]int{"go": 10, "java": 30}),
			windowResult(50, map[string]int{"go": 15, "rust": 1}),
		}, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Trends.GetDevSkillMovers(ctx, SkillMoverWindows{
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
		}}}, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Trends.GetDevRoleShareByMonth(ctx)
		}},
		{"dev-remote-share-by-month", [][]bson.M{{
			{"_id": bson.M{"month": "2024-02", "remote": true}, "count": int32(3)},
			{"_id": bson.M{"month": "2024-02", "remote": false}, "count": int64(5)},
			{"_id": bson.M{"month": "2024-01", "remote": nil}, "count": 2.0},
			{"_id": bson.M{"month": "2024-01", "remote": true}, "count": int32(1)},
		}}, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Trends.GetDevRemoteShareByMonth(ctx)
		}},
		{"dev-contract-share-by-month", [][]bson.M{{
			{"_id": "2024-01", "total": int32(9), "contract": int32(2)},
			{"_id": "2024-02", "total": int32(0), "contract": int32(0)},
		}}, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Trends.GetDevContractShareByMonth(ctx)
		}},
		{"dev-cohort-invalid", passthrough, func(ctx context.Context, s *StatsServices) (interface{}, error) {
			return s.Trends.GetDevCohortRemote(ctx, "nobody")
		}},
	}

	cohortCalls := []struct {
		name    string
		results [][]bson.M
		call    func(s *DevTrendsService, ctx context.Context, cohort string) ([]bson.M, error)
	}{
		{"top-skills", passthrough, (*DevTrendsService).GetDevCohortTopSkills},
		{"remote", passthrough, (*DevTrendsService).GetDevCohortRemote},
		{"languages", passthrough, (*DevTrendsService).GetDevCohortLanguages},
		{"metros", passthrough, (*DevTrendsService).GetDevCohortMetros},
		{"employers", passthrough, (*DevTrendsService).GetDevCohortEmployers},
		{"employment-types", passthrough, (*DevTrendsService).GetDevCohortEmploymentTypes},
		{"experience", passthrough, (*DevTrendsService).GetDevCohortExperience},
		{"summary", [][]bson.M{{{
			"total":    bson.A{bson.M{"n": int32(12)}},
			"remote":   bson.A{bson.M{"n": int32(5)}},
			"contract": bson.A{},
			"exp":      bson.A{bson.M{"_id": nil, "avg": 4.26, "n": int32(7)}},
		}}}, (*DevTrendsService).GetDevCohortSummary},
	}
	for _, cohort := range []string{"architect", "senior", "dev"} {
		for _, c := range cohortCalls {
			cohort, c := cohort, c
			cases = append(cases, goldenCase{
				name:    "dev-cohort-" + cohort + "-" + c.name,
				results: c.results,
				call: func(ctx context.Context, s *StatsServices) (interface{}, error) {
					return c.call(s.Trends, ctx, cohort)
				},
			})
		}
	}
	return cases
}

// salaryBandsResult: midpoints 90k, 100k (2x), 110k, 120k (2x), 150k overall of five
// companies; six SOFTWARE_DEVELOPER jobs of four companies and two DEVOPS_ENGINEER jobs
// (hidden: fewer than five).
var salaryBandsResult = [][]bson.M{{{
	"total": bson.A{
		bson.M{"_id": 100000.0, "n": int32(2)},
		bson.M{"_id": int32(90000), "n": int32(1)},
		bson.M{"_id": 120000.0, "n": int64(2)},
		bson.M{"_id": 110000.0, "n": int32(1)},
		bson.M{"_id": 150000.0, "n": int32(1)},
	},
	"companies": bson.A{bson.M{"n": int32(5)}},
	"byCategoryCompanies": bson.A{
		bson.M{"_id": "SOFTWARE_DEVELOPER", "n": int32(4)},
		bson.M{"_id": "DEVOPS_ENGINEER", "n": int64(2)},
	},
	"byCategory": bson.A{
		bson.M{"_id": bson.M{"category": "SOFTWARE_DEVELOPER", "bucket": 100000.0}, "n": int32(2)},
		bson.M{"_id": bson.M{"category": "SOFTWARE_DEVELOPER", "bucket": 120000.0}, "n": int32(2)},
		bson.M{"_id": bson.M{"category": "SOFTWARE_DEVELOPER", "bucket": 110000.0}, "n": int32(1)},
		bson.M{"_id": bson.M{"category": "SOFTWARE_DEVELOPER", "bucket": 150000.0}, "n": int32(1)},
		bson.M{"_id": bson.M{"category": "DEVOPS_ENGINEER", "bucket": 90000.0}, "n": int32(1)},
		bson.M{"_id": bson.M{"category": "DEVOPS_ENGINEER", "bucket": 120000.0}, "n": int32(1)},
	},
}}}

// spellings is the spellings list skillGroupStages builds: name, count, name, count...
func spellings(pairs ...interface{}) bson.A {
	out := bson.A{}
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, bson.M{"name": pairs[i], "count": pairs[i+1]})
	}
	return out
}

// topSkillsResult holds case variants as jobs stored before the skill normalisation
// have them: a skill outside the taxonomy takes its most frequent spelling, a taxonomy
// skill its canonical name, a tie the first spelling in byte order.
var topSkillsResult = [][]bson.M{{
	{"_id": "project management", "count": int32(166), "spellings": spellings("Project management", int32(103), "Project Management", int32(63))},
	{"_id": "java", "count": int64(12), "spellings": spellings("java", int32(7), "JAVA", int32(5))},
	{"_id": "data analysis", "count": int32(4), "spellings": spellings("data analysis", int32(2), "Data Analysis", int32(2))},
	{"_id": "kotlin", "count": int32(1), "spellings": spellings("kotlin", int32(1))},
}}

// skillsByResult is a nested result (_id.dim and _id.skill) with case variants spread
// over two dim values a and b: the display name is chosen over all rows, so
// "Project Management" (2 + 3) beats "Project management" (4) in both.
func skillsByResult(dim, a, b string) [][]bson.M {
	return [][]bson.M{{
		{"_id": bson.M{dim: a, "skill": "project management"}, "count": int32(6), "spellings": spellings("Project management", int32(4), "Project Management", int32(2))},
		{"_id": bson.M{dim: b, "skill": "project management"}, "count": int32(3), "spellings": spellings("Project Management", int32(3))},
		{"_id": bson.M{dim: a, "skill": "spring boot"}, "count": int32(2), "spellings": spellings("spring boot", int32(1), "SPRING BOOT", int32(1))},
		{"_id": bson.M{dim: b, "skill": "camunda"}, "count": int32(1), "spellings": spellings("Camunda", int32(1))},
	}}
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
			out, err := tc.call(ctx, NewStatsServices(st, testListing))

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
			_, _ = tc.call(ctx, NewStatsServices(st, testListing))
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
