package processor

import (
	"context"
	"errors"
	"job-scraper/internal/models"
	"sync"
	"time"
)

// JobProcessor structures one scraped job. An error that wraps ErrSkipped means the job
// was deliberately left out (e.g. not an IT job); it is not a failure.
type JobProcessor interface {
	Process(ctx context.Context, job models.Job) (models.Job, error)
}

// ErrSkipped marks a job a processor deliberately does not return because it is not
// relevant (the prompt skips non-IT postings, apprenticeships and internships). Test
// with errors.Is; a *SkipError carries the details.
var ErrSkipped = errors.New("job skipped as not relevant")

// SkipError is the error of a deliberately skipped job; it matches ErrSkipped.
type SkipError struct {
	Reason      string // why the job was skipped, for logs
	SourceTitle string // the job title from the source data, if known
}

func (e *SkipError) Error() string { return ErrSkipped.Error() + ": " + e.Reason }

// Is makes errors.Is(err, ErrSkipped) true for every *SkipError.
func (e *SkipError) Is(target error) bool { return target == ErrSkipped }

// RunStats sums the LLM requests of one scrape run. A processor adds to the RunStats
// in the context of Process (see WithRunStats). Safe for concurrent use.
type RunStats struct {
	mu sync.Mutex
	s  RunStatsSnapshot
}

// RunStatsSnapshot is a copy of the sums of a RunStats.
type RunStatsSnapshot struct {
	Requests         int           // LLM requests sent, retries included
	FailedRequests   int           // requests without a usable response
	Duration         time.Duration // time of all requests, without slot waits
	SlotWait         time.Duration // time jobs waited for a free request slot
	PromptTokens     int64
	CompletionTokens int64
}

// AddRequest records one LLM request: its duration, the slot wait before it, the
// tokens of its usage and whether it failed.
func (r *RunStats) AddRequest(duration, slotWait time.Duration, promptTokens, completionTokens int, failed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.s.Requests++
	if failed {
		r.s.FailedRequests++
	}
	r.s.Duration += duration
	r.s.SlotWait += slotWait
	r.s.PromptTokens += int64(promptTokens)
	r.s.CompletionTokens += int64(completionTokens)
}

// Snapshot returns the current sums.
func (r *RunStats) Snapshot() RunStatsSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.s
}

type runStatsKey struct{}

// WithRunStats returns a context whose Process calls add their LLM requests to stats.
func WithRunStats(ctx context.Context, stats *RunStats) context.Context {
	return context.WithValue(ctx, runStatsKey{}, stats)
}

// RunStatsFrom returns the RunStats of ctx, or nil.
func RunStatsFrom(ctx context.Context) *RunStats {
	stats, _ := ctx.Value(runStatsKey{}).(*RunStats)
	return stats
}
