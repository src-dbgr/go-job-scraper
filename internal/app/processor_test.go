package app

import (
	"context"
	"errors"
	"testing"

	"job-scraper/internal/models"
)

type stubProcessor struct {
	out         models.Job
	err         error
	concurrency int
}

func (s stubProcessor) Process(context.Context, models.Job) (models.Job, error) { return s.out, s.err }
func (s stubProcessor) Concurrency() int                                        { return s.concurrency }

type plainProcessor struct{}

func (plainProcessor) Process(_ context.Context, job models.Job) (models.Job, error) {
	return models.Job{URL: job.URL}, nil
}

func TestKeepSourceFieldsCopiesLink(t *testing.T) {
	in := models.Job{URL: "https://www.jobup.ch/api/v1/public/search/job/1", Link: "https://www.jobup.ch/fr/emplois/detail/1/"}

	out, err := keepSourceFields{stubProcessor{out: models.Job{URL: in.URL, Title: "Dev"}}}.Process(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if out.Link != in.Link || out.Title != "Dev" {
		t.Errorf("got %+v, want Link %q and the processed title", out, in.Link)
	}

	// A link set by the processor wins.
	out, _ = keepSourceFields{stubProcessor{out: models.Job{Link: "other"}}}.Process(context.Background(), in)
	if out.Link != "other" {
		t.Errorf("Link = %q, want the processor's", out.Link)
	}

	// Errors pass through.
	wantErr := errors.New("llm down")
	if _, err := (keepSourceFields{stubProcessor{err: wantErr}}).Process(context.Background(), in); !errors.Is(err, wantErr) {
		t.Errorf("err = %v, want %v", err, wantErr)
	}
}

func TestKeepSourceFieldsConcurrency(t *testing.T) {
	if got := (keepSourceFields{stubProcessor{concurrency: 4}}).Concurrency(); got != 4 {
		t.Errorf("Concurrency = %d, want 4", got)
	}
	if got := (keepSourceFields{plainProcessor{}}).Concurrency(); got != 0 {
		t.Errorf("Concurrency = %d, want 0 without an inner limit", got)
	}
}
