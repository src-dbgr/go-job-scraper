package mongodb

import (
	"context"
	"errors"

	"job-scraper/internal/apperrors"
	"job-scraper/internal/models"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Storage methods of the maintenance commands (normalize, reprocess); the server does
// not use them.

// forEachJobFindOptions returns the find options of ForEachJob: _id order, at most limit
// jobs (0 = all) and only _id, url and fields.
func forEachJobFindOptions(limit int64, fields []string) *options.FindOptions {
	projection := bson.D{{Key: "_id", Value: 1}, {Key: "url", Value: 1}}
	for _, f := range fields {
		projection = append(projection, bson.E{Key: f, Value: 1})
	}
	opts := options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetProjection(projection)
	if limit > 0 {
		opts.SetLimit(limit)
	}
	return opts
}

// ForEachJob calls fn for every stored job (at most limit, 0 = all) in _id order, with
// only _id, url and fields read. An error of fn ends the iteration and is returned.
func (c *Client) ForEachJob(ctx context.Context, limit int64, fields []string, fn func(models.Job) error) error {
	cursor, err := c.db.Collection(jobsCollection).Find(ctx, bson.D{}, forEachJobFindOptions(limit, fields))
	if err != nil {
		return apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to read jobs", err)
	}
	defer closeCursor(ctx, cursor)
	for cursor.Next(ctx) {
		var job models.Job
		if err := cursor.Decode(&job); err != nil {
			return apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to decode job", err)
		}
		if err := fn(job); err != nil {
			return err
		}
	}
	return cursor.Err()
}

// UpdateJobFields sets the fields in set on the job with id and leaves the rest of the
// document alone.
func (c *Client) UpdateJobFields(ctx context.Context, id primitive.ObjectID, set bson.D) error {
	res, err := c.db.Collection(jobsCollection).UpdateOne(ctx, bson.D{{Key: "_id", Value: id}}, bson.D{{Key: "$set", Value: set}})
	if err != nil {
		return apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to update job", err)
	}
	if res.MatchedCount == 0 {
		return apperrors.NewNotFoundError("Job", id.Hex())
	}
	return nil
}

// GetJobByURL returns the job stored under url, or nil if there is none.
func (c *Client) GetJobByURL(ctx context.Context, url string) (*models.Job, error) {
	var job models.Job
	err := c.db.Collection(jobsCollection).FindOne(ctx, bson.D{{Key: "url", Value: url}}).Decode(&job)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to read job", err)
	}
	return &job, nil
}
