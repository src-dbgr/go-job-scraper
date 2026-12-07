package api

import "time"

// ScraperStatus is the state of the last API-triggered run of a scraper. It stays
// available after the run has ended, until the next run of that scraper replaces it.
type ScraperStatus struct {
	Name string `json:"name"`
	// Status is Running, Completed, Failed or Cancelled.
	Status     string     `json:"status"`
	Pages      int        `json:"pages"`
	Jobs       int        `json:"jobs"`       // jobs processed and saved
	TotalJobs  int        `json:"total_jobs"` // jobs found
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Error      string     `json:"error,omitempty"`
}
