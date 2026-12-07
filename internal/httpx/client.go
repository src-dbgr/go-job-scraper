// Package httpx is the shared outbound HTTP client of the scrapers.
//
// It identifies the project honestly (no browser disguise), bounds every attempt with a
// timeout, retries transient failures (429, 502, 503, 504, network errors) with
// exponential backoff and jitter, respects Retry-After up to a cap, and keeps a minimum
// delay between requests of the same client so the portals see a fair, steady load.
package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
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
	// RetryStatus, if set, decides which statuses are retried instead of the default
	// (429, 502, 503, 504).
	RetryStatus func(status int) bool
	// RetryError, if set, decides which network errors are retried (default: all), e.g.
	// only errors before the request was sent, for a receiver that cannot drop a
	// duplicate.
	RetryError func(err error) bool
	// RedactURL keeps path and query of the request URL out of logs and returned
	// errors (only scheme and host remain): the URL may carry a secret.
	RedactURL bool
	// NoRedirects returns 3xx responses to the caller instead of following them.
	NoRedirects bool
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
	retryStatus   func(int) bool
	retryError    func(error) bool
	redactURL     bool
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

// NewTransport returns a transport meant to be shared by all scraper clients. Each scraper
// sends its requests one after another, so a few idle connections per portal host are
// enough; the pool keeps them alive between requests instead of re-dialling TLS.
func NewTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns = 100
	t.MaxIdleConnsPerHost = 4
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
	hc := &http.Client{Timeout: opts.Timeout, Transport: opts.Transport}
	if opts.NoRedirects {
		hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return &Client{
		http:          hc,
		userAgent:     strings.ReplaceAll(opts.UserAgent, "{version}", buildVersion()),
		maxAttempts:   opts.MaxAttempts,
		backoffBase:   opts.BackoffBase,
		maxRetryAfter: opts.MaxRetryAfter,
		name:          opts.Name,
		limiter:       &limiter{delay: opts.RequestDelay},
		retryStatus:   opts.RetryStatus,
		retryError:    opts.RetryError,
		redactURL:     opts.RedactURL,
	}
}

// Do sends req. Missing User-Agent, Accept and Accept-Language headers are filled in.
// Retryable statuses are retried; if they persist, Do closes the body and returns a
// *StatusError. Other statuses are returned to the caller unchanged. Only idempotent
// requests are retried (GET, HEAD, OPTIONS, or an Idempotency-Key header), and requests
// with a body only when req.GetBody is set.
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
		if err != nil {
			err = c.redact(err)
		}

		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if last || (c.retryError != nil && !c.retryError(err)) {
				return nil, err
			}
		case !c.retryable(resp.StatusCode):
			return resp, nil
		default:
			drain(resp)
			if last {
				return nil, &StatusError{StatusCode: resp.StatusCode, Attempts: attempt, URL: c.logURL(req.URL)}
			}
		}

		delay := c.retryDelay(attempt, resp)
		event := log.Warn().Str("client", c.name).Str("url", c.logURL(req.URL)).
			Int("attempt", attempt).Dur("retry_in", delay)
		if err != nil {
			event = event.Err(err)
		} else {
			event = event.Int("status", resp.StatusCode)
		}
		event.Msg("Retrying HTTP request")

		if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
			// The portal asked this client to slow down: hold back every request of it,
			// including concurrent ones, until the wait is over. The limiter does the wait.
			c.limiter.deferUntil(time.Now().Add(delay))
			continue
		}
		if err := sleep(ctx, delay); err != nil {
			return nil, err
		}
	}
}

func (c *Client) canRetry(req *http.Request) bool {
	idempotent := req.Header.Get("Idempotency-Key") != ""
	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions:
		idempotent = true
	}
	rewindable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	return idempotent && rewindable
}

// retryDelay uses exponential backoff with equal jitter (half of the step fixed, the other
// half random). A valid Retry-After, capped at maxRetryAfter, lengthens it but never
// shortens it, so "Retry-After: 0" or a past date does not cause a retry storm.
func (c *Client) retryDelay(attempt int, resp *http.Response) time.Duration {
	step := c.backoffBase << (attempt - 1)
	if step <= 0 || step > maxBackoff {
		step = maxBackoff
	}
	half := step / 2
	backoff := half + rand.N(half+1) //nolint:gosec // G404: jitter needs no crypto-grade randomness

	if resp != nil {
		if d, ok := parseRetryAfter(resp.Header.Get("Retry-After"), c.maxRetryAfter); ok {
			return max(d, backoff)
		}
	}
	return backoff
}

// parseRetryAfter reads delay-seconds or an HTTP-date, capped at limit. Negative or
// malformed values report ok=false.
func parseRetryAfter(v string, limit time.Duration) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs < 0 {
			return 0, false
		}
		// Compare before multiplying so huge values cannot overflow.
		if secs > int64(limit/time.Second) {
			return limit, true
		}
		return min(time.Duration(secs)*time.Second, limit), true
	}
	if t, err := http.ParseTime(v); err == nil {
		return min(max(time.Until(t), 0), limit), true
	}
	return 0, false
}

// retryable reports whether status code is retried by c.
func (c *Client) retryable(code int) bool {
	if c.retryStatus != nil {
		return c.retryStatus(code)
	}
	return retryableStatus(code)
}

// logURL is u as it may appear in logs and errors: only scheme and host with
// RedactURL.
func (c *Client) logURL(u *url.URL) string {
	if !c.redactURL {
		return u.String()
	}
	return u.Scheme + "://" + u.Host
}

// redact replaces the URL of a *url.Error by logURL (with RedactURL); the inner error
// stays.
func (c *Client) redact(err error) error {
	var ue *url.Error
	if !c.redactURL || !errors.As(err, &ue) {
		return err
	}
	if u, perr := url.Parse(ue.URL); perr == nil {
		return &url.Error{Op: ue.Op, URL: c.logURL(u), Err: ue.Err}
	}
	return &url.Error{Op: ue.Op, URL: "(redacted)", Err: ue.Err}
}

// SentNothing reports whether err happened before the request could be sent: the
// connection could not be established (dial or DNS error). Use it as RetryError for a
// receiver that cannot drop a duplicate.
func SentNothing(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	var dns *net.DNSError
	return errors.As(err, &dns)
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

// deferUntil makes no slot start before t.
func (l *limiter) deferUntil(t time.Time) {
	l.mu.Lock()
	if t.After(l.next) {
		l.next = t
	}
	l.mu.Unlock()
}

func (l *limiter) wait(ctx context.Context) error {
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
