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
	// SortBy is the date field to sort by: SortPostingDate (also ""), SortLastSeen or
	// SortFirstSeen.
	SortBy string
	// Ascending sorts oldest first; the default is newest first.
	Ascending bool
	// Filter selects the jobs (e.g. by listing status); nil = all jobs.
	Filter bson.D
}

// Sort fields of JobListOptions.
const (
	SortPostingDate = "postingDate"
	SortLastSeen    = "lastSeen"
	SortFirstSeen   = "firstSeen"
)

type Storage interface {
	// ListJobs returns one page of jobs without the description field (fetch a single
	// job for the full document) and the number of all jobs that match opts.Filter.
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

// SeenStore records that stored jobs are still listed on their portal. It is separate
// from Storage, so that fakes of Storage need not implement it.
type SeenStore interface {
	// MarkJobsSeen sets lastSeen of the jobs stored under urls to at and lastSeenPage
	// to page (0 = unknown: lastSeenPage is removed), unless their lastSeen is later
	// already, and removes delistedAt if it is not later than at, in one bulk update.
	// It returns the number of stored jobs among urls. URLs that are not stored are
	// ignored.
	MarkJobsSeen(ctx context.Context, urls []string, at time.Time, page int) (matched int64, err error)
}

// SourceFilter selects stored job sources (see models.JobSource).
type SourceFilter struct {
	Source string    // scraper key; empty = all
	Since  time.Time // fetched at or after; zero = any time
	Limit  int64     // at most this many, newest first; 0 = all
}

// DuplicateURL is a job URL stored in more than one job document.
type DuplicateURL struct {
	URL    string `bson:"_id"`
	Copies int64  `bson:"copies"` // number of job documents with this URL (> 1)
	// Jobs are the job documents with this URL in _id order, with only the fields the
	// caller asked for.
	Jobs []models.Job `bson:"jobs"`
}

// Lock is a lease in the locks collection: the maintenance lock a reprocess or dedupe
// command holds while it runs (ID MaintenanceLockID), or the lease of a running
// scrape (ID ScrapeLockPrefix + scraper key). It ends at ExpiresAt unless renewed, so
// the lock of a crashed process frees itself. Times come from the clock of the process
// that writes them.
type Lock struct {
	ID         string    `bson:"_id"`
	Owner      string    `bson:"owner"`
	AcquiredAt time.Time `bson:"acquiredAt"`
	ExpiresAt  time.Time `bson:"expiresAt"`
}

// Lock IDs.
const (
	MaintenanceLockID = "maintenance"
	ScrapeLockPrefix  = "scrape:"
)

// LockReader tells which locks are held.
type LockReader interface {
	// ActiveLocks returns the unexpired locks whose ID is id or, if id ends with ":",
	// starts with id.
	ActiveLocks(ctx context.Context, id string) ([]Lock, error)
}

// Locker takes, renews and gives back locks.
type Locker interface {
	LockReader
	// AcquireLock takes lock id for owner until now+ttl if it is free or expired.
	// Otherwise acquired is false and holder is the current lock.
	AcquireLock(ctx context.Context, id, owner string, ttl time.Duration) (acquired bool, holder *Lock, err error)
	// RenewLock extends lock id of owner to now+ttl; false if owner no longer holds it.
	RenewLock(ctx context.Context, id, owner string, ttl time.Duration) (bool, error)
	// ReleaseLock gives lock id of owner back; a lock of another owner stays.
	ReleaseLock(ctx context.Context, id, owner string) error
}

// AlertStore records which jobs were reported for which alert profile on which
// channel, so that a job is reported at most once per profile and channel, also across
// restarts and several instances. It is separate from Storage, so that fakes of
// Storage need not implement it.
type AlertStore interface {
	// ClaimAlerts records that the jobs stored under urls are reported for profile on
	// channel at at, and returns the URLs it recorded: those not recorded before. On an
	// error, claimed holds the URLs recorded nonetheless.
	ClaimAlerts(ctx context.Context, profile, channel string, urls []string, at time.Time) (claimed []string, err error)
	// ReleaseAlerts removes records of ClaimAlerts, e.g. when the channel could not
	// send the message.
	ReleaseAlerts(ctx context.Context, profile, channel string, urls []string) error
}
