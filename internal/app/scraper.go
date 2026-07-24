package app

import (
	"job-scraper/internal/config"
	"job-scraper/internal/models"
	"job-scraper/internal/scraper"
	"job-scraper/internal/scraper/jobsch"
	"net/http"

	"github.com/rs/zerolog/log"
)

func initScrapers(cfg *config.Config) map[string]scraper.Scraper {
	client := &http.Client{}
	scrapers := make(map[string]scraper.Scraper)

	// IT/software-focused query fills Dev/Architect-relevant ads faster than an empty (all-jobs) search.
	if s := buildJobCloudScraper(client, cfg, scraper.JobsChScraperName, "Jobs.ch", "software"); s != nil {
		scrapers[scraper.JobsChScraperName] = s
	}
	if s := buildJobCloudScraper(client, cfg, scraper.JobUpScraperName, "Jobup.ch", "software"); s != nil {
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
	defaultQuery string,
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
		PageSize:    20,
		Query:       defaultQuery,
		DisplayName: displayName,
		JobFetcher:  fetcher,
		ParseFunc: func(data []byte) (*models.Job, error) {
			return &models.Job{}, nil
		},
	}

	baseScraper := jobsch.NewJobsChScraper(jobsChConfig)
	return scraper.NewPaginatedMetricsDecorator(baseScraper)
}
