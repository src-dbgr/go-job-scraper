package services

import (
	"context"
	"sync"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
)

// seenSaveTimeout bounds one bulk update of lastSeen.
const seenSaveTimeout = 5 * time.Second

// seenURLs collects the URLs of the stored jobs a run found again among its search hits
// (reported by the scraper through KnownSkipped, or found stored meanwhile), so that the
// run can update their lastSeen in one bulk write per search page instead of one write
// per job. Safe for concurrent use.
type seenURLs struct {
	mu   sync.Mutex
	urls []string
}

func (s *seenURLs) add(url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.urls = append(s.urls, url)
}

// take returns the collected URLs and starts a new batch.
func (s *seenURLs) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	urls := s.urls
	s.urls = nil
	return urls
}

// WithSeenStore makes the service record that the jobs it finds again are still listed:
// after each search page it sets lastSeen of the known hits of that page with one bulk
// update (storage.SeenStore), without fetching or processing them again. A failure only
// logs a warning; the run goes on.
func WithSeenStore(store storage.SeenStore) Option {
	return func(s *ScraperService) { s.seen = store }
}

// stampSeen marks freshly scraped jobs as found at at by the scraper key: a job saved
// from them carries firstSeen = lastSeen = at and its source.
func stampSeen(jobs []models.Job, key string, at time.Time) {
	at = at.UTC()
	for i := range jobs {
		t := at
		jobs[i].Source = key
		jobs[i].FirstSeen, jobs[i].LastSeen = &t, &t
	}
}

// flushSeen sets lastSeen of the URLs collected in c to at (see WithSeenStore). Like
// saveSource it also runs right after the run was cancelled, with a short timeout of its
// own: the hits were found, so the observation is kept.
func (s *ScraperService) flushSeen(ctx context.Context, c *runCounters, at time.Time) {
	urls := c.seen.take()
	if s.seen == nil || len(urls) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), seenSaveTimeout)
	defer cancel()
	matched, err := s.seen.MarkJobsSeen(ctx, urls, at.UTC())
	if err != nil {
		log.Warn().Err(err).Str("scraper", c.key).Int("jobs", len(urls)).
			Msg("Failed to update lastSeen of known jobs; the run goes on")
		return
	}
	log.Debug().Str("scraper", c.key).Int("jobs", len(urls)).Int64("matched", matched).
		Msg("Updated lastSeen of known jobs")
}
