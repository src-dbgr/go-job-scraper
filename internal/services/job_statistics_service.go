package services

import (
	"context"
	"errors"
	"math"
	"time"

	"job-scraper/internal/apperrors"
	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// ErrInvalidSizeType is returned for a size type other than small, medium or large.
var ErrInvalidSizeType = errors.New("invalid size type: use small, medium or large")

// Timeouts of one aggregation. Each is derived from the caller's ctx, so a request that
// is cancelled (client gone, server shutdown) also cancels its MongoDB query.
const (
	queryTimeout      = 10 * time.Second // plain aggregations over all jobs
	devQueryTimeout   = 15 * time.Second // aggregations over Dev jobs
	heavyQueryTimeout = 20 * time.Second // facets and unwinds over skills, metros and windows
	trendQueryTimeout = 30 * time.Second // monthly skill shares over all Dev jobs
)

type JobStatisticsService struct {
	storage storage.Storage
}

func NewJobStatisticsService(storage storage.Storage) *JobStatisticsService {
	return &JobStatisticsService{storage: storage}
}

// knownPositive matches documents whose numeric field holds a known value. The LLM
// writes 0 when a posting does not state companySize or yearsOfExperience, so 0,
// negative values, null and a missing field all count as unknown and stay out of
// buckets, averages and min/max.
func knownPositive(field string) bson.D {
	return bson.D{{Key: field, Value: bson.D{{Key: "$gt", Value: 0}}}}
}

// companySizeBucket maps a known companySize to Small (1-50), Medium (51-250) or
// Large (> 250). Use it only after a knownPositive("companySize") match.
func companySizeBucket() bson.D {
	return bson.D{{Key: "$switch", Value: bson.D{
		{Key: "branches", Value: bson.A{
			bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$companySize", 50}}}}, {Key: "then", Value: "Small"}},
			bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$companySize", 250}}}}, {Key: "then", Value: "Medium"}},
		}},
		{Key: "default", Value: "Large"},
	}}}
}

func (s *JobStatisticsService) GetTopJobCategories(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$jobCategories"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
		{{Key: "$limit", Value: 10}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetAvgExperienceByCategory(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: knownPositive("yearsOfExperience")}},
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$jobCategories"},
			{Key: "avgExperience", Value: bson.D{{Key: "$avg", Value: "$yearsOfExperience"}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "avgExperience", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetRemoteVsOnsite(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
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
		}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetTopSkills(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$mustSkills"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$mustSkills"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
		{{Key: "$limit", Value: 100}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetTopOptionalSkills(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$optionalSkills"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$optionalSkills"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
		{{Key: "$limit", Value: 100}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetBenefitsByCompanySize(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: knownPositive("companySize")}},
		{{Key: "$unwind", Value: "$benefits"}},
		{{Key: "$project", Value: bson.D{
			{Key: "companySize", Value: companySizeBucket()},
			{Key: "benefit", Value: "$benefits"},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "companySize", Value: "$companySize"}, {Key: "benefit", Value: "$benefit"}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetAvgSalaryByEducation(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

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
		{{Key: "$sort", Value: bson.D{{Key: "avgSalary", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetJobPostingsTrend(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$project", Value: bson.D{
			{Key: "monthYear", Value: bson.D{{Key: "$dateToString", Value: bson.D{
				{Key: "format", Value: "%Y-%m"},
				{Key: "date", Value: "$postingDate"},
			}}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$monthYear"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetLanguagesByLocation(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$languages"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "location", Value: "$location"}, {Key: "language", Value: "$languages"}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetEmploymentTypes(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$employmentType"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetRemoteWorkByCategory(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "category", Value: "$jobCategories"}, {Key: "remote", Value: "$remote"}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetTechnologyTrends(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$mustSkills"}},
		{{Key: "$project", Value: bson.D{
			{Key: "monthYear", Value: bson.D{{Key: "$dateToString", Value: bson.D{
				{Key: "format", Value: "%Y-%m"},
				{Key: "date", Value: "$postingDate"},
			}}}},
			{Key: "skill", Value: "$mustSkills"},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "monthYear", Value: "$monthYear"}, {Key: "skill", Value: "$skill"}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "_id.monthYear", Value: 1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetJobRequirementsByLocation(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$mustSkills"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "location", Value: "$location"}, {Key: "skill", Value: "$mustSkills"}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetRemoteVsOnsiteByIndustry(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "category", Value: "$jobCategories"}, {Key: "remote", Value: "$remote"}}},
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
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetJobCategoriesByCompanySize(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: knownPositive("companySize")}},
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$project", Value: bson.D{
			{Key: "companySize", Value: companySizeBucket()},
			{Key: "category", Value: "$jobCategories"},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "companySize", Value: "$companySize"}, {Key: "category", Value: "$category"}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetSkillsByExperienceLevel(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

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
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "experienceLevel", Value: "$experienceLevel"}, {Key: "skill", Value: "$skill"}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetCompaniesBySize(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	// A company with only unknown sizes (0) gets companySize null; a known size of
	// another posting wins over an unknown one.
	pipeline := mongo.Pipeline{
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$company"},
			{Key: "companySize", Value: bson.D{{Key: "$max", Value: bson.D{{Key: "$cond", Value: bson.A{
				bson.D{{Key: "$gt", Value: bson.A{"$companySize", 0}}}, "$companySize", nil,
			}}}}}},
			{Key: "jobCount", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "companySize", Value: -1}}}},
		{{Key: "$project", Value: bson.D{
			{Key: "company", Value: "$_id"},
			{Key: "companySize", Value: 1},
			{Key: "jobCount", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetCompaniesBySizeAndType(ctx context.Context, sizeType string) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	var sizeCriteria bson.D
	switch sizeType {
	case "small":
		// 0 means unknown, not small.
		sizeCriteria = bson.D{{Key: "$gt", Value: 0}, {Key: "$lte", Value: 50}}
	case "medium":
		sizeCriteria = bson.D{{Key: "$gt", Value: 50}, {Key: "$lte", Value: 250}}
	case "large":
		sizeCriteria = bson.D{{Key: "$gt", Value: 250}}
	default:
		return nil, ErrInvalidSizeType
	}

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "companySize", Value: sizeCriteria}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "company", Value: "$company"}, {Key: "location", Value: "$location"}}},
			{Key: "companySize", Value: bson.D{{Key: "$first", Value: "$companySize"}}},
			{Key: "locationCount", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "locationCount", Value: -1}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$_id.company"},
			{Key: "companySize", Value: bson.D{{Key: "$first", Value: "$companySize"}}},
			{Key: "location", Value: bson.D{{Key: "$push", Value: "$_id.location"}}},
			{Key: "totalJobs", Value: bson.D{{Key: "$sum", Value: "$locationCount"}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "companySize", Value: -1}}}},
		{{Key: "$project", Value: bson.D{
			{Key: "company", Value: "$_id"},
			{Key: "companySize", Value: 1},
			{Key: "location", Value: 1},
			{Key: "totalJobs", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetCompanySizeDistribution(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	// Buckets start at 1: 0 (the LLM's "not stated"), negative, null, missing and
	// non-numeric sizes fall into the default bucket "Unknown". percentage stays the share
	// of all jobs, so the categories add up to 1.
	pipeline := mongo.Pipeline{
		{{Key: "$facet", Value: bson.D{
			{Key: "sizes", Value: bson.A{
				bson.D{{Key: "$bucket", Value: bson.D{
					{Key: "groupBy", Value: "$companySize"},
					{Key: "boundaries", Value: bson.A{1, 51, 251, math.MaxInt64}},
					{Key: "default", Value: "Unknown"},
					{Key: "output", Value: bson.D{
						{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
					}},
				}}},
			}},
			{Key: "total", Value: bson.A{
				bson.D{{Key: "$count", Value: "count"}},
			}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "sizes", Value: bson.D{{Key: "$map", Value: bson.D{
				{Key: "input", Value: "$sizes"},
				{Key: "as", Value: "size"},
				{Key: "in", Value: bson.D{
					{Key: "sizeCategory", Value: bson.D{{Key: "$switch", Value: bson.D{
						{Key: "branches", Value: bson.A{
							bson.D{{Key: "case", Value: bson.D{{Key: "$eq", Value: bson.A{"$$size._id", "Unknown"}}}}, {Key: "then", Value: "Unknown"}},
							bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$$size._id", 50}}}}, {Key: "then", Value: "Small"}},
							bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$$size._id", 250}}}}, {Key: "then", Value: "Medium"}},
						}},
						{Key: "default", Value: "Large"},
					}}}},
					{Key: "count", Value: "$$size.count"},
					{Key: "percentage", Value: bson.D{{Key: "$divide", Value: bson.A{"$$size.count", bson.D{{Key: "$arrayElemAt", Value: bson.A{"$total.count", 0}}}}}}},
				}},
			}}}},
		}}},
		{{Key: "$unwind", Value: "$sizes"}},
		{{Key: "$replaceRoot", Value: bson.D{{Key: "newRoot", Value: "$sizes"}}}},
		{{Key: "$sort", Value: bson.D{{Key: "sizeCategory", Value: 1}}}},
	}

	results, err := s.aggregateResults(ctx, pipeline)
	if err != nil {
		return nil, apperrors.NewBaseError(
			apperrors.ErrCodeStorage,
			"Failed to execute aggregation query",
			err,
		)
	}

	return results, nil
}

func (s *JobStatisticsService) GetJobPostingsPerDay(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "$dateToString", Value: bson.D{
				{Key: "format", Value: "%Y-%m-%d"},
				{Key: "date", Value: "$postingDate"},
			}}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "day", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "day", Value: 1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetJobPostingsPerMonth(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "$dateToString", Value: bson.D{
				{Key: "format", Value: "%Y-%m"},
				{Key: "date", Value: "$postingDate"},
			}}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "month", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "month", Value: 1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetJobPostingsPerCompany(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$company"},
			{Key: "numberOfPostings", Value: bson.D{{Key: "$sum", Value: 1}}},
			{Key: "postingDates", Value: bson.D{{Key: "$push", Value: "$postingDate"}}},
			{Key: "postingUrls", Value: bson.D{{Key: "$push", Value: "$url"}}},
			{Key: "mostRecentPost", Value: bson.D{{Key: "$max", Value: "$postingDate"}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "numberOfPostings", Value: -1}}}},
		{{Key: "$project", Value: bson.D{
			{Key: "companyName", Value: "$_id"},
			{Key: "numberOfPostings", Value: 1},
			{Key: "postingDates", Value: 1},
			{Key: "postingUrls", Value: 1},
			{Key: "mostRecentPost", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetMustSkillFrequencyPerDay(ctx context.Context, skill string) ([]bson.M, error) {
	return s.getSkillFrequencyPerDay(ctx, skill, "mustSkills")
}

func (s *JobStatisticsService) GetOptionalSkillFrequencyPerDay(ctx context.Context, skill string) ([]bson.M, error) {
	return s.getSkillFrequencyPerDay(ctx, skill, "optionalSkills")
}

func (s *JobStatisticsService) getSkillFrequencyPerDay(ctx context.Context, skill, skillField string) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	pipeline := mongo.Pipeline{
		{{
			Key: "$match",
			Value: bson.D{{
				Key: skillField,
				Value: bson.D{{
					Key:   "$regex",
					Value: exactMatchRegex(skill),
				}},
			}},
		}},
		{{
			Key: "$group",
			Value: bson.D{
				{Key: "_id", Value: bson.D{{
					Key: "$dateToString",
					Value: bson.D{
						{Key: "format", Value: "%Y-%m-%d"},
						{Key: "date", Value: "$postingDate"},
					},
				}}},
				{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
			},
		}},
		{{
			Key: "$project",
			Value: bson.D{
				{Key: "_id", Value: 0},
				{Key: "day", Value: "$_id"},
				{Key: "count", Value: 1},
			},
		}},
		{{Key: "$sort", Value: bson.D{{Key: "day", Value: 1}}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetJobCategoryCounts(ctx context.Context) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$jobCategories"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}

	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) aggregateResults(ctx context.Context, pipeline mongo.Pipeline) ([]bson.M, error) {
	return s.storage.AggregateJobs(ctx, pipeline)
}
