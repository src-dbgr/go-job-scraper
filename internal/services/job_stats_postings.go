package services

import (
	"context"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// Time series over all jobs.

func (s *JobStatsService) GetJobPostingsTrend(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$project", Value: bson.D{
			{Key: "monthYear", Value: postingDateString(monthFormat)},
		}}},
		groupCount("$monthYear"),
		{{Key: "$match", Value: notNull("_id")}}, // jobs without postingDate have no period
		{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

// GetTechnologyTrends counts must-have skills per posting month, case-insensitively.
func (s *JobStatsService) GetTechnologyTrends(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$mustSkills"}},
		{{Key: "$project", Value: bson.D{
			{Key: "monthYear", Value: postingDateString(monthFormat)},
			{Key: "skill", Value: "$mustSkills"},
		}}},
	}
	pipeline = append(pipeline, skillGroupStages(bson.D{{Key: "monthYear", Value: "$monthYear"}}, "$skill")...)
	pipeline = append(pipeline,
		bson.D{{Key: "$match", Value: notNull("_id.monthYear")}}, // jobs without postingDate have no month
		bson.D{{Key: "$sort", Value: bson.D{{Key: "_id.monthYear", Value: 1}}}},
	)
	return s.aggregateSkills(ctx, pipeline, true)
}

func (s *JobStatsService) GetJobPostingsPerDay(ctx context.Context) ([]bson.M, error) {
	return s.postingsPer(ctx, dayFormat, "day")
}

func (s *JobStatsService) GetJobPostingsPerMonth(ctx context.Context) ([]bson.M, error) {
	return s.postingsPer(ctx, monthFormat, "month")
}

// postingsPer counts postings per period (format) and returns them as {name, count},
// oldest first. Jobs without postingDate are left out.
func (s *JobStatsService) postingsPer(ctx context.Context, format, name string) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		groupCount(postingDateString(format)),
		{{Key: "$match", Value: notNull("_id")}}, // jobs without postingDate have no period
		{{Key: "$project", Value: bson.D{
			{Key: name, Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: name, Value: 1}}}},
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetJobPostingsPerCompany(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$company"},
			{Key: "numberOfPostings", Value: sumOne()},
			{Key: "postingDates", Value: bson.D{{Key: "$push", Value: "$postingDate"}}},
			{Key: "postingUrls", Value: bson.D{{Key: "$push", Value: "$url"}}},
			{Key: "mostRecentPost", Value: bson.D{{Key: "$max", Value: "$postingDate"}}},
		}}},
		sortDesc("numberOfPostings"),
		{{Key: "$project", Value: bson.D{
			{Key: "companyName", Value: "$_id"},
			{Key: "numberOfPostings", Value: 1},
			{Key: "postingDates", Value: 1},
			{Key: "postingUrls", Value: 1},
			{Key: "mostRecentPost", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetMustSkillFrequencyPerDay(ctx context.Context, skill string) ([]bson.M, error) {
	return s.skillFrequencyPerDay(ctx, skill, "mustSkills")
}

func (s *JobStatsService) GetOptionalSkillFrequencyPerDay(ctx context.Context, skill string) ([]bson.M, error) {
	return s.skillFrequencyPerDay(ctx, skill, "optionalSkills")
}

// skillFrequencyPerDay counts per day the jobs whose skillField holds skill or a synonym
// (exact, case-insensitive; see skillMatch).
func (s *JobStatsService) skillFrequencyPerDay(ctx context.Context, skill, skillField string) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: skillField, Value: skillMatch(skill)}}}},
		groupCount(postingDateString(dayFormat)),
		{{Key: "$match", Value: notNull("_id")}}, // jobs without postingDate have no period
		{{Key: "$project", Value: bson.D{
			{Key: "_id", Value: 0},
			{Key: "day", Value: "$_id"},
			{Key: "count", Value: 1},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "day", Value: 1}}}},
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}
