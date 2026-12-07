//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
}
