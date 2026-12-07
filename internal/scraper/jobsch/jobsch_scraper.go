package jobsch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"job-scraper/internal/apperrors"
	"job-scraper/internal/httpx"
	"job-scraper/internal/models"
	"job-scraper/internal/scraper"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/rs/zerolog/log"
)

// ErrTooManyFailures ends a run once maxFailures search/detail fetches failed in a row:
// the portal is down or refusing us, and hammering on would not help. It wraps
// scraper.ErrAbortRun, so the ScraperService ends the run as failed.
var ErrTooManyFailures = fmt.Errorf("too many consecutive failed requests: %w", scraper.ErrAbortRun)

// defaultMaxConsecutiveFailures applies when Config.MaxConsecutiveFailures is 0.
const defaultMaxConsecutiveFailures = 5

type JobsChScraper struct {
	client      HTTPClient
	baseURL     string
	maxPages    int
	pageSize    int
	query       string
	displayName string
	jobFetcher  JobFetcher
	maxFailures int64
	// failures counts consecutive failed fetches; reset by a success and at page 1.
	failures atomic.Int64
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
	// MaxConsecutiveFailures aborts a run after this many failed fetches in a row;
	// 0 = defaultMaxConsecutiveFailures.
	MaxConsecutiveFailures int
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
	maxFailures := config.MaxConsecutiveFailures
	if maxFailures <= 0 {
		maxFailures = defaultMaxConsecutiveFailures
	}
	return &JobsChScraper{
		maxFailures: int64(maxFailures),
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
			allJobs = append(allJobs, jobs...)
			if errors.Is(err, ErrTooManyFailures) {
				return allJobs, err
			}
			if err != nil {
				log.Error().Err(err).Int("page", page).Msg("Error scraping page")
				continue
			}
			if hitCount == 0 {
				return allJobs, nil
			}
		}
	}
	return allJobs, nil
}

// ScrapePage fetches one search page. If skipURLs is set, known job detail URLs are not fetched.
// hitCount is the number of search hits on the page (before skip); 0 means end of results.
//
// Page 1 starts a new run and resets the failure count. Once maxFailures fetches failed in
// a row, ScrapePage returns ErrTooManyFailures (with the jobs fetched so far) and sends no
// further requests until the next run starts at page 1.
func (s *JobsChScraper) ScrapePage(ctx context.Context, page int, skipURLs map[string]bool) ([]models.Job, int, error) {
	if page == 1 {
		s.failures.Store(0)
	}
	if err := s.tripped(); err != nil {
		return nil, 0, err
	}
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
		return nil, 0, s.fail(ctx, apperrors.NewScrapingError(s.displayName, searchURL, err))
	}
	defer func() { _ = resp.Body.Close() }() // a Close error on a client response body is not actionable

	if resp.StatusCode != http.StatusOK {
		discard(resp.Body)
		return nil, 0, s.fail(ctx, apperrors.NewScrapingError(
			s.displayName,
			searchURL,
			fmt.Errorf("unexpected status code: %d", resp.StatusCode),
		))
	}
	s.failures.Store(0)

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
	observer := scraper.RunObserverFrom(ctx)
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
			observer.KnownSkipped(detailURL)
			continue
		}

		job, err := s.jobFetcher.FetchJob(ctx, jobData.JobID)
		if err != nil {
			log.Warn().Err(err).Str("jobID", jobData.JobID).Msg("Error fetching job details")
			if ctx.Err() == nil {
				observer.FetchFailed()
			}
			if err := s.fail(ctx, err); errors.Is(err, ErrTooManyFailures) {
				return jobs, hitCount, err
			}
			continue
		}
		s.failures.Store(0)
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

// fail counts a failed fetch (cancellation does not count) and turns err into
// ErrTooManyFailures once the limit is reached.
func (s *JobsChScraper) fail(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	if s.failures.Add(1) >= s.maxFailures {
		log.Error().Err(err).Int64("failures", s.maxFailures).Str("scraper", s.displayName).
			Msg("Aborting run after consecutive failed requests")
		//nolint:errorlint // only ErrTooManyFailures is meant to match; the last error is context
		return fmt.Errorf("%s: %w (%d in a row, last: %v)", s.displayName, ErrTooManyFailures, s.maxFailures, err)
	}
	return err
}

func (s *JobsChScraper) tripped() error {
	if s.failures.Load() >= s.maxFailures {
		return fmt.Errorf("%s: %w (%d in a row)", s.displayName, ErrTooManyFailures, s.maxFailures)
	}
	return nil
}

// discard reads up to 64 KiB of an unused body so the connection can be reused.
func discard(body io.Reader) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 64<<10))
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
	defer func() { _ = resp.Body.Close() }() // a Close error on a client response body is not actionable

	if resp.StatusCode != http.StatusOK {
		discard(resp.Body)
		return nil, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("error reading response body: %w", err)
	}

	return &models.Job{
		URL:         detailURL,
		Link:        JobLink(f.baseURL, jobID),
		Description: string(CompactDetail(body)), // what the processor reads
		SourceData:  string(body),                // kept unshortened in job_sources
	}, nil
}

// JobLink returns the public posting page (the page a browser shows) of jobID on the
// JobCloud portal behind apiBaseURL, e.g. https://www.jobs.ch/api/v1 ->
// https://www.jobs.ch/de/stellenangebote/detail/<id>/. It returns "" if apiBaseURL has no host.
//
// The link is built from the job ID and the portal host on purpose: the detail response
// the scraper stores carries no field with the public URL that our data shows reliably
// (no slug/links in the known fields or fixtures). jobup.ch is the French-language
// portal and uses /fr/emplois/detail/<id>/; every other host gets the jobs.ch path.
func JobLink(apiBaseURL, jobID string) string {
	u, err := url.Parse(apiBaseURL)
	if err != nil || u.Host == "" || jobID == "" {
		return ""
	}
	path := "/de/stellenangebote/detail/"
	if host := u.Hostname(); host == "jobup.ch" || strings.HasSuffix(host, ".jobup.ch") {
		path = "/fr/emplois/detail/"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: path + jobID + "/"}).String()
}
