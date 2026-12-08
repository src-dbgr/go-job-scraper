package mongodb

import (
	"reflect"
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

func TestFindJobsOptions(t *testing.T) {
	opts := findJobsOptions(5, []string{"source"})
	assert.Equal(t, bson.D{{Key: "_id", Value: -1}}, opts.Sort, "newest stored first")
	assert.Equal(t, bson.D{{Key: "_id", Value: 1}, {Key: "url", Value: 1}, {Key: "source", Value: 1}}, opts.Projection)
	if assert.NotNil(t, opts.Limit) {
		assert.Equal(t, int64(5), *opts.Limit)
	}
	assert.Nil(t, findJobsOptions(0, nil).Limit, "0 = all")
}

func TestUpdateFieldsDocUnsetsNilValues(t *testing.T) {
	got := updateFieldsDoc(bson.D{{Key: "salary", Value: "x"}, {Key: "salaryMax", Value: nil}, {Key: "salaryMin", Value: 1}})
	want := bson.D{
		{Key: "$set", Value: bson.D{{Key: "salary", Value: "x"}, {Key: "salaryMin", Value: 1}}},
		{Key: "$unset", Value: bson.D{{Key: "salaryMax", Value: ""}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if only := updateFieldsDoc(bson.D{{Key: "a", Value: nil}}); len(only) != 1 || only[0].Key != "$unset" {
		t.Fatalf("no empty $set: %v", only)
	}
}
