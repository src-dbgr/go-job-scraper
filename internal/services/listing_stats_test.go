package services

import (
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
)

func TestHistogramPercentiles(t *testing.T) {
	h := histogram{}
	for _, d := range []float64{2.5, 10, 10, 20, 30} {
		h.add(d, 1)
	}
	h.add("x", 3)   // not a number: ignored
	h.add(1.0, 0)   // no jobs: ignored
	h.add(1e-9, -1) // ignored
	st := h.stats()
	if st.Count != 5 || *st.MedianDays != 10 || *st.P75Days != 20 || *st.P90Days != 26 {
		t.Errorf("stats = %d %v %v %v, want 5 10 20 26", st.Count, *st.MedianDays, *st.P75Days, *st.P90Days)
	}
	// Interpolation between two buckets, and a bucket holding several ranks.
	h = histogram{}
	h.add(1.0, 3)
	h.add(2.0, 1)
	st = h.stats()
	if *st.MedianDays != 1 || *st.P75Days != 1.3 || *st.P90Days != 1.7 {
		t.Errorf("stats = %v %v %v, want 1 1.3 1.7", *st.MedianDays, *st.P75Days, *st.P90Days)
	}
	if st := (histogram{}).stats(); st.Count != 0 || st.MedianDays != nil {
		t.Errorf("empty = %+v, want no percentiles", st)
	}
}

func TestListingFilter(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-7 * 24 * time.Hour)
	s := NewListingStatsService(nil, testListing)
	safe := bson.A{
		bson.D{{Key: "source", Value: "jobsch"}, {Key: "lastSeenPage", Value: bson.D{{Key: "$gte", Value: 1}, {Key: "$lte", Value: 3}}}},
		bson.D{{Key: "source", Value: "jobup"}, {Key: "lastSeenPage", Value: bson.D{{Key: "$gte", Value: 1}, {Key: "$lte", Value: 3}}}},
	}
	stale := bson.E{Key: "lastSeen", Value: bson.D{{Key: "$lt", Value: cutoff}}}
	verified := bson.D{
		{Key: "delistedAt", Value: bson.D{{Key: "$type", Value: "date"}}},
		{Key: "$expr", Value: bson.D{{Key: "$not", Value: bson.A{bson.D{{Key: "$gt", Value: bson.A{"$lastSeen", "$delistedAt"}}}}}}},
	}
	notVerified := bson.E{Key: "$expr", Value: bson.D{{Key: "$not", Value: bson.A{bson.D{{Key: "$and", Value: bson.A{
		bson.D{{Key: "$eq", Value: bson.A{bson.D{{Key: "$type", Value: "$delistedAt"}}, "date"}}},
		bson.D{{Key: "$not", Value: bson.A{bson.D{{Key: "$gt", Value: bson.A{"$lastSeen", "$delistedAt"}}}}}},
	}}}}}}}
	for _, tc := range []struct {
		status ListingStatus
		want   bson.D
	}{
		{ListingActive, bson.D{{Key: "lastSeen", Value: bson.D{{Key: "$gte", Value: cutoff}}}, notVerified}},
		{ListingDelisted, bson.D{{Key: "$or", Value: bson.A{verified, bson.D{stale, {Key: "$or", Value: safe}}}}}},
		{ListingUncertain, bson.D{stale, {Key: "$nor", Value: safe}, notVerified}},
		{ListingUnknown, bson.D{{Key: "lastSeen", Value: bson.D{{Key: "$not", Value: bson.D{{Key: "$type", Value: "date"}}}}}, notVerified}},
	} {
		if got := s.ListingFilter(tc.status, now); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("status %d: filter = %v, want %v", tc.status, got, tc.want)
		}
	}

	// A window of 2 pages with margin 1 leaves no safe page: only verified jobs are
	// delisted, every other job not seen lately is uncertain.
	narrow := NewListingStatsService(nil, ListingOptions{StaleAfter: 7 * 24 * time.Hour, SafePageMargin: 1, Pages: map[string]int{"jobsch": 2}})
	if got := narrow.ListingFilter(ListingDelisted, now); !reflect.DeepEqual(got, verified) {
		t.Errorf("no safe page, delisted: %v", got)
	}
	want := bson.D{stale, notVerified}
	if got := narrow.ListingFilter(ListingUncertain, now); !reflect.DeepEqual(got, want) {
		t.Errorf("no safe page, uncertain: %v", got)
	}
	if got := narrow.safeExpr(); got != false {
		t.Errorf("safeExpr = %v, want false", got)
	}
}

// GET /stats/active-jobs counts with exactly the filters of GET /jobs?active=.
func TestActiveJobsPipelineUsesListingFilters(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	s := NewListingStatsService(nil, testListing)
	p := s.activeJobsPipeline(now)
	facet, _ := p[0][0].Value.(bson.D)
	match := map[string]interface{}{}
	for _, e := range facet {
		stages, _ := e.Value.(bson.A)
		first, _ := stages[0].(bson.D)
		match[e.Key] = first[0].Value
	}
	for key, status := range map[string]ListingStatus{
		"active": ListingActive, "delisted": ListingDelisted, "uncertain": ListingUncertain, "unknown": ListingUnknown,
	} {
		if want := s.ListingFilter(status, now); !reflect.DeepEqual(match[key], want) {
			t.Errorf("%s: $match = %v, want ListingFilter %v", key, match[key], want)
		}
	}
	if len(facet) != 4 {
		t.Errorf("facet = %v", facet)
	}
}
