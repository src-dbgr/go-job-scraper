package jobsch

import (
	"bytes"
	"context"
	"io"
	"job-scraper/internal/httpx"
	"job-scraper/internal/models"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type MockHTTPClient struct {
	mock.Mock
}

func (m *MockHTTPClient) Do(req *http.Request) (*http.Response, error) {
	args := m.Called(req)
	return args.Get(0).(*http.Response), args.Error(1)
}

type MockJobFetcher struct {
	mock.Mock
}

func (m *MockJobFetcher) FetchJob(ctx context.Context, jobID string) (*models.Job, error) {
	args := m.Called(ctx, jobID)
	return args.Get(0).(*models.Job), args.Error(1)
}

func (m *MockJobFetcher) JobURL(jobID string) string {
	return "http://example.test/public/search/job/" + jobID
}

func TestJobsChScraper_Scrape(t *testing.T) {
	// Create a mock HTTP client
	mockClient := new(MockHTTPClient)
	mockFetcher := new(MockJobFetcher)

	// Create a test server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"documents": [{"job_id": "123"}]}`))
	}))
	defer ts.Close()

	// Create a JobsChScraper instance with the mock client
	scraper := NewJobsChScraper(Config{
		BaseURL:    ts.URL,
		MaxPages:   1,
		PageSize:   10,
		JobFetcher: mockFetcher,
	})
	scraper.client = mockClient

	// Set up expectations
	mockClient.On("Do", mock.Anything).Return(&http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(bytes.NewReader([]byte(`{"documents": [{"job_id": "123"}]}`))),
	}, nil)

	objectID := primitive.NewObjectID()
	mockFetcher.On("FetchJob", mock.Anything, "123").Return(&models.Job{
		ID:    objectID,
		Title: "Test Job",
	}, nil)

	// Call the Scrape method
	ctx := context.Background()
	jobs, err := scraper.Scrape(ctx)

	// Assert the results
	assert.NoError(t, err)
	assert.Len(t, jobs, 1)
	assert.Equal(t, objectID, jobs[0].ID)
	assert.Equal(t, "Test Job", jobs[0].Title)

	// Verify that the expectations were met
	mockClient.AssertExpectations(t)
	mockFetcher.AssertExpectations(t)
}

// Search and detail requests both go through the shared httpx client.
func TestJobsChScraperSendsUserAgentOnSearchAndDetail(t *testing.T) {
	var mu sync.Mutex
	agents := map[string]string{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		agents[r.URL.Path] = r.Header.Get("User-Agent")
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/public/search/job/") {
			_, _ = w.Write([]byte(`{"title":"Go Dev"}`))
			return
		}
		_, _ = w.Write([]byte(`{"documents": [{"job_id": "123"}]}`))
	}))
	defer ts.Close()

	client := httpx.New(httpx.Options{UserAgent: "job-scraper/test"})
	s := NewJobsChScraper(Config{
		BaseURL:    ts.URL,
		MaxPages:   1,
		JobFetcher: NewJobsChFetcher(client, ts.URL),
		Client:     client,
	})

	jobs, err := s.Scrape(context.Background())
	assert.NoError(t, err)
	assert.Len(t, jobs, 1)
	assert.Equal(t, "job-scraper/test", agents["/public/search"])
	assert.Equal(t, "job-scraper/test", agents["/public/search/job/123"])
}
