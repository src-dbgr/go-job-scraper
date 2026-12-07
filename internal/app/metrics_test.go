package app

import (
	"context"
	"testing"
	"time"

	"job-scraper/internal/metrics"
	"job-scraper/internal/storage"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// countStorage implements only what the job collector reads.
type countStorage struct {
	storage.Storage
	total int
}

func (s countStorage) GetJobCountByCategory(context.Context) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s countStorage) GetTotalJobCount(context.Context) (int, error) { return s.total, nil }

// A second App in the same process (integration tests with -count>1) must not panic on
// the already registered job collector; the newer collector replaces the older one, whose
// storage is closed by then.
func TestRegisterJobCollectorTwice(t *testing.T) {
	reg := prometheus.NewRegistry()

	if err := registerJobCollector(reg, metrics.NewJobCollector(context.Background(), countStorage{total: 1})); err != nil {
		t.Fatalf("first registration: %v", err)
	}
	if err := registerJobCollector(reg, metrics.NewJobCollector(context.Background(), countStorage{total: 2})); err != nil {
		t.Fatalf("second registration: %v", err)
	}

	got, err := testutil.GatherAndCount(reg, "total_jobs")
	if err != nil || got != 1 {
		t.Fatalf("total_jobs series = %d, err = %v; want 1", got, err)
	}
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() == "total_jobs" {
			if v := mf.GetMetric()[0].GetGauge().GetValue(); v != 2 {
				t.Fatalf("total_jobs = %v, want 2 (from the newer collector)", v)
			}
		}
	}
}

// trackConnections runs for the lifetime of the App and must end with the App's ctx, so
// that no goroutine is left behind after Shutdown.
func TestTrackConnectionsStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		trackConnections(ctx, countStorage{})
	}()

	select {
	case <-done:
		t.Fatal("trackConnections returned before ctx was cancelled")
	case <-time.After(50 * time.Millisecond):
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("trackConnections still running 5s after ctx was cancelled")
	}
}
