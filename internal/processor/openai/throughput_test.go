package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"job-scraper/internal/models"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

type staticPrompt struct{}

func (staticPrompt) GetPrompt(string) (string, error) { return "Extract: %s", nil }

const slotLLMResponse = `{"choices":[{"message":{"content":"{\"title\":\"Go Developer\"}"}}],` +
	`"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}}`

// slotLLM is an OpenAI-compatible endpoint that records how many requests it got and
// how many ran at the same time. handle decides the answer of request n (1-based).
type slotLLM struct {
	requests    atomic.Int64
	inFlight    atomic.Int64
	maxInFlight atomic.Int64
	handle      func(n int64, w http.ResponseWriter, r *http.Request)
}

func newSlotLLM(t *testing.T, handle func(n int64, w http.ResponseWriter, r *http.Request)) (*slotLLM, string) {
	t.Helper()
	f := &slotLLM{handle: handle}
	// The server does not always notice a client that gave up; stop ends the waiting
	// handlers when the test is over, so ts.Close does not wait for them.
	stop := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() {
			select {
			case <-stop:
				cancel()
			case <-ctx.Done():
			}
		}()
		r = r.WithContext(ctx)
		n := f.requests.Add(1)
		cur := f.inFlight.Add(1)
		defer f.inFlight.Add(-1)
		for {
			prev := f.maxInFlight.Load()
			if cur <= prev || f.maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		f.handle(n, w, r)
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { close(stop) }) // runs before ts.Close
	return f, ts.URL
}

// respondAfter answers with a valid result after d, or gives up when the client leaves.
func respondAfter(d time.Duration) func(int64, http.ResponseWriter, *http.Request) {
	return func(_ int64, w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(d):
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, slotLLMResponse)
	}
}

func newSlotProcessor(t *testing.T, url string, timeout time.Duration, concurrency int) *Processor {
	t.Helper()
	p, err := NewProcessor(Config{
		APIURL:      url,
		Model:       "test-model",
		Timeout:     timeout,
		Concurrency: concurrency,
		Provider:    "test",
	}, staticPrompt{})
	if err != nil {
		t.Fatalf("NewProcessor: %v", err)
	}
	p.retryBackoff = 10 * time.Millisecond
	p.maxRetryAfter = 10 * time.Millisecond
	return p
}

func testJob() models.Job {
	return models.Job{ID: primitive.NewObjectID(), URL: "https://example.test/job", Description: "Go developer wanted"}
}

// processParallel runs n Process calls at once and returns their errors.
func processParallel(ctx context.Context, p *Processor, n int) []error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = p.Process(ctx, testJob())
		}()
	}
	wg.Wait()
	return errs
}

func TestConcurrencyLimitsRequestsInFlight(t *testing.T) {
	for _, limit := range []int{1, 3} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			llm, url := newSlotLLM(t, respondAfter(10*time.Millisecond))
			p := newSlotProcessor(t, url, 5*time.Second, limit)

			for i, err := range processParallel(context.Background(), p, 9) {
				if err != nil {
					t.Fatalf("job %d: %v", i, err)
				}
			}
			if got := llm.maxInFlight.Load(); got != int64(limit) {
				t.Errorf("max requests in flight = %d, want %d", got, limit)
			}
			if got := llm.requests.Load(); got != 9 {
				t.Errorf("requests = %d, want 9", got)
			}
		})
	}
}

// Three jobs on one slot need ~3x the request time in all; each must still succeed
// because the timeout starts only when its request is sent.
func TestTimeoutDoesNotCountSlotWait(t *testing.T) {
	llm, url := newSlotLLM(t, respondAfter(60*time.Millisecond))
	p := newSlotProcessor(t, url, 150*time.Millisecond, 1)

	start := time.Now()
	for i, err := range processParallel(context.Background(), p, 3) {
		if err != nil {
			t.Fatalf("job %d: %v", i, err)
		}
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Fatalf("elapsed %v: jobs did not queue behind one slot", elapsed)
	}
	if got := llm.requests.Load(); got != 3 {
		t.Errorf("requests = %d, want 3 (no retries)", got)
	}
}

func TestRetry(t *testing.T) {
	status := func(codes ...int) func(int64, http.ResponseWriter, *http.Request) {
		return func(n int64, w http.ResponseWriter, _ *http.Request) {
			code := codes[len(codes)-1]
			if int(n) <= len(codes) {
				code = codes[n-1]
			}
			if code < 200 || code > 299 {
				http.Error(w, "fail", code)
				return
			}
			w.WriteHeader(code)
			_, _ = fmt.Fprint(w, slotLLMResponse)
		}
	}
	cases := []struct {
		name         string
		handle       func(int64, http.ResponseWriter, *http.Request)
		wantRequests int64
		wantErr      bool
	}{
		{"5xx then ok", status(http.StatusServiceUnavailable, http.StatusOK), 2, false},
		{"5xx twice: only one retry", status(http.StatusInternalServerError), 2, true},
		{"4xx: no retry", status(http.StatusBadRequest), 1, true},
		{"timeout: no retry", respondAfter(time.Second), 1, true},
		{"429 then ok", status(http.StatusTooManyRequests, http.StatusOK), 2, false},
		{"429 twice: only one retry", status(http.StatusTooManyRequests), 2, true},
		{"201 is success", status(http.StatusCreated), 1, false},
		{"unparsable content: no retry", func(int64, http.ResponseWriter, *http.Request) {}, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			llm, url := newSlotLLM(t, tc.handle)
			p := newSlotProcessor(t, url, 50*time.Millisecond, 1)

			_, err := p.Process(context.Background(), testJob())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got := llm.requests.Load(); got != tc.wantRequests {
				t.Errorf("requests = %d, want %d", got, tc.wantRequests)
			}
		})
	}
}

// A 429 waits for its Retry-After, capped at maxRetryAfter.
func TestRetryAfterIsHonouredAndCapped(t *testing.T) {
	llm, url := newSlotLLM(t, func(n int64, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			w.Header().Set("Retry-After", "3600")
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		_, _ = fmt.Fprint(w, slotLLMResponse)
	})
	p := newSlotProcessor(t, url, time.Second, 1)
	p.maxRetryAfter = 50 * time.Millisecond

	start := time.Now()
	if _, err := p.Process(context.Background(), testJob()); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond || elapsed > 2*time.Second {
		t.Errorf("elapsed %v, want the capped Retry-After of 50ms", elapsed)
	}
	if got := llm.requests.Load(); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := map[string]time.Duration{
		"":    0,
		"7":   7 * time.Second,
		"0":   0,
		"-3":  0,
		"abc": 0,
		now.Add(20 * time.Second).Format(http.TimeFormat): 20 * time.Second,
		now.Add(-time.Minute).Format(http.TimeFormat):     0,
	}
	for in, want := range cases {
		if got := parseRetryAfter(in, now); got != want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestConnectionErrorIsRetriedOnce(t *testing.T) {
	ts := httptest.NewServer(http.NotFoundHandler())
	url := ts.URL
	ts.Close() // nothing listens any more: connection refused

	p := newSlotProcessor(t, url, time.Second, 1)
	var attempts atomic.Int64
	p.client = countingClient{inner: p.client, n: &attempts}

	if _, err := p.Process(context.Background(), testJob()); err == nil {
		t.Fatal("expected error")
	}
	if got := attempts.Load(); got != 2 {
		t.Errorf("attempts = %d, want 2", got)
	}
}

type countingClient struct {
	inner HTTPClient
	n     *atomic.Int64
}

func (c countingClient) Do(req *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.inner.Do(req)
}

func TestCancelWhileWaitingForSlot(t *testing.T) {
	release := make(chan struct{})
	llm, url := newSlotLLM(t, func(_ int64, w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, slotLLMResponse)
	})
	p := newSlotProcessor(t, url, 5*time.Second, 1)

	first := make(chan error, 1)
	go func() {
		_, err := p.Process(context.Background(), testJob())
		first <- err
	}()
	for llm.requests.Load() == 0 { // the first job holds the only slot
		time.Sleep(time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := p.Process(ctx, testJob())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("cancelled job returned after %v", elapsed)
	}

	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first job: %v", err)
	}
	if got := llm.requests.Load(); got != 1 {
		t.Errorf("requests = %d, want 1 (the cancelled job must not be sent)", got)
	}
}

func TestCancelDuringRequestAndBackoffEndsAtOnce(t *testing.T) {
	t.Run("during request", func(t *testing.T) {
		llm, url := newSlotLLM(t, respondAfter(10*time.Second))
		p := newSlotProcessor(t, url, 30*time.Second, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		start := time.Now()
		if _, err := p.Process(ctx, testJob()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("returned after %v", elapsed)
		}
		if got := llm.requests.Load(); got != 1 {
			t.Errorf("requests = %d, want 1 (no retry after cancel)", got)
		}
	})
	t.Run("during backoff", func(t *testing.T) {
		llm, url := newSlotLLM(t, func(_ int64, w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "busy", http.StatusServiceUnavailable)
		})
		p := newSlotProcessor(t, url, time.Second, 1)
		p.retryBackoff = 10 * time.Second
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		start := time.Now()
		if _, err := p.Process(ctx, testJob()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("returned after %v", elapsed)
		}
		if got := llm.requests.Load(); got != 1 {
			t.Errorf("requests = %d, want 1", got)
		}
	})
}

func TestOllamaPayloadDisablesReasoningAndKeepsModelLoaded(t *testing.T) {
	for _, tc := range []struct {
		keepAlive string
		want      any
	}{{"30m0s", "30m0s"}, {"-1", float64(-1)}, {"0", float64(0)}} {
		t.Run(tc.keepAlive, func(t *testing.T) {
			got := ollamaPayload(t, tc.keepAlive)
			if got["reasoning_effort"] != "none" || got["think"] != false || got["keep_alive"] != tc.want {
				t.Errorf("payload = %v, want reasoning_effort none, think false, keep_alive %v", got, tc.want)
			}
		})
	}
	if got := ollamaPayload(t, ""); got["keep_alive"] != nil {
		t.Errorf("empty keep_alive sent as %v", got["keep_alive"])
	}
}

// ollamaPayload returns the request body an Ollama processor sends.
func ollamaPayload(t *testing.T, keepAlive string) map[string]any {
	t.Helper()
	var got map[string]any
	_, url := newSlotLLM(t, func(_ int64, w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = fmt.Fprint(w, slotLLMResponse)
	})
	p, err := NewProcessor(Config{
		APIURL: url, Model: "m", Timeout: time.Second, Provider: "ollama",
		DisableThink: true, KeepAlive: keepAlive,
	}, staticPrompt{})
	if err != nil {
		t.Fatalf("NewProcessor: %v", err)
	}
	if _, err := p.Process(context.Background(), testJob()); err != nil {
		t.Fatalf("Process: %v", err)
	}
	return got
}

// URL and the public Link come from the scraper; the LLM result never replaces them.
func TestProcessKeepsURLAndLink(t *testing.T) {
	_, url := newSlotLLM(t, func(_ int64, w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"title\":\"Dev\",\"link\":\"https://llm.example/x\"}"}}]}`)
	})
	p := newSlotProcessor(t, url, time.Second, 1)
	in := testJob()
	in.Link = "https://www.jobup.ch/fr/emplois/detail/1/"

	out, err := p.Process(context.Background(), in)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if out.URL != in.URL || out.Link != in.Link {
		t.Errorf("URL/Link = %q/%q, want %q/%q", out.URL, out.Link, in.URL, in.Link)
	}
}
