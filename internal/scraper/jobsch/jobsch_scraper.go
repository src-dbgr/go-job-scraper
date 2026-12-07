package jobsch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"job-scraper/internal/apperrors"
	"job-scraper/internal/httpx"
	"job-scraper/internal/models"
	"net/http"
	"net/url"

	"github.com/rs/zerolog/log"
)

type JobsChScraper struct {
	client      HTTPClient
	baseURL     string
	maxPages    int
	pageSize    int
	query       string
	displayName string
	jobFetcher  JobFetcher
}

type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

type JobFetcher interface {
	FetchJob(ctx context.Context, jobID string) (*models.Job, error)
	JobURL(jobID string) string
}

type Config struct {
	BaseURL     string
	MaxPages    int
	PageSize    int
	Query       string // search term; empty = all currently listed jobs (newest first)
	DisplayName string
	JobFetcher  JobFetcher
	// Client sends the search requests; share it with the JobFetcher so the scraper's
	// request delay covers both. Nil = an httpx client with default settings.
	Client HTTPClient
}

func NewJobsChScraper(config Config) *JobsChScraper {
	displayName := config.DisplayName
	if displayName == "" {
		displayName = "Jobs.ch"
	}
	pageSize := config.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	client := config.Client
	if client == nil {
		client = httpx.New(httpx.Options{Name: displayName})
	}
	return &JobsChScraper{
		client:      client,
		baseURL:     config.BaseURL,
		maxPages:    config.MaxPages,
		pageSize:    pageSize,
		query:       config.Query,
		displayName: displayName,
		jobFetcher:  config.JobFetcher,
	}
}

func (s *JobsChScraper) Scrape(ctx context.Context) ([]models.Job, error) {
	return s.ScrapePages(ctx, s.maxPages)
}

func (s *JobsChScraper) ScrapePages(ctx context.Context, pages int) ([]models.Job, error) {
	var allJobs []models.Job
	for page := 1; page <= pages; page++ {
		select {
		case <-ctx.Done():
			return allJobs, ctx.Err()
		default:
			jobs, hitCount, err := s.ScrapePage(ctx, page, nil)
			if err != nil {
				log.Error().Err(err).Int("page", page).Msg("Error scraping page")
				continue
			}
			allJobs = append(allJobs, jobs...)
			if hitCount == 0 {
				return allJobs, nil
			}
		}
	}
	return allJobs, nil
}

// ScrapePage fetches one search page. If skipURLs is set, known job detail URLs are not fetched.
// hitCount is the number of search hits on the page (before skip); 0 means end of results.
func (s *JobsChScraper) ScrapePage(ctx context.Context, page int, skipURLs map[string]bool) ([]models.Job, int, error) {
	searchURL := fmt.Sprintf("%s/public/search?page=%d&rows=%d", s.baseURL, page, s.pageSize)
	if s.query != "" {
		searchURL = fmt.Sprintf("%s&query=%s", searchURL, url.QueryEscape(s.query))
	}

	log.Info().
		Int("page", page).
		Int("pageSize", s.pageSize).
		Str("query", s.query).
		Str("scraper", s.displayName).
		Str("url", searchURL).
		Msg("Scraping JobCloud search page")

	req, err := http.NewRequestWithContext(ctx, "GET", searchURL, nil)
	if err != nil {
		return nil, 0, apperrors.NewScrapingError(s.displayName, searchURL, err)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0, apperrors.NewScrapingError(s.displayName, searchURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, 0, apperrors.NewScrapingError(
			s.displayName,
			searchURL,
			fmt.Errorf("unexpected status code: %d", resp.StatusCode),
		)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("error reading response body: %w", err)
	}

	var searchResponse struct {
		Documents []json.RawMessage `json:"documents"`
		NumPages  int               `json:"num_pages"`
	}
	if err := json.Unmarshal(body, &searchResponse); err != nil {
		return nil, 0, fmt.Errorf("error unmarshaling response: %w", err)
	}

	var jobs []models.Job
	skipped := 0
	hitCount := len(searchResponse.Documents)
	for _, doc := range searchResponse.Documents {
		var jobData struct {
			JobID string `json:"job_id"`
		}
		if err := json.Unmarshal(doc, &jobData); err != nil {
			log.Warn().Err(err).Msg("Error parsing job data")
			continue
		}
		if jobData.JobID == "" {
			continue
		}

		detailURL := s.jobFetcher.JobURL(jobData.JobID)
		if skipURLs != nil && skipURLs[detailURL] {
			skipped++
			continue
		}

		job, err := s.jobFetcher.FetchJob(ctx, jobData.JobID)
		if err != nil {
			log.Warn().Err(err).Str("jobID", jobData.JobID).Msg("Error fetching job details")
			continue
		}
		jobs = append(jobs, *job)
	}

	log.Info().
		Int("page", page).
		Int("search_hits", hitCount).
		Int("fetched", len(jobs)).
		Int("skipped_known", skipped).
		Int("num_pages", searchResponse.NumPages).
		Str("scraper", s.displayName).
		Msg("Finished search page")

	return jobs, hitCount, nil
}

func (s *JobsChScraper) Name() string {
	return s.displayName
}

func (s *JobsChScraper) PageSize() int {
	return s.pageSize
}

type JobsChFetcher struct {
	client  HTTPClient
	baseURL string
}

func NewJobsChFetcher(client HTTPClient, baseURL string) *JobsChFetcher {
	return &JobsChFetcher{
		client:  client,
		baseURL: baseURL,
	}
}

func (f *JobsChFetcher) JobURL(jobID string) string {
	return fmt.Sprintf("%s/public/search/job/%s", f.baseURL, jobID)
}

func (f *JobsChFetcher) FetchJob(ctx context.Context, jobID string) (*models.Job, error) {
	detailURL := f.JobURL(jobID)
	req, err := http.NewRequestWithContext(ctx, "GET", detailURL, nil)
	if err != nil {
		return nil, fmt.Errorf("error creating request: %w", err)
	}

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("error making request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("error reading response body: %w", err)
	}

	return &models.Job{
		URL:         detailURL,
		Description: string(body),
	}, nil
}
