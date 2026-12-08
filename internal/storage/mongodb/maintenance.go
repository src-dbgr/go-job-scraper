package mongodb

import (
	"context"
	"errors"

	"job-scraper/internal/apperrors"
	"job-scraper/internal/models"
	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Storage methods of the maintenance commands (normalize, reprocess, verify-listings);
// the server does not use them.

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

// findJobsOptions returns the find options of FindJobs: newest stored first (_id
// descending), at most limit jobs (0 = all) and only _id, url and fields.
func findJobsOptions(limit int64, fields []string) *options.FindOptions {
	opts := forEachJobFindOptions(limit, fields)
	return opts.SetSort(bson.D{{Key: "_id", Value: -1}})
}

// FindJobs returns the jobs that match filter, newest stored first (_id descending), at
// most limit (0 = all), with only _id, url and fields read. They are read in full
// before FindJobs returns, so no cursor stays open while the caller works on them.
func (c *Client) FindJobs(ctx context.Context, filter bson.D, limit int64, fields []string) ([]models.Job, error) {
	cursor, err := c.db.Collection(jobsCollection).Find(ctx, filter, findJobsOptions(limit, fields))
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to read jobs", err)
	}
	defer closeCursor(ctx, cursor)
	jobs := []models.Job{}
	if err := cursor.All(ctx, &jobs); err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to decode jobs", err)
	}
	return jobs, nil
}

// CountJobs returns the number of jobs that match filter.
func (c *Client) CountJobs(ctx context.Context, filter bson.D) (int64, error) {
	n, err := c.db.Collection(jobsCollection).CountDocuments(ctx, filter)
	if err != nil {
		return 0, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to count jobs", err)
	}
	return n, nil
}

// UpdateJobFields sets the fields in set on the job with id, if the job also matches
// match (extra filter conditions, nil = none), and leaves the rest of the document
// alone. A field whose value in set is nil is removed ($unset). matched is false if no
// such job is stored (any more).
func (c *Client) UpdateJobFields(ctx context.Context, id primitive.ObjectID, match, set bson.D) (matched bool, err error) {
	filter := append(bson.D{{Key: "_id", Value: id}}, match...)
	res, err := c.db.Collection(jobsCollection).UpdateOne(ctx, filter, updateFieldsDoc(set))
	if err != nil {
		return false, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to update job", err)
	}
	return res.MatchedCount > 0, nil
}

// updateFieldsDoc turns set into {$set: ..., $unset: ...}: nil values are removed.
func updateFieldsDoc(set bson.D) bson.D {
	var sets, unsets bson.D
	for _, e := range set {
		if e.Value == nil {
			unsets = append(unsets, bson.E{Key: e.Key, Value: ""})
		} else {
			sets = append(sets, e)
		}
	}
	update := bson.D{}
	if len(sets) > 0 {
		update = append(update, bson.E{Key: "$set", Value: sets})
	}
	if len(unsets) > 0 {
		update = append(update, bson.E{Key: "$unset", Value: unsets})
	}
	return update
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

// sourceQuery returns the filter and find options of ListJobSourceURLs: newest first
// (url as tie-breaker), only the url read.
func sourceQuery(f storage.SourceFilter) (bson.D, *options.FindOptions) {
	filter := bson.D{}
	if f.Source != "" {
		filter = append(filter, bson.E{Key: "source", Value: f.Source})
	}
	if !f.Since.IsZero() {
		filter = append(filter, bson.E{Key: "fetchedAt", Value: bson.D{{Key: "$gte", Value: f.Since}}})
	}
	opts := options.Find().
		SetSort(bson.D{{Key: "fetchedAt", Value: -1}, {Key: "url", Value: 1}}).
		SetProjection(bson.D{{Key: "_id", Value: 0}, {Key: "url", Value: 1}})
	if f.Limit > 0 {
		opts.SetLimit(f.Limit)
	}
	return filter, opts
}

// ListJobSourceURLs returns the URLs of the stored job sources that match f. Only URLs
// are returned, so that no cursor stays open while each source is processed.
func (c *Client) ListJobSourceURLs(ctx context.Context, f storage.SourceFilter) ([]string, error) {
	filter, opts := sourceQuery(f)
	cursor, err := c.db.Collection(sourcesCollection).Find(ctx, filter, opts)
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to read job sources", err)
	}
	defer closeCursor(ctx, cursor)
	var docs []struct {
		URL string `bson:"url"`
	}
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to decode job sources", err)
	}
	urls := make([]string, len(docs))
	for i, d := range docs {
		urls[i] = d.URL
	}
	return urls, nil
}

// GetJobSource returns the source stored under url, or nil if there is none.
func (c *Client) GetJobSource(ctx context.Context, url string) (*models.JobSource, error) {
	var src models.JobSource
	err := c.db.Collection(sourcesCollection).FindOne(ctx, bson.D{{Key: "url", Value: url}}).Decode(&src)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to read job source", err)
	}
	return &src, nil
}
