package maintenance

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"job-scraper/internal/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var testBaseURLs = map[string]string{
	"jobsch": "https://www.jobs.ch/api/v1",
	"jobup":  "https://www.jobup.ch/api/v1/",
}

func legacyJob(created time.Time, url string) models.Job {
	return models.Job{
		ID:          primitive.NewObjectIDFromTimestamp(created),
		URL:         url,
		Title:       "Go Dev",
		PostingDate: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func TestBackfillSeenFillsOnlyEmptyFields(t *testing.T) {
	created := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	seen := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	jobsch := legacyJob(created, "https://www.jobs.ch/api/v1/public/search/job/a")
	jobup := legacyJob(created, "https://www.jobup.ch/api/v1/public/search/job/b")
	// Found again by a scrape run before the backfill: lastSeen and source stay.
	marked := legacyJob(created, "https://elsewhere.test/job/c")
	marked.LastSeen, marked.Source = &seen, "jobsch"
	// Unknown host: firstSeen only, counted as without source.
	foreign := legacyJob(created, "https://elsewhere.test/job/e")
	// Stored by the current version: nothing to fill.
	current := legacyJob(created, "https://www.jobs.ch/api/v1/public/search/job/d")
	current.FirstSeen, current.LastSeen, current.Source = &seen, &seen, "jobsch"

	store := &memJobs{jobs: []models.Job{jobsch, jobup, marked, current, foreign}}
	var out bytes.Buffer
	res, err := BackfillSeen(context.Background(), store, BackfillSeenOptions{BaseURLs: testBaseURLs}, &out)
	require.NoError(t, err)
	assert.Equal(t, BackfillSeenResult{
		Scanned: 5, Changed: 4, Updated: 4, NoSource: 1,
		Fields: map[string]int64{fieldFirstSeen: 4, fieldSource: 2},
	}, res)
	assert.Contains(t, out.String(), "backfill-seen: 5 jobs scanned, 4 changed, 4 updated, 0 changed concurrently, 0 failed")
	assert.Contains(t, out.String(), "1 jobs without source match no scraper base_url")

	got := store.jobs
	for i, wantSource := range []string{"jobsch", "jobup"} {
		require.NotNil(t, got[i].FirstSeen, got[i].URL)
		assert.True(t, got[i].FirstSeen.Equal(created), "firstSeen = %v, want the ObjectID time %v", got[i].FirstSeen, created)
		assert.Nil(t, got[i].LastSeen, "lastSeen of an old job is unknown and stays empty")
		assert.Equal(t, wantSource, got[i].Source)
		assert.Equal(t, "Go Dev", got[i].Title, "other fields stay")
	}
	assert.True(t, got[2].FirstSeen.Equal(created))
	assert.True(t, got[2].LastSeen.Equal(seen), "a lastSeen set by a scrape run is kept")
	assert.Equal(t, "jobsch", got[2].Source)
	assert.Equal(t, current, got[3], "a job with all fields is not touched")
	_, touched := store.updates[current.ID]
	assert.False(t, touched)
	assert.True(t, got[4].FirstSeen.Equal(created))
	assert.Empty(t, got[4].Source)

	// Idempotent: a second run finds nothing left to fill.
	out.Reset()
	res, err = BackfillSeen(context.Background(), store, BackfillSeenOptions{BaseURLs: testBaseURLs}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(0), res.Changed)
	assert.Contains(t, out.String(), "5 jobs scanned, 0 changed")
}

func TestSeenBackfillFallsBackToPostingDate(t *testing.T) {
	job := legacyJob(time.Now(), "https://unknown.test/job/e")
	job.ID = primitive.NilObjectID
	set, match, noSource := seenBackfill(job, testBaseURLs)
	require.Len(t, set, 1)
	assert.Equal(t, fieldFirstSeen, set[0].Key)
	assert.Equal(t, job.PostingDate, set[0].Value)
	assert.Len(t, match, 1)
	assert.True(t, noSource)

	job.PostingDate = time.Time{}
	set, _, _ = seenBackfill(job, testBaseURLs)
	assert.Empty(t, set, "no time to derive firstSeen from: nothing is guessed")
}

func TestSourceOf(t *testing.T) {
	assert.Equal(t, "jobsch", sourceOf("https://www.jobs.ch/api/v1/public/search/job/x", testBaseURLs))
	assert.Equal(t, "jobup", sourceOf("https://www.jobup.ch/api/v1/public/search/job/x", testBaseURLs))
	assert.Equal(t, "", sourceOf("https://www.jobs.ch/api/v10/x", testBaseURLs), "prefix must end at a path segment")
	assert.Equal(t, "", sourceOf("https://other.test/x", testBaseURLs))
	ambiguous := map[string]string{"a": "https://x.test/api", "b": "https://x.test/api/"}
	assert.Equal(t, "", sourceOf("https://x.test/api/job", ambiguous), "ambiguous base URLs: no source")
}

func TestBackfillSeenDryRunWritesNothing(t *testing.T) {
	store := &memJobs{jobs: []models.Job{legacyJob(time.Now(), "https://www.jobs.ch/api/v1/public/search/job/a")}}
	var out bytes.Buffer
	res, err := BackfillSeen(context.Background(), store, BackfillSeenOptions{DryRun: true, BaseURLs: testBaseURLs}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(1), res.Changed)
	assert.Equal(t, int64(0), res.Updated)
	assert.Empty(t, store.updates)
	assert.Nil(t, store.jobs[0].FirstSeen)
	assert.Contains(t, out.String(), "dry run, nothing written): 1 jobs scanned, 1 would change")
}

func TestBackfillSeenDoesNotOverwriteConcurrentFirstSeen(t *testing.T) {
	seen := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	store := &memJobs{jobs: []models.Job{legacyJob(time.Now(), "https://www.jobs.ch/api/v1/public/search/job/a")}}
	store.beforeUpdate = func(m *memJobs) { m.jobs[0].FirstSeen = &seen } // written meanwhile
	res, err := BackfillSeen(context.Background(), store, BackfillSeenOptions{BaseURLs: testBaseURLs}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, int64(1), res.Concurrent)
	assert.True(t, store.jobs[0].FirstSeen.Equal(seen), "the value written meanwhile stays")
}

func TestBackfillSeenCountsFailedUpdates(t *testing.T) {
	job := legacyJob(time.Now(), "https://www.jobs.ch/api/v1/public/search/job/a")
	store := &memJobs{jobs: []models.Job{job}, failFor: job.ID}
	res, err := BackfillSeen(context.Background(), store, BackfillSeenOptions{}, &bytes.Buffer{})
	require.ErrorIs(t, err, ErrJobsFailed)
	assert.Equal(t, int64(1), res.Failed)
	assert.False(t, errors.Is(err, context.Canceled))
}
