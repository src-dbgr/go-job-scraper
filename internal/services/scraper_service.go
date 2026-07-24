package services

import (
	"context"
	"job-scraper/internal/models"
	"job-scraper/internal/processor"
	"job-scraper/internal/scraper"
	"job-scraper/internal/storage"
	"sync"
	"sync/atomic"

	"github.com/rs/zerolog/log"
)

const defaultProcessWorkers = 3

// ScraperService kapselt die Scraping-Logik
type ScraperService struct {
	storage   storage.Storage
	processor processor.JobProcessor
	workers   int
}

// ScrapingResult repräsentiert das Ergebnis eines Scraping-Durchlaufs
type ScrapingResult struct {
	TotalJobs     int
	ProcessedJobs int
	Status        string
	Error         error
}

func NewScraperService(storage storage.Storage, processor processor.JobProcessor) *ScraperService {
	return &ScraperService{
		storage:   storage,
		processor: processor,
		workers:   defaultProcessWorkers,
	}
}

// pageScraper can scrape one page at a time and skip known URLs before detail fetch.
type pageScraper interface {
	scraper.Scraper
	ScrapePage(ctx context.Context, page int, skipURLs map[string]bool) ([]models.Job, int, error)
}

// ExecuteScraping führt den Scraping-Workflow aus (page-by-page, skip known, parallel LLM).
func (s *ScraperService) ExecuteScraping(ctx context.Context, scr scraper.Scraper, pages int) (*ScrapingResult, error) {
	result := &ScrapingResult{Status: "Running"}

	existingURLs, err := s.storage.GetExistingURLs(ctx)
	if err != nil {
		log.Error().Err(err).Msg("Failed to fetch existing URLs")
		result.Status = "Failed"
		result.Error = err
		return result, err
	}

	var (
		mu              sync.Mutex
		processedAtomic int64
		totalAtomic     int64
	)

	processOne := func(job models.Job) {
		if err := s.processJob(ctx, job, existingURLs, &mu, &processedAtomic); err != nil {
			log.Error().Err(err).Str("job_url", job.URL).Msg("Failed to process job")
		}
	}

	if ps, ok := scr.(pageScraper); ok && pages > 0 {
		jobsCh := make(chan models.Job, 64)
		var wg sync.WaitGroup
		workers := s.workers
		if workers < 1 {
			workers = 1
		}
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobsCh {
					select {
					case <-ctx.Done():
						return
					default:
						processOne(job)
					}
				}
			}()
		}

		for page := 1; page <= pages; page++ {
			select {
			case <-ctx.Done():
				close(jobsCh)
				wg.Wait()
				result.Status = "Cancelled"
				result.TotalJobs = int(totalAtomic)
				result.ProcessedJobs = int(atomic.LoadInt64(&processedAtomic))
				return result, ctx.Err()
			default:
			}

			mu.Lock()
			skipSnapshot := make(map[string]bool, len(existingURLs))
			for u, v := range existingURLs {
				skipSnapshot[u] = v
			}
			mu.Unlock()

			pageJobs, hitCount, pageErr := ps.ScrapePage(ctx, page, skipSnapshot)
			if pageErr != nil {
				log.Error().Err(pageErr).Int("page", page).Msg("Failed to scrape page")
				continue
			}
			if hitCount == 0 {
				log.Info().Int("page", page).Msg("Empty search page, stopping pagination")
				break
			}
			atomic.AddInt64(&totalAtomic, int64(len(pageJobs)))
			for _, job := range pageJobs {
				jobsCh <- job
			}
		}

		close(jobsCh)
		wg.Wait()
		result.TotalJobs = int(totalAtomic)
		result.ProcessedJobs = int(atomic.LoadInt64(&processedAtomic))
		result.Status = "Completed"
		return result, nil
	}

	// Fallback: legacy full scrape then process
	var jobs []models.Job
	if pScraper, ok := scr.(interface {
		ScrapePages(ctx context.Context, pages int) ([]models.Job, error)
	}); ok && pages > 0 {
		jobs, err = pScraper.ScrapePages(ctx, pages)
	} else {
		jobs, err = scr.Scrape(ctx)
	}
	if err != nil {
		log.Error().Err(err).Msg("Failed to scrape jobs")
		result.Status = "Failed"
		result.Error = err
		return result, err
	}
	result.TotalJobs = len(jobs)
	for _, job := range jobs {
		select {
		case <-ctx.Done():
			result.ProcessedJobs = int(atomic.LoadInt64(&processedAtomic))
			return result, ctx.Err()
		default:
			processOne(job)
		}
	}
	result.ProcessedJobs = int(atomic.LoadInt64(&processedAtomic))
	result.Status = "Completed"
	return result, nil
}

func (s *ScraperService) processJob(
	ctx context.Context,
	job models.Job,
	existingURLs map[string]bool,
	mu *sync.Mutex,
	processed *int64,
) error {
	mu.Lock()
	if existingURLs[job.URL] {
		mu.Unlock()
		log.Info().Str("job_url", job.URL).Msg("Job already exists, skipping processing")
		return nil
	}
	mu.Unlock()

	processedJob, err := s.processor.Process(ctx, job)
	if err != nil {
		return err
	}

	if err := s.storage.SaveJob(ctx, processedJob); err != nil {
		return err
	}

	mu.Lock()
	existingURLs[job.URL] = true
	mu.Unlock()
	atomic.AddInt64(processed, 1)

	log.Info().
		Str("job_url", processedJob.URL).
		Str("job_title", processedJob.Title).
		Msg("Successfully processed and saved job")

	return nil
}
