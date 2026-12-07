package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"job-scraper/internal/config"
	"job-scraper/internal/httpx"
)

// Channel delivers alert messages.
type Channel interface {
	// Name is the channel label of the metrics and logs (ntfy, webhook).
	Name() string
	Send(ctx context.Context, msg Message) error
}

// Channel names.
const (
	ChannelNtfy    = "ntfy"
	ChannelWebhook = "webhook"
)

// doer sends HTTP requests; *httpx.Client in production.
type doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// NewHTTPClient builds the client of one alert channel: its own timeout and attempts
// (alerts.timeout, alerts.max_attempts), the User-Agent and backoff of http_client, no
// redirects followed and no URL path or query in logs and errors (it may carry a
// secret). POSTs are retried because every request carries an Idempotency-Key.
//
// What is retried depends on the channel. A webhook receiver can drop a duplicate by
// its Idempotency-Key, so network errors, 429 and every 5xx are retried. ntfy ignores
// the key, so a retry after the request reached it may push the message twice: only
// connection errors before sending, 429 and 503 are retried.
func NewHTTPClient(cfg *config.Config, channel string) *httpx.Client {
	opts := httpx.Options{
		Timeout:       cfg.Alerts.Timeout,
		UserAgent:     cfg.HTTPClient.UserAgent,
		MaxAttempts:   cfg.Alerts.MaxAttempts,
		BackoffBase:   cfg.HTTPClient.BackoffBase,
		MaxRetryAfter: cfg.HTTPClient.MaxRetryAfter,
		Name:          "alerts-" + channel,
		RedactURL:     true,
		NoRedirects:   true,
		RetryStatus: func(code int) bool {
			return code == http.StatusTooManyRequests || (code >= 500 && code <= 599)
		},
	}
	if channel == ChannelNtfy {
		opts.RetryStatus = func(code int) bool {
			return code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable
		}
		opts.RetryError = httpx.SentNothing
	}
	return httpx.New(opts)
}

// NewChannels returns the configured channels (none if alerts.ntfy.topic and
// alerts.webhook.url are empty), each with its own client (see NewHTTPClient).
func NewChannels(cfg *config.Config) []Channel {
	a := cfg.Alerts
	var out []Channel
	if a.Ntfy.Topic != "" {
		out = append(out, &Ntfy{URL: a.Ntfy.URL, Topic: a.Ntfy.Topic, Token: a.Ntfy.Token,
			Client: NewHTTPClient(cfg, ChannelNtfy)})
	}
	if a.Webhook.URL != "" {
		out = append(out, &Webhook{URL: a.Webhook.URL, SecretHeader: a.Webhook.SecretHeader, Secret: a.Webhook.Secret,
			Client: NewHTTPClient(cfg, ChannelWebhook)})
	}
	return out
}

// Ntfy publishes to an ntfy server with its JSON API (POST to the server's base URL,
// topic in the body), optionally with a Bearer token.
type Ntfy struct {
	URL    string // base URL, e.g. https://ntfy.sh
	Topic  string
	Token  string
	Client doer
}

// Name implements Channel.
func (n *Ntfy) Name() string { return ChannelNtfy }

// ntfyPublish is the body of an ntfy JSON publish request.
type ntfyPublish struct {
	Topic   string   `json:"topic"`
	Title   string   `json:"title"`
	Message string   `json:"message"`
	Tags    []string `json:"tags,omitempty"`
	Click   string   `json:"click,omitempty"`
}

// Send implements Channel.
func (n *Ntfy) Send(ctx context.Context, msg Message) error {
	body := ntfyPublish{
		Topic:   n.Topic,
		Title:   msg.Title(),
		Message: msg.Text(),
		Tags:    []string{"briefcase"},
	}
	if len(msg.Items) == 1 && msg.More == 0 && isWebLink(msg.Items[0].Link) {
		body.Click = msg.Items[0].Link // tapping the notification opens the posting
	}
	header := http.Header{}
	if n.Token != "" {
		header.Set("Authorization", "Bearer "+n.Token)
	}
	return postJSON(ctx, n.Client, n.URL, body, header, msg.IdempotencyKey())
}

// Webhook POSTs the message as JSON (see webhookPayload), optionally with a secret in
// a header of its own.
type Webhook struct {
	URL          string
	SecretHeader string
	Secret       string
	Client       doer
}

// Name implements Channel.
func (w *Webhook) Name() string { return ChannelWebhook }

// webhookPayload is the JSON body of a webhook request.
type webhookPayload struct {
	Profile string `json:"profile"`
	Title   string `json:"title"`
	Text    string `json:"text"`
	Total   int    `json:"total"`
	More    int    `json:"more"`
	Test    bool   `json:"test"`
	Jobs    []Item `json:"jobs"`
}

// Send implements Channel.
func (w *Webhook) Send(ctx context.Context, msg Message) error {
	jobs := msg.Items
	if jobs == nil {
		jobs = []Item{}
	}
	body := webhookPayload{
		Profile: msg.Profile,
		Title:   msg.Title(),
		Text:    msg.Text(),
		Total:   msg.Total(),
		More:    msg.More,
		Test:    msg.Test,
		Jobs:    jobs,
	}
	header := http.Header{}
	if w.Secret != "" {
		header.Set(w.SecretHeader, w.Secret)
	}
	return postJSON(ctx, w.Client, w.URL, body, header, msg.IdempotencyKey())
}

// isWebLink reports whether link is an absolute http(s) URL.
func isWebLink(link string) bool {
	u, err := url.Parse(link)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// maxErrorBody is how much of an error response is quoted in the error.
const maxErrorBody = 200

// postJSON POSTs body as JSON to target. Any status but 2xx is an error; retries are
// up to client (see NewHTTPClient). Errors never contain target: a webhook URL may
// carry a secret.
func postJSON(ctx context.Context, client doer, target string, body any, header http.Header, idempotencyKey string) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode message: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(data))
	if err != nil {
		return errors.New("build request: invalid URL")
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Idempotency-Key", idempotencyKey)

	resp, err := client.Do(req)
	if err != nil {
		return redact(err)
	}
	defer func() { _ = resp.Body.Close() }() // a Close error on a client response body is not actionable
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 && resp.StatusCode <= 399 {
		return fmt.Errorf("status %d: redirect not followed; configure the final URL", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return nil
}

// redact drops the request URL from err.
func redact(err error) error {
	var status *httpx.StatusError
	if errors.As(err, &status) {
		return fmt.Errorf("status %d after %d attempts", status.StatusCode, status.Attempts)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s request: %w", ue.Op, ue.Err)
	}
	return err
}
