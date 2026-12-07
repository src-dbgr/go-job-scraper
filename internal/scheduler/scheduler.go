package scheduler

import (
	"context"
	"job-scraper/internal/scraper"
	"job-scraper/internal/services"

	"github.com/robfig/cron/v3"
	"github.com/rs/zerolog/log"
)

type ScraperConfig struct {
	Type     string
	Schedule cron.Schedule
	Pages    int
}

type Scheduler struct {
	scraperService *services.ScraperService
	scrapers       map[string]scraper.Scraper
	configs        map[string]ScraperConfig
	cron           *cron.Cron
	// ctx is the app-wide context handed to Start; scheduled runs derive from it.
	ctx context.Context
}

func NewScheduler(
	scraperService *services.ScraperService,
	scrapers map[string]scraper.Scraper,
	configs []ScraperConfig,
) *Scheduler {
	s := &Scheduler{
		scraperService: scraperService,
		scrapers:       scrapers,
		configs:        make(map[string]ScraperConfig),
		cron:           cron.New(),
	}

	for _, config := range configs {
		s.configs[config.Type] = config
		scraper := scrapers[config.Type]
		s.cron.Schedule(config.Schedule, cron.FuncJob(func() {
			s.runScraper(s.ctx, scraper, config.Type)
		}))
	}

	return s
}

// Start runs the cron scheduler until ctx is cancelled. Scheduled runs use ctx, so they
// are cancelled on shutdown as well.
func (s *Scheduler) Start(ctx context.Context) {
	s.ctx = ctx // set before cron.Start, so job goroutines see it
	s.cron.Start()
	<-ctx.Done()
}

// Stop prevents new scheduled runs. Running ones are cancelled and awaited by the
// ScraperService.
func (s *Scheduler) Stop() {
	s.cron.Stop()
}

func (s *Scheduler) runScraper(ctx context.Context, scraper scraper.Scraper, scraperType string) {
	config := s.configs[scraperType]
	log.Info().
		Str("scraper", scraper.Name()).
		Int("pages", config.Pages).
		Msg("Starting scheduled scraping")

	result, err := s.scraperService.ExecuteScraping(ctx, scraper, config.Pages)
	if err != nil {
		log.Error().
			Err(err).
			Str("scraper", scraper.Name()).
			Msg("Scheduled scraping failed")
		return
	}

	log.Info().
		Str("scraper", scraper.Name()).
		Int("total_jobs", result.TotalJobs).
		Int("processed_jobs", result.ProcessedJobs).
		Str("status", result.Status).
		Msg("Scheduled scraping completed")
}
