package domains

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// ScrapingDuration is the time of one fetch operation (a search page with its
	// detail requests); see ScraperRunDuration for whole runs.
	ScrapingDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "jobscraper",
			Subsystem: "scraper",
			Name:      "operation_duration_seconds",
			Help:      "Duration of one fetch operation (search page with its detail requests)",
			Buckets:   []float64{0.1, 0.5, 1, 2, 5, 10},
		},
		[]string{"scraper", "status"},
	)

	// ScraperRunDuration is the time of a whole run (fetching, LLM processing, saving);
	// status is the run's end state: completed, completed_with_errors, failed or
	// cancelled.
	ScraperRunDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "jobscraper",
			Subsystem: "scraper",
			Name:      "run_duration_seconds",
			Help:      "Duration of a whole scrape run, including LLM processing and saving",
			Buckets:   []float64{10, 30, 60, 120, 300, 600, 900, 1200, 1800, 3600, 7200},
		},
		[]string{"scraper", "status"},
	)

	ScrapedJobsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "jobscraper",
			Subsystem: "scraper",
			Name:      "jobs_total",
			Help:      "Total number of scraped jobs",
		},
		[]string{"scraper", "status"},
	)

	// ScraperJobResults counts the jobs of scrape runs by outcome; scraper is the run's
	// key as in ScraperRunDuration. result: saved, skipped_known (already stored),
	// skipped_non_it (skipped as not relevant by the processor) or failed (detail fetch,
	// LLM or storage error). Unlike ScrapedJobsTotal (jobs returned by fetches), it
	// follows every hit of a run to its end.
	ScraperJobResults = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "jobscraper",
			Subsystem: "scraper",
			Name:      "job_results_total",
			Help:      "Jobs found by scrape runs, by outcome (saved, skipped_known, skipped_non_it, failed)",
		},
		[]string{"scraper", "result"},
	)

	ScraperErrors = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "jobscraper",
			Subsystem: "scraper",
			Name:      "errors_total",
			Help:      "Total number of scraper errors",
		},
		[]string{"scraper", "error_type"},
	)
)
