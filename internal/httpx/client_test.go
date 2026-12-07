package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fastOptions keeps retries quick so the tests stay in the millisecond range.
func fastOptions() Options {
	return Options{
		Timeout:       2 * time.Second,
		UserAgent:     "job-scraper-test/1.0 (+https://example.test)",
		MaxAttempts:   3,
		BackoffBase:   time.Millisecond,
		MaxRetryAfter: 2 * time.Second,
	}
}

func get(t *testing.T, ctx context.Context, c *Client, url string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.Do(req)
}

func TestDoSendsUserAgentAndAcceptHeaders(t *testing.T) {
	var ua, accept, lang atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua.Store(r.Header.Get("User-Agent"))
		accept.Store(r.Header.Get("Accept"))
		lang.Store(r.Header.Get("Accept-Language"))
	}))
	defer srv.Close()

	resp, err := get(t, context.Background(), New(fastOptions()), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if got := ua.Load(); got != "job-scraper-test/1.0 (+https://example.test)" {
		t.Errorf("User-Agent = %q", got)
	}
	if got := accept.Load().(string); !strings.Contains(got, "application/json") {
		t.Errorf("Accept = %q, want application/json", got)
	}
	if got := lang.Load().(string); !strings.HasPrefix(got, "de-CH") {
		t.Errorf("Accept-Language = %q, want de-CH first", got)
	}
}

func TestDefaultUserAgentIdentifiesProject(t *testing.T) {
	ua := New(Options{}).userAgent
	if !strings.HasPrefix(ua, "job-scraper/") || !strings.Contains(ua, "github.com/src-dbgr/go-job-scraper") {
		t.Errorf("default User-Agent = %q", ua)
	}
	if strings.Contains(ua, "{version}") || strings.Contains(ua, "Mozilla") {
		t.Errorf("default User-Agent = %q, want expanded version and no browser disguise", ua)
	}
}

func TestDoKeepsCallerHeaders(t *testing.T) {
	var accept atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept.Store(r.Header.Get("Accept"))
	}))
	defer srv.Close()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	req.Header.Set("Accept", "text/html")
	resp, err := New(fastOptions()).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := accept.Load(); got != "text/html" {
		t.Errorf("Accept = %q, want caller value", got)
	}
}

func TestDoTimesOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()

	opts := fastOptions()
	opts.Timeout = 50 * time.Millisecond
	opts.MaxAttempts = 1

	start := time.Now()
	_, err := get(t, context.Background(), New(opts), srv.URL)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("timeout took %v, want about 50ms", elapsed)
	}
}

func TestDoRetries429WithRetryAfter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	start := time.Now()
	resp, err := get(t, context.Background(), New(fastOptions()), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("calls = %d, want 2", got)
	}
	// Retry-After: 1 must win over the 1ms backoff.
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Errorf("retry after %v, want >= 1s (Retry-After)", elapsed)
	}
}

func TestRetryAfterIsCapped(t *testing.T) {
	c := New(Options{MaxRetryAfter: 3 * time.Second})
	resp := &http.Response{Header: http.Header{"Retry-After": []string{"3600"}}}
	if got := c.retryDelay(1, resp); got != 3*time.Second {
		t.Errorf("retryDelay = %v, want cap 3s", got)
	}
	date := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	resp.Header.Set("Retry-After", date)
	if got := c.retryDelay(1, resp); got != 3*time.Second {
		t.Errorf("retryDelay(HTTP-date) = %v, want cap 3s", got)
	}
}

func TestDoGivesUpAfterThreeAttemptsOn503(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	resp, err := get(t, context.Background(), New(fastOptions()), srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected error after exhausted retries")
	}
	var statusErr *StatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusServiceUnavailable || statusErr.Attempts != 3 {
		t.Errorf("err = %v, want StatusError 503 after 3 attempts", err)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("calls = %d, want 3", got)
	}
}

func TestDoDoesNotRetry404(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	resp, err := get(t, context.Background(), New(fastOptions()), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || calls.Load() != 1 {
		t.Errorf("status = %d, calls = %d, want 404 once", resp.StatusCode, calls.Load())
	}
}

func TestDoRetriesNetworkErrors(t *testing.T) {
	var calls atomic.Int32
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) < 3 {
			return nil, errors.New("connection reset by peer")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}}, nil
	})
	opts := fastOptions()
	opts.Transport = rt

	resp, err := get(t, context.Background(), New(opts), "http://example.test/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := calls.Load(); got != 3 {
		t.Errorf("calls = %d, want 3", got)
	}
}

func TestDoReturnsImmediatelyWhenContextCancelledDuringBackoff(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	opts := fastOptions()
	opts.MaxRetryAfter = time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := get(t, ctx, New(opts), srv.URL)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("returned after %v, want right after ctx cancel", elapsed)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("calls = %d, want 1", got)
	}
}

func TestRequestDelayIsKeptBetweenConcurrentRequests(t *testing.T) {
	var mu sync.Mutex
	var stamps []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		stamps = append(stamps, time.Now())
		mu.Unlock()
	}))
	defer srv.Close()

	const delay = 60 * time.Millisecond
	const n = 4
	opts := fastOptions()
	opts.RequestDelay = delay
	c := New(opts)

	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := get(t, context.Background(), c, srv.URL)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
		}()
	}
	wg.Wait()

	if len(stamps) != n {
		t.Fatalf("requests = %d, want %d", len(stamps), n)
	}
	first, last := stamps[0], stamps[0]
	for _, s := range stamps {
		if s.Before(first) {
			first = s
		}
		if s.After(last) {
			last = s
		}
	}
	// n requests need at least (n-1) gaps; allow some scheduling slack.
	if span := last.Sub(first); span < (n-1)*delay-20*time.Millisecond {
		t.Errorf("span = %v, want >= %v", span, (n-1)*delay)
	}
}

func TestRequestDelayStopsOnContextCancel(t *testing.T) {
	c := New(Options{RequestDelay: time.Hour})
	if err := c.limiter.wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := c.limiter.wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("wait returned after %v", elapsed)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
