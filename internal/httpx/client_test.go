package httpx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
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
	closeBody(t, resp)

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
	closeBody(t, resp)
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
	closeBody(t, resp)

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
		closeBody(t, resp)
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
	closeBody(t, resp)
	if resp.StatusCode != http.StatusNotFound || calls.Load() != 1 {
		t.Errorf("status = %d, calls = %d, want 404 once", resp.StatusCode, calls.Load())
	}
}

func TestRetryStatusReplacesTheDefault(t *testing.T) {
	for _, custom := range []bool{false, true} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		opts := fastOptions()
		if custom {
			opts.RetryStatus = func(code int) bool { return code >= 500 }
		}
		resp, err := get(t, context.Background(), New(opts), srv.URL)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		closeBody(t, resp)
		want, wantCalls := http.StatusInternalServerError, int32(1)
		if custom {
			want, wantCalls = http.StatusOK, 2
		}
		if resp.StatusCode != want || calls.Load() != wantCalls {
			t.Errorf("custom RetryStatus=%v: status %d after %d calls, want %d after %d",
				custom, resp.StatusCode, calls.Load(), want, wantCalls)
		}
	}
}

// captureLog sends the global logger into a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })
	return &buf
}

func TestRedactURLKeepsPathAndQueryOutOfLogsAndErrors(t *testing.T) {
	const secret = "s3cr3t-path-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	for _, redact := range []bool{true, false} {
		buf := captureLog(t)
		opts := fastOptions()
		opts.RedactURL = redact
		c := New(opts)
		var errs []error
		for _, base := range []string{srv.URL, closed.URL} {
			resp, err := get(t, context.Background(), c, base+"/hook/"+secret+"?token="+secret)
			if err == nil {
				closeBody(t, resp)
				t.Fatal("expected an error")
			}
			errs = append(errs, err)
		}
		leaked := strings.Contains(buf.String(), secret)
		for _, err := range errs {
			leaked = leaked || strings.Contains(err.Error(), secret)
		}
		if leaked == redact {
			t.Errorf("RedactURL=%v: secret in log or error = %v\nlog: %s\nerrors: %v", redact, leaked, buf.String(), errs)
		}
		if redact && !strings.Contains(buf.String(), srv.URL) {
			t.Errorf("redacted log lost scheme and host: %s", buf.String())
		}
		var ue *url.Error
		if redact && !errors.As(errs[1], &ue) {
			t.Errorf("network error %T is no *url.Error any more", errs[1])
		}
	}
}

func TestNoRedirectsReturns3xx(t *testing.T) {
	var target atomic.Int32
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { target.Add(1) }))
	defer dst.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dst.URL, http.StatusFound)
	}))
	defer srv.Close()
	for _, noRedirects := range []bool{true, false} {
		opts := fastOptions()
		opts.NoRedirects = noRedirects
		resp, err := get(t, context.Background(), New(opts), srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		closeBody(t, resp)
		if noRedirects && (resp.StatusCode != http.StatusFound || target.Load() != 0) {
			t.Errorf("NoRedirects: status %d, target hit %d times", resp.StatusCode, target.Load())
		}
		if !noRedirects && resp.StatusCode != http.StatusOK {
			t.Errorf("default: status %d, want the redirect followed", resp.StatusCode)
		}
	}
}

func TestRetryErrorLimitsNetworkRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("no hijacker")
			return
		}
		conn, _, _ := hj.Hijack()
		_ = conn.Close() // request sent, connection dropped: not SentNothing
	}))
	defer srv.Close()
	opts := fastOptions()
	opts.RetryError = SentNothing
	resp, err := get(t, context.Background(), New(opts), srv.URL)
	if err == nil {
		closeBody(t, resp)
		t.Fatal("expected an error")
	}
	if calls.Load() != 1 {
		t.Errorf("%d attempts after the request was sent, want 1", calls.Load())
	}

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	_, err = get(t, context.Background(), New(opts), closed.URL)
	if err == nil || !SentNothing(err) {
		t.Errorf("connection refused: err %v, SentNothing %v; want true", err, err != nil && SentNothing(err))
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
	closeBody(t, resp)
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
			closeBody(t, resp)
		}()
	}
	wg.Wait()

	if len(stamps) != n {
		t.Fatalf("requests = %d, want %d", len(stamps), n)
	}
	assertGaps(t, stamps, delay)
}

// assertGaps checks every gap between consecutive (sorted) arrival times, with a little
// slack for scheduling between leaving the limiter and reaching the server.
func assertGaps(t *testing.T, stamps []time.Time, delay time.Duration) {
	t.Helper()
	sorted := slices.Clone(stamps)
	slices.SortFunc(sorted, func(a, b time.Time) int { return a.Compare(b) })
	for i := 1; i < len(sorted); i++ {
		if gap := sorted[i].Sub(sorted[i-1]); gap < delay-15*time.Millisecond {
			t.Errorf("gap %d = %v, want >= %v", i, gap, delay)
		}
	}
}

func TestDoDoesNotRetryNonIdempotentPOST(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, strings.NewReader("x"))
	if _, err := New(fastOptions()).Do(req); err == nil {
		t.Fatal("expected error")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("calls = %d, want 1", got)
	}
}

func TestDoRetriesPOSTWithIdempotencyKeyAndRewindsBody(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		n := len(bodies)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, strings.NewReader("payload"))
	req.Header.Set("Idempotency-Key", "k1")
	resp, err := New(fastOptions()).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, resp)
	if len(bodies) != 2 || bodies[0] != "payload" || bodies[1] != "payload" {
		t.Errorf("bodies = %q, want payload twice", bodies)
	}
}

func TestDoDoesNotRetryBodyWithoutGetBody(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPut, srv.URL, io.NopCloser(strings.NewReader("x")))
	req.Header.Set("Idempotency-Key", "k2")
	req.GetBody = nil
	if _, err := New(fastOptions()).Do(req); err == nil {
		t.Fatal("expected error")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("calls = %d, want 1", got)
	}
}

func TestRetryDrainsBodyAndReusesConnection(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(strings.Repeat("x", 8<<10)))
		}
	}))
	defer srv.Close()

	var mu sync.Mutex
	var reused []bool
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		mu.Lock()
		reused = append(reused, info.Reused)
		mu.Unlock()
	}}
	ctx := httptrace.WithClientTrace(context.Background(), trace)

	resp, err := get(t, ctx, New(fastOptions()), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, resp)
	if len(reused) != 2 || !reused[1] {
		t.Errorf("GotConn reused = %v, want second attempt on a reused connection", reused)
	}
}

func TestRetryDelayEdgeCases(t *testing.T) {
	c := New(Options{BackoffBase: 100 * time.Millisecond, MaxRetryAfter: 5 * time.Second})
	past := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
	cases := []struct {
		header   string
		min, max time.Duration
	}{
		{"", 50 * time.Millisecond, 100 * time.Millisecond},       // backoff only
		{"-5", 50 * time.Millisecond, 100 * time.Millisecond},     // negative -> backoff
		{"0", 50 * time.Millisecond, 100 * time.Millisecond},      // never below backoff
		{past, 50 * time.Millisecond, 100 * time.Millisecond},     // past date -> backoff
		{"abc", 50 * time.Millisecond, 100 * time.Millisecond},    // malformed -> backoff
		{"2", 2 * time.Second, 2 * time.Second},                   // honoured
		{"9223372036854775807", 5 * time.Second, 5 * time.Second}, // no overflow, capped
	}
	for _, tc := range cases {
		resp := &http.Response{Header: http.Header{}}
		if tc.header != "" {
			resp.Header.Set("Retry-After", tc.header)
		}
		if got := c.retryDelay(1, resp); got < tc.min || got > tc.max {
			t.Errorf("Retry-After %q: delay = %v, want [%v, %v]", tc.header, got, tc.min, tc.max)
		}
	}
}

func TestTooManyRequestsHoldsBackConcurrentRequests(t *testing.T) {
	limited := make(chan time.Time, 1)
	var callsA atomic.Int32
	var arrivedB atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			if callsA.Add(1) == 1 {
				limited <- time.Now()
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
			}
		case "/b":
			arrivedB.Store(time.Now().UnixNano())
		}
	}))
	defer srv.Close()

	c := New(fastOptions())
	done := make(chan error, 1)
	go func() {
		resp, err := get(t, context.Background(), c, srv.URL+"/a")
		if err == nil {
			closeBody(t, resp)
		}
		done <- err
	}()
	limitedAt := <-limited
	// Wait until request A has pushed the limiter's next slot past the 429.
	for {
		c.limiter.mu.Lock()
		set := c.limiter.next.After(limitedAt.Add(500 * time.Millisecond))
		c.limiter.mu.Unlock()
		if set {
			break
		}
		time.Sleep(time.Millisecond)
	}

	resp, err := get(t, context.Background(), c, srv.URL+"/b")
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, resp)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if gap := time.Unix(0, arrivedB.Load()).Sub(limitedAt); gap < 900*time.Millisecond {
		t.Errorf("request B arrived %v after the 429, want >= 1s", gap)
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

func closeBody(t *testing.T, resp *http.Response) {
	t.Helper()
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
}
