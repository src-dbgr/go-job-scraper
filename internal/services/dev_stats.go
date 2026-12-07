package services

import (
	"context"

	"job-scraper/internal/models"
	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// DevStatsService serves snapshots over Dev jobs (the IT role family in
// models.DevFocusCategories) with skills limited to the tech whitelist.
type DevStatsService struct {
	aggregator
}

func NewDevStatsService(st storage.Storage) *DevStatsService {
	return &DevStatsService{aggregator{storage: st}}
}

func (s *DevStatsService) GetDevRoleMix(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: devCategoryMatch()}},
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$match", Value: devCategoryMatch()}},
		groupCount("$jobCategories"),
		sortDesc("count"),
		renameIDWithCount("category"),
	}
	return s.aggregate(ctx, devQueryTimeout, pipeline)
}

func (s *DevStatsService) GetDevTopSkills(ctx context.Context) ([]bson.M, error) {
	return s.devTopSkills(ctx, "mustSkills")
}

func (s *DevStatsService) GetDevTopOptionalSkills(ctx context.Context) ([]bson.M, error) {
	return s.devTopSkills(ctx, "optionalSkills")
}

func (s *DevStatsService) devTopSkills(ctx context.Context, field string) ([]bson.M, error) {
	pipeline := mongo.Pipeline{{{Key: "$match", Value: devCategoryMatch()}}}
	pipeline = append(pipeline, whitelistedSkillStages(field, "skillNorm")...)
	pipeline = append(pipeline,
		groupCount("$skillNorm"),
		sortDesc("count"),
		bson.D{{Key: "$limit", Value: 30}},
		renameIDWithCount("skill"),
	)
	return s.aggregate(ctx, devQueryTimeout, pipeline)
}

func (s *DevStatsService) GetDevRemoteVsOnsite(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: devCategoryMatch()}},
		groupCount("$remote"),
		{{Key: "$project", Value: bson.D{
			{Key: "workType", Value: workTypeExpr("$_id")},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregate(ctx, devQueryTimeout, pipeline)
}

func (s *DevStatsService) GetDevRemoteByRole(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: devCategoryMatch()}},
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$match", Value: devCategoryMatch()}},
		groupCount(bson.D{
			{Key: "category", Value: "$jobCategories"},
			{Key: "remote", Value: "$remote"},
		}),
		{{Key: "$project", Value: bson.D{
			{Key: "category", Value: "$_id.category"},
			{Key: "workType", Value: workTypeExpr("$_id.remote")},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		sortDesc("count"),
	}
	return s.aggregate(ctx, devQueryTimeout, pipeline)
}

func (s *DevStatsService) GetDevPostingsPerMonth(ctx context.Context) ([]bson.M, error) {
	return s.devPostingsPer(ctx, datedDevMatch(), monthFormat, "month")
}

func (s *DevStatsService) GetDevPostingsPerDay(ctx context.Context) ([]bson.M, error) {
	return s.devPostingsPer(ctx, datedDevMatch(), dayFormat, "day")
}

// GetDevMustSkillFrequencyPerDay counts per day the Dev jobs whose mustSkills hold
// skill (exact, case-insensitive).
func (s *DevStatsService) GetDevMustSkillFrequencyPerDay(ctx context.Context, skill string) ([]bson.M, error) {
	match := bson.D{
		{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
		{Key: "mustSkills", Value: bson.D{{Key: "$regex", Value: exactMatchRegex(skill)}}},
		{Key: "postingDate", Value: bson.D{{Key: "$ne", Value: nil}}},
	}
	return s.devPostingsPer(ctx, match, dayFormat, "day")
}

// devPostingsPer counts the jobs matching match per period (format) and returns them as
// {name, count}, oldest first. match must exclude jobs without postingDate.
func (s *DevStatsService) devPostingsPer(ctx context.Context, match bson.D, format, name string) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		groupCount(postingDateString(format)),
		{{Key: "$match", Value: notNull("_id")}},
		renameIDWithCount(name),
		{{Key: "$sort", Value: bson.D{{Key: name, Value: 1}}}},
	}
	return s.aggregate(ctx, devQueryTimeout, pipeline)
}

func (s *DevStatsService) GetDevEmployers(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: devCategoryMatch()}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$company"},
			{Key: "numberOfPostings", Value: sumOne()},
			{Key: "mostRecentPost", Value: bson.D{{Key: "$max", Value: "$postingDate"}}},
		}}},
		sortDesc("numberOfPostings"),
		{{Key: "$limit", Value: 50}},
		{{Key: "$project", Value: bson.D{
			{Key: "companyName", Value: "$_id"},
			{Key: "numberOfPostings", Value: 1},
			{Key: "mostRecentPost", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregate(ctx, devQueryTimeout, pipeline)
}

func (s *DevStatsService) GetDevJobsByMetro(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: devCategoryMatch()}},
		{{Key: "$addFields", Value: bson.D{{Key: "metro", Value: metroExpr()}}}},
		groupCount("$metro"),
		renameIDWithCount("metro"),
		sortDesc("count"),
	}
	return s.aggregate(ctx, devQueryTimeout, pipeline)
}

// metroStages keeps Dev jobs in one of the known metros and adds the field metro.
func metroStages() []bson.D {
	return []bson.D{
		{{Key: "$match", Value: devCategoryMatch()}},
		{{Key: "$addFields", Value: bson.D{{Key: "metro", Value: metroExpr()}}}},
		{{Key: "$match", Value: bson.D{{Key: "metro", Value: bson.D{{Key: "$ne", Value: "Other"}}}}}},
	}
}

func (s *DevStatsService) GetDevLanguagesByMetro(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline(metroStages())
	pipeline = append(pipeline,
		bson.D{{Key: "$unwind", Value: "$languages"}},
		groupCount(bson.D{
			{Key: "metro", Value: "$metro"},
			{Key: "language", Value: "$languages"},
		}),
		bson.D{{Key: "$project", Value: bson.D{
			{Key: "metro", Value: "$_id.metro"},
			{Key: "language", Value: "$_id.language"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		sortDesc("count"),
		bson.D{{Key: "$limit", Value: 100}},
	)
	return s.aggregate(ctx, devQueryTimeout, pipeline)
}

func (s *DevStatsService) GetDevSkillsByMetro(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline(metroStages())
	pipeline = append(pipeline, whitelistedSkillStages("mustSkills", "skillNorm")...)
	pipeline = append(pipeline,
		groupCount(bson.D{
			{Key: "metro", Value: "$metro"},
			{Key: "skill", Value: "$skillNorm"},
		}),
		bson.D{{Key: "$project", Value: bson.D{
			{Key: "metro", Value: "$_id.metro"},
			{Key: "skill", Value: "$_id.skill"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		sortDesc("count"),
		bson.D{{Key: "$limit", Value: 150}},
	)
	return s.aggregate(ctx, heavyQueryTimeout, pipeline)
}
