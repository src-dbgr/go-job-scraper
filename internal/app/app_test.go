package app

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// recorder records the order of shutdown steps and checks each step's context.
type recorder struct {
	t     *testing.T
	mu    sync.Mutex
	steps []string
}

func (r *recorder) record(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, name)
}

// step returns a step func that records name, checks ctx is live with a deadline and
// returns err.
func (r *recorder) step(name string, err error) func(context.Context) error {
	return func(ctx context.Context) error {
		r.record(name)
		if ctx.Err() != nil {
			r.t.Errorf("%s: ctx already done: %v", name, ctx.Err())
		}
		if _, ok := ctx.Deadline(); !ok {
			r.t.Errorf("%s: ctx has no deadline", name)
		}
		return err
	}
}

var testTimeouts = shutdownTimeouts{runs: time.Second, server: time.Second, storage: time.Second}

func TestShutdownOrderWithCancelledContext(t *testing.T) {
	r := &recorder{t: t}
	steps := shutdownSteps{
		stopScheduler: func() { r.record("scheduler") },
		awaitRuns:     r.step("runs", nil),
		stopServer:    r.step("server", nil),
		closeStorage:  r.step("storage", nil),
	}

	// Shutdown is usually called with the already cancelled signal context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := shutdown(ctx, steps, testTimeouts); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	want := []string{"scheduler", "runs", "server", "storage"}
	if !slices.Equal(r.steps, want) {
		t.Fatalf("order = %v, want %v", r.steps, want)
	}
}

func TestShutdownRunsAllStepsAndJoinsErrors(t *testing.T) {
	r := &recorder{t: t}
	errServer := errors.New("server failed")
	errStorage := errors.New("storage failed")
	steps := shutdownSteps{
		stopScheduler: func() { r.record("scheduler") },
		// The runs step times out, like ScraperService.Shutdown with a stuck run.
		awaitRuns: func(ctx context.Context) error {
			r.record("runs")
			<-ctx.Done()
			return ctx.Err()
		},
		stopServer:   r.step("server", errServer),
		closeStorage: r.step("storage", errStorage),
	}

	timeouts := testTimeouts
	timeouts.runs = 20 * time.Millisecond
	err := shutdown(context.Background(), steps, timeouts)

	for _, want := range []error{context.DeadlineExceeded, errServer, errStorage} {
		if !errors.Is(err, want) {
			t.Errorf("error %v does not wrap %v", err, want)
		}
	}
	// Storage is closed even though the runs timed out.
	want := []string{"scheduler", "runs", "server", "storage"}
	if !slices.Equal(r.steps, want) {
		t.Fatalf("order = %v, want %v", r.steps, want)
	}
}

// captureLog sends the global logger to a buffer for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })
	return &buf
}

func TestShutdownLogsClosingLine(t *testing.T) {
	ok := func(context.Context) error { return nil }
	steps := shutdownSteps{stopScheduler: func() {}, awaitRuns: ok, stopServer: ok, closeStorage: ok}

	buf := captureLog(t)
	if err := shutdown(context.Background(), steps, testTimeouts); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, `"level":"info"`) || !strings.Contains(out, `"message":"Shutdown complete"`) ||
		!strings.Contains(out, `"shutdown_duration"`) {
		t.Errorf("log = %s, want an info line \"Shutdown complete\" with shutdown_duration", out)
	}

	steps.closeStorage = func(context.Context) error { return errors.New("storage failed") }
	buf.Reset()
	if err := shutdown(context.Background(), steps, testTimeouts); err == nil {
		t.Fatal("shutdown: err = nil, want the storage error")
	}
	out = buf.String()
	if strings.Contains(out, "Shutdown complete") ||
		!strings.Contains(out, `"message":"Shutdown incomplete"`) || !strings.Contains(out, "storage failed") {
		t.Errorf("log = %s, want an error line \"Shutdown incomplete\" with the error", out)
	}
}
