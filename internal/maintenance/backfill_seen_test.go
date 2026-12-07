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
	// Stored by the current version: nothing to fill.
	current := legacyJob(created, "https://www.jobs.ch/api/v1/public/search/job/d")
	current.FirstSeen, current.LastSeen, current.Source = &seen, &seen, "jobsch"

	store := &memJobs{jobs: []models.Job{jobsch, jobup, marked, current}}
	var out bytes.Buffer
	res, err := BackfillSeen(context.Background(), store, BackfillSeenOptions{BaseURLs: testBaseURLs}, &out)
	require.NoError(t, err)
	assert.Equal(t, BackfillSeenResult{
		Scanned: 4, Changed: 3, Updated: 3,
		Fields: map[string]int64{fieldFirstSeen: 3, fieldLastSeen: 2, fieldSource: 2},
	}, res)
	assert.Contains(t, out.String(), "backfill-seen: 4 jobs scanned, 3 changed, 3 updated, 0 changed concurrently, 0 failed")

	got := store.jobs
	for i, wantSource := range []string{"jobsch", "jobup"} {
		require.NotNil(t, got[i].FirstSeen, got[i].URL)
		require.NotNil(t, got[i].LastSeen, got[i].URL)
		assert.True(t, got[i].FirstSeen.Equal(created), "firstSeen = %v, want the ObjectID time %v", got[i].FirstSeen, created)
		assert.True(t, got[i].LastSeen.Equal(created), "lastSeen = firstSeen for a job never seen again")
		assert.Equal(t, wantSource, got[i].Source)
		assert.Equal(t, "Go Dev", got[i].Title, "other fields stay")
	}
	assert.True(t, got[2].FirstSeen.Equal(created))
	assert.True(t, got[2].LastSeen.Equal(seen), "a lastSeen set by a scrape run is kept")
	assert.Equal(t, "jobsch", got[2].Source)
	assert.Equal(t, current, got[3], "a job with all fields is not touched")
	_, touched := store.updates[current.ID]
	assert.False(t, touched)

	// Idempotent: a second run finds nothing left to fill.
	out.Reset()
	res, err = BackfillSeen(context.Background(), store, BackfillSeenOptions{BaseURLs: testBaseURLs}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(0), res.Changed)
	assert.Contains(t, out.String(), "4 jobs scanned, 0 changed")
}

func TestSeenBackfillFallsBackToPostingDate(t *testing.T) {
	job := legacyJob(time.Now(), "https://unknown.test/job/e")
	job.ID = primitive.NilObjectID
	set, match := seenBackfill(job, testBaseURLs)
	require.Len(t, set, 2)
	assert.Equal(t, fieldFirstSeen, set[0].Key)
	assert.Equal(t, job.PostingDate, set[0].Value)
	assert.Equal(t, fieldLastSeen, set[1].Key)
	assert.Equal(t, job.PostingDate, set[1].Value)
	assert.Len(t, match, 2)

	job.PostingDate = time.Time{}
	set, _ = seenBackfill(job, testBaseURLs)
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

func TestBackfillSeenDoesNotOverwriteConcurrentLastSeen(t *testing.T) {
	seen := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	store := &memJobs{jobs: []models.Job{legacyJob(time.Now(), "https://www.jobs.ch/api/v1/public/search/job/a")}}
	store.beforeUpdate = func(m *memJobs) { m.jobs[0].LastSeen = &seen } // a scrape run found it meanwhile
	res, err := BackfillSeen(context.Background(), store, BackfillSeenOptions{BaseURLs: testBaseURLs}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, int64(1), res.Concurrent)
	assert.True(t, store.jobs[0].LastSeen.Equal(seen), "lastSeen of the scrape run stays")
}

func TestBackfillSeenCountsFailedUpdates(t *testing.T) {
	job := legacyJob(time.Now(), "https://www.jobs.ch/api/v1/public/search/job/a")
	store := &memJobs{jobs: []models.Job{job}, failFor: job.ID}
	res, err := BackfillSeen(context.Background(), store, BackfillSeenOptions{}, &bytes.Buffer{})
	require.ErrorIs(t, err, ErrJobsFailed)
	assert.Equal(t, int64(1), res.Failed)
	assert.False(t, errors.Is(err, context.Canceled))
}
