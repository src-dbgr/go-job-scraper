package services

import (
	"context"

	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// JobStatsService serves the statistics over all jobs (GET /stats/*, without /dev).
type JobStatsService struct {
	aggregator
}

func NewJobStatsService(st storage.Storage) *JobStatsService {
	return &JobStatsService{aggregator{storage: st}}
}

func (s *JobStatsService) GetTopJobCategories(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$jobCategories"}},
		groupCount("$jobCategories"),
		sortDesc("count"),
		{{Key: "$limit", Value: 10}},
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetJobCategoryCounts(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$jobCategories"}},
		groupCount("$jobCategories"),
		sortDesc("count"),
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetRemoteVsOnsite(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		groupCount("$remote"),
		{{Key: "$project", Value: bson.D{
			{Key: "workType", Value: workTypeExpr("$_id")},
			{Key: "count", Value: 1},
		}}},
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetTopSkills(ctx context.Context) ([]bson.M, error) {
	return s.topSkills(ctx, "mustSkills")
}

func (s *JobStatsService) GetTopOptionalSkills(ctx context.Context) ([]bson.M, error) {
	return s.topSkills(ctx, "optionalSkills")
}

// topSkills counts the skills in field case-insensitively (see skillGroupStages), most
// frequent first (ties by name), at most 100.
func (s *JobStatsService) topSkills(ctx context.Context, field string) ([]bson.M, error) {
	pipeline := mongo.Pipeline{{{Key: "$unwind", Value: "$" + field}}}
	pipeline = append(pipeline, skillGroupStages(nil, "$"+field)...)
	pipeline = append(pipeline,
		bson.D{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}, {Key: "_id", Value: 1}}}},
		bson.D{{Key: "$limit", Value: 100}},
	)
	return s.aggregateSkills(ctx, pipeline, false)
}

// aggregateSkills runs a pipeline built with skillGroupStages and names its skills.
func (s *JobStatsService) aggregateSkills(ctx context.Context, pipeline mongo.Pipeline, nested bool) ([]bson.M, error) {
	rows, err := s.aggregate(ctx, queryTimeout, pipeline)
	if err != nil {
		return nil, err
	}
	return displaySkillNames(rows, nested), nil
}

func (s *JobStatsService) GetLanguagesByLocation(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$languages"}},
		groupCount(bson.D{{Key: "location", Value: "$location"}, {Key: "language", Value: "$languages"}}),
		sortDesc("count"),
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetEmploymentTypes(ctx context.Context) ([]bson.M, error) {
	// Case-insensitive: older jobs hold "Full-time", normalised ones "full-time".
	pipeline := mongo.Pipeline{
		groupCount(bson.D{{Key: "$toLower", Value: "$employmentType"}}),
		sortDesc("count"),
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetRemoteWorkByCategory(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$jobCategories"}},
		groupCount(bson.D{{Key: "category", Value: "$jobCategories"}, {Key: "remote", Value: "$remote"}}),
		sortDesc("count"),
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetRemoteVsOnsiteByIndustry(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$jobCategories"}},
		groupCount(bson.D{{Key: "category", Value: "$jobCategories"}, {Key: "remote", Value: "$remote"}}),
		{{Key: "$project", Value: bson.D{
			{Key: "category", Value: "$_id.category"},
			{Key: "workType", Value: workTypeExpr("$_id.remote")},
			{Key: "count", Value: 1},
		}}},
		sortDesc("count"),
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

// GetJobRequirementsByLocation counts must-have skills per location, case-insensitively.
func (s *JobStatsService) GetJobRequirementsByLocation(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{{{Key: "$unwind", Value: "$mustSkills"}}}
	pipeline = append(pipeline, skillGroupStages(bson.D{{Key: "location", Value: "$location"}}, "$mustSkills")...)
	pipeline = append(pipeline, sortDesc("count"))
	return s.aggregateSkills(ctx, pipeline, true)
}

func (s *JobStatsService) GetAvgExperienceByCategory(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: knownPositive("yearsOfExperience")}},
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$jobCategories"},
			{Key: "avgExperience", Value: bson.D{{Key: "$avg", Value: "$yearsOfExperience"}}},
		}}},
		sortDesc("avgExperience"),
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

// GetSkillsByExperienceLevel counts must-have skills per experience level,
// case-insensitively.
func (s *JobStatsService) GetSkillsByExperienceLevel(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: knownPositive("yearsOfExperience")}},
		{{Key: "$unwind", Value: "$mustSkills"}},
		{{Key: "$project", Value: bson.D{
			{Key: "experienceLevel", Value: bson.D{{Key: "$switch", Value: bson.D{
				{Key: "branches", Value: bson.A{
					bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$yearsOfExperience", 2}}}}, {Key: "then", Value: "Junior"}},
					bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$yearsOfExperience", 5}}}}, {Key: "then", Value: "Mid-Level"}},
				}},
				{Key: "default", Value: "Senior"},
			}}}},
			{Key: "skill", Value: "$mustSkills"},
		}}},
	}
	pipeline = append(pipeline, skillGroupStages(bson.D{{Key: "experienceLevel", Value: "$experienceLevel"}}, "$skill")...)
	pipeline = append(pipeline, sortDesc("count"))
	return s.aggregateSkills(ctx, pipeline, true)
}

func (s *JobStatsService) GetAvgSalaryByEducation(ctx context.Context) ([]bson.M, error) {
	// salary is free text. Only values that convert to a positive number count; ranges
	// such as "100000-120000 CHF", "", null and 0 are unknown.
	pipeline := mongo.Pipeline{
		{{Key: "$addFields", Value: bson.D{
			{Key: "salaryValue", Value: bson.D{{Key: "$convert", Value: bson.D{
				{Key: "input", Value: "$salary"},
				{Key: "to", Value: "double"},
				{Key: "onError", Value: nil},
				{Key: "onNull", Value: nil},
			}}}},
		}}},
		{{Key: "$match", Value: knownPositive("salaryValue")}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$educationLevel"},
			{Key: "avgSalary", Value: bson.D{{Key: "$avg", Value: "$salaryValue"}}},
		}}},
		sortDesc("avgSalary"),
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}
