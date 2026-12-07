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

// testConfig has fast retries.
func testConfig(timeout time.Duration) *config.Config {
	cfg := &config.Config{}
	cfg.Alerts.Timeout = timeout
	cfg.Alerts.MaxAttempts = 3
	cfg.HTTPClient.UserAgent = "job-scraper-test/1.0"
	cfg.HTTPClient.BackoffBase = time.Millisecond
	cfg.HTTPClient.MaxRetryAfter = time.Second
	return cfg
}

// testClient is the alert client of channel with fast retries.
func testClient(channel string) *httpx.Client {
	return NewHTTPClient(testConfig(2*time.Second), channel)
}

func TestNtfyPublishesJSONWithBearerToken(t *testing.T) {
	rcv := newFakeReceiver(t)
	ch := &Ntfy{URL: rcv.URL, Topic: "jobs-x7Kq2", Token: "tk_test", Client: testClient(ChannelNtfy)}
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
	ch := &Ntfy{URL: rcv.URL, Topic: "t", Client: testClient(ChannelNtfy)}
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
	ch := &Webhook{URL: rcv.URL + "/hook", SecretHeader: "X-Job-Scraper-Secret", Secret: "s3cr3t-test", Client: testClient(ChannelNtfy)}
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
	ch := &Webhook{URL: rcv.URL, SecretHeader: "X-Job-Scraper-Secret", Client: testClient(ChannelNtfy)}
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

func TestChannelRetries(t *testing.T) {
	tests := []struct {
		channel  string
		statuses []int
		attempts int
		ok       bool
		errText  string
	}{
		{ChannelWebhook, []int{500, 500}, 3, true, ""},
		{ChannelWebhook, []int{502, 503}, 3, true, ""},
		{ChannelWebhook, []int{429}, 2, true, ""},
		{ChannelWebhook, []int{500, 500, 500, 500}, 3, false, "status 500 after 3 attempts"},
		{ChannelNtfy, []int{503, 503}, 3, true, ""},
		{ChannelNtfy, []int{429}, 2, true, ""},
		{ChannelNtfy, []int{503, 503, 503, 503}, 3, false, "status 503 after 3 attempts"},
		// ntfy may have published already: no retry, no double push.
		{ChannelNtfy, []int{500}, 1, false, "status 500"},
		{ChannelNtfy, []int{502}, 1, false, "status 502"},
		{ChannelNtfy, []int{504}, 1, false, "status 504"},
	}
	for _, tt := range tests {
		ch, rcv := channelFor(t, tt.channel, testClient(tt.channel), tt.statuses...)
		err := ch.Send(context.Background(), BuildMessage("p", jobsN(1), 10))
		if (err == nil) != tt.ok || (err != nil && !strings.Contains(err.Error(), tt.errText)) {
			t.Errorf("%s %v: err = %v, want ok=%v %q", tt.channel, tt.statuses, err, tt.ok, tt.errText)
		}
		if n := len(rcv.got()); n != tt.attempts {
			t.Errorf("%s %v: %d attempts, want %d", tt.channel, tt.statuses, n, tt.attempts)
		}
		if err != nil && strings.Contains(err.Error(), rcv.URL) {
			t.Errorf("%s: error contains the URL: %v", tt.channel, err)
		}
	}
}

func TestChannelsDoNotRetry4xx(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		for _, name := range []string{ChannelNtfy, ChannelWebhook} {
			ch, rcv := channelFor(t, name, testClient(name), status)
			err := ch.Send(context.Background(), BuildMessage("p", jobsN(1), 10))
			if err == nil || !strings.Contains(err.Error(), "status") {
				t.Errorf("%s on %d: err = %v, want a status error", name, status, err)
			}
			if n := len(rcv.got()); n != 1 {
				t.Errorf("%s: %d attempts for %d, want 1", name, n, status)
			}
		}
	}
}

func TestTimeoutAfterSendingIsRetriedForWebhookOnly(t *testing.T) {
	for _, tt := range []struct {
		channel  string
		attempts int
	}{{ChannelNtfy, 1}, {ChannelWebhook, 3}} {
		var mu sync.Mutex
		calls := 0
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			calls++
			mu.Unlock()
			select { // answer only after the client gave up
			case <-release:
			case <-r.Context().Done():
			}
		}))
		ch, _ := channelFor(t, tt.channel, NewHTTPClient(testConfig(100*time.Millisecond), tt.channel))
		setURL(ch, srv.URL)
		err := ch.Send(context.Background(), BuildMessage("p", jobsN(1), 10))
		close(release)
		srv.Close()
		mu.Lock()
		got := calls
		mu.Unlock()
		if err == nil || got != tt.attempts {
			t.Errorf("%s: err %v after %d attempts, want an error after %d", tt.channel, err, got, tt.attempts)
		}
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	for _, name := range []string{ChannelNtfy, ChannelWebhook} {
		var hits int
		var mu sync.Mutex
		dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits++
			mu.Unlock()
		}))
		src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, dst.URL+"/elsewhere", http.StatusTemporaryRedirect)
		}))
		ch, _ := channelFor(t, name, testClient(name))
		setURL(ch, src.URL)
		err := ch.Send(context.Background(), BuildMessage("p", jobsN(1), 10))
		src.Close()
		dst.Close()
		if err == nil || !strings.Contains(err.Error(), "redirect not followed") || strings.Contains(err.Error(), dst.URL) {
			t.Errorf("%s: err = %v; want a redirect error without the target", name, err)
		}
		if hits != 0 {
			t.Errorf("%s: redirect target was called", name)
		}
	}
}

func TestNtfyClickOnlyForWebLinks(t *testing.T) {
	for link, want := range map[string]bool{
		"https://portal.example/job/1": true, "http://portal.example/job/1": true,
		"javascript:alert(1)": false, "file:///etc/passwd": false, "/relative": false,
	} {
		rcv := newFakeReceiver(t)
		ch := &Ntfy{URL: rcv.URL, Topic: "t", Client: testClient(ChannelNtfy)}
		jobs := jobsN(1)
		jobs[0].Link = link
		if err := ch.Send(context.Background(), BuildMessage("p", jobs, 10)); err != nil {
			t.Fatal(err)
		}
		var body ntfyPublish
		_ = json.Unmarshal(rcv.got()[0].body, &body)
		if (body.Click != "") != want {
			t.Errorf("link %q: click %q, want set=%v", link, body.Click, want)
		}
	}
}

func TestNetworkErrorDoesNotLeakURL(t *testing.T) {
	rcv := newFakeReceiver(t)
	target := rcv.URL + "/secret-path-token"
	rcv.Close()
	ch := &Webhook{URL: target, Client: testClient(ChannelNtfy)}
	err := ch.Send(context.Background(), BuildMessage("p", nil, 10))
	if err == nil || strings.Contains(err.Error(), "secret-path-token") {
		t.Errorf("err = %v; want an error without the URL", err)
	}
}

// channelFor returns a channel of the given kind with client, sending to a new
// receiver that answers statuses.
func channelFor(t *testing.T, name string, client doer, statuses ...int) (Channel, *fakeReceiver) {
	t.Helper()
	rcv := newFakeReceiver(t, statuses...)
	if name == ChannelNtfy {
		return &Ntfy{URL: rcv.URL, Topic: "t", Client: client}, rcv
	}
	return &Webhook{URL: rcv.URL, Client: client}, rcv
}

func setURL(ch Channel, u string) {
	switch c := ch.(type) {
	case *Ntfy:
		c.URL = u
	case *Webhook:
		c.URL = u
	}
}

func TestNewChannelsFromConfig(t *testing.T) {
	cfg := testConfig(time.Second)
	if got := NewChannels(cfg); len(got) != 0 {
		t.Errorf("no channel configured, got %d", len(got))
	}
	cfg.Alerts.Ntfy = config.NtfyConfig{URL: "https://ntfy.example", Topic: "t"}
	cfg.Alerts.Webhook = config.WebhookConfig{URL: "https://hooks.example/x"}
	got := NewChannels(cfg)
	if len(got) != 2 || got[0].Name() != ChannelNtfy || got[1].Name() != ChannelWebhook {
		t.Errorf("channels = %v", got)
	}
}
