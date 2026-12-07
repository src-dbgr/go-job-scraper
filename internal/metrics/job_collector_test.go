package metrics

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"job-scraper/internal/storage"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// fakeStorage implements only the two methods the collector uses; any other call panics.
type fakeStorage struct {
	storage.Storage
	categories  map[string]int
	total       int
	err         error
	calls       atomic.Int32
	sawDeadline atomic.Bool
}

func (f *fakeStorage) GetJobCountByCategory(ctx context.Context) (map[string]int, error) {
	f.calls.Add(1)
	if _, ok := ctx.Deadline(); ok {
		f.sawDeadline.Store(true)
	}
	return f.categories, f.err
}

func (f *fakeStorage) GetTotalJobCount(ctx context.Context) (int, error) {
	return f.total, f.err
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })
	return &buf
}

func TestJobCollector_Success(t *testing.T) {
	fs := &fakeStorage{categories: map[string]int{"Backend": 3, "Frontend": 2}, total: 4}
	c := NewJobCollector(context.Background(), fs)

	expected := `
# HELP jobs_by_category Number of jobs by category
# TYPE jobs_by_category gauge
jobs_by_category{category="Backend"} 3
jobs_by_category{category="Frontend"} 2
# HELP total_jobs Total number of jobs
# TYPE total_jobs gauge
total_jobs 4
`
	if err := testutil.CollectAndCompare(c, strings.NewReader(expected)); err != nil {
		t.Fatal(err)
	}
	if !fs.sawDeadline.Load() {
		t.Error("storage was called without a deadline on the context")
	}
}

func TestJobCollector_ErrorIsLoggedAndDoesNotPanic(t *testing.T) {
	buf := captureLog(t)
	fs := &fakeStorage{err: errors.New("mongo down")}
	c := NewJobCollector(context.Background(), fs)

	if n := testutil.CollectAndCount(c, "total_jobs"); n != 1 {
		t.Errorf("total_jobs series = %d, want 1", n)
	}
	if n := testutil.CollectAndCount(c, "jobs_by_category"); n != 0 {
		t.Errorf("jobs_by_category series = %d, want 0", n)
	}
	if !strings.Contains(buf.String(), "mongo down") {
		t.Errorf("error was not logged, log output: %q", buf.String())
	}
}

func TestJobCollector_CachesResults(t *testing.T) {
	fs := &fakeStorage{categories: map[string]int{"Backend": 1}, total: 1}
	c := NewJobCollector(context.Background(), fs)

	testutil.CollectAndCount(c)
	testutil.CollectAndCount(c)
	if got := fs.calls.Load(); got != 1 {
		t.Errorf("storage queried %d times within cache TTL, want 1", got)
	}

	c.cacheTTL = 0
	testutil.CollectAndCount(c)
	if got := fs.calls.Load(); got != 2 {
		t.Errorf("storage queried %d times after TTL expiry, want 2", got)
	}
}

func TestJobCollector_DropsVanishedCategories(t *testing.T) {
	fs := &fakeStorage{categories: map[string]int{"Backend": 1, "Old": 5}, total: 6}
	c := NewJobCollector(context.Background(), fs)
	c.cacheTTL = 0
	testutil.CollectAndCount(c)

	fs.categories = map[string]int{"Backend": 2}
	if n := testutil.CollectAndCount(c, "jobs_by_category"); n != 1 {
		t.Errorf("jobs_by_category series = %d, want 1 (stale category kept)", n)
	}
}
