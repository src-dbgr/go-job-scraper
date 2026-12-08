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

// ListingOptions configure the listing statistics (see ListingStatsService).
type ListingOptions struct {
	// StaleAfter is listing_stale_after: a job whose lastSeen is older counts as no
	// longer seen.
	StaleAfter time.Duration
	// SafePageMargin is listing_safe_page_margin: how many pages before the last
	// scraped page a job must have been last seen on to count as safely delisted.
	SafePageMargin int
	// Pages holds default_pages per scraper key, the size of each scraper's window.
	Pages map[string]int
}

// ListingStatsService serves the statistics on when postings appeared and how long they
// stayed listed, from the firstSeen/lastSeen times the scrape runs record (not from the
// postingDate the LLM or the portal states), and classifies jobs as listed, delisted or
// uncertain. All of it is derived at query time and never stored, so a job that shows up
// again, or a changed setting, needs no migration.
//
//   - listed (active): lastSeen >= now - StaleAfter;
//   - delisted: lastSeen older, and last seen on a page at least SafePageMargin pages
//     before the last page of its scraper's window (lastSeenPage <= default_pages - 1 -
//     SafePageMargin): it was well inside the scraped pages, so it did not just slide
//     beyond them;
//   - uncertain: lastSeen older, but last seen near the end of the window, on an unknown
//     page or by an unknown scraper: it may still be online beyond the scraped pages.
//
// Jobs without lastSeen (old jobs never seen again) are in none of the three sets
// ("unknown").
//
// A job with delistedAt (set by the verify-listings command when the portal answered
// its detail URL with 404 or 410) counts as delisted whatever its lastSeen, unless it
// was seen again after it (lastSeen > delistedAt); then the rules above apply. A scrape
// run that finds the job again removes delistedAt anyway (storage.SeenStore).
type ListingStatsService struct {
	aggregator
	opts ListingOptions
}

// NewListingStatsService creates the service.
func NewListingStatsService(st storage.Storage, opts ListingOptions) *ListingStatsService {
	return &ListingStatsService{aggregator: aggregator{storage: st}, opts: opts}
}

// ListingStatus selects jobs by whether they are still listed (see ListingStatsService).
type ListingStatus int

const (
	ListingActive ListingStatus = iota + 1
	ListingDelisted
	ListingUncertain
	// ListingUnknown selects the jobs without lastSeen that are not verified as
	// delisted.
	ListingUnknown
)

// cutoff returns the lastSeen from which on a job counts as still listed at now.
func (s *ListingStatsService) cutoff(now time.Time) time.Time {
	return now.UTC().Add(-s.opts.StaleAfter)
}

// safePage is the last page of one scraper on which a job must have been last seen to
// count as safely delisted.
type safePage struct {
	source  string
	maxPage int
}

// safePages returns the scrapers whose window leaves room for a safe page, sorted by
// key (stable pipelines).
func (s *ListingStatsService) safePages() []safePage {
	var out []safePage
	for source, pages := range s.opts.Pages {
		if m := pages - 1 - s.opts.SafePageMargin; m >= 1 {
			out = append(out, safePage{source: source, maxPage: m})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].source < out[j].source })
	return out
}

// safeQuery is the query condition "last seen on a safe page"; empty if no scraper has
// one.
func (s *ListingStatsService) safeQuery() bson.A {
	var or bson.A
	for _, p := range s.safePages() {
		or = append(or, bson.D{
			{Key: "source", Value: p.source},
			{Key: "lastSeenPage", Value: bson.D{{Key: "$gte", Value: 1}, {Key: "$lte", Value: p.maxPage}}},
		})
	}
	return or
}

// safeExpr is safeQuery as an aggregation expression.
func (s *ListingStatsService) safeExpr() interface{} {
	or := bson.A{}
	for _, p := range s.safePages() {
		or = append(or, bson.D{{Key: "$and", Value: bson.A{
			bson.D{{Key: "$eq", Value: bson.A{"$source", p.source}}},
			bson.D{{Key: "$gte", Value: bson.A{"$lastSeenPage", 1}}},
			bson.D{{Key: "$lte", Value: bson.A{"$lastSeenPage", p.maxPage}}},
		}}})
	}
	if len(or) == 0 {
		return false
	}
	return bson.D{{Key: "$or", Value: or}}
}

// verifiedDelistedExpr is the aggregation expression "verified as delisted": delistedAt
// is set and the job was not seen after it (a missing lastSeen sorts before any date).
func verifiedDelistedExpr() bson.D {
	return bson.D{{Key: "$and", Value: bson.A{
		bson.D{{Key: "$eq", Value: bson.A{bson.D{{Key: "$type", Value: "$delistedAt"}}, "date"}}},
		bson.D{{Key: "$not", Value: bson.A{bson.D{{Key: "$gt", Value: bson.A{"$lastSeen", "$delistedAt"}}}}}},
	}}}
}

// verifiedDelistedQuery is verifiedDelistedExpr as a query filter (the $type condition
// can use an index).
func verifiedDelistedQuery() bson.D {
	return bson.D{
		{Key: "delistedAt", Value: bson.D{{Key: "$type", Value: "date"}}},
		{Key: "$expr", Value: bson.D{{Key: "$not", Value: bson.A{
			bson.D{{Key: "$gt", Value: bson.A{"$lastSeen", "$delistedAt"}}},
		}}}},
	}
}

// notVerifiedDelisted is the query condition that a job is not verified as delisted.
func notVerifiedDelisted() bson.E {
	return bson.E{Key: "$expr", Value: bson.D{{Key: "$not", Value: bson.A{verifiedDelistedExpr()}}}}
}

// ListingFilter returns the query filter of the jobs with status at now (for
// GET /jobs?active= and the verify-listings command). The four states are disjoint
// and cover all jobs.
func (s *ListingStatsService) ListingFilter(status ListingStatus, now time.Time) bson.D {
	cutoff := s.cutoff(now)
	switch status {
	case ListingActive:
		return bson.D{{Key: "lastSeen", Value: bson.D{{Key: "$gte", Value: cutoff}}}, notVerifiedDelisted()}
	case ListingUnknown:
		return append(unknownLastSeen(), notVerifiedDelisted())
	}
	stale := bson.E{Key: "lastSeen", Value: bson.D{{Key: "$lt", Value: cutoff}}}
	safe := s.safeQuery()
	if status == ListingDelisted {
		if len(safe) == 0 { // no scraper has a safe page: only verified jobs
			return verifiedDelistedQuery()
		}
		return bson.D{{Key: "$or", Value: bson.A{
			verifiedDelistedQuery(),
			bson.D{stale, {Key: "$or", Value: safe}},
		}}}
	}
	filter := bson.D{stale}
	if len(safe) > 0 {
		filter = append(filter, bson.E{Key: "$nor", Value: safe})
	}
	return append(filter, notVerifiedDelisted())
}

// unknownLastSeen is the query condition "no lastSeen" (stored before it existed, or
// never found again since).
func unknownLastSeen() bson.D {
	return bson.D{{Key: "lastSeen", Value: bson.D{{Key: "$not", Value: bson.D{{Key: "$type", Value: "date"}}}}}}
}

// ActiveJobCounts is the result of GET /stats/active-jobs: the number of jobs per
// listing state at the time of the request. The four counts add up to all jobs.
type ActiveJobCounts struct {
	Active    int `json:"active"`    // still listed (GET /jobs?active=true)
	Delisted  int `json:"delisted"`  // safely or verified delisted (active=false)
	Uncertain int `json:"uncertain"` // not seen lately, maybe beyond the scraped pages (active=uncertain)
	Unknown   int `json:"unknown"`   // without lastSeen and not verified as delisted
	// StaleAfterDays is listing_stale_after in days.
	StaleAfterDays float64 `json:"staleAfterDays"`
}

// activeJobsPipeline counts the jobs of every listing state at now in one aggregation,
// with the same filters as GET /jobs?active= (ListingFilter).
func (s *ListingStatsService) activeJobsPipeline(now time.Time) mongo.Pipeline {
	count := func(filter bson.D) bson.A {
		return bson.A{bson.D{{Key: "$match", Value: filter}}, bson.D{{Key: "$count", Value: "n"}}}
	}
	return mongo.Pipeline{{{Key: "$facet", Value: bson.D{
		{Key: "active", Value: count(s.ListingFilter(ListingActive, now))},
		{Key: "delisted", Value: count(s.ListingFilter(ListingDelisted, now))},
		{Key: "uncertain", Value: count(s.ListingFilter(ListingUncertain, now))},
		{Key: "unknown", Value: count(s.ListingFilter(ListingUnknown, now))},
	}}}}
}

// GetActiveJobCounts counts the jobs that are listed, safely delisted, uncertain or
// without lastSeen at now (see ListingStatsService).
func (s *ListingStatsService) GetActiveJobCounts(ctx context.Context, now time.Time) (ActiveJobCounts, error) {
	res := ActiveJobCounts{StaleAfterDays: round1(s.opts.StaleAfter.Hours() / 24)}
	rows, err := s.aggregate(ctx, queryTimeout, s.activeJobsPipeline(now))
	if err != nil || len(rows) == 0 {
		return res, err
	}
	n := func(key string) int {
		if r := facetRows(rows, key); len(r) > 0 {
			return toInt(r[0]["n"])
		}
		return 0 // $count emits no document for 0 jobs
	}
	res.Active, res.Delisted, res.Uncertain, res.Unknown = n("active"), n("delisted"), n("uncertain"), n("unknown")
	return res, nil
}

// statsTimezone is the time zone of calendar days in the listing statistics, the one
// the processor normalises posting dates to.
const statsTimezone = "Europe/Zurich"

// GetNewPostingsPerDay counts the jobs per calendar day in Europe/Zurich on which a
// scrape run first found them (firstSeen), oldest first, as [{day, count}]. Jobs
// without firstSeen are left out.
func (s *ListingStatsService) GetNewPostingsPerDay(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "firstSeen", Value: bson.D{{Key: "$type", Value: "date"}}}}}},
		groupCount(bson.D{{Key: "$dateToString", Value: bson.D{
			{Key: "format", Value: dayFormat},
			{Key: "date", Value: "$firstSeen"},
			{Key: "timezone", Value: statsTimezone},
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
	StaleAfterDays float64 `json:"staleAfterDays"` // listing_stale_after in days
	WindowDays     float64 `json:"windowDays"`     // the window parameter in days
	// Since and Cutoff bound lastSeen of the jobs looked at: Since <= lastSeen < Cutoff.
	Since  time.Time `json:"since"`
	Cutoff time.Time `json:"cutoff"`
	// Uncertain counts jobs not seen since Cutoff but last seen near the end of the
	// scraped pages (or on an unknown page) and not verified as delisted (delistedAt):
	// maybe still online beyond them.
	Uncertain int `json:"uncertain"`
	// SeenOnce counts delisted jobs with lastSeen = firstSeen (found by one run only):
	// their duration is unknown.
	SeenOnce int `json:"seenOnce"`
	// LeftCensored counts delisted jobs whose postingDate is more than two days before
	// firstSeen: they were online long before the first run saw them, so
	// lastSeen - firstSeen understates their duration.
	LeftCensored int `json:"leftCensored"`
	DurationStats
	ByCategory []CategoryDuration `json:"byCategory"`
}

// Classes of a job in the listing-duration pipeline.
const (
	durationCounted      = "counted"
	durationUncertain    = "uncertain"
	durationSeenOnce     = "seenOnce"
	durationLeftCensored = "leftCensored"
)

const (
	// msPerDay converts the millisecond difference of two dates into days.
	msPerDay = 24 * 60 * 60 * 1000
	// leftCensorMargin: a postingDate this much before firstSeen marks a job that was
	// online before the scrape runs saw it.
	leftCensorMargin = 2 * msPerDay
)

// minPostingDate guards the left-censoring test: older postingDates (the zero time of
// jobs without a stated date) carry no information.
var minPostingDate = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// listingDurationPipeline classifies the jobs with since <= lastSeen < cutoff and a
// firstSeen (uncertain, seenOnce, leftCensored, counted; the first that applies) and
// returns the counts per class and, for the counted ones, a histogram of their listing
// duration in 0.1-day buckets, overall and per category. Only the histograms leave
// MongoDB, not one row per job.
func (s *ListingStatsService) listingDurationPipeline(since, cutoff time.Time) mongo.Pipeline {
	counted := bson.D{{Key: "$match", Value: bson.D{{Key: "class", Value: durationCounted}}}}
	return mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "lastSeen", Value: bson.D{{Key: "$gte", Value: since}, {Key: "$lt", Value: cutoff}}},
			{Key: "firstSeen", Value: bson.D{{Key: "$type", Value: "date"}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "_id", Value: 0},
			{Key: "jobCategories", Value: 1},
			{Key: "bucket", Value: bson.D{{Key: "$round", Value: bson.A{
				bson.D{{Key: "$divide", Value: bson.A{
					bson.D{{Key: "$subtract", Value: bson.A{"$lastSeen", "$firstSeen"}}},
					msPerDay,
				}}},
				1,
			}}}},
			{Key: "class", Value: bson.D{{Key: "$switch", Value: bson.D{
				{Key: "branches", Value: bson.A{
					bson.D{
						// Not uncertain if the portal confirmed it is gone (delistedAt).
						{Key: "case", Value: bson.D{{Key: "$not", Value: bson.A{
							bson.D{{Key: "$or", Value: bson.A{s.safeExpr(), verifiedDelistedExpr()}}},
						}}}},
						{Key: "then", Value: durationUncertain},
					},
					bson.D{
						{Key: "case", Value: bson.D{{Key: "$eq", Value: bson.A{"$lastSeen", "$firstSeen"}}}},
						{Key: "then", Value: durationSeenOnce},
					},
					bson.D{
						{Key: "case", Value: bson.D{{Key: "$and", Value: bson.A{
							bson.D{{Key: "$gt", Value: bson.A{"$postingDate", minPostingDate}}},
							bson.D{{Key: "$lt", Value: bson.A{
								"$postingDate",
								bson.D{{Key: "$subtract", Value: bson.A{"$firstSeen", leftCensorMargin}}},
							}}},
						}}}},
						{Key: "then", Value: durationLeftCensored},
					},
				}},
				{Key: "default", Value: durationCounted},
			}}}},
		}}},
		{{Key: "$facet", Value: bson.D{
			{Key: "classes", Value: bson.A{
				bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$class"}, {Key: "n", Value: sumOne()}}}},
			}},
			{Key: "total", Value: bson.A{
				counted,
				bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$bucket"}, {Key: "n", Value: sumOne()}}}},
			}},
			{Key: "byCategory", Value: bson.A{
				counted,
				bson.D{{Key: "$unwind", Value: "$jobCategories"}},
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: bson.D{{Key: "category", Value: "$jobCategories"}, {Key: "bucket", Value: "$bucket"}}},
					{Key: "n", Value: sumOne()},
				}}},
			}},
		}}},
	}
}

// GetListingDuration returns median, 75th and 90th percentile of the time delisted jobs
// were listed (lastSeen - firstSeen, in days), over all of them and per category, for
// the jobs last seen within window before the cutoff (now - listing_stale_after). A job
// counts in each of its categories. Uncertain, seen-once and left-censored jobs are only
// counted (see ListingDuration). The percentiles are taken from 0.1-day histograms by
// linear interpolation between the closest ranks, rounded to one decimal.
func (s *ListingStatsService) GetListingDuration(ctx context.Context, now time.Time, window time.Duration) (ListingDuration, error) {
	cutoff := s.cutoff(now)
	since := cutoff.Add(-window)
	res := ListingDuration{
		StaleAfterDays: round1(s.opts.StaleAfter.Hours() / 24),
		WindowDays:     round1(window.Hours() / 24),
		Since:          since,
		Cutoff:         cutoff,
		ByCategory:     []CategoryDuration{},
	}
	rows, err := s.aggregate(ctx, heavyQueryTimeout, s.listingDurationPipeline(since, cutoff))
	if err != nil || len(rows) == 0 {
		return res, err
	}
	for _, row := range facetRows(rows, "classes") {
		n := toInt(row["n"])
		switch row["_id"] {
		case durationUncertain:
			res.Uncertain = n
		case durationSeenOnce:
			res.SeenOnce = n
		case durationLeftCensored:
			res.LeftCensored = n
		}
	}
	total := histogram{}
	for _, row := range facetRows(rows, "total") {
		total.add(row["_id"], toInt(row["n"]))
	}
	res.DurationStats = total.stats()
	byCategory := map[string]histogram{}
	for _, row := range facetRows(rows, "byCategory") {
		id, _ := row["_id"].(bson.M)
		c, _ := id["category"].(string)
		if c == "" {
			continue
		}
		if byCategory[c] == nil {
			byCategory[c] = histogram{}
		}
		byCategory[c].add(id["bucket"], toInt(row["n"]))
	}
	for c, h := range byCategory {
		res.ByCategory = append(res.ByCategory, CategoryDuration{Category: c, DurationStats: h.stats()})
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

// histogram counts durations by 0.1-day bucket (key: tenths of a day).
type histogram map[int64]int

func (h histogram) add(bucket interface{}, n int) {
	days, ok := toFloat(bucket)
	if !ok || n <= 0 {
		return
	}
	h[int64(math.Round(days*10))] += n
}

// stats returns count, median, p75 and p90 of h.
func (h histogram) stats() DurationStats {
	keys := make([]int64, 0, len(h))
	n := 0
	for k, c := range h {
		keys = append(keys, k)
		n += c
	}
	st := DurationStats{Count: n}
	if n == 0 {
		return st
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	// at returns the value of rank r (0-based) among the sorted durations.
	at := func(r int) float64 {
		for _, k := range keys {
			if r < h[k] {
				return float64(k) / 10
			}
			r -= h[k]
		}
		return float64(keys[len(keys)-1]) / 10
	}
	pct := func(p float64) *float64 {
		pos := p * float64(n-1)
		lo, hi := int(math.Floor(pos)), int(math.Ceil(pos))
		v := round1(at(lo) + (at(hi)-at(lo))*(pos-float64(lo)))
		return &v
	}
	st.MedianDays, st.P75Days, st.P90Days = pct(0.5), pct(0.75), pct(0.9)
	return st
}
