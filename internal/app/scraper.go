package app

import (
	"job-scraper/internal/config"
	"job-scraper/internal/scraper"
	"job-scraper/internal/scraper/jobsch"
	"net/http"

	"github.com/rs/zerolog/log"
)

func initScrapers(cfg *config.Config) map[string]scraper.Scraper {
	client := &http.Client{}
	scrapers := make(map[string]scraper.Scraper)

	if s := buildJobCloudScraper(client, cfg, scraper.JobsChScraperName, "Jobs.ch"); s != nil {
		scrapers[scraper.JobsChScraperName] = s
	}
	if s := buildJobCloudScraper(client, cfg, scraper.JobUpScraperName, "Jobup.ch"); s != nil {
		scrapers[scraper.JobUpScraperName] = s
	}

	if len(scrapers) == 0 {
		log.Fatal().Msg("No scrapers configured")
	}

	return scrapers
}

func buildJobCloudScraper(
	client *http.Client,
	cfg *config.Config,
	key string,
	displayName string,
) scraper.PaginatedScraper {
	scraperCfg := cfg.Scrapers[key]
	if scraperCfg == nil {
		log.Warn().Str("scraper", key).Msg("Scraper configuration not found, skipping")
		return nil
	}

	baseURL := scraperCfg.BaseURL
	fetcher := jobsch.NewJobsChFetcher(client, baseURL)

	jobsChConfig := jobsch.Config{
		BaseURL:     baseURL,
		MaxPages:    scraperCfg.MaxPages,
		PageSize:    scraperCfg.PageSize,
		Query:       scraperCfg.Query,
		DisplayName: displayName,
		JobFetcher:  fetcher,
	}

	baseScraper := jobsch.NewJobsChScraper(jobsChConfig)
	return scraper.NewPaginatedMetricsDecorator(baseScraper)
}
