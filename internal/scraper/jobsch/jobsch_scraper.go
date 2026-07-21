package jobsch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"job-scraper/internal/apperrors"
	"job-scraper/internal/models"
	"net/http"
	"net/url"
	"time"

	"github.com/rs/zerolog/log"
)

type JobsChScraper struct {
	client      HTTPClient
	baseURL     string
	maxPages    int
	pageSize    int
	query       string
	displayName string
	parseFunc   func([]byte) (*models.Job, error)
	jobFetcher  JobFetcher
}

type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

type JobFetcher interface {
	FetchJob(ctx context.Context, jobID string) (*models.Job, error)
}

type Config struct {
	BaseURL     string
	MaxPages    int
	PageSize    int
	Query       string // search term, e.g. "software" or "informatique"
	DisplayName string // human-readable scraper name for logs/metrics
	ParseFunc   func([]byte) (*models.Job, error)
	JobFetcher  JobFetcher
}

func NewJobsChScraper(config Config) *JobsChScraper {
	query := config.Query
	if query == "" {
		query = "software"
	}
	displayName := config.DisplayName
	if displayName == "" {
		displayName = "Jobs.ch"
	}
	return &JobsChScraper{
		client:      &http.Client{Timeout: 10 * time.Second},
		baseURL:     config.BaseURL,
		maxPages:    config.MaxPages,
		pageSize:    config.PageSize,
		query:       query,
		displayName: displayName,
		parseFunc:   config.ParseFunc,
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
			jobs, err := s.scrapePage(ctx, page)
			if err != nil {
				log.Error().Err(err).Int("page", page).Msg("Error scraping page")
				continue
			}
			allJobs = append(allJobs, jobs...)
			if len(jobs) < s.pageSize {
				return allJobs, nil // No more jobs to scrape
			}
		}
	}

	return allJobs, nil
}

func (s *JobsChScraper) scrapePage(ctx context.Context, page int) ([]models.Job, error) {
	searchURL := fmt.Sprintf("%s/public/search?page=%d&query=%s&rows=%d",
		s.baseURL,
		page,
		url.QueryEscape(s.query),
		s.pageSize)

	log.Info().
		Int("page", page).
		Int("pageSize", s.pageSize).
		Str("query", s.query).
		Str("scraper", s.displayName).
		Str("url", searchURL).
		Msg("Scraping JobCloud search page")

	req, err := http.NewRequestWithContext(ctx, "GET", searchURL, nil)
	if err != nil {
		return nil, apperrors.NewScrapingError(s.displayName, searchURL, err)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, apperrors.NewScrapingError(s.displayName, searchURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, apperrors.NewScrapingError(
			s.displayName,
			searchURL,
			fmt.Errorf("unexpected status code: %d", resp.StatusCode),
		)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("error reading response body: %w", err)
	}

	var searchResponse struct {
		Documents []json.RawMessage `json:"documents"`
	}
	if err := json.Unmarshal(body, &searchResponse); err != nil {
		return nil, fmt.Errorf("error unmarshaling response: %w", err)
	}

	var jobs []models.Job
	for _, doc := range searchResponse.Documents {
		var jobData struct {
			JobID string `json:"job_id"`
		}
		if err := json.Unmarshal(doc, &jobData); err != nil {
			log.Warn().Err(err).Msg("Error parsing job data")
			continue
		}

		job, err := s.jobFetcher.FetchJob(ctx, jobData.JobID)
		if err != nil {
			log.Warn().Err(err).Str("jobID", jobData.JobID).Msg("Error fetching job details")
			continue
		}

		jobs = append(jobs, *job)
	}

	return jobs, nil
}

func (s *JobsChScraper) Name() string {
	return s.displayName
}

// JobsChFetcher impls the JobFetcher Interface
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

func (f *JobsChFetcher) FetchJob(ctx context.Context, jobID string) (*models.Job, error) {
	detailURL := fmt.Sprintf("%s/public/search/job/%s", f.baseURL, jobID)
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

	job := &models.Job{
		URL:         detailURL,
		Description: string(body),
	}

	return job, nil
}
