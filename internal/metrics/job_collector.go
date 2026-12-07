package metrics

import (
	"context"
	"sync"
	"time"

	"job-scraper/internal/storage"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog/log"
)

const (
	// collectTimeout bounds the MongoDB queries made during one Prometheus scrape.
	collectTimeout = 5 * time.Second
	// collectCacheTTL limits how often a Prometheus scrape hits MongoDB.
	collectCacheTTL = 30 * time.Second
)

type JobCollector struct {
	// ctx bounds the lifetime of the collector's queries: Prometheus' Collect has no
	// context, so the app's context is handed in once.
	ctx            context.Context
	storage        storage.Storage
	jobsByCategory *prometheus.GaugeVec
	totalJobs      prometheus.Gauge

	timeout  time.Duration
	cacheTTL time.Duration

	mu          sync.Mutex
	lastRefresh time.Time
}

// NewJobCollector returns a collector that reads from storage. Its queries are cancelled
// together with ctx.
func NewJobCollector(ctx context.Context, storage storage.Storage) *JobCollector {
	return &JobCollector{
		ctx:     ctx,
		storage: storage,
		jobsByCategory: prometheus.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "jobs_by_category",
				Help: "Number of jobs by category",
			},
			[]string{"category"},
		),
		totalJobs: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "total_jobs",
			Help: "Total number of jobs",
		}),
		timeout:  collectTimeout,
		cacheTTL: collectCacheTTL,
	}
}

func (c *JobCollector) Describe(ch chan<- *prometheus.Desc) {
	c.jobsByCategory.Describe(ch)
	c.totalJobs.Describe(ch)
}

func (c *JobCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.lastRefresh.IsZero() || time.Since(c.lastRefresh) >= c.cacheTTL {
		c.refresh()
		// Also set after a failed refresh, so an unreachable DB is not queried on every scrape.
		c.lastRefresh = time.Now()
	}

	c.jobsByCategory.Collect(ch)
	c.totalJobs.Collect(ch)
}

// refresh reloads the gauges from storage. On error the previous values are kept.
func (c *JobCollector) refresh() {
	ctx, cancel := context.WithTimeout(c.ctx, c.timeout)
	defer cancel()

	categoryCount, err := c.storage.GetJobCountByCategory(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("metrics: failed to get job count by category")
	} else {
		c.jobsByCategory.Reset()
		for category, count := range categoryCount {
			c.jobsByCategory.WithLabelValues(category).Set(float64(count))
		}
	}

	totalCount, err := c.storage.GetTotalJobCount(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("metrics: failed to get total job count")
	} else {
		c.totalJobs.Set(float64(totalCount))
	}
}
