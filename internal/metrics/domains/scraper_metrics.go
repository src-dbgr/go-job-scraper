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
	// status is the run's end state in lower case (completed, failed, cancelled).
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
