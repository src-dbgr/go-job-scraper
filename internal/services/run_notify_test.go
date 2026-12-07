package services

import (
	"context"
	"sort"
	"sync"
	"testing"

	"job-scraper/internal/models"
)

// recordingHandler records what NotifyNewJobs got.
type recordingHandler struct {
	mu    sync.Mutex
	calls int
	key   string
	urls  []string
	desc  bool // a job came with a description
	ctxOK bool // the context was live
	panic bool
}

func (h *recordingHandler) NotifyNewJobs(ctx context.Context, key string, jobs []models.Job) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	h.key = key
	h.ctxOK = ctx.Err() == nil
	for _, j := range jobs {
		h.urls = append(h.urls, j.URL)
		h.desc = h.desc || j.Description != ""
	}
	if h.panic {
		panic("handler broke")
	}
}

// describingProcessor processes by outcome like scriptedProcessor and adds a description.
type describingProcessor struct{ scriptedProcessor }

func (p *describingProcessor) Process(ctx context.Context, job models.Job) (models.Job, error) {
	job, err := p.scriptedProcessor.Process(ctx, job)
	job.Description = "long text"
	return job, err
}

func TestNewJobsHandlerGetsOnlySavedJobsAfterTheRun(t *testing.T) {
	outcomes := []string{outcomeOK, outcomeKnown, outcomeNonIT, outcomeFail, outcomeFetch, outcomeOK}
	h := &recordingHandler{}
	svc := NewScraperService(context.Background(), &knownStorage{urls: knownURLs(outcomes)},
		&describingProcessor{*newScriptedProcessor()}, 0, WithNewJobsHandler(h))

	if _, err := svc.ExecuteScraping(context.Background(), "jobsch", &accountingScraper{outcomes: outcomes}, 1); err == nil {
		t.Log("run ended without error")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.calls != 1 || h.key != "jobsch" || !h.ctxOK {
		t.Fatalf("calls %d, key %q, live ctx %v; want one call for jobsch with a live context", h.calls, h.key, h.ctxOK)
	}
	sort.Strings(h.urls)
	want := []string{accountingURL(outcomeOK, 0), accountingURL(outcomeOK, 5)}
	if len(h.urls) != 2 || h.urls[0] != want[0] || h.urls[1] != want[1] {
		t.Errorf("urls = %v, want %v", h.urls, want)
	}
	if h.desc {
		t.Error("the handler got descriptions; they are dropped to save memory")
	}
}

func TestNewJobsHandlerNotCalledWithoutSavedJobs(t *testing.T) {
	outcomes := []string{outcomeKnown, outcomeNonIT, outcomeFail}
	h := &recordingHandler{}
	svc := NewScraperService(context.Background(), &knownStorage{urls: knownURLs(outcomes)},
		newScriptedProcessor(), 0, WithNewJobsHandler(h))
	_, _ = svc.ExecuteScraping(context.Background(), "jobsch", &accountingScraper{outcomes: outcomes}, 1)
	if h.calls != 0 {
		t.Errorf("handler called %d times for a run that saved nothing", h.calls)
	}
}

func TestNewJobsHandlerPanicDoesNotBreakTheService(t *testing.T) {
	outcomes := []string{outcomeOK}
	h := &recordingHandler{panic: true}
	svc := NewScraperService(context.Background(), &fakeStorage{}, newScriptedProcessor(), 0, WithNewJobsHandler(h))
	res, err := svc.ExecuteScraping(context.Background(), "jobsch", &accountingScraper{outcomes: outcomes}, 1)
	if err != nil || res.Status != StatusCompleted {
		t.Fatalf("run: %v, %+v; want Completed despite the handler panic", err, res)
	}
	// The key is free again.
	if _, err := svc.ExecuteScraping(context.Background(), "jobsch", &accountingScraper{outcomes: outcomes}, 1); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}
