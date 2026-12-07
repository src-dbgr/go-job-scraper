package mongodb

import (
	"testing"
	"time"

	"job-scraper/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

func TestJobListFindOptions(t *testing.T) {
	t.Run("newest first", func(t *testing.T) {
		o := jobListFindOptions(storage.JobListOptions{Limit: 50, Skip: 100})
		require.NotNil(t, o.Limit)
		require.NotNil(t, o.Skip)
		assert.Equal(t, int64(50), *o.Limit)
		assert.Equal(t, int64(100), *o.Skip)
		assert.Equal(t, bson.D{{Key: "postingDate", Value: -1}, {Key: "_id", Value: -1}}, o.Sort)
		assert.Equal(t, bson.D{{Key: "description", Value: 0}}, o.Projection)
	})
	t.Run("oldest first", func(t *testing.T) {
		o := jobListFindOptions(storage.JobListOptions{Limit: 1, Ascending: true})
		assert.Equal(t, bson.D{{Key: "postingDate", Value: 1}, {Key: "_id", Value: 1}}, o.Sort)
	})
}

func TestJobListSortFields(t *testing.T) {
	for _, field := range []string{storage.SortLastSeen, storage.SortFirstSeen} {
		o := jobListFindOptions(storage.JobListOptions{Limit: 1, SortBy: field})
		assert.Equal(t, bson.D{{Key: field, Value: -1}, {Key: "_id", Value: -1}}, o.Sort)
		o = jobListFindOptions(storage.JobListOptions{Limit: 1, SortBy: field, Ascending: true})
		assert.Equal(t, bson.D{{Key: field, Value: 1}, {Key: "_id", Value: 1}}, o.Sort)
	}
}

func TestJobListFilter(t *testing.T) {
	cutoff := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	assert.Equal(t, bson.D{}, jobListFilter(storage.JobListOptions{ListedCutoff: cutoff}))
	assert.Equal(t, bson.D{{Key: "lastSeen", Value: bson.D{{Key: "$gte", Value: cutoff}}}},
		jobListFilter(storage.JobListOptions{Listed: storage.ListedActive, ListedCutoff: cutoff}))
	assert.Equal(t, bson.D{{Key: "lastSeen", Value: bson.D{{Key: "$lt", Value: cutoff}}}},
		jobListFilter(storage.JobListOptions{Listed: storage.ListedInactive, ListedCutoff: cutoff}))
}

// Every sort of ListJobs must be served by an index, or Mongo sorts the whole
// collection in memory for every page.
func TestJobIndexesCoverListSort(t *testing.T) {
	var names []string
	for _, m := range jobIndexes() {
		require.NotNil(t, m.Options.Name)
		names = append(names, *m.Options.Name)
	}
	assert.ElementsMatch(t, []string{"uniq_url", "posting_date_id", "last_seen_id", "first_seen_id"}, names)
	for _, field := range []string{"", storage.SortPostingDate, storage.SortLastSeen, storage.SortFirstSeen} {
		sort := jobListFindOptions(storage.JobListOptions{Limit: 1, SortBy: field}).Sort
		covered := false
		for _, m := range jobIndexes() {
			if assert.ObjectsAreEqual(sort, m.Keys) {
				covered = true
			}
		}
		assert.True(t, covered, "no index with keys %v", sort)
	}
}

// MarkJobsSeen is one bulk update over the URLs of a page; $max never moves lastSeen
// back (a delayed write of an older page) and leaves firstSeen alone.
func TestMarkSeenUpdate(t *testing.T) {
	at := time.Date(2026, 12, 7, 7, 0, 0, 0, time.FixedZone("CET", 3600))
	filter, update := markSeenUpdate([]string{"a", "b"}, at)
	assert.Equal(t, bson.D{{Key: "url", Value: bson.D{{Key: "$in", Value: []string{"a", "b"}}}}}, filter)
	assert.Equal(t, bson.D{{Key: "$max", Value: bson.D{{Key: "lastSeen", Value: at.UTC()}}}}, update)
}
