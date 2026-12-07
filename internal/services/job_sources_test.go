package services

import (
	"context"
	"errors"
	"sync"
	"testing"

	"job-scraper/internal/models"
	"job-scraper/internal/storage"
)

// recordingSources is a storage.SourceStore in memory.
type recordingSources struct {
	mu   sync.Mutex
	srcs map[string]models.JobSource
	err  error
}

func (r *recordingSources) SaveJobSource(_ context.Context, src models.JobSource) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	if r.srcs == nil {
		r.srcs = map[string]models.JobSource{}
	}
	r.srcs[src.URL] = src
	return nil
}

// rawScraper is an accountingScraper whose jobs carry raw source data, like the
// JobCloud scraper's detail JSON.
type rawScraper struct{ accountingScraper }

func (r *rawScraper) ScrapePage(ctx context.Context, page int, skip map[string]bool) ([]models.Job, int, error) {
	jobs, hits, err := r.accountingScraper.ScrapePage(ctx, page, skip)
	for i := range jobs {
		jobs[i].Description = `{"title":"compact"}`
		jobs[i].SourceData = `{"title":"raw ` + jobs[i].URL + `"}`
		jobs[i].Link = jobs[i].URL + "/page"
	}
	return jobs, hits, err
}

// summarizingProcessor replaces the description like the LLM processor does.
type summarizingProcessor struct{ scriptedProcessor }

func (p *summarizingProcessor) Process(ctx context.Context, job models.Job) (models.Job, error) {
	out, err := p.scriptedProcessor.Process(ctx, job)
	out.Description = "LLM summary"
	return out, err
}

func TestSavedJobsKeepTheirSourceData(t *testing.T) {
	outcomes := []string{outcomeOK, outcomeOK, outcomeKnown, outcomeNonIT, outcomeFail}
	sources := &recordingSources{}
	svc := NewScraperService(context.Background(), &knownStorage{urls: knownURLs(outcomes)},
		&summarizingProcessor{*newScriptedProcessor()}, 0, WithSourceStore(sources))

	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &rawScraper{accountingScraper{outcomes: outcomes}}, 1)
	if err != nil || res.ProcessedJobs != 2 {
		t.Fatalf("run: %+v, %v", res, err)
	}

	if len(sources.srcs) != 2 {
		t.Fatalf("sources stored for %d jobs, want only the 2 saved ones: %v", len(sources.srcs), sources.srcs)
	}
	for i, o := range outcomes {
		url := accountingURL(o, i)
		src, ok := sources.srcs[url]
		if o != outcomeOK {
			if ok {
				t.Errorf("%s: source stored for a job that was not saved", url)
			}
			continue
		}
		if !ok {
			t.Fatalf("%s: no source stored", url)
		}
		if src.Data != `{"title":"raw `+url+`"}` {
			t.Errorf("%s: data = %q, want the raw source data", url, src.Data)
		}
		if src.Source != "jobsch" || src.Link != url+"/page" || len(src.Hash) != 64 || src.FetchedAt.IsZero() {
			t.Errorf("%s: source = %+v", url, src)
		}
	}
}

func TestFailedSourceSaveKeepsTheJob(t *testing.T) {
	sources := &recordingSources{err: errors.New("disk full")}
	store := &fakeStorage{}
	svc := NewScraperService(context.Background(), store, &summarizingProcessor{*newScriptedProcessor()}, 0,
		WithSourceStore(sources))

	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &rawScraper{accountingScraper{outcomes: []string{outcomeOK}}}, 1)
	if err != nil || res.Status != StatusCompleted || res.ProcessedJobs != 1 || res.FailedJobs != 0 {
		t.Fatalf("a failed source save must not fail the job: %+v, %v", res, err)
	}
	if store.saved.Load() != 1 {
		t.Errorf("saved jobs = %d, want 1", store.saved.Load())
	}
}

// existingStorage reports every job as stored in the meantime.
type existingStorage struct{ fakeStorage }

func (*existingStorage) SaveJob(context.Context, models.Job) error { return storage.ErrJobExists }

func TestJobStoredMeanwhileKeepsItsSource(t *testing.T) {
	sources := &recordingSources{}
	svc := NewScraperService(context.Background(), &existingStorage{}, &summarizingProcessor{*newScriptedProcessor()}, 0,
		WithSourceStore(sources))

	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &rawScraper{accountingScraper{outcomes: []string{outcomeOK}}}, 1)
	if err != nil || res.ProcessedJobs != 1 || res.FailedJobs != 0 {
		t.Fatalf("a known URL is no failure: %+v, %v", res, err)
	}
	if len(sources.srcs) != 0 {
		t.Errorf("source of a job not inserted by this run was stored: %v", sources.srcs)
	}
}

func TestSourceIsSavedAfterCancel(t *testing.T) {
	sources := &recordingSources{}
	svc := &ScraperService{sources: sources}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.saveSource(ctx, models.Job{URL: "u", SourceData: "raw"}, "jobsch")
	if sources.srcs["u"].Data != "raw" {
		t.Errorf("source not saved with a cancelled run context: %v", sources.srcs)
	}
}
