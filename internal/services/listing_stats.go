package services

import (
	"context"
	"math"
	"sort"
	"time"

	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// ListingStatsService serves the statistics on when postings appeared and how long they
// stayed listed, from the firstSeen/lastSeen times the scrape runs record (not from the
// postingDate the LLM or the portal states).
//
// A job counts as no longer listed once its lastSeen is older than staleAfter
// (listing_stale_after). That is derived at query time and never stored, so a job that
// shows up again after a gap, or a changed listing_stale_after, needs no migration.
type ListingStatsService struct {
	aggregator
	staleAfter time.Duration
	now        func() time.Time // clock of the cutoff; replaced in tests
}

// NewListingStatsService creates the service; staleAfter is listing_stale_after.
func NewListingStatsService(st storage.Storage, staleAfter time.Duration) *ListingStatsService {
	return &ListingStatsService{aggregator: aggregator{storage: st}, staleAfter: staleAfter, now: time.Now}
}

// CutoffAt returns the lastSeen from which on a job counts as still listed at now:
// now minus listing_stale_after, in UTC.
func (s *ListingStatsService) CutoffAt(now time.Time) time.Time {
	return now.UTC().Add(-s.staleAfter)
}

// ActiveCutoff is CutoffAt the current time.
func (s *ListingStatsService) ActiveCutoff() time.Time {
	return s.CutoffAt(s.now())
}

// GetNewPostingsPerDay counts the jobs per day (UTC) on which a scrape run first found
// them (firstSeen), oldest first, as [{day, count}]. Jobs without firstSeen (stored
// before it existed and not backfilled) are left out.
func (s *ListingStatsService) GetNewPostingsPerDay(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "firstSeen", Value: bson.D{{Key: "$type", Value: "date"}}}}}},
		groupCount(bson.D{{Key: "$dateToString", Value: bson.D{
			{Key: "format", Value: dayFormat},
			{Key: "date", Value: "$firstSeen"},
		}}}),
		renameIDWithCount("day"),
		{{Key: "$sort", Value: bson.D{{Key: "day", Value: 1}}}},
	}
	return s.aggregate(ctx, queryTimeout, pipeline)
}

// DurationStats are the listing durations of a group of delisted jobs in days; the
// percentiles are null without jobs.
type DurationStats struct {
	Count      int      `json:"count"`
	MedianDays *float64 `json:"medianDays"`
	P75Days    *float64 `json:"p75Days"`
	P90Days    *float64 `json:"p90Days"`
}

// CategoryDuration is DurationStats of one job category.
type CategoryDuration struct {
	Category string `json:"category"`
	DurationStats
}

// ListingDuration is the result of GET /stats/listing-duration.
type ListingDuration struct {
	// StaleAfterDays is listing_stale_after in days: jobs unseen for longer count as
	// delisted.
	StaleAfterDays float64 `json:"staleAfterDays"`
	// Cutoff is the lastSeen before which a job counts as delisted (UTC).
	Cutoff time.Time `json:"cutoff"`
	// SeenOnce counts delisted jobs with lastSeen = firstSeen: found by a single run
	// (or backfilled and never found again), so their duration is unknown; they are
	// left out of the durations.
	SeenOnce int `json:"seenOnce"`
	DurationStats
	ByCategory []CategoryDuration `json:"byCategory"`
}

// msPerDay converts the millisecond difference of two dates into days.
const msPerDay = 24 * 60 * 60 * 1000

// listingDurationPipeline selects the delisted jobs (lastSeen before cutoff) that have
// a firstSeen and returns their listing duration in days and their categories.
func listingDurationPipeline(cutoff time.Time) mongo.Pipeline {
	return mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "lastSeen", Value: bson.D{{Key: "$lt", Value: cutoff}}},
			{Key: "firstSeen", Value: bson.D{{Key: "$type", Value: "date"}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "_id", Value: 0},
			{Key: "days", Value: bson.D{{Key: "$divide", Value: bson.A{
				bson.D{{Key: "$subtract", Value: bson.A{"$lastSeen", "$firstSeen"}}},
				msPerDay,
			}}}},
			{Key: "jobCategories", Value: 1},
		}}},
	}
}

// GetListingDuration returns median, 75th and 90th percentile of the time delisted jobs
// were listed (lastSeen - firstSeen, in days), over all of them and per category. A
// job counts in each of its categories. The percentiles are computed here, exactly, not
// with MongoDB's approximate $percentile: linear interpolation between the closest
// ranks, rounded to one decimal.
func (s *ListingStatsService) GetListingDuration(ctx context.Context) (ListingDuration, error) {
	cutoff := s.ActiveCutoff()
	res := ListingDuration{
		StaleAfterDays: round1(s.staleAfter.Hours() / 24),
		Cutoff:         cutoff,
		ByCategory:     []CategoryDuration{},
	}
	rows, err := s.aggregate(ctx, heavyQueryTimeout, listingDurationPipeline(cutoff))
	if err != nil {
		return res, err
	}
	var all []float64
	byCategory := map[string][]float64{}
	for _, row := range rows {
		days, ok := toFloat(row["days"])
		if !ok {
			continue
		}
		if days <= 0 {
			res.SeenOnce++
			continue
		}
		all = append(all, days)
		for _, c := range stringList(row["jobCategories"]) {
			byCategory[c] = append(byCategory[c], days)
		}
	}
	res.DurationStats = durationStats(all)
	for c, days := range byCategory {
		res.ByCategory = append(res.ByCategory, CategoryDuration{Category: c, DurationStats: durationStats(days)})
	}
	sort.Slice(res.ByCategory, func(i, j int) bool {
		a, b := res.ByCategory[i], res.ByCategory[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Category < b.Category
	})
	return res, nil
}

// durationStats sorts days and returns their count, median, p75 and p90.
func durationStats(days []float64) DurationStats {
	st := DurationStats{Count: len(days)}
	if len(days) == 0 {
		return st
	}
	sort.Float64s(days)
	st.MedianDays = percentile(days, 0.5)
	st.P75Days = percentile(days, 0.75)
	st.P90Days = percentile(days, 0.9)
	return st
}

// percentile returns the p-quantile (0..1) of the sorted values by linear
// interpolation between the closest ranks, rounded to one decimal.
func percentile(sorted []float64, p float64) *float64 {
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	v := sorted[lo] + (sorted[hi]-sorted[lo])*(pos-float64(lo))
	v = round1(v)
	return &v
}

// stringList returns the strings of a BSON array value; anything else yields nil.
func stringList(v interface{}) []string {
	var items []interface{}
	switch a := v.(type) {
	case bson.A:
		items = a
	case []interface{}:
		items = a
	case []string:
		return a
	default:
		return nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s, ok := it.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}
