//go:build integration

// Package integration runs the whole application against a MongoDB testcontainer and a local
// httptest server that fakes both the JobCloud portal API and the LLM endpoint. No real portal
// or LLM is contacted. Run with `make test-integration` (needs Docker).
package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"job-scraper/internal/app"
	"job-scraper/internal/lease"
	"job-scraper/internal/maintenance"
	"job-scraper/internal/models"
	"job-scraper/internal/storage/mongodb"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// fakeJob describes one posting served by the fake portal and the LLM answer for it.
type fakeJob struct {
	id       string
	company  string
	detail   map[string]interface{}
	category string
	llmReply string
}

var fakeJobs = []fakeJob{
	{
		id:      "dev-1",
		company: "Tech Corp",
		detail: map[string]interface{}{
			"title":       "Software Engineer",
			"company":     "Tech Corp",
			"description": "Looking for a senior engineer with strong backend experience...",
			"location":    "Zürich",
		},
		category: "SOFTWARE_DEVELOPER",
		llmReply: `{
			"title": "Software Engineer",
			"company": "Tech Corp",
			"description": "Backend engineering position",
			"location": "Zürich",
			"employmentType": "Full-time",
			"postingDate": "2024-10-22T00:00:00Z",
			"expirationDate": "2024-11-22T00:00:00Z",
			"isActive": true,
			"jobCategories": ["SOFTWARE_DEVELOPER"],
			"mustSkills": ["Go", "Java", "Microservices"],
			"optionalSkills": ["Kubernetes", "AWS"],
			"salary": "120000-160000 CHF",
			"yearsOfExperience": 5,
			"educationLevel": "Master's",
			"benefits": ["Health Insurance", "Remote Work"],
			"companySize": 500,
			"workCulture": "Agile",
			"remote": true,
			"languages": ["English", "German"]
		}`,
	},
	{
		id:      "dev-2",
		company: "Cloud Systems AG",
		detail: map[string]interface{}{
			"title":       "DevOps Engineer",
			"company":     "Cloud Systems AG",
			"description": "DevOps position with focus on Kubernetes...",
			"location":    "Bern",
		},
		category: "DEVOPS_ENGINEER",
		llmReply: `{
			"title": "DevOps Engineer",
			"company": "Cloud Systems AG",
			"description": "DevOps position",
			"location": "Bern",
			"employmentType": "Full-time",
			"postingDate": "2024-10-22T00:00:00Z",
			"expirationDate": "2024-11-22T00:00:00Z",
			"isActive": true,
			"jobCategories": ["DEVOPS_ENGINEER"],
			"mustSkills": ["Kubernetes", "Docker", "Jenkins"],
			"optionalSkills": ["Terraform", "AWS"],
			"salary": "110000-150000 CHF",
			"yearsOfExperience": 3,
			"educationLevel": "Bachelor's",
			"benefits": ["Flexible Hours"],
			"companySize": 200,
			"workCulture": "DevOps",
			"remote": true,
			"languages": ["English", "German"]
		}`,
	},
	{
		id:      "data-1",
		company: "AI Solutions GmbH",
		detail: map[string]interface{}{
			"title":       "Data Scientist",
			"company":     "AI Solutions GmbH",
			"description": "Data Science position with focus on ML...",
			"location":    "Basel",
		},
		category: "DATA_SCIENTIST",
		llmReply: `{
			"title": "Data Scientist",
			"company": "AI Solutions GmbH",
			"description": "Data Science position",
			"location": "Basel",
			"employmentType": "80-100%",
			"postingDate": "2024-10-22T00:00:00Z",
			"expirationDate": "2024-11-22T00:00:00Z",
			"isActive": true,
			"jobCategories": ["DATA_SCIENTIST"],
			"mustSkills": ["Python", "Machine Learning", "Deep Learning"],
			"optionalSkills": ["TensorFlow", "PyTorch"],
			"salary": "115000-155000 CHF",
			"yearsOfExperience": 4,
			"educationLevel": "PhD",
			"benefits": ["Research Budget"],
			"companySize": 100,
			"workCulture": "Research-Driven",
			"remote": false,
			"languages": ["English", "German"]
		}`,
	},
}

// nonITJobs are listed by the fake portal as well, but the LLM skips them with the
// {"relevant": false} the prompt asks for. They count as skipped_non_it, not as failed,
// and are not stored.
var nonITJobs = []fakeJob{
	{
		id:      "cook-1",
		company: "Restaurant Sonne",
		detail: map[string]interface{}{
			"title":       "Koch/Köchin EFZ",
			"company":     "Restaurant Sonne",
			"description": "Wir suchen eine Köchin für unsere Brasserie...",
			"location":    "Luzern",
		},
		llmReply: `{"relevant": false}`,
	},
}

// brokenJobs are listed by the fake portal, but the LLM answers without a title and
// without the relevant flag: an unusable result, counted as failed and not stored.
var brokenJobs = []fakeJob{
	{
		id:      "care-1",
		company: "Pflegeheim Abendrot",
		detail: map[string]interface{}{
			"title":       "Pflegefachperson HF",
			"company":     "Pflegeheim Abendrot",
			"description": "Pflege und Betreuung unserer Bewohnerinnen...",
			"location":    "Aarau",
		},
		llmReply: `{"title": ""}`,
	},
}

// portalJobs are all postings the fake portal lists.
func portalJobs() []fakeJob {
	return append(append(append([]fakeJob(nil), fakeJobs...), nonITJobs...), brokenJobs...)
}

// fakeUpstream is an httptest server standing in for the JobCloud API and the LLM.
type fakeUpstream struct {
	*httptest.Server

	mu         sync.Mutex
	unexpected []string
	// replies replaces the LLM answer for a company (see setLLMReply).
	replies map[string]string

	portalRequests atomic.Int64 // search and detail requests
	llmRequests    atomic.Int64
	// detailRequests and llmJobs count the detail fetches per job ID and the LLM
	// requests per company.
	detailRequests map[string]int
	llmJobs        map[string]int
	// detailReplies answers detail requests of job IDs that are not portal jobs (see
	// setDetailReply).
	detailReplies map[string]detailReply
}

// detailReply is the status and JSON body the fake portal answers for a job ID.
type detailReply struct {
	status int
	body   string
}

// setDetailReply makes the fake portal answer detail requests for id with status and
// body, e.g. 404 or 410 for a job that is no longer listed.
func (f *fakeUpstream) setDetailReply(id string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.detailReplies == nil {
		f.detailReplies = map[string]detailReply{}
	}
	f.detailReplies[id] = detailReply{status: status, body: body}
}

func (f *fakeUpstream) detailReply(id string) (detailReply, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.detailReplies[id]
	return r, ok
}

// requestCounts returns the detail fetches of job id and the LLM requests for company.
func (f *fakeUpstream) requestCounts(id, company string) (details, llm int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.detailRequests[id], f.llmJobs[company]
}

func (f *fakeUpstream) countRequest(m *map[string]int, key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if *m == nil {
		*m = map[string]int{}
	}
	(*m)[key]++
}

// setLLMReply makes the fake LLM answer reply for postings of company from now on, as a
// new model or prompt would.
func (f *fakeUpstream) setLLMReply(company, reply string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.replies == nil {
		f.replies = map[string]string{}
	}
	f.replies[company] = reply
}

func (f *fakeUpstream) llmReply(j fakeJob) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.replies[j.company]; ok {
		return r
	}
	return j.llmReply
}

func (f *fakeUpstream) recordUnexpected(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unexpected = append(f.unexpected, r.Method+" "+r.URL.String())
}

func (f *fakeUpstream) unexpectedRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.unexpected...)
}

func newFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	f := &fakeUpstream{}
	mux := http.NewServeMux()

	// Search: page 1 lists all fake jobs, later pages are empty (end of results).
	mux.HandleFunc("/api/v1/public/search", func(w http.ResponseWriter, r *http.Request) {
		f.portalRequests.Add(1)
		docs := []map[string]interface{}{}
		if r.URL.Query().Get("page") == "1" {
			for _, j := range portalJobs() {
				docs = append(docs, map[string]interface{}{"job_id": j.id, "title": j.detail["title"]})
			}
		}
		writeJSON(w, map[string]interface{}{"documents": docs, "num_pages": 1})
	})

	// Job detail by ID.
	mux.HandleFunc("/api/v1/public/search/job/", func(w http.ResponseWriter, r *http.Request) {
		f.portalRequests.Add(1)
		id := path.Base(r.URL.Path)
		f.countRequest(&f.detailRequests, id)
		for _, j := range portalJobs() {
			if j.id == id {
				writeJSON(w, j.detail)
				return
			}
		}
		if reply, ok := f.detailReply(id); ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(reply.status)
			_, _ = io.WriteString(w, reply.body)
			return
		}
		f.recordUnexpected(r)
		http.NotFound(w, r)
	})

	// OpenAI-compatible chat completions; the answer is chosen by the company in the prompt.
	mux.HandleFunc("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		f.llmRequests.Add(1)
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) == 0 {
			f.recordUnexpected(r)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}

		prompt := body.Messages[0].Content
		if !strings.Contains(prompt, `{"relevant": false}`) {
			f.recordUnexpected(r) // the shipped prompt asks for the explicit skip reply
		}
		for _, j := range portalJobs() {
			if strings.Contains(prompt, j.company) {
				f.countRequest(&f.llmJobs, j.company)
				writeJSON(w, map[string]interface{}{
					"choices": []map[string]interface{}{
						{"message": map[string]interface{}{"content": f.llmReply(j)}},
					},
				})
				return
			}
		}
		f.recordUnexpected(r)
		http.Error(w, "unknown job in prompt", http.StatusBadRequest)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.recordUnexpected(r)
		http.NotFound(w, r)
	})

	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// getFreePort returns a free local TCP port.
func getFreePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "localhost:0")
	require.NoError(t, err, "failed to get free port")
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close(), "failed to release free port")
	return port
}

// eventually polls cond every interval until it returns nil or timeout expires; then it fails
// the test with the last error returned by cond.
func eventually(t *testing.T, timeout, interval time.Duration, cond func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		err := cond()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("condition not met within %s: %v", timeout, err)
		}
		time.Sleep(interval)
	}
}

func startMongo(ctx context.Context, t *testing.T) string {
	t.Helper()
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "mongo:7",
			ExposedPorts: []string{"27017/tcp"},
			WaitingFor:   wait.ForLog("Waiting for connections").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	require.NoError(t, err, "failed to start MongoDB container")
	t.Cleanup(func() {
		if err := container.Terminate(context.Background()); err != nil {
			t.Logf("failed to terminate MongoDB container: %v", err)
		}
	})

	host, err := container.Host(ctx)
	require.NoError(t, err)
	port, err := container.MappedPort(ctx, "27017")
	require.NoError(t, err)
	return fmt.Sprintf("mongodb://%s:%s", host, port.Port())
}

// writeTestConfig writes a config.yaml that only knows the fake jobsch portal and the fake LLM.
// The relevant environment variables are pinned as well, because viper's AutomaticEnv would
// otherwise let values from the developer's shell override the file.
func writeTestConfig(t *testing.T, mongoURI, upstreamURL string, apiPort, promPort int, extraYAML ...string) {
	t.Helper()
	t.Setenv("JOBSCRAPER_PROMPT_PATH", filepath.Join("..", "..", "prompts"))
	dir := t.TempDir()
	portalURL := upstreamURL + "/api/v1"
	llmURL := upstreamURL + "/chat/completions"

	cfg := fmt.Sprintf(`api:
  port: %[1]d
mongodb:
  uri: %[2]q
  database: jobsdb_test
processor:
  type: openai
scrape_run_timeout: 1m
scrape_failure_threshold: 0.2
scrape_failure_min_jobs: 1
scrapers:
  jobsch:
    base_url: %[3]q
    api_key: test-key
    default_pages: 5
    max_pages: 5
    schedule: "0 0 1 1 *"
logging:
  level: info
  file: %[4]q
prometheus:
  port: %[5]d
openai:
  api_key: test-key
  api_url: %[6]q
  model: test-model
  timeout: 10s
  temperature: 0
  max_tokens: 1024
  top_p: 1
`, apiPort, mongoURI, portalURL, filepath.Join(dir, "job_scraper.log"), promPort, llmURL)
	cfg += strings.Join(extraYAML, "\n")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600))

	t.Setenv("JOBSCRAPER_CONFIG_PATH", dir)
	t.Setenv("JOBSCRAPER_CONFIG_LOCAL", "") // no local override file in dir
	t.Setenv("API_PORT", fmt.Sprint(apiPort))
	t.Setenv("API_TOKEN", "") // the API stays open in this test
	t.Setenv("SCRAPE_RUN_TIMEOUT", "")
	t.Setenv("SCRAPE_FAILURE_THRESHOLD", "")
	t.Setenv("SCRAPE_FAILURE_MIN_JOBS", "")
	t.Setenv("MONGODB_URI", mongoURI)
	t.Setenv("MONGODB_DATABASE", "jobsdb_test")
	t.Setenv("PROCESSOR_TYPE", "openai")
	t.Setenv("PROMETHEUS_PORT", fmt.Sprint(promPort))
	t.Setenv("OPENAI_API_KEY", "test-key")
	t.Setenv("OPENAI_API_URL", llmURL)
	t.Setenv("SCRAPERS_JOBSCH_BASE_URL", portalURL)
	t.Setenv("SCRAPERS_JOBSCH_API_KEY", "test-key")
}

func getJSON(client *http.Client, url string, out interface{}) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // a Close error on a client response body is not actionable
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: status %d", url, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// startScrape starts a jobsch run of one page over the API.
func startScrape(ctx context.Context, t *testing.T, client *http.Client, baseURL string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/scrape/jobsch?pages=1", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusAccepted, resp.StatusCode, "scraping request should be accepted")
}

// waitForRunEnd waits until the jobsch run started after since has ended and returns
// its skipped_known count.
func waitForRunEnd(t *testing.T, client *http.Client, baseURL string, since time.Time) (skippedKnown int) {
	t.Helper()
	eventually(t, 30*time.Second, 200*time.Millisecond, func() error {
		var statuses []struct {
			Name         string    `json:"name"`
			Status       string    `json:"status"`
			StartedAt    time.Time `json:"started_at"`
			SkippedKnown int       `json:"skipped_known"`
		}
		if err := getJSON(client, baseURL+"/api/v1/scrapers/status", &statuses); err != nil {
			return err
		}
		for _, st := range statuses {
			if st.Name == "jobsch" && !st.StartedAt.Before(since.Truncate(time.Second)) && st.Status != "Running" {
				skippedKnown = st.SkippedKnown
				return nil
			}
		}
		return fmt.Errorf("jobsch run not finished: %+v", statuses)
	})
	return skippedKnown
}

func validateJobProperties(t *testing.T, job models.Job) {
	t.Helper()

	assert.NotEmpty(t, job.Title, "job title should not be empty")
	assert.NotEmpty(t, job.Company, "company should not be empty")
	assert.NotEmpty(t, job.Location, "location should not be empty")
	assert.NotEmpty(t, job.MustSkills, "must skills should not be empty")
	assert.NotEmpty(t, job.OptionalSkills, "optional skills should not be empty")
	assert.NotEmpty(t, job.EmploymentType, "employment type should not be empty")
	assert.NotEmpty(t, job.URL, "URL should not be empty")

	assert.False(t, job.PostingDate.IsZero(), "posting date should be set")
	assert.False(t, job.ExpirationDate.IsZero(), "expiration date should be set")
	assert.True(t, job.IsActive, "job should be active")

	if assert.NotEmpty(t, job.JobCategories, "job categories should not be empty") {
		assert.Contains(t, []string{"SOFTWARE_DEVELOPER", "DEVOPS_ENGINEER", "DATA_SCIENTIST"},
			job.JobCategories[0], "job category should be valid")
	}
}

func TestJobScraper(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	upstream := newFakeUpstream(t)
	mongoURI := startMongo(ctx, t)
	apiPort := getFreePort(t)
	promPort := getFreePort(t)
	writeTestConfig(t, mongoURI, upstream.URL, apiPort, promPort)

	application, err := app.New(ctx)
	require.NoError(t, err, "failed to initialize application")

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

	t.Run("Scraping Process", func(t *testing.T) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/scrape/jobsch?pages=1", nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusAccepted, resp.StatusCode, "scraping request should be accepted")

		// The run ends in the background; its final status stays on the status endpoint.
		// The skipped non-IT posting is no failure; the broken one is: 1 of 4 relevant
		// jobs failed, 25% > scrape_failure_threshold 0.2, so CompletedWithErrors.
		type runCounts struct {
			Jobs         int `json:"jobs"`
			TotalJobs    int `json:"total_jobs"`
			Saved        int `json:"saved"`
			SkippedKnown int `json:"skipped_known"`
			SkippedNonIT int `json:"skipped_non_it"`
			Failed       int `json:"failed"`
		}
		var final runCounts
		var finalError string
		eventually(t, 30*time.Second, 200*time.Millisecond, func() error {
			var statuses []struct {
				Name, Status, Error string
				runCounts
			}
			if err := getJSON(client, baseURL+"/api/v1/scrapers/status", &statuses); err != nil {
				return err
			}
			for _, st := range statuses {
				if st.Name != "jobsch" {
					continue
				}
				if st.Status != "Running" {
					if st.Status != "CompletedWithErrors" {
						return fmt.Errorf("jobsch status %q (error %q) %+v", st.Status, st.Error, st.runCounts)
					}
					final, finalError = st.runCounts, st.Error
					return nil
				}
				return fmt.Errorf("jobsch still running: %+v", st.runCounts)
			}
			return fmt.Errorf("no status for jobsch in %+v", statuses)
		})
		assert.Equal(t, runCounts{
			Jobs:         len(fakeJobs),
			TotalJobs:    len(fakeJobs) + len(nonITJobs) + len(brokenJobs),
			Saved:        len(fakeJobs),
			SkippedNonIT: len(nonITJobs),
			Failed:       len(brokenJobs),
		}, final)
		assert.Equal(t, "partial failure", finalError)

		var jobs []models.Job
		require.NoError(t, getJSON(client, baseURL+"/api/v1/jobs", &jobs))

		require.Len(t, jobs, len(fakeJobs), "every fake posting should be stored exactly once")
		for _, job := range jobs {
			t.Logf("job %q at %q: categories=%v must=%v", job.Title, job.Company, job.JobCategories, job.MustSkills)
			validateJobProperties(t, job)
			assert.True(t, strings.HasPrefix(job.URL, upstream.URL), "job URL %q should point to the fake portal", job.URL)
			id := path.Base(job.URL)
			assert.Equal(t, upstream.URL+"/de/stellenangebote/detail/"+id+"/", job.Link, "public posting link")
		}
		assert.Empty(t, upstream.unexpectedRequests(), "fake upstream got unexpected requests")
	})

	t.Run("Second Run Updates LastSeen", func(t *testing.T) {
		// The jobs saved by the first run carry firstSeen = lastSeen and their scraper.
		var first []models.Job
		require.NoError(t, getJSON(client, baseURL+"/api/v1/jobs", &first))
		require.Len(t, first, len(fakeJobs))
		firstByURL := map[string]models.Job{}
		for _, job := range first {
			require.NotNil(t, job.FirstSeen, "%s has no firstSeen", job.URL)
			require.NotNil(t, job.LastSeen, "%s has no lastSeen", job.URL)
			assert.Equal(t, *job.FirstSeen, *job.LastSeen)
			assert.WithinDuration(t, time.Now(), *job.FirstSeen, time.Minute)
			assert.Equal(t, "jobsch", job.Source)
			firstByURL[job.URL] = job
		}
		before := map[string][2]int{}
		for _, j := range fakeJobs {
			d, l := upstream.requestCounts(j.id, j.company)
			before[j.id] = [2]int{d, l}
		}

		// The search page lists the same jobs again: the known ones only get a new
		// lastSeen, without a detail fetch or an LLM call.
		time.Sleep(10 * time.Millisecond) // lastSeen must be measurably later
		started := time.Now()
		startScrape(ctx, t, client, baseURL)
		assert.Equal(t, len(fakeJobs), waitForRunEnd(t, client, baseURL, started))
		for _, j := range fakeJobs {
			d, l := upstream.requestCounts(j.id, j.company)
			assert.Equal(t, before[j.id], [2]int{d, l}, "%s: detail fetches/LLM requests changed in the second run", j.id)
		}

		var second []models.Job
		require.NoError(t, getJSON(client, baseURL+"/api/v1/jobs", &second))
		require.Len(t, second, len(fakeJobs), "no job is stored twice")
		for _, job := range second {
			prev := firstByURL[job.URL]
			require.NotNil(t, job.LastSeen)
			assert.Equal(t, *prev.FirstSeen, *job.FirstSeen, "%s: firstSeen stays", job.URL)
			assert.True(t, job.LastSeen.After(*prev.LastSeen), "%s: lastSeen %v not after %v", job.URL, job.LastSeen, prev.LastSeen)
			assert.False(t, job.LastSeen.Before(started.Truncate(time.Millisecond)), "%s: lastSeen %v before the second run", job.URL, job.LastSeen)
			assert.Equal(t, 1, job.LastSeenPage, "%s: found on search page 1", job.URL)
		}
		assert.Empty(t, upstream.unexpectedRequests())

		// Directly on MongoDB: an older sighting (a delayed write) changes neither
		// lastSeen nor lastSeenPage; a newer one moves both, page 0 removes the page.
		store, err := mongodb.NewClient(ctx, mongoURI, "jobsdb_test")
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close(context.Background()) })
		job := second[0]
		n, err := store.MarkJobsSeen(ctx, []string{job.URL, upstream.URL + "/not-stored"}, job.LastSeen.Add(-time.Hour), 4)
		require.NoError(t, err)
		assert.Equal(t, int64(1), n)
		got, err := store.GetJobByURL(ctx, job.URL)
		require.NoError(t, err)
		assert.True(t, got.LastSeen.Equal(*job.LastSeen))
		assert.Equal(t, 1, got.LastSeenPage, "an older sighting keeps the page")
		later := job.LastSeen.Add(time.Second)
		_, err = store.MarkJobsSeen(ctx, []string{job.URL}, later, 3)
		require.NoError(t, err)
		got, err = store.GetJobByURL(ctx, job.URL)
		require.NoError(t, err)
		assert.True(t, got.LastSeen.Equal(later))
		assert.Equal(t, 3, got.LastSeenPage)
		_, err = store.MarkJobsSeen(ctx, []string{job.URL}, later.Add(time.Second), 0)
		require.NoError(t, err)
		got, err = store.GetJobByURL(ctx, job.URL)
		require.NoError(t, err)
		assert.Equal(t, 0, got.LastSeenPage, "page 0 removes lastSeenPage")
		_, err = store.MarkJobsSeen(ctx, []string{job.URL}, later.Add(2*time.Second), 1)
		require.NoError(t, err)
	})

	t.Run("Job Sources", func(t *testing.T) {
		// Every saved job keeps its scraped detail data in job_sources (not in jobs), so
		// that it can be reprocessed without the portal; skipped and failed jobs do not.
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })

		cur, err := mc.Database("jobsdb_test").Collection("job_sources").Find(ctx, bson.D{})
		require.NoError(t, err)
		var sources []models.JobSource
		require.NoError(t, cur.All(ctx, &sources))
		require.Len(t, sources, len(fakeJobs), "one source record per saved job")

		byID := map[string]fakeJob{}
		for _, j := range fakeJobs {
			byID[j.id] = j
		}
		for _, src := range sources {
			id := path.Base(src.URL)
			fj, ok := byID[id]
			require.True(t, ok, "source for unsaved job %s", src.URL)
			want, err := json.Marshal(fj.detail)
			require.NoError(t, err)
			assert.JSONEq(t, string(want), src.Data, "source data of %s is the portal's detail JSON", id)
			assert.Equal(t, "jobsch", src.Source)
			assert.Equal(t, upstream.URL+"/de/stellenangebote/detail/"+id+"/", src.Link)
			assert.Len(t, src.Hash, 64)
			assert.WithinDuration(t, time.Now(), src.FetchedAt, time.Minute)
		}

		idx, err := mc.Database("jobsdb_test").Collection("job_sources").Indexes().ListSpecifications(ctx)
		require.NoError(t, err)
		unique := false
		for _, spec := range idx {
			if spec.Name == "uniq_url" && spec.Unique != nil && *spec.Unique {
				unique = true
			}
		}
		assert.True(t, unique, "job_sources has a unique index on url")

		// A record fetched again replaces the old one in full, even fields now empty.
		store, err := mongodb.NewClient(ctx, mongoURI, "jobsdb_test")
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close(context.Background()) })
		url := upstream.URL + "/upsert-test"
		require.NoError(t, store.SaveJobSource(ctx, models.JobSource{URL: url, Link: "https://example.test/old", Source: "jobsch", Data: "old"}))
		require.NoError(t, store.SaveJobSource(ctx, models.JobSource{URL: url, Source: "jobsch", Data: "new"}))
		var doc bson.M
		coll := mc.Database("jobsdb_test").Collection("job_sources")
		require.NoError(t, coll.FindOne(ctx, bson.M{"url": url}).Decode(&doc))
		assert.Equal(t, "new", doc["data"])
		assert.NotContains(t, doc, "link", "an empty link replaces the old one")
		n, err := coll.CountDocuments(ctx, bson.M{"url": url})
		require.NoError(t, err)
		assert.Equal(t, int64(1), n)
		_, err = coll.DeleteOne(ctx, bson.M{"url": url})
		require.NoError(t, err)
	})

	t.Run("Job List Pagination", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/api/v1/jobs?limit=1&sort=postingDate")
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, strconv.Itoa(len(fakeJobs)), resp.Header.Get("X-Total-Count"))

		var page []map[string]interface{}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&page))
		require.Len(t, page, 1, "limit=1 must be applied by MongoDB")
		assert.NotContains(t, page[0], "description", "the list omits the description field")

		bad, err := client.Get(baseURL + "/api/v1/jobs?limit=501")
		require.NoError(t, err)
		_ = bad.Body.Close()
		assert.Equal(t, http.StatusBadRequest, bad.StatusCode)
	})

	t.Run("Job Statistics", func(t *testing.T) {
		var stats []map[string]interface{}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/job-categories-counts", &stats))
		t.Logf("category counts: %+v", stats)

		counts := map[string]float64{}
		for _, s := range stats {
			if id, ok := s["_id"].(string); ok {
				counts[id], _ = s["count"].(float64)
			}
		}
		for _, j := range fakeJobs {
			assert.Equal(t, float64(1), counts[j.category], "count for category %s", j.category)
		}
	})

	t.Run("Unknown Company Size", func(t *testing.T) {
		// The LLM writes 0 when a posting does not state the size; such a job must count
		// as Unknown, not as Small. Inserted directly to keep the scrape fixtures unchanged.
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		_, err = mc.Database("jobsdb_test").Collection("jobs").InsertOne(ctx, bson.M{
			"title":             "Unknown Size Engineer",
			"company":           "Mystery AG",
			"url":               upstream.URL + "/unknown-size",
			"companySize":       0,
			"yearsOfExperience": 0,
			"jobCategories":     []string{"SOFTWARE_DEVELOPER"},
			"postingDate":       time.Date(2024, 10, 22, 0, 0, 0, 0, time.UTC),
		})
		require.NoError(t, err)

		var dist []struct {
			SizeCategory string  `json:"sizeCategory"`
			Count        int     `json:"count"`
			Percentage   float64 `json:"percentage"`
		}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/company-size-distribution", &dist))
		t.Logf("company size distribution: %+v", dist)
		got := map[string]int{}
		for _, d := range dist {
			got[d.SizeCategory] = d.Count
		}
		// fakeJobs: 500 (Large), 200 and 100 (Medium); the inserted job is Unknown.
		assert.Equal(t, map[string]int{"Large": 1, "Medium": 2, "Unknown": 1}, got)

		var small []map[string]interface{}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/companies-by-size/small", &small))
		assert.Empty(t, small, "companySize 0 must not count as a small company")

		var companies []map[string]interface{}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/companies-by-size", &companies))
		for _, c := range companies {
			if c["company"] == "Mystery AG" {
				assert.Nil(t, c["companySize"], "unknown size is reported as null")
			}
		}

		// The other pipelines that drop unknown values must still run on MongoDB.
		for _, path := range []string{
			"avg-experience-by-category",
			"skills-by-experience-level",
			"benefits-by-company-size",
			"job-categories-by-company-size",
			"avg-salary-by-education",
			"dev/cohort/senior/summary",
			"dev/cohort/dev/experience",
		} {
			assert.NoError(t, getJSON(client, baseURL+"/api/v1/stats/"+path, nil), path)
		}
	})

	t.Run("Normalize Command", func(t *testing.T) {
		// An old job (no source data, skills as an older model wrote them) is normalized
		// in place; the jobs stored by the scrape are normalized already.
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		jobs := mc.Database("jobsdb_test").Collection("jobs")
		res, err := jobs.InsertOne(ctx, bson.M{
			"title":          "Legacy Engineer",
			"company":        "Old Data AG",
			"url":            upstream.URL + "/legacy-1",
			"link":           "https://example.test/legacy-1",
			"mustSkills":     []string{"golang", "Deutsch"},
			"optionalSkills": []string{"GO", "k8s"},
			"languages":      []string{"English"},
			"benefits":       []string{"Gym", "gym"},
			"jobCategories":  []string{"SOFTWARE_DEVELOPER"},
			"employmentType": "Vollzeit",
			"remote":         true,
			"postingDate":    time.Date(2024, 10, 22, 0, 0, 0, 0, time.UTC),
		})
		require.NoError(t, err)
		// Without languages: the update condition must match a missing field.
		noLangs, err := jobs.InsertOne(ctx, bson.M{
			"title":       "Legacy Analyst",
			"url":         upstream.URL + "/legacy-2",
			"mustSkills":  []string{"SQL", "Deutsch"},
			"postingDate": time.Date(2024, 10, 22, 0, 0, 0, 0, time.UTC),
		})
		require.NoError(t, err)
		before := bson.M{}
		require.NoError(t, jobs.FindOne(ctx, bson.M{"_id": res.InsertedID}).Decode(&before))

		var out strings.Builder
		require.NoError(t, app.RunNormalize(ctx, maintenance.NormalizeOptions{DryRun: true, Examples: 5}, &out))
		t.Logf("dry run:\n%s", out.String())
		assert.Contains(t, out.String(), "2 would change")
		after := bson.M{}
		require.NoError(t, jobs.FindOne(ctx, bson.M{"_id": res.InsertedID}).Decode(&after))
		assert.Equal(t, before, after, "a dry run writes nothing")

		out.Reset()
		require.NoError(t, app.RunNormalize(ctx, maintenance.NormalizeOptions{}, &out))
		assert.Contains(t, out.String(), "2 changed, 2 updated, 0 changed concurrently, 0 failed")
		var got models.Job
		require.NoError(t, jobs.FindOne(ctx, bson.M{"_id": res.InsertedID}).Decode(&got))
		assert.Equal(t, []string{"Go"}, got.MustSkills)
		assert.Equal(t, []string{"Kubernetes"}, got.OptionalSkills)
		assert.ElementsMatch(t, []string{"English", "German"}, got.Languages)
		assert.Equal(t, []string{"Gym"}, got.Benefits)
		assert.Equal(t, "full-time", got.EmploymentType)
		assert.Equal(t, "Legacy Engineer", got.Title)
		assert.Equal(t, "https://example.test/legacy-1", got.Link)
		assert.Empty(t, got.WorkModel, "workModel is not guessed")
		assert.True(t, got.Remote)

		var analyst models.Job
		require.NoError(t, jobs.FindOne(ctx, bson.M{"_id": noLangs.InsertedID}).Decode(&analyst))
		assert.Equal(t, []string{"SQL"}, analyst.MustSkills)
		assert.Equal(t, []string{"German"}, analyst.Languages)

		out.Reset()
		require.NoError(t, app.RunNormalize(ctx, maintenance.NormalizeOptions{}, &out))
		assert.Contains(t, out.String(), "0 changed", "normalize is idempotent")

		_, err = jobs.DeleteMany(ctx, bson.M{"_id": bson.M{"$in": bson.A{res.InsertedID, noLangs.InsertedID}}})
		require.NoError(t, err)
	})

	t.Run("Structured Salary", func(t *testing.T) {
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		jobs := mc.Database("jobsdb_test").Collection("jobs")

		// The scrape parsed the salary text of the LLM result ("120000-160000 CHF").
		var scraped models.Job
		require.NoError(t, jobs.FindOne(ctx, bson.M{"company": "Tech Corp"}).Decode(&scraped))
		assert.Equal(t, 120000, scraped.SalaryMin)
		assert.Equal(t, 160000, scraped.SalaryMax)
		assert.Equal(t, "CHF", scraped.SalaryCurrency)
		assert.Equal(t, "year", scraped.SalaryPeriod)
		assert.Equal(t, "parsed", scraped.SalarySource)

		// normalize derives the structured salary of an old job from its text.
		posted := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
		legacy, err := jobs.InsertOne(ctx, bson.M{
			"title": "Legacy Go Dev", "company": "Alpha AG", "url": upstream.URL + "/salary-legacy", "location": "Lugano",
			"jobCategories": []string{"SOFTWARE_DEVELOPER"}, "yearsOfExperience": 4,
			"salary": "CHF 8'000 pro Monat x13", "postingDate": posted,
		})
		require.NoError(t, err)
		var out strings.Builder
		require.NoError(t, app.RunNormalize(ctx, maintenance.NormalizeOptions{}, &out))
		t.Logf("normalize:\n%s", out.String())
		assert.Contains(t, out.String(), "1 changed, 1 updated")
		var got models.Job
		require.NoError(t, jobs.FindOne(ctx, bson.M{"_id": legacy.InsertedID}).Decode(&got))
		assert.Equal(t, 104000, got.SalaryMin, "8'000 x 13")
		assert.Equal(t, 104000, got.SalaryMax)
		assert.Equal(t, "month", got.SalaryPeriod)
		assert.Equal(t, "parsed", got.SalarySource)

		// More jobs in Lugano: developers of three companies (Alpha twice), an open
		// range, an hourly rate, two DevOps jobs and an EUR salary.
		ids := []interface{}{legacy.InsertedID}
		insert := func(i int, category, company string, years, lo, hi int, currency, period string) {
			doc := bson.M{
				"title": fmt.Sprintf("Salary Job %d", i), "company": company, "url": fmt.Sprintf("%s/salary-%d", upstream.URL, i),
				"location": "6900 Lugano", "jobCategories": []string{category}, "yearsOfExperience": years,
				"salary": "stated", "salaryCurrency": currency, "salaryPeriod": period, "salarySource": "llm",
				"postingDate": posted.AddDate(0, 1, 0),
			}
			if lo > 0 {
				doc["salaryMin"] = lo
			}
			if hi > 0 {
				doc["salaryMax"] = hi
			}
			res, err := jobs.InsertOne(ctx, doc)
			require.NoError(t, err)
			ids = append(ids, res.InsertedID)
		}
		insert(1, "SOFTWARE_DEVELOPER", "Beta GmbH", 5, 90000, 110000, "CHF", "year")  // midpoint 100'000
		insert(2, "SOFTWARE_DEVELOPER", "Gamma SA", 6, 120000, 140000, "CHF", "year")  // 130'000
		insert(3, "SOFTWARE_DEVELOPER", "alpha ag", 2, 100000, 100000, "CHF", "year")  // 100'000, same company as the legacy job
		insert(4, "SOFTWARE_DEVELOPER", "Delta AG", 8, 95000, 0, "CHF", "year")        // open range: not in the bands
		insert(5, "DEVOPS_ENGINEER", "Epsilon AG", 3, 100000, 120000, "CHF", "year")   // DevOps: fewer than 5 jobs
		insert(6, "DEVOPS_ENGINEER", "Zeta AG", 3, 110000, 130000, "CHF", "year")      //
		insert(7, "SOFTWARE_DEVELOPER", "Eta GmbH", 5, 300000, 300000, "EUR", "year")  // never mixed with CHF
		insert(8, "SOFTWARE_DEVELOPER", "Beta GmbH", 7, 100000, 120000, "CHF", "year") // 110'000
		insert(9, "SOFTWARE_DEVELOPER", "Theta AG", 5, 104000, 104000, "CHF", "hour")  // hourly rate: coverage only
		t.Cleanup(func() { _, _ = jobs.DeleteMany(context.Background(), bson.M{"_id": bson.M{"$in": ids}}) })

		type band struct {
			Category  string `json:"category"`
			Count     int    `json:"count"`
			Companies int    `json:"companies"`
			P25       *int   `json:"p25"`
			Median    *int   `json:"median"`
			P75       *int   `json:"p75"`
		}
		var bands struct {
			band
			MinGroupSize     int    `json:"minGroupSize"`
			MinCompanies     int    `json:"minCompanies"`
			HiddenCategories int    `json:"hiddenCategories"`
			ByCategory       []band `json:"byCategory"`
		}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/salary-bands?location=lugano", &bands))
		t.Logf("salary bands: %+v", bands)
		assert.Equal(t, 7, bands.Count, "5 developer and 2 DevOps salary ranges in CHF per year or month")
		assert.Equal(t, 5, bands.Companies)
		require.Len(t, bands.ByCategory, 1, "DevOps has fewer than 5 jobs")
		dev := bands.ByCategory[0]
		assert.Equal(t, "SOFTWARE_DEVELOPER", dev.Category)
		assert.Equal(t, 5, dev.Count)
		assert.Equal(t, 3, dev.Companies, "Alpha AG and alpha ag are one company")
		// Midpoints 100'000, 100'000, 104'000, 110'000, 130'000.
		require.NotNil(t, dev.Median)
		assert.Equal(t, 104000, *dev.Median)
		assert.Equal(t, 100000, *dev.P25)
		assert.Equal(t, 110000, *dev.P75)
		assert.Equal(t, 1, bands.HiddenCategories)

		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/salary-bands?location=lugano&experienceMin=5&category=software_developer", &bands))
		assert.Equal(t, 3, bands.Count)
		assert.Nil(t, bands.Median, "fewer than 5 jobs: no percentiles")
		assert.Empty(t, bands.ByCategory)

		var coverage struct {
			Total                 int     `json:"total"`
			WithSalary            int     `json:"withSalary"`
			WithHourlyOrDailyRate int     `json:"withHourlyOrDailyRate"`
			Percentage            float64 `json:"percentage"`
			ByMonth               []struct {
				Month      string `json:"month"`
				Total      int    `json:"total"`
				WithSalary int    `json:"withSalary"`
			} `json:"byMonth"`
		}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/salary-coverage", &coverage))
		t.Logf("salary coverage: %+v", coverage)
		assert.GreaterOrEqual(t, coverage.WithSalary, 3+10, "the scraped jobs and the ten inserted ones")
		assert.Equal(t, 1, coverage.WithHourlyOrDailyRate)
		assert.Greater(t, coverage.Total, coverage.WithSalary, "the job without a salary counts in the total")
		months := map[string][2]int{}
		for _, m := range coverage.ByMonth {
			months[m.Month] = [2]int{m.Total, m.WithSalary}
		}
		assert.Equal(t, [2]int{1, 1}, months["2026-11"])
		assert.Equal(t, [2]int{9, 9}, months["2026-12"])
	})

	t.Run("Backfill Seen Command", func(t *testing.T) {
		// A job stored before firstSeen/lastSeen/source existed gets them from its
		// ObjectID time and its URL; the jobs of the scrape runs keep theirs.
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		jobs := mc.Database("jobsdb_test").Collection("jobs")
		created := time.Date(2025, 5, 6, 7, 8, 9, 0, time.UTC)
		legacyID := primitive.NewObjectIDFromTimestamp(created)
		_, err = jobs.InsertOne(ctx, bson.M{
			"_id":           legacyID,
			"title":         "Legacy Seen Engineer",
			"url":           upstream.URL + "/api/v1/public/search/job/legacy-seen",
			"jobCategories": []string{"SOFTWARE_DEVELOPER"},
			"postingDate":   time.Date(2024, 10, 22, 0, 0, 0, 0, time.UTC),
		})
		require.NoError(t, err)
		missing, err := jobs.CountDocuments(ctx, bson.M{"firstSeen": nil})
		require.NoError(t, err)
		require.GreaterOrEqual(t, missing, int64(1))
		var scraped models.Job
		require.NoError(t, jobs.FindOne(ctx, bson.M{"company": "Tech Corp"}).Decode(&scraped))

		var out strings.Builder
		require.NoError(t, app.RunBackfillSeen(ctx, maintenance.BackfillSeenOptions{DryRun: true}, &out))
		assert.Contains(t, out.String(), fmt.Sprintf("%d would change", missing))
		n, err := jobs.CountDocuments(ctx, bson.M{"firstSeen": nil})
		require.NoError(t, err)
		assert.Equal(t, missing, n, "a dry run writes nothing")

		out.Reset()
		require.NoError(t, app.RunBackfillSeen(ctx, maintenance.BackfillSeenOptions{}, &out))
		t.Logf("backfill-seen:\n%s", out.String())
		assert.Contains(t, out.String(), fmt.Sprintf("%d changed, %d updated, 0 changed concurrently, 0 failed", missing, missing))
		// The job of "Unknown Company Size" has a URL outside the jobsch base_url.
		assert.Contains(t, out.String(), "1 jobs without source match no scraper base_url")
		var legacy models.Job
		require.NoError(t, jobs.FindOne(ctx, bson.M{"_id": legacyID}).Decode(&legacy))
		require.NotNil(t, legacy.FirstSeen)
		assert.True(t, legacy.FirstSeen.Equal(created), "firstSeen %v, want the ObjectID time %v", legacy.FirstSeen, created)
		assert.Nil(t, legacy.LastSeen, "when an old job was last listed is unknown")
		assert.Equal(t, "jobsch", legacy.Source, "source from the jobsch base_url")
		assert.Equal(t, "Legacy Seen Engineer", legacy.Title)

		var after models.Job
		require.NoError(t, jobs.FindOne(ctx, bson.M{"_id": scraped.ID}).Decode(&after))
		assert.Equal(t, scraped.FirstSeen, after.FirstSeen, "set fields are not touched")
		assert.Equal(t, scraped.LastSeen, after.LastSeen)

		out.Reset()
		require.NoError(t, app.RunBackfillSeen(ctx, maintenance.BackfillSeenOptions{}, &out))
		assert.Contains(t, out.String(), " 0 changed", "backfill-seen is idempotent")
		// The legacy job stays for the listing statistics below.
	})

	t.Run("Listing Lifecycle", func(t *testing.T) {
		// Jobs with known listing times. default_pages is 5 and listing_safe_page_margin
		// 1, so a job last seen on page 1..3 and not for 7 days is safely delisted; one
		// last seen on page 4..5 or on an unknown page is uncertain.
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		jobs := mc.Database("jobsdb_test").Collection("jobs")
		now := time.Now().UTC().Truncate(time.Millisecond)
		days := func(n float64) time.Time { return now.Add(-time.Duration(n * 24 * float64(time.Hour))) }
		job := func(title string, cats []string, first, last float64, page int, posted float64) bson.M {
			doc := bson.M{"title": title, "url": upstream.URL + "/lifecycle-" + title, "source": "jobsch",
				"jobCategories": cats, "firstSeen": days(first), "lastSeen": days(last), "postingDate": days(posted)}
			if page > 0 {
				doc["lastSeenPage"] = page
			}
			return doc
		}
		sw, ops := []string{"SOFTWARE_DEVELOPER"}, []string{"DEVOPS_ENGINEER"}
		docs := []interface{}{
			job("A", sw, 40, 30, 1, 40), // delisted, 10 days
			job("B", []string{"SOFTWARE_DEVELOPER", "DEVOPS_ENGINEER"}, 50, 20, 3, 51), // delisted, 30 days
			job("C", ops, 3, 0.05, 5, 3),   // still listed
			job("D", sw, 30, 15, 5, 30),    // uncertain: last page
			job("E", sw, 30, 15, 0, 30),    // uncertain: page unknown
			job("F", sw, 60, 25, 2, 70),    // left-censored: posted 10 days before firstSeen
			job("G", sw, 12, 12, 2, 12),    // seen once
			job("H", sw, 110, 100, 1, 110), // delisted 10 days, outside a 30d window
		}
		ins, err := jobs.InsertMany(ctx, docs)
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = jobs.DeleteMany(context.Background(), bson.M{"_id": bson.M{"$in": ins.InsertedIDs}}) })

		cutoff := now.Add(-7 * 24 * time.Hour)
		wantActive, err := jobs.CountDocuments(ctx, bson.M{"lastSeen": bson.M{"$gte": cutoff}})
		require.NoError(t, err)
		for _, tc := range []struct {
			query string
			want  []string // titles of the inserted jobs; nil = check the count only
			count int64
		}{
			{"active=true", nil, wantActive},
			{"active=false", []string{"G", "A", "B", "F", "H"}, 5},
			{"active=uncertain", []string{"D", "E"}, 2},
		} {
			resp, err := client.Get(baseURL + "/api/v1/jobs?" + tc.query + "&sort=-lastSeen&limit=500")
			require.NoError(t, err)
			var page []models.Job
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&page))
			_ = resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, strconv.FormatInt(tc.count, 10), resp.Header.Get("X-Total-Count"), tc.query)
			require.Len(t, page, int(tc.count), tc.query)
			var titles []string
			for i, j := range page {
				require.NotNil(t, j.LastSeen, tc.query)
				assert.Equal(t, tc.query == "active=true", !j.LastSeen.Before(cutoff), "%s in %s", j.Title, tc.query)
				if i > 0 {
					assert.False(t, j.LastSeen.After(*page[i-1].LastSeen), "sorted by lastSeen, newest first")
				}
				titles = append(titles, j.Title)
			}
			if tc.want != nil {
				assert.ElementsMatch(t, tc.want, titles, tc.query)
			}
		}

		// /stats/active-jobs counts with the same filters; jobs without lastSeen (the
		// backfilled legacy job) are unknown.
		var counts struct {
			Active, Delisted, Uncertain, Unknown int
			StaleAfterDays                       float64
		}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/active-jobs", &counts))
		t.Logf("active jobs: %+v", counts)
		withoutLastSeen, err := jobs.CountDocuments(ctx, bson.M{"lastSeen": bson.M{"$not": bson.M{"$type": "date"}}})
		require.NoError(t, err)
		all, err := jobs.CountDocuments(ctx, bson.M{})
		require.NoError(t, err)
		assert.Equal(t, int(wantActive), counts.Active)
		assert.Equal(t, 5, counts.Delisted)
		assert.Equal(t, 2, counts.Uncertain)
		assert.Equal(t, int(withoutLastSeen), counts.Unknown)
		assert.Positive(t, counts.Unknown, "the backfilled legacy job has no lastSeen")
		assert.Equal(t, int(all), counts.Active+counts.Delisted+counts.Uncertain+counts.Unknown)
		assert.Equal(t, 7.0, counts.StaleAfterDays)

		type durStats struct {
			Count        int      `json:"count"`
			MedianDays   *float64 `json:"medianDays"`
			P90Days      *float64 `json:"p90Days"`
			WindowDays   float64  `json:"windowDays"`
			Uncertain    int      `json:"uncertain"`
			SeenOnce     int      `json:"seenOnce"`
			LeftCensored int      `json:"leftCensored"`
			ByCategory   []struct {
				Category   string   `json:"category"`
				Count      int      `json:"count"`
				MedianDays *float64 `json:"medianDays"`
			} `json:"byCategory"`
		}
		var dur durStats
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/listing-duration", &dur))
		t.Logf("listing duration (180d): %+v", dur)
		assert.Equal(t, 180.0, dur.WindowDays)
		assert.Equal(t, 3, dur.Count, "A (10), B (30), H (10)")
		assert.Equal(t, 2, dur.Uncertain, "D and E")
		assert.Equal(t, 1, dur.SeenOnce, "G")
		assert.Equal(t, 1, dur.LeftCensored, "F")
		require.NotNil(t, dur.MedianDays)
		assert.Equal(t, 10.0, *dur.MedianDays)
		assert.Equal(t, 26.0, *dur.P90Days)

		dur = durStats{}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/listing-duration?window=30d", &dur))
		t.Logf("listing duration (30d): %+v", dur)
		assert.Equal(t, 2, dur.Count, "H was last seen before the window")
		require.NotNil(t, dur.MedianDays)
		assert.Equal(t, 20.0, *dur.MedianDays)
		assert.Equal(t, 28.0, *dur.P90Days)
		cats := map[string]float64{}
		for _, c := range dur.ByCategory {
			require.NotNil(t, c.MedianDays)
			cats[c.Category] = *c.MedianDays
		}
		assert.Equal(t, map[string]float64{"SOFTWARE_DEVELOPER": 20, "DEVOPS_ENGINEER": 30}, cats)

		resp, err := client.Get(baseURL + "/api/v1/stats/listing-duration?window=180")
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "a window without unit is rejected")

		var perDay []struct {
			Day   string `json:"day"`
			Count int    `json:"count"`
		}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/new-postings-per-day", &perDay))
		got, sum := map[string]int{}, 0
		for _, d := range perDay {
			got[d.Day] = d.Count
			sum += d.Count
		}
		zurich, err := time.LoadLocation("Europe/Zurich")
		require.NoError(t, err)
		assert.Equal(t, 1, got[days(110).In(zurich).Format(time.DateOnly)], "H by its firstSeen day in Zurich: %v", perDay)
		assert.Equal(t, 1, got["2025-05-06"], "the backfilled legacy job by its ObjectID day")
		withFirstSeen, err := jobs.CountDocuments(ctx, bson.M{"firstSeen": bson.M{"$type": "date"}})
		require.NoError(t, err)
		assert.Equal(t, int(withFirstSeen), sum, "every job with firstSeen is counted once")
	})

	t.Run("API Responses", func(t *testing.T) {
		resp, err := client.Get(baseURL + "/api/v1/jobs/doesnotexist")
		require.NoError(t, err)
		var apiErr struct{ Error, Code string }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&apiErr))
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
		assert.Equal(t, "VALIDATION_ERROR", apiErr.Code)

		resp, err = client.Get(baseURL + "/api/v1/jobs/000000000000000000000000")
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)

		var empty json.RawMessage
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/mustskills/nosuchskill", &empty))
		assert.JSONEq(t, "[]", string(empty))

		// A synonym finds the canonical skill (and older data under the synonym): golang -> Go.
		var bySynonym, byCanonical json.RawMessage
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/mustskills/golang", &bySynonym))
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/mustskills/Go", &byCanonical))
		assert.NotEqual(t, "[]", string(byCanonical))
		assert.JSONEq(t, string(byCanonical), string(bySynonym))

		// The fixtures are from 2024: the default windows (last 6 months) hold no job.
		var movers []map[string]interface{}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/dev/skill-movers", &movers))
		assert.Empty(t, movers)
		require.NoError(t, getJSON(client,
			baseURL+"/api/v1/stats/dev/skill-movers?fromA=2024-01-01&toA=2024-10-01&fromB=2024-10-01&toB=2024-11-01", &movers))
		require.NotEmpty(t, movers)
		for _, m := range movers {
			assert.Equal(t, "unknown", m["direction"], "empty early window: %v", m)
			assert.Equal(t, true, m["lowConfidence"])
		}
	})
	t.Run("Reprocess Command", func(t *testing.T) {
		// Last subtest: it changes the skills of a stored job.
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		jobs := mc.Database("jobsdb_test").Collection("jobs")
		var before models.Job
		require.NoError(t, jobs.FindOne(ctx, bson.M{"company": "Tech Corp"}).Decode(&before))
		// A field outside models.Job (set by hand or a later version) must survive.
		_, err = jobs.UpdateOne(ctx, bson.M{"_id": before.ID}, bson.M{"$set": bson.M{"reviewNote": "keep me"}})
		require.NoError(t, err)

		var out strings.Builder
		require.NoError(t, app.RunReprocess(ctx, maintenance.ReprocessOptions{DryRun: true}, &out))
		assert.Contains(t, out.String(), fmt.Sprintf(": %d jobs", len(fakeJobs)), "dry run counts the jobs with source data")
		out.Reset()
		require.NoError(t, app.RunReprocess(ctx, maintenance.ReprocessOptions{DryRun: true, Scraper: "jobup"}, &out))
		assert.Contains(t, out.String(), ": 0 jobs")

		// A new model answers differently for Tech Corp.
		upstream.setLLMReply("Tech Corp", `{
			"title": "Staff Software Engineer",
			"company": "Tech Corp",
			"description": "Reprocessed description",
			"location": "Zürich",
			"employmentType": "Vollzeit",
			"isActive": true,
			"jobCategories": ["SOFTWARE_DEVELOPER"],
			"mustSkills": ["Rust", "golang"],
			"optionalSkills": [],
			"yearsOfExperience": 8,
			"benefits": [],
			"companySize": 0,
			"workModel": "Hybrid",
			"languages": ["English"]
		}`)
		portalBefore, llmBefore := upstream.portalRequests.Load(), upstream.llmRequests.Load()

		out.Reset()
		require.NoError(t, app.RunReprocess(ctx, maintenance.ReprocessOptions{Since: time.Now().Add(time.Hour)}, &out))
		assert.Contains(t, out.String(), "0 selected", "--since in the future selects nothing")
		assert.Equal(t, llmBefore, upstream.llmRequests.Load())

		// A preview calls the LLM but writes nothing.
		out.Reset()
		require.NoError(t, app.RunReprocess(ctx, maintenance.ReprocessOptions{Preview: true}, &out))
		t.Logf("preview:\n%s", out.String())
		assert.Contains(t, out.String(), `title: "Software Engineer" -> "Staff Software Engineer"`)
		assert.Contains(t, out.String(), fmt.Sprintf("%d selected, 1 would update", len(fakeJobs)))
		var unchanged models.Job
		require.NoError(t, jobs.FindOne(ctx, bson.M{"_id": before.ID}).Decode(&unchanged))
		assert.Equal(t, before.Title, unchanged.Title, "the preview wrote nothing")
		llmBefore = upstream.llmRequests.Load()

		out.Reset()
		require.NoError(t, app.RunReprocess(ctx, maintenance.ReprocessOptions{Limit: 1}, &out))
		assert.Contains(t, out.String(), "1 selected, ")
		assert.Equal(t, llmBefore+1, upstream.llmRequests.Load(), "--limit 1 sends one job to the LLM")

		out.Reset()
		require.NoError(t, app.RunReprocess(ctx, maintenance.ReprocessOptions{Scraper: "jobsch"}, &out))
		assert.Contains(t, out.String(), fmt.Sprintf("%d selected, ", len(fakeJobs)))
		assert.Contains(t, out.String(), "0 not relevant, 0 missing, 0 failed, 0 not done")
		assert.Equal(t, portalBefore, upstream.portalRequests.Load(), "reprocess does not contact the portal")

		var after models.Job
		require.NoError(t, jobs.FindOne(ctx, bson.M{"_id": before.ID}).Decode(&after))
		assert.Equal(t, before.URL, after.URL)
		assert.Equal(t, before.Link, after.Link)
		assert.Equal(t, before.Source, after.Source, "reprocess keeps source")
		assert.Equal(t, before.FirstSeen, after.FirstSeen, "reprocess keeps firstSeen")
		assert.Equal(t, before.LastSeen, after.LastSeen, "reprocess keeps lastSeen")
		assert.Equal(t, "Staff Software Engineer", after.Title)
		assert.Equal(t, "Reprocessed description", after.Description)
		assert.Equal(t, []string{"Rust", "Go"}, after.MustSkills, "the new result is normalized")
		assert.Equal(t, "full-time", after.EmploymentType)
		assert.Equal(t, "hybrid", after.WorkModel)
		assert.Equal(t, 8, after.YearsOfExperience)
		assert.Equal(t, "Software Engineer", after.SourceTitle, "source facts come from the stored detail data")
		assert.Equal(t, before.CompanySize, after.CompanySize, "an empty result (0) keeps the stored value")
		assert.Equal(t, before.OptionalSkills, after.OptionalSkills, "an empty list keeps the stored one")
		var raw bson.M
		require.NoError(t, jobs.FindOne(ctx, bson.M{"_id": before.ID}).Decode(&raw))
		assert.Equal(t, "keep me", raw["reviewNote"], "fields outside the allowlist stay")
		n, err := jobs.CountDocuments(ctx, bson.M{"url": before.URL})
		require.NoError(t, err)
		assert.Equal(t, int64(1), n, "the job is updated, not duplicated")
		assert.Empty(t, upstream.unexpectedRequests())
	})
	t.Run("Maintenance Lock", func(t *testing.T) {
		store, err := mongodb.NewClient(ctx, mongoURI, "jobsdb_test")
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close(context.Background()) })
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		locks := mc.Database("jobsdb_test").Collection("locks")

		// The scrape run of the earlier subtests gave its lease back.
		n, err := locks.CountDocuments(ctx, bson.M{"_id": bson.M{"$regex": "^scrape:"}})
		require.NoError(t, err)
		assert.Equal(t, int64(0), n, "no scrape lease after the run ended")

		// While a scrape run holds its lease, reprocess is refused and names the scraper.
		ok, _, err := store.AcquireLock(ctx, "scrape:jobup", "scrape jobup elsewhere", time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
		err = app.RunReprocess(ctx, maintenance.ReprocessOptions{Limit: 1}, io.Discard)
		require.ErrorIs(t, err, lease.ErrLocked)
		assert.Contains(t, err.Error(), "scrape running for jobup")
		require.NoError(t, store.ReleaseLock(ctx, "scrape:jobup", "scrape jobup elsewhere"))
		n, err = locks.CountDocuments(ctx, bson.M{"_id": "maintenance"})
		require.NoError(t, err)
		assert.Equal(t, int64(0), n, "the refused reprocess gave the maintenance lock back")

		// Another reprocess holds the lock.
		ok, _, err = store.AcquireLock(ctx, "maintenance", "other reprocess", time.Minute)
		require.NoError(t, err)
		require.True(t, ok)

		err = app.RunReprocess(ctx, maintenance.ReprocessOptions{Limit: 1}, io.Discard)
		require.ErrorIs(t, err, lease.ErrLocked, "a second reprocess is refused")
		assert.Contains(t, err.Error(), "other reprocess")
		require.NoError(t, app.RunReprocess(ctx, maintenance.ReprocessOptions{DryRun: true}, io.Discard),
			"a dry run needs no lock")

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/scrape/jobsch?pages=1", nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		var apiErr struct{ Error string }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&apiErr))
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusConflict, resp.StatusCode, "no scrape run during maintenance")
		assert.Contains(t, apiErr.Error, "maintenance")

		// The holder crashed: once its lock has expired, the next reprocess takes it over
		// and gives it back when done.
		_, err = locks.UpdateOne(ctx, bson.M{"_id": "maintenance"},
			bson.M{"$set": bson.M{"expiresAt": time.Now().Add(-time.Second)}})
		require.NoError(t, err)
		var out strings.Builder
		require.NoError(t, app.RunReprocess(ctx, maintenance.ReprocessOptions{Limit: 1}, &out))
		assert.Contains(t, out.String(), "1 selected")
		n, err = locks.CountDocuments(ctx, bson.M{})
		require.NoError(t, err)
		assert.Equal(t, int64(0), n, "the lock is released after the run")

		idx, err := locks.Indexes().ListSpecifications(ctx)
		require.NoError(t, err)
		ttl := false
		for _, spec := range idx {
			if spec.ExpireAfterSeconds != nil && *spec.ExpireAfterSeconds == 0 {
				ttl = true
			}
		}
		assert.True(t, ttl, "locks has a TTL index on expiresAt")
	})
	t.Run("Time Series Without PostingDate", func(t *testing.T) {
		// A job without postingDate has no day or month: the time series leave it out
		// instead of returning a bucket with a null key (Grafana rejects null times).
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		jobs := mc.Database("jobsdb_test").Collection("jobs")
		res, err := jobs.InsertOne(ctx, bson.M{
			"title": "Undated Go Engineer", "company": "Undated AG",
			"url": upstream.URL + "/undated", "mustSkills": []string{"Go"},
			"optionalSkills": []string{"Go"}, "jobCategories": []string{"SOFTWARE_DEVELOPER"},
		})
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = jobs.DeleteOne(context.Background(), bson.M{"_id": res.InsertedID}) })

		for path, key := range map[string]string{
			"job-postings-per-day": "day", "job-postings-per-month": "month",
			"mustskills/Go": "day", "optionalskills/Go": "day", "job-postings-trend": "_id",
		} {
			var rows []map[string]interface{}
			require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/"+path, &rows), path)
			if path != "optionalskills/Go" { // no dated fixture has Go as optional skill
				require.NotEmpty(t, rows, path)
			}
			for _, r := range rows {
				assert.NotNil(t, r[key], "%s: %v", path, r)
			}
		}
		var trends []struct {
			ID struct{ MonthYear *string } `json:"_id"`
		}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/technology-trends", &trends))
		require.NotEmpty(t, trends)
		for _, tr := range trends {
			assert.NotNil(t, tr.ID.MonthYear)
		}
	})
	t.Run("Dedupe Command", func(t *testing.T) {
		// Duplicate URLs from before the unique index: dedupe keeps the newest job per
		// URL, merges the lifecycle fields of all copies into it, deletes the others and
		// creates the unique index again.
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		jobs := mc.Database("jobsdb_test").Collection("jobs")
		total, err := jobs.CountDocuments(ctx, bson.M{})
		require.NoError(t, err)

		urlA := upstream.URL + "/api/v1/public/search/job/dedupe-a"
		urlB := upstream.URL + "/api/v1/public/search/job/dedupe-b"
		t.Cleanup(func() {
			// Also after a failure: remove the test jobs and restore uniq_url, so the
			// shared test database keeps its indexes.
			cleanupCtx := context.Background()
			_, _ = jobs.DeleteMany(cleanupCtx, bson.M{"url": bson.M{"$in": bson.A{urlA, urlB}}})
			store, err := mongodb.NewClient(cleanupCtx, mongoURI, "jobsdb_test")
			if !assert.NoError(t, err) {
				return
			}
			defer func() { _ = store.Close(cleanupCtx) }()
			unique, err := store.EnsureJobIndexes(cleanupCtx)
			assert.NoError(t, err)
			assert.True(t, unique, "uniq_url restored after the test")
		})
		_, err = jobs.Indexes().DropOne(ctx, "uniq_url")
		require.NoError(t, err)
		day := func(d int) time.Time { return time.Date(2026, 11, d, 9, 0, 0, 0, time.UTC) }
		idAt := func(d int) primitive.ObjectID { return primitive.NewObjectIDFromTimestamp(day(d)) }
		keptA := idAt(20)
		_, err = jobs.InsertMany(ctx, []any{
			bson.M{"_id": idAt(1), "url": urlA, "title": "Dedupe Engineer (old)", "source": "jobsch",
				"firstSeen": day(1), "lastSeen": day(25), "lastSeenPage": 3},
			bson.M{"_id": idAt(10), "url": urlA, "title": "Dedupe Engineer (middle)",
				"firstSeen": day(10), "lastSeen": day(12), "lastSeenPage": 1},
			bson.M{"_id": keptA, "url": urlA, "title": "Dedupe Engineer (new)",
				"firstSeen": day(20), "lastSeen": day(21), "lastSeenPage": 2},
			bson.M{"_id": idAt(2), "url": urlB, "title": "Dedupe Analyst (old)"},
			bson.M{"_id": idAt(3), "url": urlB, "title": "Dedupe Analyst (new)", "firstSeen": day(3)},
		})
		require.NoError(t, err, "without uniq_url the duplicates can be stored")

		var out strings.Builder
		require.NoError(t, app.RunDedupe(ctx, maintenance.DedupeOptions{DryRun: true, Examples: 5}, &out))
		t.Logf("dedupe --dry-run:\n%s", out.String())
		assert.Contains(t, out.String(), "2 duplicated URLs, 3 jobs would be deleted, at most 3 copies per URL")
		assert.Contains(t, out.String(), "3 copies  "+urlA)
		n, err := jobs.CountDocuments(ctx, bson.M{})
		require.NoError(t, err)
		assert.Equal(t, total+5, n, "a dry run writes nothing")

		out.Reset()
		require.NoError(t, app.RunDedupe(ctx, maintenance.DedupeOptions{}, &out))
		t.Logf("dedupe:\n%s", out.String())
		assert.Contains(t, out.String(), "dedupe: 2 duplicated URLs, 2 merged, 3 jobs deleted, 0 changed concurrently, 0 failed")
		assert.Contains(t, out.String(), "unique index uniq_url exists")

		var a []models.Job
		cur, err := jobs.Find(ctx, bson.M{"url": urlA})
		require.NoError(t, err)
		require.NoError(t, cur.All(ctx, &a))
		require.Len(t, a, 1)
		assert.Equal(t, keptA, a[0].ID, "the newest job is kept")
		assert.Equal(t, "Dedupe Engineer (new)", a[0].Title, "content fields are not merged")
		require.NotNil(t, a[0].FirstSeen)
		require.NotNil(t, a[0].LastSeen)
		assert.True(t, a[0].FirstSeen.Equal(day(1)), "earliest firstSeen: %v", a[0].FirstSeen)
		assert.True(t, a[0].LastSeen.Equal(day(25)), "latest lastSeen: %v", a[0].LastSeen)
		assert.Equal(t, 3, a[0].LastSeenPage, "the page of the latest sighting")
		assert.Equal(t, "jobsch", a[0].Source)

		var b []models.Job
		cur, err = jobs.Find(ctx, bson.M{"url": urlB})
		require.NoError(t, err)
		require.NoError(t, cur.All(ctx, &b))
		require.Len(t, b, 1)
		assert.Equal(t, "Dedupe Analyst (new)", b[0].Title)
		assert.Nil(t, b[0].LastSeen)

		n, err = jobs.CountDocuments(ctx, bson.M{})
		require.NoError(t, err)
		assert.Equal(t, total+2, n, "only the inserted copies were deleted")
		specs, err := jobs.Indexes().ListSpecifications(ctx)
		require.NoError(t, err)
		unique := false
		for _, s := range specs {
			unique = unique || (s.Name == "uniq_url" && s.Unique != nil && *s.Unique)
		}
		assert.True(t, unique, "uniq_url exists again without a restart")
		_, err = jobs.InsertOne(ctx, bson.M{"url": urlA, "title": "again"})
		assert.True(t, mongo.IsDuplicateKeyError(err), "the index rejects a duplicate: %v", err)

		locks, err := mc.Database("jobsdb_test").Collection("locks").CountDocuments(ctx, bson.M{"_id": "maintenance"})
		require.NoError(t, err)
		assert.Equal(t, int64(0), locks, "dedupe gave the maintenance lock back")
	})

	t.Run("Verify Listings Command", func(t *testing.T) {
		// verify-listings asks the fake portal for the detail URL of the uncertain jobs
		// and the jobs without lastSeen: 200 sets lastSeen, 404 and 410 set delistedAt;
		// /stats/active-jobs and /jobs?active= count the result. It runs while a scrape
		// holds its lease (no maintenance lock). A scrape run that finds a delisted job
		// again removes delistedAt.
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		db := mc.Database("jobsdb_test")
		jobs := db.Collection("jobs")
		now := time.Now().UTC().Truncate(time.Millisecond)
		days := func(n float64) time.Time { return now.Add(-time.Duration(n * 24 * float64(time.Hour))) }
		detail := func(id string) string { return upstream.URL + "/api/v1/public/search/job/" + id }
		notFound := `{"error":"Could not find job with id x for job detail view."}`
		zurich, err := time.LoadLocation("Europe/Zurich")
		require.NoError(t, err)
		endDay := days(15).Format(time.DateOnly)
		endDate, err := time.ParseInLocation(time.DateOnly, endDay, zurich)
		require.NoError(t, err)
		endDate = endDate.AddDate(0, 0, 1) // the end of the last day of publication

		upstream.setDetailReply("verify-listed", http.StatusOK, `{"job_id":"verify-listed","title":"Still There"}`)
		upstream.setDetailReply("verify-gone", http.StatusNotFound, notFound)
		upstream.setDetailReply("verify-relisted", http.StatusNotFound, notFound)
		upstream.setDetailReply("verify-expired", http.StatusGone,
			`{"job_id":"verify-expired","publication_end_date":"`+endDay+`"}`)
		// The legacy job of "Backfill Seen Command" has no lastSeen: a candidate too.
		upstream.setDetailReply("legacy-seen", http.StatusNotFound, notFound)

		job := func(id, source string, last *time.Time, page int) bson.M {
			doc := bson.M{"title": "Verify " + id, "url": detail(id), "source": source,
				"jobCategories": []string{"SOFTWARE_DEVELOPER"}, "firstSeen": days(30)}
			if last != nil {
				doc["lastSeen"] = *last
			}
			if page > 0 {
				doc["lastSeenPage"] = page
			}
			return doc
		}
		stale := days(20)
		relisted := job("verify-relisted", "jobsch", &stale, 5) // seen after an old delistedAt: uncertain
		relisted["delistedAt"] = days(25)
		ins, err := jobs.InsertMany(ctx, []any{
			relisted,
			job("verify-listed", "jobsch", &stale, 5),  // uncertain: last page
			job("verify-gone", "jobsch", nil, 0),       // unknown
			job("verify-expired", "jobsch", &stale, 0), // uncertain: page unknown
			job("verify-safe", "jobsch", &stale, 2),    // safely delisted: no candidate
			job("verify-jobup", "jobup", nil, 0),       // scraper not configured: no candidate
		})
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = jobs.DeleteMany(context.Background(), bson.M{"_id": bson.M{"$in": ins.InsertedIDs}}) })

		type activeCounts struct{ Active, Delisted, Uncertain, Unknown int }
		counts := func() activeCounts {
			var c activeCounts
			require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/active-jobs", &c))
			all, err := jobs.CountDocuments(ctx, bson.M{})
			require.NoError(t, err)
			assert.Equal(t, int(all), c.Active+c.Delisted+c.Uncertain+c.Unknown, "the states cover all jobs: %+v", c)
			return c
		}
		before := counts()
		t.Logf("active jobs before: %+v", before)

		var out strings.Builder
		require.NoError(t, app.RunVerifyListings(ctx, maintenance.VerifyListingsOptions{DryRun: true, Delay: 10 * time.Millisecond}, &out))
		t.Logf("verify-listings --dry-run:\n%s", out.String())
		assert.Contains(t, out.String(), "5 candidates (uncertain 3, unknown 2), 5 would be checked")
		details, _ := upstream.requestCounts("verify-gone", "")
		assert.Zero(t, details, "a dry run sends no request")
		n, err := jobs.CountDocuments(ctx, bson.M{"delistedAt": bson.M{"$exists": true}})
		require.NoError(t, err)
		assert.Equal(t, int64(1), n, "a dry run writes nothing")

		// A scrape holds its lease: verify-listings takes no maintenance lock and runs.
		store, err := mongodb.NewClient(ctx, mongoURI, "jobsdb_test")
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close(context.Background()) })
		ok, _, err := store.AcquireLock(ctx, "scrape:jobsch", "scrape jobsch elsewhere", time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
		out.Reset()
		start := time.Now()
		require.NoError(t, app.RunVerifyListings(ctx, maintenance.VerifyListingsOptions{Delay: 10 * time.Millisecond}, &out))
		t.Logf("verify-listings:\n%s", out.String())
		require.NoError(t, store.ReleaseLock(ctx, "scrape:jobsch", "scrape jobsch elsewhere"))
		assert.Contains(t, out.String(),
			"verify-listings: 5 candidates, 5 checked, 1 still listed, 4 delisted (404: 3, 410: 1), 0 failed, 0 changed concurrently")
		for _, id := range []string{"verify-listed", "verify-gone", "verify-expired", "verify-relisted", "legacy-seen"} {
			details, _ := upstream.requestCounts(id, "")
			assert.Equal(t, 1, details, "one request for %s", id)
		}
		for _, id := range []string{"verify-safe", "verify-jobup"} {
			details, _ := upstream.requestCounts(id, "")
			assert.Zero(t, details, "no request for %s", id)
		}
		assert.Empty(t, upstream.unexpectedRequests())

		get := func(id string) models.Job {
			var j models.Job
			require.NoError(t, jobs.FindOne(ctx, bson.M{"url": detail(id)}).Decode(&j))
			return j
		}
		listed := get("verify-listed")
		require.NotNil(t, listed.LastSeen)
		assert.False(t, listed.LastSeen.Before(start.Truncate(time.Millisecond)), "200 sets lastSeen to the check time")
		assert.Zero(t, listed.LastSeenPage, "the page of a detail check is unknown")
		assert.Nil(t, listed.DelistedAt)
		gone := get("verify-gone")
		require.NotNil(t, gone.DelistedAt)
		assert.False(t, gone.DelistedAt.Before(start.Truncate(time.Millisecond)), "404: the check time")
		expired := get("verify-expired")
		require.NotNil(t, expired.DelistedAt)
		assert.True(t, expired.DelistedAt.Equal(endDate), "410: the end of the publication end date, got %v", expired.DelistedAt)
		relistedJob := get("verify-relisted")
		require.NotNil(t, relistedJob.DelistedAt)
		assert.False(t, relistedJob.DelistedAt.Before(start.Truncate(time.Millisecond)), "the outdated delistedAt is replaced")
		assert.Nil(t, get("verify-safe").DelistedAt)

		after := counts()
		t.Logf("active jobs after: %+v", after)
		assert.Equal(t, before.Active+1, after.Active, "verify-listed is listed again")
		assert.Equal(t, before.Uncertain-3, after.Uncertain)
		assert.Equal(t, before.Unknown-2, after.Unknown, "verify-gone and the legacy job are delisted")
		assert.Equal(t, before.Delisted+4, after.Delisted)

		var page []models.Job
		resp, err := client.Get(baseURL + "/api/v1/jobs?active=false&limit=500")
		require.NoError(t, err)
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&page))
		_ = resp.Body.Close()
		var titles []string
		for _, j := range page {
			titles = append(titles, j.Title)
		}
		assert.Subset(t, titles, []string{"Verify verify-gone", "Verify verify-expired", "Verify verify-safe", "Legacy Seen Engineer"})

		out.Reset()
		require.NoError(t, app.RunVerifyListings(ctx, maintenance.VerifyListingsOptions{Delay: 10 * time.Millisecond}, &out))
		assert.Contains(t, out.String(), "verify-listings: 0 candidates, 0 checked", "verified jobs are no candidates again")

		// The partial index delisted_at serves the delistedAt condition.
		var explain bson.M
		require.NoError(t, db.RunCommand(ctx, bson.D{{Key: "explain", Value: bson.D{
			{Key: "find", Value: "jobs"},
			{Key: "filter", Value: bson.D{{Key: "delistedAt", Value: bson.D{{Key: "$type", Value: "date"}}}}},
		}}}).Decode(&explain))
		plan, err := json.Marshal(explain["queryPlanner"])
		require.NoError(t, err)
		assert.Contains(t, string(plan), `"indexName":"delisted_at"`)

		// A scrape run finds verify-gone again: delistedAt goes, the job is listed.
		matched, err := store.MarkJobsSeen(ctx, []string{detail("verify-gone")}, time.Now(), 1)
		require.NoError(t, err)
		assert.Equal(t, int64(1), matched)
		assert.Nil(t, get("verify-gone").DelistedAt, "found again: no longer delisted")
		again := counts()
		assert.Equal(t, after.Active+1, again.Active)
		assert.Equal(t, after.Delisted-1, again.Delisted)

		locks, err := db.Collection("locks").CountDocuments(ctx, bson.M{"_id": "maintenance"})
		require.NoError(t, err)
		assert.Equal(t, int64(0), locks, "verify-listings takes no maintenance lock")
	})
	t.Run("Skill Statistics Ignore Case", func(t *testing.T) {
		// Jobs stored before the skill normalisation hold case variants of one skill: the
		// statistics merge them into one entry with the summed count.
		mc, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoURI))
		require.NoError(t, err)
		t.Cleanup(func() { _ = mc.Disconnect(context.Background()) })
		jobs := mc.Database("jobsdb_test").Collection("jobs")
		posted := time.Date(2024, 3, 15, 0, 0, 0, 0, time.UTC)
		var ids []interface{}
		for i, skill := range []string{"Quantum basket weaving", "Quantum basket weaving", "Quantum Basket Weaving", "QUANTUM BASKET WEAVING"} {
			kube := "kubernetes"
			if i%2 == 1 {
				kube = "KUBERNETES"
			}
			res, err := jobs.InsertOne(ctx, bson.M{
				"title": fmt.Sprintf("Weaver %d", i), "company": "Case AG", "location": "Casehausen",
				"url": fmt.Sprintf("%s/case-%d", upstream.URL, i), "postingDate": posted, "yearsOfExperience": 7,
				"mustSkills": []string{skill, kube}, "optionalSkills": []string{strings.ToLower(skill)},
			})
			require.NoError(t, err)
			ids = append(ids, res.InsertedID)
		}
		t.Cleanup(func() { _, _ = jobs.DeleteMany(context.Background(), bson.M{"_id": bson.M{"$in": ids}}) })

		const weaving = "quantum basket weaving"
		for _, path := range []string{"top-skills", "top-optional-skills"} {
			var rows []struct {
				ID    string `json:"_id"`
				Count int    `json:"count"`
			}
			require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/"+path, &rows), path)
			var found []string
			for _, r := range rows {
				if strings.EqualFold(r.ID, weaving) {
					found = append(found, r.ID)
					assert.Equal(t, 4, r.Count, path)
				}
				if path == "top-skills" && strings.EqualFold(r.ID, "kubernetes") {
					assert.Equal(t, "Kubernetes", r.ID, "the canonical name of a taxonomy skill")
				}
			}
			want := "Quantum basket weaving" // the most frequent spelling
			if path == "top-optional-skills" {
				want = weaving
			}
			assert.Equal(t, []string{want}, found, path)
		}

		type nestedRow struct {
			ID    map[string]interface{} `json:"_id"`
			Count int                    `json:"count"`
		}
		for path, dim := range map[string][2]string{
			"technology-trends":            {"monthYear", "2024-03"},
			"skills-by-experience-level":   {"experienceLevel", "Senior"},
			"job-requirements-by-location": {"location", "Casehausen"},
		} {
			var rows []nestedRow
			require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/"+path, &rows), path)
			var matched []nestedRow
			for _, r := range rows {
				skill, _ := r.ID["skill"].(string)
				if r.ID[dim[0]] == dim[1] && strings.EqualFold(skill, weaving) {
					matched = append(matched, r)
				}
			}
			require.Len(t, matched, 1, path)
			assert.Equal(t, "Quantum basket weaving", matched[0].ID["skill"], path)
			assert.Equal(t, 4, matched[0].Count, path)
		}

		var days []struct {
			Day   string `json:"day"`
			Count int    `json:"count"`
		}
		require.NoError(t, getJSON(client, baseURL+"/api/v1/stats/mustskills/QUANTUM%20basket%20Weaving", &days))
		total := 0
		for _, d := range days {
			total += d.Count
		}
		assert.Equal(t, 4, total, "the skill path parameter matches every spelling")
	})
}
