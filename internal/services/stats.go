package services

import (
	"context"
	"time"

	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// StatsServices bundles the statistics services the API serves.
type StatsServices struct {
	Jobs   *JobStatsService  // GET /stats/* over all jobs
	Dev    *DevStatsService  // GET /stats/dev/* snapshots over Dev jobs
	Trends *DevTrendsService // GET /stats/dev/* trends, skill movers and cohorts
	// Listing serves the statistics from firstSeen/lastSeen and the cutoff of
	// GET /jobs?active=.
	Listing *ListingStatsService
}

// NewStatsServices creates all statistics services over one storage; listing
// configures the listing statistics (see ListingStatsService).
func NewStatsServices(st storage.Storage, listing ListingOptions) *StatsServices {
	return &StatsServices{
		Jobs:    NewJobStatsService(st),
		Dev:     NewDevStatsService(st),
		Trends:  NewDevTrendsService(st),
		Listing: NewListingStatsService(st, listing),
	}
}

// Timeouts of one aggregation. Each is derived from the caller's ctx, so a request that
// is cancelled (client gone, server shutdown) also cancels its MongoDB query.
const (
	queryTimeout      = 10 * time.Second // plain aggregations over all jobs
	devQueryTimeout   = 15 * time.Second // aggregations over Dev jobs
	heavyQueryTimeout = 20 * time.Second // facets and unwinds over skills, metros and windows
	trendQueryTimeout = 30 * time.Second // monthly skill shares over all Dev jobs
)

// aggregator runs aggregation pipelines on the jobs collection; the statistics services
// embed it.
type aggregator struct {
	storage storage.Storage
}

// aggregate runs pipeline with a timeout derived from ctx.
func (a aggregator) aggregate(ctx context.Context, timeout time.Duration, pipeline mongo.Pipeline) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return a.storage.AggregateJobs(ctx, pipeline)
}
