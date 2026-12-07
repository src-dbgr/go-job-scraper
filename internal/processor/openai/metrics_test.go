package openai

import (
	"context"
	"errors"
	"fmt"
	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/processor"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
)

var providerSeq atomic.Int64

// metricsProcessor uses its own provider label: the collectors are process-global, so
// a shared label would carry counts over between tests and with -count>1.
func metricsProcessor(t *testing.T, url string, timeout time.Duration) (*Processor, string) {
	t.Helper()
	p := newSlotProcessor(t, url, timeout, 1)
	p.config.Provider = fmt.Sprintf("metrics-%d", providerSeq.Add(1))
	return p, p.config.Provider
}

func histogramCount(t *testing.T, o prometheus.Observer) uint64 {
	t.Helper()
	m, ok := o.(prometheus.Metric)
	if !ok {
		t.Fatal("observer is not a prometheus.Metric")
	}
	var out dto.Metric
	if err := m.Write(&out); err != nil {
		t.Fatalf("write histogram: %v", err)
	}
	return out.GetHistogram().GetSampleCount()
}

func errorsOf(provider, kind string) float64 {
	return testutil.ToFloat64(domains.ProcessorErrors.WithLabelValues(provider, kind))
}

func TestSuccessfulRequestSetsMetricsAndRunStats(t *testing.T) {
	_, url := newSlotLLM(t, respondAfter(0))
	p, provider := metricsProcessor(t, url, time.Second)
	stats := &processor.RunStats{}

	if _, err := p.Process(processor.WithRunStats(context.Background(), stats), testJob()); err != nil {
		t.Fatalf("Process: %v", err)
	}

	if got := histogramCount(t, domains.ProcessorDuration.WithLabelValues(provider, "success")); got != 1 {
		t.Errorf("duration samples = %d, want 1", got)
	}
	if got := histogramCount(t, domains.ProcessorSlotWait.WithLabelValues(provider)); got != 1 {
		t.Errorf("slot wait samples = %d, want 1", got)
	}
	if got := testutil.ToFloat64(domains.ProcessorTokens.WithLabelValues(provider, "test-model", "prompt")); got != 100 {
		t.Errorf("prompt tokens = %v, want 100", got)
	}
	if got := testutil.ToFloat64(domains.ProcessorTokens.WithLabelValues(provider, "test-model", "completion")); got != 20 {
		t.Errorf("completion tokens = %v, want 20", got)
	}
	if got := testutil.ToFloat64(domains.ProcessorInFlight.WithLabelValues(provider)); got != 0 {
		t.Errorf("requests in flight after the request = %v, want 0", got)
	}
	st := stats.Snapshot()
	if st.Requests != 1 || st.FailedRequests != 0 || st.PromptTokens != 100 || st.CompletionTokens != 20 || st.Duration <= 0 {
		t.Errorf("run stats = %+v", st)
	}
}

func TestFailuresAreCountedByErrorType(t *testing.T) {
	fail := func(code int) func(int64, http.ResponseWriter, *http.Request) {
		return func(_ int64, w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", code) }
	}
	content := func(c string) func(int64, http.ResponseWriter, *http.Request) {
		return func(_ int64, w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, c)
		}
	}
	cases := []struct {
		name        string
		handle      func(int64, http.ResponseWriter, *http.Request)
		kind        string
		want        float64 // errors of kind
		wantRetries float64
		wantFailed  int // failed requests in the run stats
	}{
		{"5xx", fail(http.StatusBadGateway), "http_5xx", 2, 1, 2},
		{"4xx", fail(http.StatusNotFound), "http_4xx", 1, 0, 1},
		{"timeout", respondAfter(time.Second), "timeout", 1, 0, 1},
		{"429", fail(http.StatusTooManyRequests), "http_429", 2, 1, 2},
		{"3xx", fail(http.StatusNotModified), "http_status", 1, 0, 1},
		{"unreadable body", func(int64, http.ResponseWriter, *http.Request) {}, "decode", 1, 0, 1},
		{"empty content", content(" "), "empty", 1, 0, 0},
		{"no json", content("sorry"), "parse", 1, 0, 0},
		{"no title", content(`{"title":""}`), "no_title", 1, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, url := newSlotLLM(t, tc.handle)
			p, provider := metricsProcessor(t, url, 50*time.Millisecond)
			stats := &processor.RunStats{}

			if _, err := p.Process(processor.WithRunStats(context.Background(), stats), testJob()); err == nil {
				t.Fatal("expected error")
			}
			if got := errorsOf(provider, tc.kind); got != tc.want {
				t.Errorf("errors{%s} = %v, want %v", tc.kind, got, tc.want)
			}
			if got := testutil.ToFloat64(domains.ProcessorRetries.WithLabelValues(provider)); got != tc.wantRetries {
				t.Errorf("retries = %v, want %v", got, tc.wantRetries)
			}
			if got := stats.Snapshot().FailedRequests; got != tc.wantFailed {
				t.Errorf("failed requests in run stats = %d, want %d", got, tc.wantFailed)
			}
		})
	}
}

// A request ended by its context says nothing about the LLM and is not counted.
func TestCancelledRequestIsNotCounted(t *testing.T) {
	_, url := newSlotLLM(t, respondAfter(10*time.Second))
	p, provider := metricsProcessor(t, url, 30*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if _, err := p.Process(ctx, testJob()); err == nil {
		t.Fatal("expected error")
	}
	for _, status := range []string{"success", "error"} {
		if got := histogramCount(t, domains.ProcessorDuration.WithLabelValues(provider, status)); got != 0 {
			t.Errorf("duration samples (%s) = %d, want 0", status, got)
		}
	}
	for _, kind := range []string{"timeout", "connection", "other", "cancelled"} {
		if got := errorsOf(provider, kind); got != 0 {
			t.Errorf("errors{%s} = %v, want 0", kind, got)
		}
	}
}

// A job the LLM marks as not relevant is a normal skip, not a processor error.
func TestNotRelevantIsNoProcessorError(t *testing.T) {
	_, url := newSlotLLM(t, func(_ int64, w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"relevant\":false}"}}]}`)
	})
	p, provider := metricsProcessor(t, url, time.Second)
	if _, err := p.Process(context.Background(), testJob()); !errors.Is(err, processor.ErrSkipped) {
		t.Fatalf("err = %v, want ErrSkipped", err)
	}
	for _, kind := range []string{"no_title", "parse", "other", "not_relevant"} {
		if got := errorsOf(provider, kind); got != 0 {
			t.Errorf("errors{%s} = %v, want 0", kind, got)
		}
	}
	if got := histogramCount(t, domains.ProcessorDuration.WithLabelValues(provider, "success")); got != 1 {
		t.Errorf("successful requests = %d, want 1", got)
	}
}
