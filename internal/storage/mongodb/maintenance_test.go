package mongodb

import (
	"testing"
	"time"

	"job-scraper/internal/storage"

	"github.com/stretchr/testify/assert"
	"go.mongodb.org/mongo-driver/bson"
)

func TestSourceQuery(t *testing.T) {
	filter, opts := sourceQuery(storage.SourceFilter{})
	assert.Empty(t, filter, "no filter selects all sources")
	assert.Nil(t, opts.Limit)
	assert.Equal(t, bson.D{{Key: "fetchedAt", Value: -1}, {Key: "url", Value: 1}}, opts.Sort, "newest first")

	since := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	filter, opts = sourceQuery(storage.SourceFilter{Source: "jobsch", Since: since, Limit: 10})
	assert.Equal(t, bson.D{
		{Key: "source", Value: "jobsch"},
		{Key: "fetchedAt", Value: bson.D{{Key: "$gte", Value: since}}},
	}, filter)
	if assert.NotNil(t, opts.Limit) {
		assert.Equal(t, int64(10), *opts.Limit)
	}
}

func TestForEachJobFindOptions(t *testing.T) {
	opts := forEachJobFindOptions(0, []string{"mustSkills"})
	assert.Nil(t, opts.Limit)
	assert.Equal(t, bson.D{{Key: "_id", Value: 1}, {Key: "url", Value: 1}, {Key: "mustSkills", Value: 1}}, opts.Projection)
	opts = forEachJobFindOptions(3, nil)
	if assert.NotNil(t, opts.Limit) {
		assert.Equal(t, int64(3), *opts.Limit)
	}
}
