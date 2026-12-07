package services

import (
	"context"
	"fmt"
	"strings"
	"time"

	"job-scraper/internal/models"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// Cohorts of GET /stats/dev/cohort/{cohort}/*: architect, senior or dev (alias all or
// empty).

var architectCategories = []string{
	"SOFTWARE_ARCHITECT",
	"CLOUD_SOLUTIONS_ARCHITECT",
}

func seniorTitleRegex() primitive.Regex {
	return primitive.Regex{Pattern: `senior|lead|principal|staff|architect`, Options: "i"}
}

// cohortMatch returns the $match filter of a cohort; an unknown cohort is an error
// whose text contains "unknown cohort".
func cohortMatch(cohort string) (bson.D, error) {
	switch strings.ToLower(strings.TrimSpace(cohort)) {
	case "architect":
		return bson.D{{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: architectCategories}}}}, nil
	case "senior":
		return bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
			{Key: "$or", Value: bson.A{
				bson.D{{Key: "title", Value: seniorTitleRegex()}},
				bson.D{{Key: "yearsOfExperience", Value: bson.D{{Key: "$gte", Value: 5}}}},
			}},
		}, nil
	case "dev", "all", "":
		return devCategoryMatch(), nil
	default:
		return nil, fmt.Errorf("unknown cohort %q (use architect|senior|dev)", cohort)
	}
}

// aggregateCohort runs the cohort's $match followed by stages.
func (s *DevTrendsService) aggregateCohort(ctx context.Context, cohort string, timeout time.Duration, stages ...bson.D) ([]bson.M, error) {
	match, err := cohortMatch(cohort)
	if err != nil {
		return nil, err
	}
	pipeline := mongo.Pipeline{{{Key: "$match", Value: match}}}
	pipeline = append(pipeline, stages...)
	return s.aggregate(ctx, timeout, pipeline)
}

func (s *DevTrendsService) GetDevCohortTopSkills(ctx context.Context, cohort string) ([]bson.M, error) {
	stages := whitelistedSkillStages("mustSkills", "skill")
	stages = append(stages,
		groupCount("$skill"),
		sortDesc("count"),
		bson.D{{Key: "$limit", Value: 25}},
		renameIDWithCount("skill"),
	)
	return s.aggregateCohort(ctx, cohort, heavyQueryTimeout, stages...)
}

func (s *DevTrendsService) GetDevCohortRemote(ctx context.Context, cohort string) ([]bson.M, error) {
	return s.aggregateCohort(ctx, cohort, devQueryTimeout,
		groupCount("$remote"),
		bson.D{{Key: "$project", Value: bson.D{
			{Key: "workType", Value: workTypeExpr("$_id")},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	)
}

func (s *DevTrendsService) GetDevCohortLanguages(ctx context.Context, cohort string) ([]bson.M, error) {
	return s.aggregateCohort(ctx, cohort, devQueryTimeout,
		bson.D{{Key: "$unwind", Value: "$languages"}},
		groupCount("$languages"),
		sortDesc("count"),
		bson.D{{Key: "$limit", Value: 20}},
		renameIDWithCount("language"),
	)
}

func (s *DevTrendsService) GetDevCohortMetros(ctx context.Context, cohort string) ([]bson.M, error) {
	return s.aggregateCohort(ctx, cohort, devQueryTimeout,
		bson.D{{Key: "$addFields", Value: bson.D{{Key: "metro", Value: metroExpr()}}}},
		groupCount("$metro"),
		renameIDWithCount("metro"),
		sortDesc("count"),
	)
}

func (s *DevTrendsService) GetDevCohortEmployers(ctx context.Context, cohort string) ([]bson.M, error) {
	return s.aggregateCohort(ctx, cohort, devQueryTimeout,
		bson.D{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$company"},
			{Key: "numberOfPostings", Value: sumOne()},
			{Key: "mostRecentPost", Value: bson.D{{Key: "$max", Value: "$postingDate"}}},
		}}},
		sortDesc("numberOfPostings"),
		bson.D{{Key: "$limit", Value: 30}},
		bson.D{{Key: "$project", Value: bson.D{
			{Key: "companyName", Value: "$_id"},
			{Key: "numberOfPostings", Value: 1},
			{Key: "mostRecentPost", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	)
}

func (s *DevTrendsService) GetDevCohortEmploymentTypes(ctx context.Context, cohort string) ([]bson.M, error) {
	return s.aggregateCohort(ctx, cohort, devQueryTimeout,
		groupCount("$employmentType"),
		sortDesc("count"),
		bson.D{{Key: "$limit", Value: 15}},
		renameIDWithCount("employmentType"),
	)
}

func (s *DevTrendsService) GetDevCohortExperience(ctx context.Context, cohort string) ([]bson.M, error) {
	// Only yearsOfExperience > 0 — 0 is usually LLM "unknown", not junior.
	return s.aggregateCohort(ctx, cohort, devQueryTimeout,
		bson.D{{Key: "$match", Value: knownPositive("yearsOfExperience")}},
		bson.D{{Key: "$project", Value: bson.D{
			{Key: "bucket", Value: bson.D{{Key: "$switch", Value: bson.D{
				{Key: "branches", Value: bson.A{
					bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$yearsOfExperience", 2}}}}, {Key: "then", Value: "1-2y"}},
					bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$yearsOfExperience", 4}}}}, {Key: "then", Value: "3-4y"}},
					bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$yearsOfExperience", 7}}}}, {Key: "then", Value: "5-7y"}},
					bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$yearsOfExperience", 10}}}}, {Key: "then", Value: "8-10y"}},
				}},
				{Key: "default", Value: "11y+"},
			}}}},
		}}},
		groupCount("$bucket"),
		renameIDWithCount("bucket"),
	)
}

func (s *DevTrendsService) GetDevCohortSummary(ctx context.Context, cohort string) ([]bson.M, error) {
	raw, err := s.aggregateCohort(ctx, cohort, heavyQueryTimeout,
		bson.D{{Key: "$facet", Value: bson.D{
			{Key: "total", Value: bson.A{bson.D{{Key: "$count", Value: "n"}}}},
			{Key: "remote", Value: bson.A{
				bson.D{{Key: "$match", Value: bson.D{{Key: "remote", Value: true}}}},
				bson.D{{Key: "$count", Value: "n"}},
			}},
			{Key: "contract", Value: bson.A{
				bson.D{{Key: "$match", Value: bson.D{{Key: "employmentType", Value: primitive.Regex{
					Pattern: contractPattern, Options: "i",
				}}}}},
				bson.D{{Key: "$count", Value: "n"}},
			}},
			{Key: "exp", Value: bson.A{
				bson.D{{Key: "$match", Value: knownPositive("yearsOfExperience")}},
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: nil},
					{Key: "avg", Value: bson.D{{Key: "$avg", Value: "$yearsOfExperience"}}},
					{Key: "n", Value: sumOne()},
				}}},
			}},
		}}},
	)
	if err != nil || len(raw) == 0 {
		return nil, err
	}

	facetCount := func(key string) int {
		arr, _ := raw[0][key].(bson.A)
		if len(arr) == 0 {
			return 0
		}
		m, _ := arr[0].(bson.M)
		return toInt(m["n"])
	}

	total := facetCount("total")
	remote := facetCount("remote")
	contract := facetCount("contract")
	// Without a single known yearsOfExperience the average is unknown (null), not 0.
	var avgExp interface{}
	expN := 0
	if arr, ok := raw[0]["exp"].(bson.A); ok && len(arr) > 0 {
		if m, ok := arr[0].(bson.M); ok {
			expN = toInt(m["n"])
			if v, ok := toFloat(m["avg"]); ok && expN > 0 {
				avgExp = round1(v)
			}
		}
	}

	return []bson.M{
		{"metric": "jobs", "value": total},
		{"metric": "remotePct", "value": sharePct(remote, total)},
		{"metric": "contractPct", "value": sharePct(contract, total)},
		{"metric": "avgExperienceYears", "value": avgExp},
		{"metric": "experienceSampleSize", "value": expN},
	}, nil
}
