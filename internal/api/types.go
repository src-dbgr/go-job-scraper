package api

import "job-scraper/internal/services"

// ScraperStatus is the state of the last run of a scraper, scheduled or API-triggered.
type ScraperStatus = services.RunStatus
