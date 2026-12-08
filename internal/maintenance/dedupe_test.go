package maintenance

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sort"
	"testing"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// memDedupe is an in-memory DedupeStore on top of memJobs.
type memDedupe struct {
	memJobs
	deleted    []primitive.ObjectID
	failDelete primitive.ObjectID // DeleteJob fails for this job
	// beforeDelete runs at the start of DeleteJob, e.g. to change a job meanwhile.
	beforeDelete func(m *memDedupe)
	indexErr     error // EnsureJobIndexes fails with it
	otherIdxErr  error // EnsureJobIndexes creates uniq_url but fails with it for another index
	ensured      int   // EnsureJobIndexes calls
}

func (m *memDedupe) DuplicateJobs(ctx context.Context, fields []string) ([]storage.DuplicateURL, error) {
	counts := map[string]int64{}
	for _, j := range m.jobs {
		if j.URL != "" {
			counts[j.URL]++
		}
	}
	dups := []storage.DuplicateURL{}
	for url, n := range counts {
		if n > 1 {
			jobs, _ := m.JobsByURL(ctx, url, fields)
			sort.Slice(jobs, func(i, j int) bool { return newerID(jobs[j].ID, jobs[i].ID) })
			dups = append(dups, storage.DuplicateURL{URL: url, Copies: n, Jobs: jobs})
		}
	}
	sort.Slice(dups, func(i, j int) bool {
		if dups[i].Copies != dups[j].Copies {
			return dups[i].Copies > dups[j].Copies
		}
		return dups[i].URL < dups[j].URL
	})
	return dups, nil
}

func (m *memDedupe) CountJobsWithoutURL(context.Context) (int64, error) {
	var n int64
	for _, j := range m.jobs {
		if j.URL == "" {
			n++
		}
	}
	return n, nil
}

func (m *memDedupe) JobsByURL(_ context.Context, url string, _ []string) ([]models.Job, error) {
	var jobs []models.Job
	for _, j := range m.jobs {
		if j.URL == url {
			jobs = append(jobs, cloneJob(j))
		}
	}
	return jobs, nil
}

func (m *memDedupe) DeleteJob(_ context.Context, id primitive.ObjectID, match bson.D) (bool, error) {
	if m.beforeDelete != nil {
		m.beforeDelete(m)
	}
	if id == m.failDelete {
		return false, errors.New("delete failed")
	}
	for i, j := range m.jobs {
		if j.ID == id && matches(j, match) {
			m.jobs = slices.Delete(m.jobs, i, i+1)
			m.deleted = append(m.deleted, id)
			return true, nil
		}
	}
	return false, nil
}

func (m *memDedupe) EnsureJobIndexes(context.Context) (bool, error) {
	m.ensured++
	if m.indexErr != nil {
		return false, m.indexErr
	}
	urls := map[string]bool{}
	for _, j := range m.jobs {
		if urls[j.URL] {
			return false, errors.New("E11000 duplicate key")
		}
		urls[j.URL] = true
	}
	return true, m.otherIdxErr
}

func (m *memDedupe) byURL(url string) []models.Job {
	jobs, _ := m.JobsByURL(context.Background(), url, nil)
	return jobs
}

func at(day int) *time.Time {
	t := time.Date(2026, 11, day, 8, 0, 0, 0, time.UTC)
	return &t
}

// copyAt returns a job stored under url by a scrape at created.
func copyAt(created time.Time, url string) models.Job {
	return models.Job{ID: primitive.NewObjectIDFromTimestamp(created), URL: url, Title: "Go Dev"}
}

const (
	dupURL   = "https://upstream.test/api/v1/public/search/job/dup"
	otherURL = "https://upstream.test/api/v1/public/search/job/other"
)

func TestMergeDuplicatesKeepsNewestAndMergesLifecycle(t *testing.T) {
	oldest := copyAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), dupURL)
	oldest.FirstSeen, oldest.LastSeen, oldest.LastSeenPage, oldest.Source = at(2), at(5), 3, "jobsch"
	middle := copyAt(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), dupURL)
	middle.FirstSeen, middle.LastSeen, middle.LastSeenPage = at(4), at(20), 2
	newest := copyAt(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), dupURL)
	newest.FirstSeen, newest.LastSeen, newest.LastSeenPage = at(10), at(12), 1
	newest.Title = "Go Dev (newest)"

	kept, others, set := mergeDuplicates([]models.Job{middle, oldest, newest})
	assert.Equal(t, newest.ID, kept.ID, "the newest _id is kept")
	assert.ElementsMatch(t, []primitive.ObjectID{oldest.ID, middle.ID}, []primitive.ObjectID{others[0].ID, others[1].ID})
	assert.Equal(t, bson.D{
		{Key: fieldFirstSeen, Value: *at(2)}, // earliest
		{Key: fieldLastSeen, Value: *at(20)}, // latest ...
		{Key: fieldLastSeenPage, Value: 2},   // ... with its page
		{Key: fieldSource, Value: "jobsch"},  // kept had none
	}, set)
}

func TestMergeDuplicatesNilHandling(t *testing.T) {
	older := copyAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), dupURL)
	newer := copyAt(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), dupURL)

	// Nothing set anywhere: nothing to write.
	_, _, set := mergeDuplicates([]models.Job{older, newer})
	assert.Empty(t, set)

	// Unset values never replace set ones on the kept job.
	newer.FirstSeen, newer.LastSeen, newer.LastSeenPage, newer.Source = at(3), at(9), 4, "jobup"
	_, _, set = mergeDuplicates([]models.Job{older, newer})
	assert.Empty(t, set, "the older copy has nothing to add")

	// The kept job lacks lifecycle fields: taken from the copy.
	_, _, set = mergeDuplicates([]models.Job{newer, copyAt(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), dupURL)})
	assert.Equal(t, bson.D{
		{Key: fieldFirstSeen, Value: *at(3)},
		{Key: fieldLastSeen, Value: *at(9)},
		{Key: fieldLastSeenPage, Value: 4},
		{Key: fieldSource, Value: "jobup"},
	}, set)

	// The latest lastSeen has no page: the kept job's page is removed, so lastSeen and
	// lastSeenPage describe one sighting.
	keptJob := copyAt(time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), dupURL)
	keptJob.LastSeen, keptJob.LastSeenPage = at(1), 2
	noPage := copyAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), dupURL)
	noPage.LastSeen = at(15)
	_, _, set = mergeDuplicates([]models.Job{noPage, keptJob})
	assert.Equal(t, bson.D{{Key: fieldLastSeen, Value: *at(15)}, {Key: fieldLastSeenPage, Value: nil}}, set)

	// A tie on lastSeen: the kept job wins, its page stays.
	noPage.LastSeen = at(1)
	_, _, set = mergeDuplicates([]models.Job{noPage, keptJob})
	assert.Empty(t, set)
}

func TestDedupeMergesAndDeletes(t *testing.T) {
	older := copyAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), dupURL)
	older.FirstSeen, older.LastSeen, older.LastSeenPage = at(1), at(25), 2
	newer := copyAt(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), dupURL)
	newer.FirstSeen, newer.LastSeen, newer.LastSeenPage, newer.Source = at(6), at(7), 1, "jobsch"
	newer.Title = "Go Dev (newest)"
	single := copyAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), otherURL)
	noURL1, noURL2 := copyAt(time.Now(), ""), copyAt(time.Now(), "")

	store := &memDedupe{memJobs: memJobs{jobs: []models.Job{older, single, newer, noURL1, noURL2}}}
	var out bytes.Buffer
	res, err := Dedupe(context.Background(), store, DedupeOptions{}, &out)
	require.Error(t, err, "two jobs without url still block the unique index")
	require.ErrorIs(t, err, ErrUniqueIndexMissing)
	assert.Equal(t, DedupeResult{
		URLs: 1, Extra: 1, MaxCopies: 2, Merged: 1, Deleted: 1, WithoutURL: 2, IndexesChecked: true,
		Fields: map[string]int64{fieldFirstSeen: 1, fieldLastSeen: 1, fieldLastSeenPage: 1},
	}, res)
	assert.Contains(t, out.String(), "dedupe: 1 duplicated URLs, 1 merged, 1 jobs deleted, 0 changed concurrently, 0 failed")
	assert.Contains(t, out.String(), "2 jobs without url (left alone")
	assert.Contains(t, out.String(), "unique index uniq_url missing: E11000")

	jobs := store.byURL(dupURL)
	require.Len(t, jobs, 1)
	got := jobs[0]
	assert.Equal(t, newer.ID, got.ID)
	assert.Equal(t, "Go Dev (newest)", got.Title, "content fields of the kept job stay")
	assert.True(t, got.FirstSeen.Equal(*at(1)))
	assert.True(t, got.LastSeen.Equal(*at(25)))
	assert.Equal(t, 2, got.LastSeenPage)
	assert.Equal(t, "jobsch", got.Source)
	assert.Equal(t, []primitive.ObjectID{older.ID}, store.deleted, "only the older copy is deleted")
	assert.Len(t, store.byURL(""), 2, "jobs without url are never deleted")
	assert.Len(t, store.byURL(otherURL), 1)

	// Idempotent: once the jobs without url are gone, a second run finds nothing and
	// the index exists.
	store.jobs = slices.DeleteFunc(store.jobs, func(j models.Job) bool { return j.URL == "" })
	out.Reset()
	res, err = Dedupe(context.Background(), store, DedupeOptions{}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(0), res.URLs)
	assert.True(t, res.UniqueIndex)
	assert.Contains(t, out.String(), "unique index uniq_url exists")
}

func TestDedupeDryRunWritesNothing(t *testing.T) {
	var jobs []models.Job
	for i := 0; i < 3; i++ {
		jobs = append(jobs, copyAt(time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC), dupURL))
	}
	jobs = append(jobs, copyAt(time.Now(), otherURL), copyAt(time.Now().Add(time.Hour), otherURL))
	jobs[0].LastSeen = at(20)
	store := &memDedupe{memJobs: memJobs{jobs: jobs}}
	var out bytes.Buffer
	res, err := Dedupe(context.Background(), store, DedupeOptions{DryRun: true, Examples: 5}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(2), res.URLs)
	assert.Equal(t, int64(3), res.Extra)
	assert.Equal(t, int64(3), res.MaxCopies)
	assert.Empty(t, store.updates)
	assert.Empty(t, store.deleted)
	assert.Equal(t, 0, store.ensured, "a dry run does not create indexes")
	assert.Len(t, store.jobs, 5)
	assert.Equal(t, "dedupe (dry run, nothing written): 2 duplicated URLs, 3 jobs would be deleted, at most 3 copies per URL\n"+
		"  3 copies  "+dupURL+"\n"+
		"  2 copies  "+otherURL+"\n", out.String())

	out.Reset()
	_, err = Dedupe(context.Background(), store, DedupeOptions{DryRun: true, Examples: 1}, &out)
	require.NoError(t, err)
	assert.NotContains(t, out.String(), otherURL, "examples are capped")
}

func TestDedupeSkipsConcurrentlyChangedKeptJob(t *testing.T) {
	older := copyAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), dupURL)
	older.LastSeen = at(20)
	newer := copyAt(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), dupURL)
	newer.LastSeen = at(10)
	store := &memDedupe{memJobs: memJobs{jobs: []models.Job{older, newer}}}
	store.beforeUpdate = func(m *memJobs) { m.jobs[1].LastSeen = at(28) } // a scrape saw it meanwhile
	res, err := Dedupe(context.Background(), store, DedupeOptions{}, &bytes.Buffer{})
	require.ErrorIs(t, err, ErrUniqueIndexMissing)
	assert.Equal(t, int64(1), res.Concurrent)
	assert.Equal(t, int64(0), res.Merged)
	assert.Empty(t, store.deleted, "nothing is deleted when the kept job changed")
	assert.True(t, store.jobs[1].LastSeen.Equal(*at(28)), "the value written meanwhile stays")
}

func TestDedupeKeepsConcurrentlyChangedCopy(t *testing.T) {
	older := copyAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), dupURL)
	older.LastSeen = at(20)
	newer := copyAt(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), dupURL)
	store := &memDedupe{memJobs: memJobs{jobs: []models.Job{older, newer}}}
	store.beforeDelete = func(m *memDedupe) { m.jobs[0].LastSeen = at(29) }
	res, err := Dedupe(context.Background(), store, DedupeOptions{}, &bytes.Buffer{})
	require.ErrorIs(t, err, ErrUniqueIndexMissing)
	assert.Equal(t, int64(1), res.Concurrent)
	assert.Empty(t, store.deleted, "a copy changed meanwhile is not deleted")
	assert.True(t, store.jobs[1].LastSeen.Equal(*at(20)), "the kept job already holds the merged values")

	// The next run merges the new value too.
	store.beforeDelete = nil
	res, err = Dedupe(context.Background(), store, DedupeOptions{}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, int64(1), res.Merged)
	require.Len(t, store.jobs, 1)
	assert.Equal(t, newer.ID, store.jobs[0].ID)
	assert.True(t, store.jobs[0].LastSeen.Equal(*at(29)))
}

func TestDedupeCountsFailures(t *testing.T) {
	older := copyAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), dupURL)
	newer := copyAt(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), dupURL)
	store := &memDedupe{memJobs: memJobs{jobs: []models.Job{older, newer}}, failDelete: older.ID}
	res, err := Dedupe(context.Background(), store, DedupeOptions{}, &bytes.Buffer{})
	require.ErrorIs(t, err, ErrJobsFailed)
	assert.Equal(t, int64(1), res.Failed)
	assert.Equal(t, 1, store.ensured, "the indexes are tried in any case")
}

func TestDedupeStopsWhenInterrupted(t *testing.T) {
	older := copyAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), dupURL)
	newer := copyAt(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), dupURL)
	store := &memDedupe{memJobs: memJobs{jobs: []models.Job{older, newer}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	_, err := Dedupe(ctx, store, DedupeOptions{}, &out)
	require.ErrorIs(t, err, context.Canceled)
	assert.Len(t, store.jobs, 2)
	assert.Equal(t, 0, store.ensured)
	assert.Contains(t, out.String(), "dedupe: 1 duplicated URLs, 0 merged")
	assert.Contains(t, out.String(), "unique index uniq_url not checked (run interrupted)")
	assert.NotContains(t, out.String(), "missing")
}

func TestDedupeFailsWhenOtherIndexesFail(t *testing.T) {
	older := copyAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), dupURL)
	newer := copyAt(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), dupURL)
	store := &memDedupe{memJobs: memJobs{jobs: []models.Job{older, newer}}, otherIdxErr: errors.New("jobs: index build aborted")}
	var out bytes.Buffer
	res, err := Dedupe(context.Background(), store, DedupeOptions{}, &out)
	require.ErrorIs(t, err, ErrIndexesFailed)
	assert.Contains(t, err.Error(), "index build aborted")
	assert.True(t, res.UniqueIndex)
	assert.Equal(t, int64(1), res.Merged)
	assert.Contains(t, out.String(), "unique index uniq_url exists; other job indexes failed: jobs: index build aborted")
}
