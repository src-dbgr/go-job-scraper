package storage

import (
	"context"
	"errors"
	"job-scraper/internal/models"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// ErrJobExists is returned by SaveJob for a job whose URL is already stored.
var ErrJobExists = errors.New("job URL already stored")

// JobListOptions selects one page of jobs for ListJobs. Bounds (default and maximum
// limit) are enforced by the caller; storage applies the values as given.
type JobListOptions struct {
	Limit int64 // > 0
	Skip  int64 // >= 0
	// Ascending sorts by postingDate oldest first; the default is newest first.
	Ascending bool
}

type Storage interface {
	// ListJobs returns one page of jobs without the description field (fetch a single
	// job for the full document) and the total number of jobs in the collection.
	ListJobs(ctx context.Context, opts JobListOptions) ([]models.Job, int64, error)
	GetJobByID(ctx context.Context, id string) (*models.Job, error)
	// SaveJob inserts job. If its URL is stored already, it changes nothing and returns
	// ErrJobExists.
	SaveJob(ctx context.Context, job models.Job) error
	GetJobCountByCategory(ctx context.Context) (map[string]int, error)
	GetTotalJobCount(ctx context.Context) (int, error)
	GetExistingURLs(ctx context.Context) (map[string]bool, error)
	Close(ctx context.Context) error
	AggregateJobs(ctx context.Context, pipeline mongo.Pipeline) ([]bson.M, error)
}

// SourceStore keeps the source data of stored jobs (see models.JobSource). It is
// separate from Storage, so that fakes of Storage need not implement it.
type SourceStore interface {
	// SaveJobSource stores src under its URL, replacing an older record of that URL.
	SaveJobSource(ctx context.Context, src models.JobSource) error
}

// SourceFilter selects stored job sources (see models.JobSource).
type SourceFilter struct {
	Source string    // scraper key; empty = all
	Since  time.Time // fetched at or after; zero = any time
	Limit  int64     // at most this many, newest first; 0 = all
}
