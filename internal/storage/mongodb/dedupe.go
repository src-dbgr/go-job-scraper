package mongodb

import (
	"context"
	"errors"
	"fmt"

	"job-scraper/internal/apperrors"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Storage methods of the dedupe command; the server does not use them.

// uniqueURLIndex is the name of the unique url index of the jobs collection.
const uniqueURLIndex = "uniq_url"

// noURLFilter selects jobs without a usable url: missing, null or empty.
func noURLFilter() bson.D {
	return bson.D{{Key: "url", Value: bson.D{{Key: "$in", Value: bson.A{nil, ""}}}}}
}

// duplicateURLsPipeline groups the jobs with a non-empty url by url and returns the
// groups with more than one job, most copies first (url as tie-breaker). Each group
// holds its jobs in _id order with only _id, url and fields, so that the jobs of all
// duplicated URLs are read in one pass (without uniq_url there is no index on url).
func duplicateURLsPipeline(fields []string) mongo.Pipeline {
	job := bson.D{{Key: "_id", Value: "$_id"}, {Key: "url", Value: "$url"}}
	for _, f := range fields {
		job = append(job, bson.E{Key: f, Value: "$" + f}) // a missing field stays missing
	}
	return mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "url", Value: bson.D{{Key: "$nin", Value: bson.A{nil, ""}}}}}}},
		{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$url"},
			{Key: "copies", Value: bson.D{{Key: "$sum", Value: 1}}},
			{Key: "jobs", Value: bson.D{{Key: "$push", Value: job}}},
		}}},
		{{Key: "$match", Value: bson.D{{Key: "copies", Value: bson.D{{Key: "$gt", Value: 1}}}}}},
		{{Key: "$sort", Value: bson.D{{Key: "copies", Value: -1}, {Key: "_id", Value: 1}}}},
	}
}

// DuplicateJobs returns the non-empty URLs stored in more than one job, most copies
// first, each with its jobs (only _id, url and fields read), in one aggregation.
func (c *Client) DuplicateJobs(ctx context.Context, fields []string) ([]storage.DuplicateURL, error) {
	cursor, err := c.db.Collection(jobsCollection).Aggregate(ctx, duplicateURLsPipeline(fields),
		options.Aggregate().SetAllowDiskUse(true))
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to find duplicate job URLs", err)
	}
	defer closeCursor(ctx, cursor)
	dups := []storage.DuplicateURL{}
	if err := cursor.All(ctx, &dups); err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to decode duplicate job URLs", err)
	}
	return dups, nil
}

// CountJobsWithoutURL returns the number of jobs whose url is missing, null or empty.
func (c *Client) CountJobsWithoutURL(ctx context.Context) (int64, error) {
	n, err := c.db.Collection(jobsCollection).CountDocuments(ctx, noURLFilter())
	if err != nil {
		return 0, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to count jobs without URL", err)
	}
	return n, nil
}

// DeleteJob deletes the job with id if it also matches match (extra filter conditions,
// nil = none); deleted is false if no such job is stored (any more).
func (c *Client) DeleteJob(ctx context.Context, id primitive.ObjectID, match bson.D) (deleted bool, err error) {
	filter := append(bson.D{{Key: "_id", Value: id}}, match...)
	res, err := c.db.Collection(jobsCollection).DeleteOne(ctx, filter)
	if err != nil {
		return false, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to delete job", err)
	}
	return res.DeletedCount > 0, nil
}

// EnsureJobIndexes creates the indexes of the jobs collection that are missing, as the
// server does at startup, and reports whether the unique url index exists afterwards.
// err joins the reasons why indexes could not be created (e.g. duplicate URLs); a
// failure to list the indexes is returned as err too, with uniqueURL false.
func (c *Client) EnsureJobIndexes(ctx context.Context) (uniqueURL bool, err error) {
	createErr := errors.Join(c.createIndexes(ctx, jobsCollection, jobIndexes())...)
	specs, err := c.db.Collection(jobsCollection).Indexes().ListSpecifications(ctx)
	if err != nil {
		return false, errors.Join(createErr,
			apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to list job indexes", err))
	}
	for _, s := range specs {
		if s.Name == uniqueURLIndex && s.Unique != nil && *s.Unique {
			uniqueURL = true
		}
	}
	return uniqueURL, createErr
}

// createIndexes creates models on coll one by one, so that a failing index does not
// prevent the others, and returns the errors.
func (c *Client) createIndexes(ctx context.Context, coll string, models []mongo.IndexModel) []error {
	var errs []error
	for _, model := range models {
		name, err := c.db.Collection(coll).Indexes().CreateOne(ctx, model)
		if err != nil {
			log.Warn().Err(err).Str("collection", coll).Msg("Could not create index")
			errs = append(errs, fmt.Errorf("%s: %w", coll, err))
			continue
		}
		log.Info().Str("collection", coll).Str("index", name).Msg("Ensured index")
	}
	return errs
}
