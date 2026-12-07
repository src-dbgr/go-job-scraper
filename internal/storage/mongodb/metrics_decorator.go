package mongodb

import (
	"context"
	"errors"
	"time"

	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/models"
	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

type MetricsDecorator struct {
	storage storage.Storage
}

func NewMetricsDecorator(storage storage.Storage) storage.Storage {
	return &MetricsDecorator{storage: storage}
}

func (d *MetricsDecorator) GetOriginalStorage() storage.Storage {
	return d.storage
}

func (d *MetricsDecorator) SaveJob(ctx context.Context, job models.Job) error {
	start := time.Now()
	err := d.storage.SaveJob(ctx, job)
	duration := time.Since(start).Seconds()

	status := "success"
	if err != nil && !errors.Is(err, storage.ErrJobExists) { // a known URL is no failure
		status = "error"
	}

	domains.DBOperationDuration.WithLabelValues("save_job", status).Observe(duration)
	domains.DBOperationsTotal.WithLabelValues("save_job", status).Inc()

	return err
}

func (d *MetricsDecorator) ListJobs(ctx context.Context, opts storage.JobListOptions) ([]models.Job, int64, error) {
	start := time.Now()
	jobs, total, err := d.storage.ListJobs(ctx, opts)
	duration := time.Since(start).Seconds()

	status := "success"
	if err != nil {
		status = "error"
	}

	domains.DBOperationDuration.WithLabelValues("get_jobs", status).Observe(duration)
	domains.DBOperationsTotal.WithLabelValues("get_jobs", status).Inc()

	return jobs, total, err
}

func (d *MetricsDecorator) GetJobByID(ctx context.Context, id string) (*models.Job, error) {
	start := time.Now()
	job, err := d.storage.GetJobByID(ctx, id)
	duration := time.Since(start).Seconds()

	status := "success"
	if err != nil {
		status = "error"
	}

	domains.DBOperationDuration.WithLabelValues("get_job_by_id", status).Observe(duration)
	domains.DBOperationsTotal.WithLabelValues("get_job_by_id", status).Inc()

	return job, err
}

func (d *MetricsDecorator) GetJobCountByCategory(ctx context.Context) (map[string]int, error) {
	start := time.Now()
	counts, err := d.storage.GetJobCountByCategory(ctx)
	duration := time.Since(start).Seconds()

	status := "success"
	if err != nil {
		status = "error"
	}

	domains.DBOperationDuration.WithLabelValues("get_job_count_by_category", status).Observe(duration)
	domains.DBOperationsTotal.WithLabelValues("get_job_count_by_category", status).Inc()

	return counts, err
}

func (d *MetricsDecorator) GetTotalJobCount(ctx context.Context) (int, error) {
	start := time.Now()
	count, err := d.storage.GetTotalJobCount(ctx)
	duration := time.Since(start).Seconds()

	status := "success"
	if err != nil {
		status = "error"
	}

	domains.DBOperationDuration.WithLabelValues("get_total_job_count", status).Observe(duration)
	domains.DBOperationsTotal.WithLabelValues("get_total_job_count", status).Inc()

	return count, err
}

func (d *MetricsDecorator) GetExistingURLs(ctx context.Context) (map[string]bool, error) {
	start := time.Now()
	urls, err := d.storage.GetExistingURLs(ctx)
	duration := time.Since(start).Seconds()

	status := "success"
	if err != nil {
		status = "error"
	}

	domains.DBOperationDuration.WithLabelValues("get_existing_urls", status).Observe(duration)
	domains.DBOperationsTotal.WithLabelValues("get_existing_urls", status).Inc()

	return urls, err
}

func (d *MetricsDecorator) Close(ctx context.Context) error {
	start := time.Now()
	err := d.storage.Close(ctx)
	duration := time.Since(start).Seconds()

	status := "success"
	if err != nil {
		status = "error"
	}

	domains.DBOperationDuration.WithLabelValues("close", status).Observe(duration)
	domains.DBOperationsTotal.WithLabelValues("close", status).Inc()

	return err
}

func (d *MetricsDecorator) AggregateJobs(ctx context.Context, pipeline mongo.Pipeline) ([]bson.M, error) {
	start := time.Now()
	results, err := d.storage.AggregateJobs(ctx, pipeline)
	duration := time.Since(start).Seconds()

	status := "success"
	if err != nil {
		status = "error"
	}

	domains.DBOperationDuration.WithLabelValues("aggregate_jobs", status).Observe(duration)
	domains.DBOperationsTotal.WithLabelValues("aggregate_jobs", status).Inc()

	return results, err
}

// SaveJobSource forwards to the wrapped storage if it keeps job sources (see
// storage.SourceStore); otherwise it does nothing.
func (d *MetricsDecorator) SaveJobSource(ctx context.Context, src models.JobSource) error {
	store, ok := d.storage.(storage.SourceStore)
	if !ok {
		return nil
	}
	start := time.Now()
	err := store.SaveJobSource(ctx, src)
	duration := time.Since(start).Seconds()

	status := "success"
	if err != nil {
		status = "error"
	}

	domains.DBOperationDuration.WithLabelValues("save_job_source", status).Observe(duration)
	domains.DBOperationsTotal.WithLabelValues("save_job_source", status).Inc()

	return err
}

// MarkJobsSeen forwards to the wrapped storage if it records seen jobs (see
// storage.SeenStore); otherwise it does nothing.
func (d *MetricsDecorator) MarkJobsSeen(ctx context.Context, urls []string, at time.Time, page int) (int64, error) {
	store, ok := d.storage.(storage.SeenStore)
	if !ok {
		return 0, nil
	}
	start := time.Now()
	n, err := store.MarkJobsSeen(ctx, urls, at, page)
	observeOp("mark_jobs_seen", start, err)
	return n, err
}

// errNoLocks is returned by the lock methods if the wrapped storage keeps no locks.
var errNoLocks = errors.New("storage keeps no locks")

func (d *MetricsDecorator) locker() (storage.Locker, error) {
	l, ok := d.storage.(storage.Locker)
	if !ok {
		return nil, errNoLocks
	}
	return l, nil
}

// observeOp records one storage operation (locks, seen jobs).
func observeOp(op string, start time.Time, err error) {
	status := "success"
	if err != nil {
		status = "error"
	}
	domains.DBOperationDuration.WithLabelValues(op, status).Observe(time.Since(start).Seconds())
	domains.DBOperationsTotal.WithLabelValues(op, status).Inc()
}

// ActiveLocks forwards to the wrapped storage (see storage.LockReader).
func (d *MetricsDecorator) ActiveLocks(ctx context.Context, id string) ([]storage.Lock, error) {
	l, err := d.locker()
	if err != nil {
		return nil, err
	}
	start := time.Now()
	locks, err := l.ActiveLocks(ctx, id)
	observeOp("active_locks", start, err)
	return locks, err
}

// AcquireLock forwards to the wrapped storage (see storage.Locker).
func (d *MetricsDecorator) AcquireLock(ctx context.Context, id, owner string, ttl time.Duration) (bool, *storage.Lock, error) {
	l, err := d.locker()
	if err != nil {
		return false, nil, err
	}
	start := time.Now()
	ok, holder, err := l.AcquireLock(ctx, id, owner, ttl)
	observeOp("acquire_lock", start, err)
	return ok, holder, err
}

// RenewLock forwards to the wrapped storage (see storage.Locker).
func (d *MetricsDecorator) RenewLock(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	l, err := d.locker()
	if err != nil {
		return false, err
	}
	start := time.Now()
	ok, err := l.RenewLock(ctx, id, owner, ttl)
	observeOp("renew_lock", start, err)
	return ok, err
}

// ReleaseLock forwards to the wrapped storage (see storage.Locker).
func (d *MetricsDecorator) ReleaseLock(ctx context.Context, id, owner string) error {
	l, err := d.locker()
	if err != nil {
		return err
	}
	start := time.Now()
	err = l.ReleaseLock(ctx, id, owner)
	observeOp("release_lock", start, err)
	return err
}

// errNoAlerts is returned by the alert methods if the wrapped storage keeps no alerts.
var errNoAlerts = errors.New("storage keeps no alert records")

// ClaimAlerts forwards to the wrapped storage (see storage.AlertStore).
func (d *MetricsDecorator) ClaimAlerts(ctx context.Context, profile, channel string, urls []string, at time.Time) ([]string, error) {
	a, ok := d.storage.(storage.AlertStore)
	if !ok {
		return nil, errNoAlerts
	}
	start := time.Now()
	claimed, err := a.ClaimAlerts(ctx, profile, channel, urls, at)
	observeOp("claim_alerts", start, err)
	return claimed, err
}

// ReleaseAlerts forwards to the wrapped storage (see storage.AlertStore).
func (d *MetricsDecorator) ReleaseAlerts(ctx context.Context, profile, channel string, urls []string) error {
	a, ok := d.storage.(storage.AlertStore)
	if !ok {
		return errNoAlerts
	}
	start := time.Now()
	err := a.ReleaseAlerts(ctx, profile, channel, urls)
	observeOp("release_alerts", start, err)
	return err
}
