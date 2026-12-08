package maintenance

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/httpx"
	"job-scraper/internal/models"
	"job-scraper/internal/scraper"
	"job-scraper/internal/scraper/jobsch"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// memVerify is an in-memory VerifyStore on top of memJobs. It cannot evaluate the
// listing filters: FindJobs returns all jobs (newest _id first) and records the
// filter; CountJobs answers from counts by call.
type memVerify struct {
	memJobs
	counts  []int64 // answers of the CountJobs calls in order
	filters []bson.D
}

func (m *memVerify) CountJobs(_ context.Context, filter bson.D) (int64, error) {
	m.filters = append(m.filters, filter)
	if len(m.counts) == 0 {
		return 0, nil
	}
	n := m.counts[0]
	m.counts = m.counts[1:]
	return n, nil
}

func (m *memVerify) FindJobs(_ context.Context, filter bson.D, limit int64, _ []string) ([]models.Job, error) {
	m.filters = append(m.filters, filter)
	var out []models.Job
	for i := len(m.jobs) - 1; i >= 0; i-- { // the test jobs are in _id order
		if limit > 0 && int64(len(out)) >= limit {
			break
		}
		out = append(out, cloneJob(m.jobs[i]))
	}
	return out, nil
}

// fakePortal serves detail URLs /api/v1/public/search/job/<id> by the reply per id;
// unknown ids get 500. It records the ids requested.
type fakePortal struct {
	*httptest.Server
	mu        sync.Mutex
	requested []string
	replies   map[string]func(w http.ResponseWriter)
}

func newFakePortal(t *testing.T, replies map[string]func(w http.ResponseWriter)) *fakePortal {
	t.Helper()
	p := &fakePortal{replies: replies}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := path.Base(r.URL.Path)
		p.mu.Lock()
		p.requested = append(p.requested, id)
		reply := p.replies[id]
		p.mu.Unlock()
		if reply == nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		reply(w)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *fakePortal) ids() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.requested...)
}

func reply(status int, body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

const notFoundBody = `{"error":"Could not find job with id x for job detail view."}`

// checkerFor returns the jobsch checker of the fake portal with a client like the one
// of the command (no retries, no redirects).
func checkerFor(p *fakePortal) (*jobsch.JobsChFetcher, string) {
	base := p.URL + "/api/v1"
	client := httpx.New(httpx.Options{Name: "test", MaxAttempts: 1, NoRedirects: true,
		RetryStatus: func(int) bool { return false }})
	return jobsch.NewJobsChFetcher(client, base), base
}

var verifyNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// verifyJob is a stored jobsch job; ids grow in creation order.
func verifyJob(n int, base, id string, lastSeen *time.Time) models.Job {
	return models.Job{
		ID:       primitive.NewObjectIDFromTimestamp(time.Date(2026, 1, n, 0, 0, 0, 0, time.UTC)),
		URL:      base + "/public/search/job/" + id,
		Source:   "jobsch",
		LastSeen: lastSeen,
	}
}

func TestVerifyWrite(t *testing.T) {
	seen := verifyNow.Add(-20 * 24 * time.Hour)
	job := models.Job{LastSeen: &seen, LastSeenPage: 4}
	end := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		job   models.Job
		check scraper.ListingCheck
		want  bson.D
	}{
		{"listed: lastSeen now, page unknown", job, scraper.ListingCheck{State: scraper.ListingListed},
			bson.D{{Key: "lastSeen", Value: verifyNow}, {Key: "lastSeenPage", Value: nil}}},
		{"listed again after an outdated delistedAt: removed", models.Job{LastSeen: &seen, DelistedAt: &end},
			scraper.ListingCheck{State: scraper.ListingListed},
			bson.D{{Key: "lastSeen", Value: verifyNow}, {Key: "lastSeenPage", Value: nil}, {Key: "delistedAt", Value: nil}}},
		{"gone: now", job, scraper.ListingCheck{State: scraper.ListingGone},
			bson.D{{Key: "delistedAt", Value: verifyNow}}},
		{"expired: end date", job, scraper.ListingCheck{State: scraper.ListingExpired, EndDate: end},
			bson.D{{Key: "delistedAt", Value: end}}},
		{"expired without end date: now", job, scraper.ListingCheck{State: scraper.ListingExpired},
			bson.D{{Key: "delistedAt", Value: verifyNow}}},
		{"expired, end date in the future: now", job,
			scraper.ListingCheck{State: scraper.ListingExpired, EndDate: verifyNow.Add(48 * time.Hour)},
			bson.D{{Key: "delistedAt", Value: verifyNow}}},
		{"expired, end date before lastSeen: lastSeen", job,
			scraper.ListingCheck{State: scraper.ListingExpired, EndDate: seen.Add(-72 * time.Hour)},
			bson.D{{Key: "delistedAt", Value: seen}}},
		{"expired, no lastSeen: end date", models.Job{},
			scraper.ListingCheck{State: scraper.ListingExpired, EndDate: end},
			bson.D{{Key: "delistedAt", Value: end}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, verifyWrite(tc.job, tc.check, verifyNow))
		})
	}
}

func TestVerifyCandidateFilter(t *testing.T) {
	uncertain := bson.D{{Key: "u", Value: 1}}
	unknown := bson.D{{Key: "k", Value: 1}}
	opts := VerifyListingsOptions{Uncertain: uncertain, Unknown: unknown,
		Checkers: map[string]scraper.ListingChecker{"jobup": nil, "jobsch": nil}}
	base := bson.D{
		{Key: "source", Value: bson.D{{Key: "$in", Value: []string{"jobsch", "jobup"}}}},
		{Key: "url", Value: bson.D{{Key: "$type", Value: "string"}, {Key: "$ne", Value: ""}}},
	}
	// Not verified as delisted: no delistedAt, or seen again after it.
	notVerified := bson.D{{Key: "$or", Value: bson.A{
		bson.D{{Key: "delistedAt", Value: bson.D{{Key: "$in", Value: bson.A{nil}}}}},
		bson.D{{Key: "$expr", Value: bson.D{{Key: "$gt", Value: bson.A{"$lastSeen", "$delistedAt"}}}}},
	}}}
	for scope, groups := range map[VerifyScope]bson.A{
		VerifyAll:       {uncertain, unknown},
		VerifyUncertain: {uncertain},
		VerifyUnknown:   {unknown},
	} {
		opts.Only = scope
		want := append(append(bson.D{}, base...), bson.E{Key: "$and", Value: bson.A{
			notVerified, bson.D{{Key: "$or", Value: groups}},
		}})
		assert.Equal(t, want, verifyCandidateFilter(opts), scope)
	}
}

func TestParseVerifyScope(t *testing.T) {
	for _, s := range []string{"all", "uncertain", "unknown"} {
		got, err := ParseVerifyScope(s)
		require.NoError(t, err)
		assert.Equal(t, VerifyScope(s), got)
	}
	_, err := ParseVerifyScope("delisted")
	assert.Error(t, err)
}

func TestVerifyListings(t *testing.T) {
	portal := newFakePortal(t, map[string]func(http.ResponseWriter){
		"listed":  reply(http.StatusOK, `{"job_id":"listed"}`),
		"gone":    reply(http.StatusNotFound, notFoundBody),
		"expired": reply(http.StatusGone, `{"job_id":"expired","publication_end_date":"2026-11-30"}`),
		"moved":   reply(http.StatusNotFound, notFoundBody),
		// "broken" is not in the map: 500
	})
	checker, base := checkerFor(portal)
	seen := verifyNow.Add(-20 * 24 * time.Hour)
	listed := verifyJob(1, base, "listed", &seen)
	listed.LastSeenPage = 5
	gone := verifyJob(2, base, "gone", nil)
	expired := verifyJob(3, base, "expired", &seen)
	broken := verifyJob(4, base, "broken", nil)
	foreign := verifyJob(5, "https://elsewhere.test/api/v1", "foreign", nil)
	moved := verifyJob(6, base, "moved", &seen)
	store := &memVerify{memJobs: memJobs{jobs: []models.Job{listed, gone, expired, broken, foreign, moved}}, counts: []int64{4, 2}}
	// A scrape run finds "moved" again between read and write.
	later := verifyNow.Add(-time.Hour)
	store.beforeUpdate = func(m *memJobs) {
		for i := range m.jobs {
			if m.jobs[i].ID == moved.ID {
				m.jobs[i].LastSeen = &later
			}
		}
	}

	var out bytes.Buffer
	res, err := VerifyListings(context.Background(), store, VerifyListingsOptions{
		Uncertain: bson.D{{Key: "u", Value: 1}}, Unknown: bson.D{{Key: "k", Value: 1}},
		Checkers: map[string]scraper.ListingChecker{"jobsch": checker},
		Now:      func() time.Time { return verifyNow },
	}, &out)
	require.ErrorIs(t, err, ErrJobsFailed, "the 500 counts as failed")
	t.Log(out.String())

	assert.Equal(t, []string{"moved", "broken", "expired", "gone", "listed"}, portal.ids(),
		"newest first, one request each, none for the foreign URL")
	assert.Equal(t, VerifyListingsResult{
		Candidates: 6, Uncertain: 4, Unknown: 2, Selected: 6,
		Checked: 4, Listed: 1, Gone: 1, Expired: 1, Concurrent: 1, Failed: 1, Skipped: 1,
	}, res)
	assert.Contains(t, out.String(),
		"verify-listings: 6 candidates, 4 checked, 1 still listed, 2 delisted (404: 1, 410: 1), 1 failed, 1 changed concurrently")
	assert.Contains(t, out.String(), "1 jobs skipped")

	byID := map[primitive.ObjectID]models.Job{}
	for _, j := range store.jobs {
		byID[j.ID] = j
	}
	got := byID[listed.ID]
	require.NotNil(t, got.LastSeen)
	assert.True(t, got.LastSeen.Equal(verifyNow), "200 sets lastSeen to now")
	assert.Zero(t, got.LastSeenPage, "the page of a detail check is unknown")
	assert.Nil(t, got.DelistedAt)
	require.NotNil(t, byID[gone.ID].DelistedAt)
	assert.True(t, byID[gone.ID].DelistedAt.Equal(verifyNow), "404: now")
	assert.Nil(t, byID[gone.ID].LastSeen)
	require.NotNil(t, byID[expired.ID].DelistedAt)
	assert.True(t, byID[expired.ID].DelistedAt.Equal(time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC)),
		"410: end of the end date in Europe/Zurich, got %v", byID[expired.ID].DelistedAt)
	assert.Nil(t, byID[broken.ID].DelistedAt, "nothing written for a failed check")
	assert.Nil(t, byID[moved.ID].DelistedAt, "changed concurrently: not overwritten")
	assert.Empty(t, store.updates[broken.ID])
	assert.Empty(t, store.updates[foreign.ID])
	assert.Empty(t, store.updates[moved.ID])

	// The candidates are read with the filter of both groups.
	require.Len(t, store.filters, 3)
	assert.Equal(t, verifyCandidateFilter(VerifyListingsOptions{
		Only: VerifyAll, Uncertain: bson.D{{Key: "u", Value: 1}}, Unknown: bson.D{{Key: "k", Value: 1}},
		Checkers: map[string]scraper.ListingChecker{"jobsch": checker},
	}), store.filters[2])
}

func TestVerifyListingsDryRun(t *testing.T) {
	portal := newFakePortal(t, nil)
	checker, base := checkerFor(portal)
	store := &memVerify{memJobs: memJobs{jobs: []models.Job{verifyJob(1, base, "a", nil)}}, counts: []int64{7, 3}}
	var out bytes.Buffer
	res, err := VerifyListings(context.Background(), store, VerifyListingsOptions{
		DryRun: true, Limit: 5,
		Checkers: map[string]scraper.ListingChecker{"jobsch": checker},
	}, &out)
	require.NoError(t, err)
	assert.Empty(t, portal.ids(), "a dry run sends no request")
	assert.Empty(t, store.updates, "a dry run writes nothing")
	assert.Equal(t, VerifyListingsResult{Candidates: 10, Uncertain: 7, Unknown: 3, Selected: 5}, res)
	assert.Contains(t, out.String(), "10 candidates (uncertain 7, unknown 3), 5 would be checked")
	assert.Contains(t, out.String(), "scrapers: jobsch")
}

func TestVerifyListingsOnlyCountsItsScope(t *testing.T) {
	store := &memVerify{counts: []int64{4}}
	var out bytes.Buffer
	res, err := VerifyListings(context.Background(), store, VerifyListingsOptions{
		DryRun: true, Only: VerifyUnknown, Checkers: map[string]scraper.ListingChecker{"jobsch": nil},
	}, &out)
	require.NoError(t, err)
	assert.Equal(t, VerifyListingsResult{Candidates: 4, Unknown: 4, Selected: 4}, res)
	assert.Len(t, store.filters, 1, "only the unknown jobs are counted")
}

// A 429 stops the run at once: no further request, nothing written for it.
func TestVerifyListingsStopsOn429(t *testing.T) {
	portal := newFakePortal(t, map[string]func(http.ResponseWriter){
		"a": reply(http.StatusNotFound, notFoundBody),
		"b": reply(http.StatusTooManyRequests, ``),
		"c": reply(http.StatusNotFound, notFoundBody),
	})
	checker, base := checkerFor(portal)
	store := &memVerify{memJobs: memJobs{jobs: []models.Job{
		verifyJob(1, base, "a", nil), verifyJob(2, base, "b", nil), verifyJob(3, base, "c", nil),
	}}, counts: []int64{0, 3}}
	var out bytes.Buffer
	res, err := VerifyListings(context.Background(), store, VerifyListingsOptions{
		Checkers: map[string]scraper.ListingChecker{"jobsch": checker}, Now: func() time.Time { return verifyNow },
	}, &out)
	require.ErrorIs(t, err, ErrVerifyAborted)
	assert.Contains(t, err.Error(), "429")
	assert.Equal(t, []string{"c", "b"}, portal.ids())
	assert.Equal(t, int64(1), res.Gone)
	assert.Equal(t, int64(1), res.Failed)
	assert.Len(t, store.updates, 1)
	assert.Contains(t, out.String(), "verify-listings: 3 candidates, 1 checked")
}

// Consecutive transport errors stop the run; a success in between resets the count.
func TestVerifyListingsStopsAfterConsecutiveFailures(t *testing.T) {
	portal := newFakePortal(t, nil)
	checker, base := checkerFor(portal)
	portal.Close() // every request fails: connection refused
	var jobs []models.Job
	for i := 1; i <= 6; i++ {
		jobs = append(jobs, verifyJob(i, base, "x", nil))
	}
	store := &memVerify{memJobs: memJobs{jobs: jobs}, counts: []int64{0, 6}}
	var out bytes.Buffer
	res, err := VerifyListings(context.Background(), store, VerifyListingsOptions{
		Checkers:               map[string]scraper.ListingChecker{"jobsch": checker},
		MaxConsecutiveFailures: 3,
	}, &out)
	require.ErrorIs(t, err, ErrVerifyAborted)
	assert.Equal(t, int64(3), res.Failed, "stopped after 3 failures in a row")
	assert.Zero(t, res.Checked)
	assert.Empty(t, store.updates)
}

// stubChecker answers from a list in order and can cancel the run.
type stubChecker struct {
	answers []error
	cancel  context.CancelFunc
	calls   int
}

func (s *stubChecker) CheckListing(ctx context.Context, _ string) (scraper.ListingCheck, error) {
	s.calls++
	if s.cancel != nil && s.calls == 2 {
		s.cancel()
		return scraper.ListingCheck{}, ctx.Err()
	}
	if len(s.answers) > 0 {
		err := s.answers[0]
		s.answers = s.answers[1:]
		if err != nil {
			return scraper.ListingCheck{}, err
		}
	}
	return scraper.ListingCheck{State: scraper.ListingGone}, nil
}

func TestVerifyListingsFailureCountResetsOnSuccess(t *testing.T) {
	boom := errors.New("boom")
	st := &stubChecker{answers: []error{boom, nil, boom, nil, boom}}
	var jobs []models.Job
	for i := 1; i <= 5; i++ {
		jobs = append(jobs, verifyJob(i, "https://example.test", "x", nil))
	}
	store := &memVerify{memJobs: memJobs{jobs: jobs}}
	res, err := VerifyListings(context.Background(), store, VerifyListingsOptions{
		Checkers: map[string]scraper.ListingChecker{"jobsch": st}, MaxConsecutiveFailures: 2,
	}, &bytes.Buffer{})
	require.ErrorIs(t, err, ErrJobsFailed, "not aborted: never 2 failures in a row")
	assert.Equal(t, 5, st.calls)
	assert.Equal(t, int64(3), res.Failed)
	assert.Equal(t, int64(2), res.Gone)
}

// An interrupt ends the run with the context error; what was written stays, the
// interrupted check is not counted.
func TestVerifyListingsInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &stubChecker{cancel: cancel}
	var jobs []models.Job
	for i := 1; i <= 3; i++ {
		jobs = append(jobs, verifyJob(i, "https://example.test", "x", nil))
	}
	store := &memVerify{memJobs: memJobs{jobs: jobs}}
	res, err := VerifyListings(ctx, store, VerifyListingsOptions{
		Checkers: map[string]scraper.ListingChecker{"jobsch": st},
	}, &bytes.Buffer{})
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 2, st.calls)
	assert.Equal(t, int64(1), res.Gone)
	assert.Zero(t, res.Failed)
}

// A failed write counts toward the limit of failures in a row like a failed check.
func TestVerifyListingsStopsAfterFailedWrites(t *testing.T) {
	var jobs []models.Job
	for i := 1; i <= 5; i++ {
		jobs = append(jobs, verifyJob(i, "https://example.test", "x", nil))
	}
	st := &stubChecker{}
	failing := &failingWrites{memVerify: &memVerify{memJobs: memJobs{jobs: jobs}}} // every write fails
	res, err := VerifyListings(context.Background(), failing, VerifyListingsOptions{
		Checkers: map[string]scraper.ListingChecker{"jobsch": st}, MaxConsecutiveFailures: 3,
	}, &bytes.Buffer{})
	require.ErrorIs(t, err, ErrVerifyAborted)
	assert.Equal(t, 3, st.calls, "stopped after 3 failed writes in a row")
	assert.Equal(t, int64(3), res.Failed)
	assert.Equal(t, int64(3), res.Checked, "the portal answered")
	assert.Zero(t, res.Gone)
}

// failingWrites is a VerifyStore whose writes all fail.
type failingWrites struct{ *memVerify }

func (f *failingWrites) UpdateJobFields(context.Context, primitive.ObjectID, bson.D, bson.D) (bool, error) {
	return false, errors.New("mongo down")
}

// A job seen again after its delistedAt is a candidate; the write matches the
// delistedAt read and replaces it.
func TestVerifyListingsRechecksOutdatedDelistedAt(t *testing.T) {
	old := verifyNow.Add(-30 * 24 * time.Hour)
	seen := verifyNow.Add(-20 * 24 * time.Hour)
	job := verifyJob(1, "https://example.test", "x", &seen)
	job.DelistedAt = &old
	store := &memVerify{memJobs: memJobs{jobs: []models.Job{job}}}
	res, err := VerifyListings(context.Background(), store, VerifyListingsOptions{
		Checkers: map[string]scraper.ListingChecker{"jobsch": &stubChecker{}},
		Now:      func() time.Time { return verifyNow },
	}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, int64(1), res.Gone)
	require.NotNil(t, store.jobs[0].DelistedAt)
	assert.True(t, store.jobs[0].DelistedAt.Equal(verifyNow))
}
