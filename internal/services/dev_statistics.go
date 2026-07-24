package services

import (
	"context"
	"time"

	"job-scraper/internal/models"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

func (s *JobStatisticsService) devCategoryMatch() bson.D {
	return bson.D{{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}}}
}

// metroExpr maps free-text Swiss locations into a small metro set for dashboards.
func metroExpr() bson.D {
	metroCase := func(pattern, metro string) bson.D {
		return bson.D{
			{Key: "case", Value: bson.D{{Key: "$regexMatch", Value: bson.D{
				{Key: "input", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$location", ""}}}},
				{Key: "regex", Value: pattern},
				{Key: "options", Value: "i"},
			}}}},
			{Key: "then", Value: metro},
		}
	}
	return bson.D{{Key: "$switch", Value: bson.D{
		{Key: "branches", Value: bson.A{
			metroCase(`z[uü]rich`, "Zürich"),
			metroCase(`\bbasel\b`, "Basel"),
			metroCase(`\bbern\b`, "Bern"),
			metroCase(`gen(ève|eve|f)\b`, "Genève"),
			metroCase(`\bzug\b`, "Zug"),
			metroCase(`lausanne`, "Lausanne"),
			metroCase(`winterthur`, "Winterthur"),
		}},
		{Key: "default", Value: "Other"},
	}}}
}

func (s *JobStatisticsService) GetDevRoleMix() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: s.devCategoryMatch()}},
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$match", Value: bson.D{{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$jobCategories"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
		{{Key: "$project", Value: bson.D{
			{Key: "category", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevTopSkills() ([]bson.M, error) {
	return s.devTopSkills("mustSkills")
}

func (s *JobStatisticsService) GetDevTopOptionalSkills() ([]bson.M, error) {
	return s.devTopSkills("optionalSkills")
}

func (s *JobStatisticsService) devTopSkills(field string) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: s.devCategoryMatch()}},
		{{Key: "$unwind", Value: "$" + field}},
		{{Key: "$addFields", Value: bson.D{
			{Key: "skillNorm", Value: bson.D{{Key: "$toLower", Value: "$" + field}}},
		}}},
		{{Key: "$match", Value: bson.D{
			{Key: "skillNorm", Value: bson.D{{Key: "$in", Value: models.TechSkillWhitelistNorm}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$skillNorm"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
		{{Key: "$limit", Value: 30}},
		{{Key: "$project", Value: bson.D{
			{Key: "skill", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevRemoteVsOnsite() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: s.devCategoryMatch()}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$remote"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "workType", Value: bson.D{{Key: "$cond", Value: bson.D{
				{Key: "if", Value: bson.D{{Key: "$eq", Value: bson.A{"$_id", true}}}},
				{Key: "then", Value: "Remote"},
				{Key: "else", Value: "On-site"},
			}}}},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevRemoteByRole() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: s.devCategoryMatch()}},
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$match", Value: bson.D{{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{
				{Key: "category", Value: "$jobCategories"},
				{Key: "remote", Value: "$remote"},
			}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "category", Value: "$_id.category"},
			{Key: "workType", Value: bson.D{{Key: "$cond", Value: bson.D{
				{Key: "if", Value: bson.D{{Key: "$eq", Value: bson.A{"$_id.remote", true}}}},
				{Key: "then", Value: "Remote"},
				{Key: "else", Value: "On-site"},
			}}}},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevPostingsPerMonth() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
			{Key: "postingDate", Value: bson.D{{Key: "$ne", Value: nil}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "$dateToString", Value: bson.D{
				{Key: "format", Value: "%Y-%m"},
				{Key: "date", Value: "$postingDate"},
			}}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$match", Value: bson.D{{Key: "_id", Value: bson.D{{Key: "$ne", Value: nil}}}}}},
		{{Key: "$project", Value: bson.D{
			{Key: "month", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "month", Value: 1}}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevPostingsPerDay() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
			{Key: "postingDate", Value: bson.D{{Key: "$ne", Value: nil}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "$dateToString", Value: bson.D{
				{Key: "format", Value: "%Y-%m-%d"},
				{Key: "date", Value: "$postingDate"},
			}}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$match", Value: bson.D{{Key: "_id", Value: bson.D{{Key: "$ne", Value: nil}}}}}},
		{{Key: "$project", Value: bson.D{
			{Key: "day", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "day", Value: 1}}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevEmployers() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: s.devCategoryMatch()}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$company"},
			{Key: "numberOfPostings", Value: bson.D{{Key: "$sum", Value: 1}}},
			{Key: "mostRecentPost", Value: bson.D{{Key: "$max", Value: "$postingDate"}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "numberOfPostings", Value: -1}}}},
		{{Key: "$limit", Value: 50}},
		{{Key: "$project", Value: bson.D{
			{Key: "companyName", Value: "$_id"},
			{Key: "numberOfPostings", Value: 1},
			{Key: "mostRecentPost", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevJobsByMetro() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: s.devCategoryMatch()}},
		{{Key: "$addFields", Value: bson.D{{Key: "metro", Value: metroExpr()}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$metro"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "metro", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevLanguagesByMetro() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: s.devCategoryMatch()}},
		{{Key: "$addFields", Value: bson.D{{Key: "metro", Value: metroExpr()}}}},
		{{Key: "$match", Value: bson.D{{Key: "metro", Value: bson.D{{Key: "$ne", Value: "Other"}}}}}},
		{{Key: "$unwind", Value: "$languages"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{
				{Key: "metro", Value: "$metro"},
				{Key: "language", Value: "$languages"},
			}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "metro", Value: "$_id.metro"},
			{Key: "language", Value: "$_id.language"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
		{{Key: "$limit", Value: 100}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevSkillsByMetro() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: s.devCategoryMatch()}},
		{{Key: "$addFields", Value: bson.D{{Key: "metro", Value: metroExpr()}}}},
		{{Key: "$match", Value: bson.D{{Key: "metro", Value: bson.D{{Key: "$ne", Value: "Other"}}}}}},
		{{Key: "$unwind", Value: "$mustSkills"}},
		{{Key: "$addFields", Value: bson.D{
			{Key: "skillNorm", Value: bson.D{{Key: "$toLower", Value: "$mustSkills"}}},
		}}},
		{{Key: "$match", Value: bson.D{
			{Key: "skillNorm", Value: bson.D{{Key: "$in", Value: models.TechSkillWhitelistNorm}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{
				{Key: "metro", Value: "$metro"},
				{Key: "skill", Value: "$skillNorm"},
			}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "metro", Value: "$_id.metro"},
			{Key: "skill", Value: "$_id.skill"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
		{{Key: "$limit", Value: 150}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevMustSkillFrequencyPerDay(skill string) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
			{Key: "mustSkills", Value: bson.D{{
				Key: "$regex", Value: primitive.Regex{Pattern: "^" + skill + "$", Options: "i"},
			}}},
			{Key: "postingDate", Value: bson.D{{Key: "$ne", Value: nil}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "$dateToString", Value: bson.D{
				{Key: "format", Value: "%Y-%m-%d"},
				{Key: "date", Value: "$postingDate"},
			}}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$match", Value: bson.D{{Key: "_id", Value: bson.D{{Key: "$ne", Value: nil}}}}}},
		{{Key: "$project", Value: bson.D{
			{Key: "day", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "day", Value: 1}}}},
	}
	return s.aggregateResults(ctx, pipeline)
}
