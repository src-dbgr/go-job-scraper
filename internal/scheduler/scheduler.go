package scheduler

import (
	"context"
	"errors"
	"job-scraper/internal/scraper"
	"job-scraper/internal/services"
	"sync"

	"github.com/robfig/cron/v3"
	"github.com/rs/zerolog"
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

	mu      sync.Mutex
	stopped bool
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

// Start starts the cron scheduler and returns immediately. Scheduled runs inherit the
// values of ctx but not its cancellation: the ScraperService cancels them on shutdown
// (its base context ends together with the app context), so that they always end as
// "cancelled: shutdown". Start after Stop does nothing.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.ctx = ctx // set before cron.Start, so job goroutines see it
	s.cron.Start()
}

// Stop prevents new scheduled runs. Running ones are cancelled and awaited by the
// ScraperService.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	s.cron.Stop()
}

func (s *Scheduler) runScraper(ctx context.Context, scraper scraper.Scraper, scraperType string) {
	config := s.configs[scraperType]
	log.Info().
		Str("scraper", scraper.Name()).
		Int("pages", config.Pages).
		Msg("Starting scheduled scraping")

	// Without ctx's cancellation: the service's shutdown cause must win over the plain
	// context.Canceled of the app context.
	result, err := s.scraperService.ExecuteScraping(context.WithoutCancel(ctx), scraperType, scraper, config.Pages)
	if errors.Is(err, services.ErrAlreadyRunning) {
		log.Info().Str("scraper", scraperType).Msg("Scheduled scraping skipped, already running")
		return
	}
	if errors.Is(err, services.ErrMaintenanceRunning) {
		log.Info().Err(err).Str("scraper", scraperType).Msg("Scheduled scraping skipped, maintenance running")
		return
	}
	// ctx is the app-wide context: when it has ended, the app is shutting down, even if
	// the run saw the plain context.Canceled of ctx before ErrShuttingDown.
	if errors.Is(err, services.ErrShuttingDown) || (err != nil && ctx.Err() != nil) {
		log.Info().Err(err).Str("scraper", scraper.Name()).Msg("Scheduled scraping stopped by shutdown")
		return
	}
	if err != nil {
		level, msg := failedRunLog(result.Status)
		log.WithLevel(level).Err(err).
			Str("scraper", scraper.Name()).
			Str("status", result.Status).
			Int("total_jobs", result.TotalJobs).
			Int("processed_jobs", result.ProcessedJobs).
			Int("failed_jobs", result.FailedJobs).
			Msg(msg)
		return
	}

	log.Info().
		Str("scraper", scraper.Name()).
		Int("total_jobs", result.TotalJobs).
		Int("processed_jobs", result.ProcessedJobs).
		Str("status", result.Status).
		Msg("Scheduled scraping completed")
}

// failedRunLog returns level and message of the line that ends a scheduled run with an
// error and the given status: error only for a failed run; a run that went through but
// lost too many jobs, or one that hit its timeout, is a warning.
func failedRunLog(status string) (zerolog.Level, string) {
	switch status {
	case services.StatusCompletedWithErrors:
		return zerolog.WarnLevel, "Scheduled scraping completed with errors"
	case services.StatusCancelled:
		return zerolog.WarnLevel, "Scheduled scraping cancelled"
	}
	return zerolog.ErrorLevel, "Scheduled scraping failed"
}
