// Package httpx is the shared outbound HTTP client of the scrapers.
//
// It identifies the project honestly (no browser disguise), bounds every attempt with a
// timeout, retries transient failures (429, 502, 503, 504, network errors) with
// exponential backoff and jitter, respects Retry-After up to a cap, and keeps a minimum
// delay between requests of the same client so the portals see a fair, steady load.
package httpx

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// Fallbacks for zero Options fields. configs/config.yaml sets the real values; these only
// keep a client that was built without config from running unbounded or anonymous.
const (
	DefaultUserAgent     = "job-scraper/{version} (+https://github.com/src-dbgr/go-job-scraper)"
	defaultTimeout       = 20 * time.Second
	defaultMaxAttempts   = 3
	defaultBackoffBase   = 500 * time.Millisecond
	maxBackoff           = 10 * time.Second
	defaultMaxRetryAfter = 30 * time.Second

	defaultAccept         = "application/json, text/plain;q=0.9, */*;q=0.8"
	defaultAcceptLanguage = "de-CH,de;q=0.9,fr-CH;q=0.8,en;q=0.7"
)

// Options configures a Client. Zero values fall back to the defaults above, except
// RequestDelay (0 = no delay).
type Options struct {
	Timeout       time.Duration // per attempt
	UserAgent     string        // "{version}" is replaced by the build version
	MaxAttempts   int           // total attempts including the first one
	BackoffBase   time.Duration // first backoff; doubles per retry, with jitter
	MaxRetryAfter time.Duration // upper bound for a server's Retry-After
	RequestDelay  time.Duration // minimum gap between requests of this client
	Name          string        // for log lines, e.g. the scraper key
	Transport     http.RoundTripper
}

// Client sends requests with identification headers, retries and a request delay.
// It is safe for concurrent use.
type Client struct {
	http          *http.Client
	userAgent     string
	maxAttempts   int
	backoffBase   time.Duration
	maxRetryAfter time.Duration
	name          string
	limiter       *limiter
}

// StatusError reports a retryable status that persisted through all attempts.
type StatusError struct {
	StatusCode int
	Attempts   int
	URL        string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: status %d after %d attempts", e.URL, e.StatusCode, e.Attempts)
}

// NewTransport returns a transport meant to be shared by all scraper clients, with a
// connection pool sized for the worker pool hitting the same portal host.
func NewTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns = 100
	t.MaxIdleConnsPerHost = 16
	t.IdleConnTimeout = 90 * time.Second
	t.ResponseHeaderTimeout = 0 // bounded by http.Client.Timeout
	return t
}

// New builds a Client. Each scraper should get its own Client (own request delay) on a
// shared transport.
func New(opts Options) *Client {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	if strings.TrimSpace(opts.UserAgent) == "" {
		opts.UserAgent = DefaultUserAgent
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = defaultMaxAttempts
	}
	if opts.BackoffBase <= 0 {
		opts.BackoffBase = defaultBackoffBase
	}
	if opts.MaxRetryAfter <= 0 {
		opts.MaxRetryAfter = defaultMaxRetryAfter
	}
	if opts.Transport == nil {
		opts.Transport = NewTransport()
	}
	return &Client{
		http:          &http.Client{Timeout: opts.Timeout, Transport: opts.Transport},
		userAgent:     strings.ReplaceAll(opts.UserAgent, "{version}", buildVersion()),
		maxAttempts:   opts.MaxAttempts,
		backoffBase:   opts.BackoffBase,
		maxRetryAfter: opts.MaxRetryAfter,
		name:          opts.Name,
		limiter:       &limiter{delay: opts.RequestDelay},
	}
}

// Do sends req. Missing User-Agent, Accept and Accept-Language headers are filled in.
// Retryable statuses are retried; if they persist, Do closes the body and returns a
// *StatusError. Other statuses are returned to the caller unchanged. Requests with a body
// are only retried when req.GetBody is set.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	setDefault(req.Header, "User-Agent", c.userAgent)
	setDefault(req.Header, "Accept", defaultAccept)
	setDefault(req.Header, "Accept-Language", defaultAcceptLanguage)

	for attempt := 1; ; attempt++ {
		if err := c.limiter.wait(ctx); err != nil {
			return nil, err
		}

		attemptReq := req
		if attempt > 1 && req.Body != nil && req.Body != http.NoBody {
			body, err := req.GetBody()
			if err != nil {
				return nil, fmt.Errorf("rewinding request body: %w", err)
			}
			attemptReq = req.Clone(ctx)
			attemptReq.Body = body
		}

		resp, err := c.http.Do(attemptReq)
		last := attempt >= c.maxAttempts || !c.canRetry(req)

		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if last {
				return nil, err
			}
		case !retryableStatus(resp.StatusCode):
			return resp, nil
		default:
			drain(resp)
			if last {
				return nil, &StatusError{StatusCode: resp.StatusCode, Attempts: attempt, URL: req.URL.String()}
			}
		}

		delay := c.retryDelay(attempt, resp)
		event := log.Warn().Str("client", c.name).Str("url", req.URL.String()).
			Int("attempt", attempt).Dur("retry_in", delay)
		if err != nil {
			event = event.Err(err)
		} else {
			event = event.Int("status", resp.StatusCode)
		}
		event.Msg("Retrying HTTP request")

		if err := sleep(ctx, delay); err != nil {
			return nil, err
		}
	}
}

func (c *Client) canRetry(req *http.Request) bool {
	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
}

// retryDelay prefers the server's Retry-After (capped) and otherwise uses exponential
// backoff with equal jitter: half of the step is fixed, the other half random.
func (c *Client) retryDelay(attempt int, resp *http.Response) time.Duration {
	if resp != nil {
		if d, ok := parseRetryAfter(resp.Header.Get("Retry-After")); ok {
			return min(d, c.maxRetryAfter)
		}
	}
	step := c.backoffBase << (attempt - 1)
	if step <= 0 || step > maxBackoff {
		step = maxBackoff
	}
	half := step / 2
	return half + rand.N(half+1)
}

func parseRetryAfter(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0), true
	}
	return 0, false
}

func retryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func setDefault(h http.Header, key, value string) {
	if h.Get(key) == "" {
		h.Set(key, value)
	}
}

// drain reads a little of the body so the connection can be reused, then closes it.
func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// limiter hands out request slots at least delay apart. Reserving a slot is done under
// the mutex; the wait itself happens outside it, so a cancelled caller does not block
// others. A cancelled caller's slot stays used, which only makes the pace more careful.
type limiter struct {
	delay time.Duration
	mu    sync.Mutex
	next  time.Time
}

func (l *limiter) wait(ctx context.Context) error {
	if l.delay <= 0 {
		return ctx.Err()
	}
	l.mu.Lock()
	now := time.Now()
	slot := l.next
	if slot.Before(now) {
		slot = now
	}
	l.next = slot.Add(l.delay)
	l.mu.Unlock()
	return sleep(ctx, time.Until(slot))
}

var (
	versionOnce sync.Once
	version     string
)

// buildVersion returns the module version, else the short VCS revision, else "dev".
func buildVersion() string {
	versionOnce.Do(func() {
		version = "dev"
		info, ok := debug.ReadBuildInfo()
		if !ok {
			return
		}
		if v := info.Main.Version; v != "" && v != "(devel)" {
			version = strings.TrimPrefix(v, "v")
			return
		}
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				version = s.Value[:7]
				return
			}
		}
	})
	return version
}
