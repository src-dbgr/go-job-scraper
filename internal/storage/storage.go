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

// MaintenanceLock is the lock a maintenance command (reprocess) holds while it keeps the
// LLM busy; scrape runs do not start meanwhile. It ends at ExpiresAt unless renewed, so
// the lock of a crashed process frees itself.
type MaintenanceLock struct {
	Owner      string    `bson:"owner"`
	AcquiredAt time.Time `bson:"acquiredAt"`
	ExpiresAt  time.Time `bson:"expiresAt"`
}

// MaintenanceLockReader tells whether a maintenance command holds the lock.
type MaintenanceLockReader interface {
	// MaintenanceLockHolder returns the current, unexpired lock, or nil if it is free.
	MaintenanceLockHolder(ctx context.Context) (*MaintenanceLock, error)
}

// MaintenanceLocker takes, renews and gives back the maintenance lock.
type MaintenanceLocker interface {
	MaintenanceLockReader
	// AcquireMaintenanceLock takes the lock for owner until now+ttl if it is free or
	// expired. Otherwise acquired is false and holder is the current lock.
	AcquireMaintenanceLock(ctx context.Context, owner string, ttl time.Duration) (acquired bool, holder *MaintenanceLock, err error)
	// RenewMaintenanceLock extends the lock of owner to now+ttl; false if owner no
	// longer holds it.
	RenewMaintenanceLock(ctx context.Context, owner string, ttl time.Duration) (bool, error)
	// ReleaseMaintenanceLock gives the lock of owner back; a lock of another owner stays.
	ReleaseMaintenanceLock(ctx context.Context, owner string) error
}
