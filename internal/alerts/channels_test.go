package alerts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/config"
	"job-scraper/internal/httpx"
)

// fakeReceiver is an httptest server that records requests and answers with the
// statuses in order (then 200).
type fakeReceiver struct {
	*httptest.Server
	mu       sync.Mutex
	statuses []int
	requests []recorded
}

type recorded struct {
	header http.Header
	body   []byte
	path   string
}

func newFakeReceiver(t *testing.T, statuses ...int) *fakeReceiver {
	t.Helper()
	f := &fakeReceiver{statuses: statuses}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, recorded{header: r.Header.Clone(), body: body, path: r.URL.Path})
		status := http.StatusOK
		if len(f.statuses) > 0 {
			status, f.statuses = f.statuses[0], f.statuses[1:]
		}
		f.mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":"test"}`)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeReceiver) got() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recorded(nil), f.requests...)
}

// testClient is the alert client with fast retries.
func testClient() *httpx.Client {
	cfg := &config.Config{}
	cfg.Alerts.Timeout = 2 * time.Second
	cfg.Alerts.MaxAttempts = 3
	cfg.HTTPClient.UserAgent = "job-scraper-test/1.0"
	cfg.HTTPClient.BackoffBase = time.Millisecond
	cfg.HTTPClient.MaxRetryAfter = time.Second
	return NewHTTPClient(cfg)
}

func TestNtfyPublishesJSONWithBearerToken(t *testing.T) {
	rcv := newFakeReceiver(t)
	ch := &Ntfy{URL: rcv.URL, Topic: "jobs-x7Kq2", Token: "tk_test", Client: testClient()}
	msg := BuildMessage("go-zurich", jobsN(1), 10)
	if err := ch.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	reqs := rcv.got()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	r := reqs[0]
	if r.path != "/" {
		t.Errorf("path %q, want / (JSON publish to the base URL)", r.path)
	}
	for k, want := range map[string]string{
		"Authorization":   "Bearer tk_test",
		"Content-Type":    "application/json",
		"User-Agent":      "job-scraper-test/1.0",
		"Idempotency-Key": msg.IdempotencyKey(),
	} {
		if got := r.header.Get(k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	var body ntfyPublish
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Topic != "jobs-x7Kq2" || body.Title != "1 new job for go-zurich" ||
		body.Click != "https://portal.example/job/0" || !strings.Contains(body.Message, "Engineer 0") {
		t.Errorf("body = %+v", body)
	}
}

func TestNtfyWithoutTokenSendsNoAuthorization(t *testing.T) {
	rcv := newFakeReceiver(t)
	ch := &Ntfy{URL: rcv.URL, Topic: "t", Client: testClient()}
	if err := ch.Send(context.Background(), BuildMessage("p", jobsN(2), 10)); err != nil {
		t.Fatal(err)
	}
	r := rcv.got()[0]
	if r.header.Get("Authorization") != "" {
		t.Error("Authorization sent without a token")
	}
	var body ntfyPublish
	_ = json.Unmarshal(r.body, &body)
	if body.Click != "" {
		t.Errorf("click %q set for a message with several jobs", body.Click)
	}
}

func TestWebhookPostsJSONWithSecretHeader(t *testing.T) {
	rcv := newFakeReceiver(t)
	ch := &Webhook{URL: rcv.URL + "/hook", SecretHeader: "X-Job-Scraper-Secret", Secret: "s3cr3t-test", Client: testClient()}
	msg := BuildMessage("go-zurich", jobsN(3), 2)
	if err := ch.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	r := rcv.got()[0]
	if r.path != "/hook" || r.header.Get("X-Job-Scraper-Secret") != "s3cr3t-test" ||
		r.header.Get("Content-Type") != "application/json" || r.header.Get("Idempotency-Key") == "" {
		t.Errorf("path %q, headers %v", r.path, r.header)
	}
	var body webhookPayload
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Profile != "go-zurich" || body.Total != 3 || body.More != 1 || len(body.Jobs) != 2 || body.Test ||
		body.Jobs[0].Link != "https://portal.example/job/0" || body.Jobs[0].Salary == "" || body.Jobs[0].WorkModel != "hybrid" {
		t.Errorf("body = %+v", body)
	}
}

func TestWebhookWithoutSecretSendsNoSecretHeader(t *testing.T) {
	rcv := newFakeReceiver(t)
	ch := &Webhook{URL: rcv.URL, SecretHeader: "X-Job-Scraper-Secret", Client: testClient()}
	if err := ch.Send(context.Background(), BuildMessage("p", nil, 10)); err != nil {
		t.Fatal(err)
	}
	r := rcv.got()[0]
	if _, ok := r.header["X-Job-Scraper-Secret"]; ok {
		t.Error("secret header sent without a secret")
	}
	if !strings.Contains(string(r.body), `"jobs":[]`) {
		t.Errorf("no jobs should be an empty list: %s", r.body)
	}
}

func TestChannelsRetry5xx(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
		for _, ch := range channelsFor(t, status, status) {
			if err := ch.channel.Send(context.Background(), BuildMessage("p", jobsN(1), 10)); err != nil {
				t.Errorf("%s after two %d: %v, want success on the third attempt", ch.channel.Name(), status, err)
			}
			if n := len(ch.rcv.got()); n != 3 {
				t.Errorf("%s: %d attempts for %d, want 3", ch.channel.Name(), n, status)
			}
		}
	}
}

func TestChannelsGiveUpAfterMaxAttempts(t *testing.T) {
	for _, ch := range channelsFor(t, 500, 500, 500, 500) {
		err := ch.channel.Send(context.Background(), BuildMessage("p", jobsN(1), 10))
		if err == nil || !strings.Contains(err.Error(), "status 500 after 3 attempts") {
			t.Errorf("%s: err = %v", ch.channel.Name(), err)
		}
		if strings.Contains(err.Error(), ch.rcv.URL) {
			t.Errorf("%s: error contains the URL: %v", ch.channel.Name(), err)
		}
	}
}

func TestChannelsDoNotRetry4xx(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		for _, ch := range channelsFor(t, status) {
			err := ch.channel.Send(context.Background(), BuildMessage("p", jobsN(1), 10))
			if err == nil || !strings.Contains(err.Error(), "status") {
				t.Errorf("%s on %d: err = %v, want a status error", ch.channel.Name(), status, err)
			}
			if n := len(ch.rcv.got()); n != 1 {
				t.Errorf("%s: %d attempts for %d, want 1", ch.channel.Name(), n, status)
			}
		}
	}
}

func TestNetworkErrorDoesNotLeakURL(t *testing.T) {
	rcv := newFakeReceiver(t)
	target := rcv.URL + "/secret-path-token"
	rcv.Close()
	ch := &Webhook{URL: target, Client: testClient()}
	err := ch.Send(context.Background(), BuildMessage("p", nil, 10))
	if err == nil || strings.Contains(err.Error(), "secret-path-token") {
		t.Errorf("err = %v; want an error without the URL", err)
	}
}

type channelUnderTest struct {
	channel Channel
	rcv     *fakeReceiver
}

// channelsFor returns an ntfy and a webhook channel, each with its own receiver
// answering statuses.
func channelsFor(t *testing.T, statuses ...int) []channelUnderTest {
	t.Helper()
	n, w := newFakeReceiver(t, statuses...), newFakeReceiver(t, statuses...)
	return []channelUnderTest{
		{&Ntfy{URL: n.URL, Topic: "t", Client: testClient()}, n},
		{&Webhook{URL: w.URL, Client: testClient()}, w},
	}
}

func TestNewChannelsFromConfig(t *testing.T) {
	var a config.AlertsConfig
	if got := NewChannels(a, testClient()); len(got) != 0 {
		t.Errorf("no channel configured, got %d", len(got))
	}
	a.Ntfy = config.NtfyConfig{URL: "https://ntfy.example", Topic: "t"}
	a.Webhook = config.WebhookConfig{URL: "https://hooks.example/x"}
	got := NewChannels(a, testClient())
	if len(got) != 2 || got[0].Name() != ChannelNtfy || got[1].Name() != ChannelWebhook {
		t.Errorf("channels = %v", got)
	}
}
