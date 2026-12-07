package services

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/scraper"
)

// seenCall is one MarkJobsSeen call.
type seenCall struct {
	urls []string
	at   time.Time
	page int
}

// recordingSeen is a storage.SeenStore in memory.
type recordingSeen struct {
	mu    sync.Mutex
	calls []seenCall
	err   error
}

func (r *recordingSeen) MarkJobsSeen(_ context.Context, urls []string, at time.Time, page int) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, seenCall{urls: slices.Clone(urls), at: at, page: page})
	return int64(len(urls)), r.err
}

// savingStorage is a knownStorage that keeps the saved jobs.
type savingStorage struct {
	knownStorage
	mu   sync.Mutex
	jobs []models.Job
}

func (s *savingStorage) SaveJob(_ context.Context, job models.Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = append(s.jobs, job)
	return nil
}

// pagedScraper serves pages of hits by URL, reports the known ones like the JobCloud
// scraper does and returns the others as jobs.
type pagedScraper struct{ pages [][]string }

func (p *pagedScraper) Name() string                                 { return "paged" }
func (p *pagedScraper) Scrape(context.Context) ([]models.Job, error) { return nil, nil }
func (p *pagedScraper) ScrapePage(ctx context.Context, page int, skip map[string]bool) ([]models.Job, int, error) {
	if page > len(p.pages) {
		return nil, 0, nil
	}
	var jobs []models.Job
	for _, url := range p.pages[page-1] {
		if skip[url] {
			scraper.RunObserverFrom(ctx).KnownSkipped(url)
			continue
		}
		jobs = append(jobs, models.Job{URL: url})
	}
	return jobs, len(p.pages[page-1]), nil
}

// countingProcessor counts the jobs it processes, as the LLM would.
type countingProcessor struct {
	mu   sync.Mutex
	urls []string
}

func (p *countingProcessor) Process(_ context.Context, job models.Job) (models.Job, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.urls = append(p.urls, job.URL)
	// A fresh result, as the LLM processor builds it: the run must carry over what it
	// observed.
	return models.Job{URL: job.URL, Title: "Go Developer"}, nil
}

// fixedClock returns a clock that returns t, t+1m, t+2m, ... in turn.
func fixedClock(t time.Time) func() time.Time {
	var mu sync.Mutex
	n := 0
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		n++
		return t.Add(time.Duration(n-1) * time.Minute)
	}
}

func TestKnownHitsUpdateLastSeenPerPageWithoutProcessing(t *testing.T) {
	known := []string{"https://example.test/k1", "https://example.test/k2", "https://example.test/k3"}
	pages := [][]string{
		{known[0], "https://example.test/new1", known[1]},
		{known[2], "https://example.test/new2"},
	}
	store := &savingStorage{knownStorage: knownStorage{urls: known}}
	seen := &recordingSeen{}
	proc := &countingProcessor{}
	start := time.Date(2026, 12, 7, 6, 0, 0, 0, time.FixedZone("CET", 3600))
	svc := NewScraperService(context.Background(), store, proc, 0, WithSeenStore(seen))
	svc.now = fixedClock(start)

	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &pagedScraper{pages: pages}, 5)
	if err != nil || res.ProcessedJobs != 2 || res.SkippedKnown != 3 {
		t.Fatalf("run: %+v, %v", res, err)
	}

	// One bulk update per search page, with the known URLs of that page and the time
	// the page was requested, in UTC.
	if len(seen.calls) != 2 {
		t.Fatalf("MarkJobsSeen calls = %+v, want one per page with known hits", seen.calls)
	}
	if !slices.Equal(seen.calls[0].urls, known[:2]) || !slices.Equal(seen.calls[1].urls, known[2:]) {
		t.Errorf("seen URLs = %v / %v, want %v / %v", seen.calls[0].urls, seen.calls[1].urls, known[:2], known[2:])
	}
	if want := start.UTC(); !seen.calls[0].at.Equal(want) || seen.calls[0].at.Location() != time.UTC {
		t.Errorf("first page seen at %v, want %v in UTC", seen.calls[0].at, want)
	}
	if !seen.calls[1].at.Equal(start.Add(time.Minute)) {
		t.Errorf("second page seen at %v, want %v", seen.calls[1].at, start.Add(time.Minute))
	}
	if seen.calls[0].page != 1 || seen.calls[1].page != 2 {
		t.Errorf("pages = %d, %d, want 1, 2", seen.calls[0].page, seen.calls[1].page)
	}

	// Known hits were neither fetched nor processed.
	slices.Sort(proc.urls)
	if want := []string{"https://example.test/new1", "https://example.test/new2"}; !slices.Equal(proc.urls, want) {
		t.Errorf("processed %v, want only the new jobs %v", proc.urls, want)
	}

	// New jobs carry firstSeen = lastSeen = the time of their page and the scraper key.
	if len(store.jobs) != 2 {
		t.Fatalf("saved %d jobs, want 2", len(store.jobs))
	}
	for _, job := range store.jobs {
		want := start.UTC()
		if job.URL == "https://example.test/new2" {
			want = start.Add(time.Minute).UTC()
		}
		wantPage := 1
		if job.URL == "https://example.test/new2" {
			wantPage = 2
		}
		if job.LastSeenPage != wantPage {
			t.Errorf("%s: lastSeenPage = %d, want %d", job.URL, job.LastSeenPage, wantPage)
		}
		if job.Source != "jobsch" || job.FirstSeen == nil || job.LastSeen == nil ||
			!job.FirstSeen.Equal(want) || !job.LastSeen.Equal(want) || job.FirstSeen.Location() != time.UTC {
			t.Errorf("%s: source/firstSeen/lastSeen = %q/%v/%v, want jobsch/%v/%v", job.URL, job.Source, job.FirstSeen, job.LastSeen, want, want)
		}
	}
}

func TestJobStoredMeanwhileIsMarkedSeen(t *testing.T) {
	seen := &recordingSeen{}
	svc := NewScraperService(context.Background(), &existingStorage{}, newScriptedProcessor(), 0, WithSeenStore(seen))

	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &accountingScraper{outcomes: []string{outcomeOK}}, 1)
	if err != nil || res.SkippedKnown != 1 {
		t.Fatalf("run: %+v, %v", res, err)
	}
	var urls []string
	for _, c := range seen.calls {
		urls = append(urls, c.urls...)
	}
	if want := []string{accountingURL(outcomeOK, 0)}; !slices.Equal(urls, want) {
		t.Errorf("seen URLs = %v, want the job stored meanwhile %v", urls, want)
	}
	if seen.calls[0].page != 1 {
		t.Errorf("page = %d, want 1, the page the job was found on", seen.calls[0].page)
	}
}

// legacyScraper only has ScrapePages: the run takes the fallback path, which gets known
// jobs returned and must mark them as seen too (page unknown).
type legacyScraper struct{ urls []string }

func (l *legacyScraper) Name() string { return "legacy" }
func (l *legacyScraper) Scrape(ctx context.Context) ([]models.Job, error) {
	return l.ScrapePages(ctx, 1)
}
func (l *legacyScraper) ScrapePages(context.Context, int) ([]models.Job, error) {
	jobs := make([]models.Job, len(l.urls))
	for i, u := range l.urls {
		jobs[i] = models.Job{URL: u}
	}
	return jobs, nil
}

func TestFallbackPathMarksKnownJobsSeen(t *testing.T) {
	known := "https://example.test/known"
	seen := &recordingSeen{}
	store := &savingStorage{knownStorage: knownStorage{urls: []string{known}}}
	svc := NewScraperService(context.Background(), store, &countingProcessor{}, 0, WithSeenStore(seen))
	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &legacyScraper{urls: []string{known, "https://example.test/new"}}, 1)
	if err != nil || res.SkippedKnown != 1 || res.ProcessedJobs != 1 {
		t.Fatalf("run: %+v, %v", res, err)
	}
	if len(seen.calls) != 1 || !slices.Equal(seen.calls[0].urls, []string{known}) || seen.calls[0].page != 0 {
		t.Errorf("MarkJobsSeen calls = %+v, want the known job with page 0 (unknown)", seen.calls)
	}
	if len(store.jobs) != 1 || store.jobs[0].LastSeenPage != 0 || store.jobs[0].LastSeen == nil {
		t.Errorf("saved = %+v, want the new job with lastSeen and no page", store.jobs)
	}
}

func TestFailedSeenUpdateDoesNotFailTheRun(t *testing.T) {
	outcomes := []string{outcomeKnown, outcomeOK}
	seen := &recordingSeen{err: errors.New("mongo down")}
	store := &knownStorage{urls: knownURLs(outcomes)}
	svc := NewScraperService(context.Background(), store, newScriptedProcessor(), 0, WithSeenStore(seen))

	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &accountingScraper{outcomes: outcomes}, 1)
	if err != nil || res.Status != StatusCompleted || res.ProcessedJobs != 1 || res.SkippedKnown != 1 {
		t.Fatalf("a failed lastSeen update must not fail the run: %+v, %v", res, err)
	}
	if len(seen.calls) != 1 {
		t.Errorf("MarkJobsSeen calls = %d, want 1", len(seen.calls))
	}
}

func TestNoSeenStoreDropsSeenURLs(t *testing.T) {
	outcomes := []string{outcomeKnown, outcomeKnown}
	svc := NewScraperService(context.Background(), &knownStorage{urls: knownURLs(outcomes)}, newScriptedProcessor(), 0)
	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &accountingScraper{outcomes: outcomes}, 1)
	if err != nil || res.SkippedKnown != 2 {
		t.Fatalf("run without a seen store: %+v, %v", res, err)
	}
}
