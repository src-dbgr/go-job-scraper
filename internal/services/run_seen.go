package services

import (
	"context"
	"sort"
	"sync"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
)

// seenSaveTimeout bounds one bulk update of lastSeen.
const seenSaveTimeout = 5 * time.Second

// seenURLs collects the URLs of the stored jobs a run found again among its search hits,
// so that the run can update their lastSeen in one bulk write per search page instead of
// one write per job. Hits the scraper reports through KnownSkipped belong to the page it
// is scraping; jobs found stored meanwhile by the workers carry the page they were
// found on. Safe for concurrent use.
type seenURLs struct {
	mu      sync.Mutex
	current []string         // reported during the current ScrapePage call
	byPage  map[int][]string // found by the workers, by search page (0 = unknown)
}

// addCurrent adds a hit of the page being scraped.
func (s *seenURLs) addCurrent(url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = append(s.current, url)
}

// add adds a hit found on search page page (0 = unknown).
func (s *seenURLs) add(url string, page int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byPage == nil {
		s.byPage = map[int][]string{}
	}
	s.byPage[page] = append(s.byPage[page], url)
}

// take returns the collected URLs by page, the current ones under currentPage (0 =
// unknown), and starts a new batch.
func (s *seenURLs) take(currentPage int) map[int][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.byPage
	s.byPage = nil
	if len(s.current) > 0 {
		if out == nil {
			out = map[int][]string{}
		}
		out[currentPage] = append(out[currentPage], s.current...)
		s.current = nil
	}
	return out
}

// WithSeenStore makes the service record that the jobs it finds again are still listed:
// after each search page it sets lastSeen of the known hits of that page with one bulk
// update (storage.SeenStore), without fetching or processing them again. A failure only
// logs a warning; the run goes on.
func WithSeenStore(store storage.SeenStore) Option {
	return func(s *ScraperService) { s.seen = store }
}

// stampSeen marks freshly scraped jobs as found at at on search page page (0 =
// unknown) by the scraper key: a job saved from them carries firstSeen = lastSeen = at,
// lastSeenPage and its source.
func stampSeen(jobs []models.Job, key string, at time.Time, page int) {
	at = at.UTC()
	for i := range jobs {
		t := at
		jobs[i].Source = key
		jobs[i].FirstSeen, jobs[i].LastSeen = &t, &t
		jobs[i].LastSeenPage = page
	}
}

// flushSeen sets lastSeen of the URLs collected in c to at and lastSeenPage to their
// search page, the hits reported during the current ScrapePage call to page (see
// WithSeenStore); one bulk update per page. Like saveSource it also runs right after
// the run was cancelled, with a short timeout of its own: the hits were found, so the
// observation is kept.
func (s *ScraperService) flushSeen(ctx context.Context, c *runCounters, at time.Time, page int) {
	byPage := c.seen.take(page)
	if s.seen == nil || len(byPage) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), seenSaveTimeout)
	defer cancel()
	pages := make([]int, 0, len(byPage))
	for p := range byPage {
		pages = append(pages, p)
	}
	sort.Ints(pages)
	for _, p := range pages {
		urls := byPage[p]
		matched, err := s.seen.MarkJobsSeen(ctx, urls, at.UTC(), p)
		if err != nil {
			log.Warn().Err(err).Str("scraper", c.key).Int("jobs", len(urls)).Int("page", p).
				Msg("Failed to update lastSeen of known jobs; the run goes on")
			continue
		}
		log.Debug().Str("scraper", c.key).Int("jobs", len(urls)).Int("page", p).Int64("matched", matched).
			Msg("Updated lastSeen of known jobs")
	}
}
