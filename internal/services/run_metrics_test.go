package services

import (
	"context"
	"fmt"
	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/models"
	"job-scraper/internal/processor"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// statsProcessor records one LLM request per job in the run's RunStats.
type statsProcessor struct{ missing *atomic.Int64 }

func (p statsProcessor) Process(ctx context.Context, job models.Job) (models.Job, error) {
	stats := processor.RunStatsFrom(ctx)
	if stats == nil {
		p.missing.Add(1)
		return job, nil
	}
	stats.AddRequest(time.Second, 0, 100, 20, false)
	return job, nil
}

var runKeySeq atomic.Int64

func runDurationCount(t *testing.T, key, status string) uint64 {
	t.Helper()
	m, ok := domains.ScraperRunDuration.WithLabelValues(key, status).(prometheus.Metric)
	if !ok {
		t.Fatal("histogram observer is not a prometheus.Metric")
	}
	var out dto.Metric
	if err := m.Write(&out); err != nil {
		t.Fatalf("write histogram: %v", err)
	}
	return out.GetHistogram().GetSampleCount()
}

func TestRunRecordsDurationAndHandsRunStatsToProcessor(t *testing.T) {
	var missing atomic.Int64
	svc := NewScraperService(context.Background(), &fakeStorage{}, statsProcessor{missing: &missing}, 0)
	key := fmt.Sprintf("metrics-%d", runKeySeq.Add(1)) // collectors are process-global

	res, err := svc.ExecuteScraping(context.Background(), key, &fakePageScraper{perPage: 4}, 2)
	if err != nil || res.Status != StatusCompleted || res.ProcessedJobs != 8 {
		t.Fatalf("run: status %q, processed %d, err %v", res.Status, res.ProcessedJobs, err)
	}
	if n := missing.Load(); n != 0 {
		t.Errorf("%d jobs were processed without RunStats in their context", n)
	}
	if got := runDurationCount(t, key, "completed"); got != 1 {
		t.Errorf("run duration samples (completed) = %d, want 1", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.ExecuteScraping(ctx, key, &fakePageScraper{perPage: 4}, 1); err == nil {
		t.Fatal("cancelled run: want error")
	}
	if got := runDurationCount(t, key, "cancelled"); got != 1 {
		t.Errorf("run duration samples (cancelled) = %d, want 1", got)
	}
}
