//go:build integration

package integration

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"job-scraper/internal/app"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUnreachablePortalFailsRun points jobsch at a portal that refuses every connection:
// no search page can be fetched, so the run must fail ("scrape failed") instead of
// completing with 0 jobs. Two pages stay below the abort after consecutive failures.
func TestUnreachablePortalFailsRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// A closed server: its address refuses connections, like a portal that is down.
	portal := httptest.NewServer(http.NotFoundHandler())
	portal.Close()

	mongoURI := startMongo(ctx, t)
	apiPort, promPort := getFreePort(t), getFreePort(t)
	writeTestConfig(t, mongoURI, portal.URL, apiPort, promPort)
	t.Setenv("HTTP_CLIENT_BACKOFF_BASE", "10ms")

	application, err := app.New(ctx)
	require.NoError(t, err)
	runErr := make(chan error, 1)
	go func() { runErr <- application.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, application.Shutdown(context.Background()), "shutdown should be clean")
	})

	client := &http.Client{Timeout: 5 * time.Second}
	baseURL := fmt.Sprintf("http://localhost:%d", apiPort)
	eventually(t, 15*time.Second, 100*time.Millisecond, func() error {
		select {
		case err := <-runErr:
			return fmt.Errorf("application stopped: %w", err)
		default:
		}
		return getJSON(client, baseURL+"/health", nil)
	})

	// The metrics are process-wide: other tests of this package may have counted runs of
	// jobsch already, so only the increase is checked.
	const (
		pageErrors = `jobscraper_scraper_errors_total{error_type="scrape_page_error",scraper="jobsch"}`
		failedRuns = `jobscraper_scraper_run_duration_seconds_count{scraper="jobsch",status="failed"}`
	)
	before := scrapeMetrics(t, client, promPort)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/scrape/jobsch?pages=2", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusAccepted, resp.StatusCode)

	type runStatus struct {
		Name        string `json:"name"`
		Status      string `json:"status"`
		Error       string `json:"error"`
		TotalJobs   int    `json:"total_jobs"`
		Saved       int    `json:"saved"`
		FailedPages int    `json:"failed_pages"`
	}
	var final runStatus
	eventually(t, 30*time.Second, 200*time.Millisecond, func() error {
		var statuses []runStatus
		if err := getJSON(client, baseURL+"/api/v1/scrapers/status", &statuses); err != nil {
			return err
		}
		for _, st := range statuses {
			if st.Name == "jobsch" && st.Status != "Running" {
				final = st
				return nil
			}
		}
		return fmt.Errorf("jobsch run not finished: %+v", statuses)
	})
	assert.Equal(t, runStatus{Name: "jobsch", Status: "Failed", Error: "scrape failed", FailedPages: 2}, final)

	// Scraper metrics carry the config key as their scraper label, like the run metrics.
	after := scrapeMetrics(t, client, promPort)
	assert.Equal(t, 2.0, metricValue(t, after, pageErrors)-metricValue(t, before, pageErrors), pageErrors)
	assert.Equal(t, 1.0, metricValue(t, after, failedRuns)-metricValue(t, before, failedRuns), failedRuns)
	assert.NotContains(t, after, `scraper="Jobs.ch"`)
}

// scrapeMetrics returns the Prometheus text exposition of the app's metrics port.
func scrapeMetrics(t *testing.T, client *http.Client, promPort int) string {
	t.Helper()
	resp, err := client.Get(fmt.Sprintf("http://localhost:%d/metrics", promPort))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }() // a Close error on a client response body is not actionable
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return strings.TrimSpace(string(body))
}

// metricValue returns the value of series in the text exposition metrics; 0 if missing.
func metricValue(t *testing.T, metrics, series string) float64 {
	t.Helper()
	for _, line := range strings.Split(metrics, "\n") {
		if v, ok := strings.CutPrefix(line, series+" "); ok {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			require.NoError(t, err, line)
			return f
		}
	}
	return 0
}
