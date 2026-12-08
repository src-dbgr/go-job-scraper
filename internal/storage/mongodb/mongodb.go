package mongodb

import (
	"context"
	"errors"
	"job-scraper/internal/apperrors"
	"job-scraper/internal/models"
	"job-scraper/internal/storage"
	"time"

	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// JobRepository definiert das Interface für Datenbankoperationen
type JobRepository interface {
	SaveJob(ctx context.Context, job models.Job) error
	GetJobByID(ctx context.Context, id string) (*models.Job, error)
	ListJobs(ctx context.Context, opts storage.JobListOptions) ([]models.Job, int64, error)
	GetJobCountByCategory(ctx context.Context) (map[string]int, error)
	GetTotalJobCount(ctx context.Context) (int, error)
	GetExistingURLs(ctx context.Context) (map[string]bool, error)
	AggregateJobs(ctx context.Context, pipeline mongo.Pipeline) ([]bson.M, error)
}

type Client struct {
	client *mongo.Client
	db     *mongo.Database
}

func NewClient(ctx context.Context, uri, dbName string) (*Client, error) {
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		return nil, err
	}

	db := client.Database(dbName)
	c := &Client{
		client: client,
		db:     db,
	}

	if err := c.ensureIndexes(ctx); err != nil {
		log.Warn().Err(err).Msg("Could not ensure MongoDB indexes (existing duplicate URLs may block unique index; run job-scraper dedupe)")
	}

	return c, nil
}

// Collection names.
const (
	jobsCollection    = "jobs"
	sourcesCollection = "job_sources"
)

// jobIndexes are created at startup. uniq_url makes SaveJob idempotent per URL (and
// serves the bulk lastSeen update); posting_date_id, last_seen_id and first_seen_id
// serve the sorted, paginated ListJobs (both directions), last_seen_id also its
// active filter and the listing statistics; delisted_at, a partial index over the
// jobs verify-listings recorded as delisted, serves the delistedAt condition of the
// delisted filter.
func jobIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "url", Value: 1}},
			Options: options.Index().SetUnique(true).SetName(uniqueURLIndex),
		},
		{
			Keys:    bson.D{{Key: "postingDate", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("posting_date_id"),
		},
		{
			Keys:    bson.D{{Key: "lastSeen", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("last_seen_id"),
		},
		{
			Keys:    bson.D{{Key: "firstSeen", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("first_seen_id"),
		},
		{
			Keys: bson.D{{Key: "delistedAt", Value: 1}},
			// Only the few verified jobs; the filter matches the query condition
			// {delistedAt: {$type: "date"}} exactly, so the planner can use it.
			Options: options.Index().SetName("delisted_at").
				SetPartialFilterExpression(bson.D{{Key: "delistedAt", Value: bson.D{{Key: "$type", Value: "date"}}}}),
		},
	}
}

// sourceIndexes are created at startup. uniq_url keeps one source record per job URL;
// source_fetched_at serves the --scraper/--since selection of the reprocess command.
func sourceIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "url", Value: 1}},
			Options: options.Index().SetUnique(true).SetName("uniq_url"),
		},
		{
			Keys:    bson.D{{Key: "source", Value: 1}, {Key: "fetchedAt", Value: 1}},
			Options: options.Index().SetName("source_fetched_at"),
		},
	}
}

func (c *Client) ensureIndexes(ctx context.Context) error {
	// One call per index: a failing uniq_url (duplicate URLs in old data) must not
	// prevent the other indexes.
	c.dropOldAlertsSentIndex(ctx)
	var errs []error
	for coll, indexes := range map[string][]mongo.IndexModel{
		jobsCollection:       jobIndexes(),
		sourcesCollection:    sourceIndexes(),
		locksCollection:      lockIndexes(),
		alertsSentCollection: alertsSentIndexes(),
	} {
		errs = append(errs, c.createIndexes(ctx, coll, indexes)...)
	}
	return errors.Join(errs...)
}

func (c *Client) GetMongoClient() *mongo.Client {
	return c.client
}

// jobListFilter returns the filter of ListJobs: opts.Filter, or all jobs.
func jobListFilter(opts storage.JobListOptions) bson.D {
	if opts.Filter == nil {
		return bson.D{}
	}
	return opts.Filter
}

// jobListFindOptions turns a page request into Mongo find options: sort by the date
// field (postingDate unless set) with _id as tie-breaker (stable pages), skip/limit on
// the server and no description, the only large field.
func jobListFindOptions(opts storage.JobListOptions) *options.FindOptions {
	dir := -1
	if opts.Ascending {
		dir = 1
	}
	field := opts.SortBy
	if field == "" {
		field = storage.SortPostingDate
	}
	return options.Find().
		SetSort(bson.D{{Key: field, Value: dir}, {Key: "_id", Value: dir}}).
		SetSkip(opts.Skip).
		SetLimit(opts.Limit).
		SetProjection(bson.D{{Key: "description", Value: 0}})
}

func (c *Client) ListJobs(ctx context.Context, opts storage.JobListOptions) ([]models.Job, int64, error) {
	coll := c.db.Collection(jobsCollection)
	filter := jobListFilter(opts)
	total, err := coll.CountDocuments(ctx, filter)
	if err != nil {
		return nil, 0, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to count jobs", err)
	}

	cursor, err := coll.Find(ctx, filter, jobListFindOptions(opts))
	if err != nil {
		return nil, 0, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to fetch jobs", err)
	}
	defer closeCursor(ctx, cursor)

	jobs := []models.Job{}
	if err = cursor.All(ctx, &jobs); err != nil {
		return nil, 0, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to decode jobs", err)
	}
	return jobs, total, nil
}

func (c *Client) GetJobByID(ctx context.Context, id string) (*models.Job, error) {
	objectID, err := primitive.ObjectIDFromHex(id)
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "invalid job id", err)
	}

	var job models.Job
	err = c.db.Collection(jobsCollection).FindOne(ctx, bson.M{"_id": objectID}).Decode(&job)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, apperrors.NewNotFoundError("Job", id)
	}
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "database error", err)
	}
	return &job, nil
}

func (c *Client) SaveJob(ctx context.Context, job models.Job) error {
	_, err := c.db.Collection(jobsCollection).InsertOne(ctx, job)
	if err != nil {
		// Never overwrite existing documents.
		if mongo.IsDuplicateKeyError(err) {
			log.Info().Str("job_url", job.URL).Msg("Job URL already exists, skipping insert")
			return storage.ErrJobExists
		}
		return apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to save job", err)
	}
	return nil
}

// SaveJobSource stores src under its URL and replaces an older record of that URL in
// full (fields empty in src, such as link, do not survive from the old record).
func (c *Client) SaveJobSource(ctx context.Context, src models.JobSource) error {
	_, err := c.db.Collection(sourcesCollection).ReplaceOne(ctx,
		bson.D{{Key: "url", Value: src.URL}},
		src,
		options.Replace().SetUpsert(true))
	if err != nil {
		return apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to save job source", err)
	}
	return nil
}

// markSeenUpdate returns filter and pipeline update of MarkJobsSeen. lastSeen becomes
// the later of the stored value and at ($max: never moves back, set if missing);
// lastSeenPage follows only if at is not older than the stored lastSeen, so both always
// describe the same sighting (page 0 = unknown removes it). delistedAt (set by
// verify-listings) is removed if at is not older than it: the job is listed again; a
// delayed write of a sighting before the check keeps it. The expressions read the
// document as it was before the update. firstSeen is left alone.
func markSeenUpdate(urls []string, at time.Time, page int) (filter bson.D, update mongo.Pipeline) {
	at = at.UTC()
	var pageValue interface{} = page
	if page <= 0 {
		pageValue = "$$REMOVE"
	}
	filter = bson.D{{Key: "url", Value: bson.D{{Key: "$in", Value: urls}}}}
	update = mongo.Pipeline{{{Key: "$set", Value: bson.D{
		{Key: "lastSeenPage", Value: bson.D{{Key: "$cond", Value: bson.A{
			// A missing lastSeen sorts before any date, so the first sighting wins too.
			bson.D{{Key: "$gte", Value: bson.A{at, "$lastSeen"}}},
			pageValue,
			"$lastSeenPage",
		}}}},
		{Key: "lastSeen", Value: bson.D{{Key: "$max", Value: bson.A{"$lastSeen", at}}}},
		{Key: "delistedAt", Value: bson.D{{Key: "$cond", Value: bson.A{
			bson.D{{Key: "$gte", Value: bson.A{at, "$delistedAt"}}},
			"$$REMOVE",
			"$delistedAt",
		}}}},
	}}}}
	return filter, update
}

// MarkJobsSeen sets lastSeen and lastSeenPage of the jobs stored under urls (see
// storage.SeenStore) with one UpdateMany, served by the unique url index.
func (c *Client) MarkJobsSeen(ctx context.Context, urls []string, at time.Time, page int) (int64, error) {
	if len(urls) == 0 {
		return 0, nil
	}
	filter, update := markSeenUpdate(urls, at, page)
	res, err := c.db.Collection(jobsCollection).UpdateMany(ctx, filter, update)
	if err != nil {
		return 0, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to mark jobs as seen", err)
	}
	return res.MatchedCount, nil
}

// jobCountByCategoryPipeline counts jobs per category. jobCategories is an array,
// so it is unwound first; jobs without categories are not counted.
func jobCountByCategoryPipeline() mongo.Pipeline {
	return mongo.Pipeline{
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$jobCategories"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
	}
}

func (c *Client) GetJobCountByCategory(ctx context.Context) (map[string]int, error) {
	cursor, err := c.db.Collection(jobsCollection).Aggregate(ctx, jobCountByCategoryPipeline())
	if err != nil {
		return nil, err
	}
	defer closeCursor(ctx, cursor)

	var results []struct {
		ID    string `bson:"_id"`
		Count int    `bson:"count"`
	}
	if err = cursor.All(ctx, &results); err != nil {
		return nil, err
	}

	countMap := make(map[string]int)
	for _, result := range results {
		countMap[result.ID] = result.Count
	}
	return countMap, nil
}

func (c *Client) GetTotalJobCount(ctx context.Context) (int, error) {
	count, err := c.db.Collection(jobsCollection).CountDocuments(ctx, bson.M{})
	return int(count), err
}

func (c *Client) GetExistingURLs(ctx context.Context) (map[string]bool, error) {
	cursor, err := c.db.Collection(jobsCollection).Find(ctx, bson.M{}, options.Find().SetProjection(bson.M{"url": 1}))
	if err != nil {
		return nil, err
	}
	defer closeCursor(ctx, cursor)

	urls := make(map[string]bool)
	for cursor.Next(ctx) {
		var job struct {
			URL string `bson:"url"`
		}
		if err := cursor.Decode(&job); err != nil {
			return nil, err
		}
		urls[job.URL] = true
	}

	if err := cursor.Err(); err != nil {
		return nil, err
	}

	return urls, nil
}

func (c *Client) Close(ctx context.Context) error {
	return c.client.Disconnect(ctx)
}

func (c *Client) AggregateJobs(ctx context.Context, pipeline mongo.Pipeline) ([]bson.M, error) {
	cursor, err := c.db.Collection(jobsCollection).Aggregate(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	defer closeCursor(ctx, cursor)

	var results []bson.M
	if err = cursor.All(ctx, &results); err != nil {
		return nil, err
	}
	return results, nil
}

// closeCursor closes a cursor in a defer. The results are already decoded by then, so a
// failed close (the server-side cursor stays open until it times out) is only logged.
func closeCursor(ctx context.Context, cursor *mongo.Cursor) {
	if err := cursor.Close(ctx); err != nil {
		log.Warn().Err(err).Msg("Failed to close MongoDB cursor")
	}
}
