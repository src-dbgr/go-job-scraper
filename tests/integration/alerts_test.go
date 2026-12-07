//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/alerts"
	"job-scraper/internal/app"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// alertReceiver fakes an ntfy server or a webhook receiver: it records every request
// and answers with status. No real notification service is contacted.
type alertReceiver struct {
	*httptest.Server
	mu       sync.Mutex
	requests []alertRequest
}

type alertRequest struct {
	header http.Header
	body   map[string]any
}

func newAlertReceiver(t *testing.T, status int) *alertReceiver {
	t.Helper()
	f := &alertReceiver{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.requests = append(f.requests, alertRequest{header: r.Header.Clone(), body: body})
		f.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *alertReceiver) got() []alertRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]alertRequest(nil), f.requests...)
}

// TestJobAlerts runs two app instances on one database: the first reports the new jobs
// to ntfy (the failing webhook does not fail the run), the second, after a restart,
// does not report the same jobs again although they are saved anew.
func TestJobAlerts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	upstream := newFakeUpstream(t)
	mongoURI := startMongo(ctx, t)
	ntfy := newAlertReceiver(t, http.StatusOK)
	hook := newAlertReceiver(t, http.StatusInternalServerError)

	alertsYAML := fmt.Sprintf(`alerts:
  max_attempts: 2
  timeout: 2s
  ntfy:
    url: %q
    topic: jobs-it-test
  webhook:
    url: %q
  profiles:
    - name: go-dev
      mustSkills: [golang]
    - name: it-all
      categories: [SOFTWARE_DEVELOPER, DEVOPS_ENGINEER, DATA_SCIENTIST]
    - name: nobody
      locations: [Lugano]
`, ntfy.URL, hook.URL+"/hook")
	for _, name := range []string{"ALERTS_NTFY_URL", "ALERTS_NTFY_TOPIC", "ALERTS_WEBHOOK_URL", "ALERTS_MAX_ATTEMPTS", "ALERTS_TIMEOUT"} {
		t.Setenv(name, "")
	}
	t.Setenv("ALERTS_NTFY_TOKEN", "tk_integration_test")
	t.Setenv("ALERTS_WEBHOOK_SECRET", "hook_integration_test")
	t.Setenv("HTTP_CLIENT_BACKOFF_BASE", "10ms")

	client := &http.Client{Timeout: 5 * time.Second}

	// startApp starts an instance and returns its API base URL and the func that shuts
	// it down (which waits for the alerts of finished runs).
	startApp := func() (apiURL string, stop func()) {
		appCtx, appCancel := context.WithCancel(ctx)
		apiPort, promPort := getFreePort(t), getFreePort(t)
		writeTestConfig(t, mongoURI, upstream.URL, apiPort, promPort, alertsYAML)
		application, err := app.New(appCtx)
		require.NoError(t, err)
		runErr := make(chan error, 1)
		go func() { runErr <- application.Run(appCtx) }()
		apiURL = fmt.Sprintf("http://localhost:%d", apiPort)
		eventually(t, 15*time.Second, 100*time.Millisecond, func() error {
			select {
			case err := <-runErr:
				return fmt.Errorf("application stopped: %w", err)
			default:
			}
			return getJSON(client, apiURL+"/health", nil)
		})
		stopped := false
		stop = func() {
			if stopped {
				return
			}
			stopped = true
			appCancel()
			assert.NoError(t, application.Shutdown(context.Background()))
		}
		t.Cleanup(stop)
		return apiURL, stop
	}

	// First instance: the run saves the three IT jobs and reports them.
	// The unique index of the first version (without channel) is dropped at startup.
	mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
	require.NoError(t, err)
	t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
	db := mc.Database("jobsdb_test")
	_, err = db.Collection("alerts_sent").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "profile", Value: 1}, {Key: "url", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("uniq_profile_url"),
	})
	require.NoError(t, err)

	apiURL, stop := startApp()
	started := time.Now()
	startScrape(ctx, t, client, apiURL)
	waitForRunEnd(t, client, apiURL, started)

	var statuses []struct{ Name, Status, Error string }
	require.NoError(t, getJSON(client, apiURL+"/api/v1/scrapers/status", &statuses))
	require.Len(t, statuses, 1)
	assert.Equal(t, "CompletedWithErrors", statuses[0].Status, "same end state as without alerts (one broken job)")
	assert.Equal(t, "partial failure", statuses[0].Error, "the failing webhook is no run error")

	eventually(t, 15*time.Second, 100*time.Millisecond, func() error {
		if n := len(ntfy.got()); n < 2 {
			return fmt.Errorf("%d ntfy messages so far", n)
		}
		return nil
	})
	stop() // waits for the alerts of the run

	byProfile := map[string]alertRequest{}
	for _, r := range ntfy.got() {
		assert.Equal(t, "Bearer tk_integration_test", r.header.Get("Authorization"))
		assert.Equal(t, "jobs-it-test", r.body["topic"])
		title, _ := r.body["title"].(string)
		switch {
		case strings.HasSuffix(title, "go-dev"):
			byProfile["go-dev"] = r
		case strings.HasSuffix(title, "it-all"):
			byProfile["it-all"] = r
		default:
			t.Errorf("unexpected ntfy message %q", title)
		}
	}
	require.Len(t, ntfy.got(), 2, "one message per matching profile, none for nobody")
	assert.Equal(t, "1 new job for go-dev", byProfile["go-dev"].body["title"])
	assert.Contains(t, byProfile["go-dev"].body["message"], "Software Engineer – Tech Corp, Zürich")
	assert.Contains(t, byProfile["go-dev"].body["click"], "/de/stellenangebote/detail/dev-1/")
	assert.Equal(t, "3 new jobs for it-all", byProfile["it-all"].body["title"])

	// The webhook answered 500: two attempts per message, then given up and counted.
	hookRequests := hook.got()
	assert.Len(t, hookRequests, 4, "2 profiles x 2 attempts")
	for _, r := range hookRequests {
		assert.Equal(t, "hook_integration_test", r.header.Get("X-Job-Scraper-Secret"))
	}

	sent, err := db.Collection("alerts_sent").CountDocuments(ctx, bson.D{})
	require.NoError(t, err)
	assert.Equal(t, int64(4), sent, "ntfy: go-dev 1 job, it-all 3 jobs; the failed webhook's records are released")
	webhookRecords, err := db.Collection("alerts_sent").CountDocuments(ctx, bson.D{{Key: "channel", Value: "webhook"}})
	require.NoError(t, err)
	assert.Zero(t, webhookRecords)
	assertTTLIndex(ctx, t, db)

	// The CLI: a dry run lists the stored matches and sends nothing; without it, one
	// test message goes to each channel and nothing is recorded.
	var out strings.Builder
	require.NoError(t, app.RunAlertTest(ctx, alerts.TestOptions{Profile: "go-dev", Days: 7, DryRun: true}, &out))
	assert.Contains(t, out.String(), "Profile go-dev: 1 of 3 jobs first seen since")
	assert.Contains(t, out.String(), "- Software Engineer – Tech Corp, Zürich")
	assert.Len(t, ntfy.got(), 2, "dry run sent nothing")
	out.Reset()
	err = app.RunAlertTest(ctx, alerts.TestOptions{Profile: "it-all", Days: 7}, &out)
	require.Error(t, err, "the webhook fails")
	assert.Contains(t, err.Error(), "webhook: status 500")
	require.Len(t, ntfy.got(), 3, "the test message reached ntfy")
	assert.Equal(t, "[Test] 3 new jobs for it-all", ntfy.got()[2].body["title"])
	sent, err = db.Collection("alerts_sent").CountDocuments(ctx, bson.D{})
	require.NoError(t, err)
	assert.Equal(t, int64(4), sent, "a test message is not recorded")
	hookBefore := len(hook.got())

	// Second instance on the same database, after the stored jobs were dropped: the
	// run saves the same jobs again as new, but they were reported already.
	_, err = db.Collection("jobs").DeleteMany(ctx, bson.D{})
	require.NoError(t, err)
	apiURL, stop = startApp()
	started = time.Now()
	startScrape(ctx, t, client, apiURL)
	waitForRunEnd(t, client, apiURL, started)
	stop()

	saved, err := db.Collection("jobs").CountDocuments(ctx, bson.D{})
	require.NoError(t, err)
	assert.Equal(t, int64(len(fakeJobs)), saved, "the second run saved the jobs again")
	assert.Len(t, ntfy.got(), 3, "no second alert for jobs already reported")
	// The webhook never delivered them, so its records were released: the jobs saved
	// anew are new for it and tried again (2 profiles x 2 attempts).
	assert.Len(t, hook.got(), hookBefore+4, "the failed channel is tried again for jobs saved anew")
}

// assertTTLIndex checks that alerts_sent expires its records after 90 days.
func assertTTLIndex(ctx context.Context, t *testing.T, db *mongo.Database) {
	t.Helper()
	cur, err := db.Collection("alerts_sent").Indexes().List(ctx)
	require.NoError(t, err)
	var indexes []bson.M
	require.NoError(t, cur.All(ctx, &indexes))
	found := false
	names := map[any]bool{}
	for _, idx := range indexes {
		names[idx["name"]] = true
		if idx["name"] == "sent_at_ttl" {
			found = true
			assert.EqualValues(t, 90*24*3600, idx["expireAfterSeconds"])
		}
	}
	assert.True(t, found, "TTL index sent_at_ttl missing: %v", indexes)
	assert.True(t, names["uniq_profile_channel_url"], "unique index per channel missing: %v", indexes)
	assert.False(t, names["uniq_profile_url"], "old unique index not dropped: %v", indexes)
}
