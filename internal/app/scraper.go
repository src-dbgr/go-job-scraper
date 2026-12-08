package app

import (
	"job-scraper/internal/config"
	"job-scraper/internal/httpx"
	"job-scraper/internal/scraper"
	"job-scraper/internal/scraper/jobsch"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"
)

func initScrapers(cfg *config.Config) map[string]scraper.Scraper {
	// One connection pool for all scrapers; each scraper gets its own client so its
	// request_delay paces search and detail requests of that portal together.
	transport := httpx.NewTransport()
	scrapers := make(map[string]scraper.Scraper)

	if s := buildJobCloudScraper(transport, cfg, scraper.JobsChScraperName, "Jobs.ch"); s != nil {
		scrapers[scraper.JobsChScraperName] = s
	}
	if s := buildJobCloudScraper(transport, cfg, scraper.JobUpScraperName, "Jobup.ch"); s != nil {
		scrapers[scraper.JobUpScraperName] = s
	}

	if len(scrapers) == 0 {
		log.Fatal().Msg("No scrapers configured")
	}

	return scrapers
}

func buildJobCloudScraper(
	transport http.RoundTripper,
	cfg *config.Config,
	key string,
	displayName string,
) scraper.PaginatedScraper {
	scraperCfg := cfg.Scrapers[key]
	if scraperCfg == nil {
		log.Warn().Str("scraper", key).Msg("Scraper configuration not found, skipping")
		return nil
	}

	client := newScraperHTTPClient(transport, cfg.HTTPClient, key, scraperCfg.RequestDelay)
	baseURL := scraperCfg.BaseURL
	fetcher := jobsch.NewJobsChFetcher(client, baseURL)

	jobsChConfig := jobsch.Config{
		BaseURL:     baseURL,
		MaxPages:    scraperCfg.MaxPages,
		PageSize:    scraperCfg.PageSize,
		Query:       scraperCfg.Query,
		DisplayName: displayName,
		JobFetcher:  fetcher,
		Client:      client,

		MaxConsecutiveFailures: scraperCfg.MaxConsecutiveFailures,
	}

	baseScraper := jobsch.NewJobsChScraper(jobsChConfig)
	return scraper.NewPaginatedMetricsDecorator(key, baseScraper)
}

func newScraperHTTPClient(
	transport http.RoundTripper,
	hc config.HTTPClientConfig,
	name string,
	requestDelay time.Duration,
) *httpx.Client {
	return httpx.New(httpx.Options{
		Timeout:       hc.Timeout,
		UserAgent:     hc.UserAgent,
		MaxAttempts:   hc.MaxAttempts,
		BackoffBase:   hc.BackoffBase,
		MaxRetryAfter: hc.MaxRetryAfter,
		RequestDelay:  requestDelay,
		Name:          name,
		Transport:     transport,
	})
}
