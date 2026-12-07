package services

import (
	"context"
	"errors"
	"math"

	"job-scraper/internal/apperrors"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// ErrInvalidSizeType is returned for a size type other than small, medium or large.
var ErrInvalidSizeType = errors.New("invalid size type: use small, medium or large")

func (s *JobStatsService) GetBenefitsByCompanySize(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: knownPositive("companySize")}},
		{{Key: "$unwind", Value: "$benefits"}},
		{{Key: "$project", Value: bson.D{
			{Key: "companySize", Value: companySizeBucket()},
			{Key: "benefit", Value: "$benefits"},
		}}},
		groupCount(bson.D{{Key: "companySize", Value: "$companySize"}, {Key: "benefit", Value: "$benefit"}}),
		sortDesc("count"),
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetJobCategoriesByCompanySize(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: knownPositive("companySize")}},
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$project", Value: bson.D{
			{Key: "companySize", Value: companySizeBucket()},
			{Key: "category", Value: "$jobCategories"},
		}}},
		groupCount(bson.D{{Key: "companySize", Value: "$companySize"}, {Key: "category", Value: "$category"}}),
		sortDesc("count"),
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetCompaniesBySize(ctx context.Context) ([]bson.M, error) {
	// A company with only unknown sizes (0) gets companySize null; a known size of
	// another posting wins over an unknown one.
	pipeline := mongo.Pipeline{
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$company"},
			{Key: "companySize", Value: bson.D{{Key: "$max", Value: bson.D{{Key: "$cond", Value: bson.A{
				bson.D{{Key: "$gt", Value: bson.A{"$companySize", 0}}}, "$companySize", nil,
			}}}}}},
			{Key: "jobCount", Value: sumOne()},
		}}},
		sortDesc("companySize"),
		{{Key: "$project", Value: bson.D{
			{Key: "company", Value: "$_id"},
			{Key: "companySize", Value: 1},
			{Key: "jobCount", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetCompaniesBySizeAndType(ctx context.Context, sizeType string) ([]bson.M, error) {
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
			{Key: "locationCount", Value: sumOne()},
		}}},
		sortDesc("locationCount"),
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$_id.company"},
			{Key: "companySize", Value: bson.D{{Key: "$first", Value: "$companySize"}}},
			{Key: "location", Value: bson.D{{Key: "$push", Value: "$_id.location"}}},
			{Key: "totalJobs", Value: bson.D{{Key: "$sum", Value: "$locationCount"}}},
		}}},
		sortDesc("companySize"),
		{{Key: "$project", Value: bson.D{
			{Key: "company", Value: "$_id"},
			{Key: "companySize", Value: 1},
			{Key: "location", Value: 1},
			{Key: "totalJobs", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

func (s *JobStatsService) GetCompanySizeDistribution(ctx context.Context) ([]bson.M, error) {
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
						{Key: "count", Value: sumOne()},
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

	results, err := s.aggregate(ctx, queryTimeout, pipeline)
	if err != nil {
		return nil, apperrors.NewBaseError(
			apperrors.ErrCodeStorage,
			"Failed to execute aggregation query",
			err,
		)
	}
	return results, nil
}
