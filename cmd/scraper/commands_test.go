package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"job-scraper/internal/alerts"
	"job-scraper/internal/maintenance"
)

// fakeRunners records which command ran and with which options.
type fakeRunners struct {
	ran       []string
	normalize maintenance.NormalizeOptions
	reprocess maintenance.ReprocessOptions
	backfill  maintenance.BackfillSeenOptions
	dedupe    maintenance.DedupeOptions
	verify    maintenance.VerifyListingsOptions
	alertTest alerts.TestOptions
	err       error
}

func (f *fakeRunners) runners() runners {
	return runners{
		server: func(context.Context) int { f.ran = append(f.ran, "server"); return 0 },
		normalize: func(_ context.Context, opts maintenance.NormalizeOptions, out io.Writer) error {
			f.ran = append(f.ran, "normalize")
			f.normalize = opts
			_, _ = io.WriteString(out, "report\n")
			return f.err
		},
		reprocess: func(_ context.Context, opts maintenance.ReprocessOptions, _ io.Writer) error {
			f.ran = append(f.ran, "reprocess")
			f.reprocess = opts
			return f.err
		},
		backfill: func(_ context.Context, opts maintenance.BackfillSeenOptions, _ io.Writer) error {
			f.ran = append(f.ran, "backfill-seen")
			f.backfill = opts
			return f.err
		},
		dedupe: func(_ context.Context, opts maintenance.DedupeOptions, out io.Writer) error {
			f.ran = append(f.ran, "dedupe")
			f.dedupe = opts
			_, _ = io.WriteString(out, "dedupe report\n")
			return f.err
		},
		verify: func(_ context.Context, opts maintenance.VerifyListingsOptions, out io.Writer) error {
			f.ran = append(f.ran, "verify-listings")
			f.verify = opts
			_, _ = io.WriteString(out, "verify report\n")
			return f.err
		},
		alertTest: func(_ context.Context, opts alerts.TestOptions, out io.Writer) error {
			f.ran = append(f.ran, "alerts test")
			f.alertTest = opts
			_, _ = io.WriteString(out, "Profile x: 0 of 0 jobs\n")
			return f.err
		},
	}
}

func runDispatch(t *testing.T, ctx context.Context, f *fakeRunners, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := dispatch(ctx, args, f.runners(), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestDispatchWithoutArgumentsStartsServer(t *testing.T) {
	f := &fakeRunners{}
	code, _, _ := runDispatch(t, context.Background(), f)
	if code != 0 || len(f.ran) != 1 || f.ran[0] != "server" {
		t.Fatalf("code %d, ran %v; want the server", code, f.ran)
	}
}

func TestDispatchUnknownCommandShowsHelp(t *testing.T) {
	f := &fakeRunners{}
	code, stdout, stderr := runDispatch(t, context.Background(), f, "serve")
	if code != exitUsage {
		t.Errorf("code = %d, want %d", code, exitUsage)
	}
	if len(f.ran) != 0 {
		t.Errorf("ran %v, want nothing", f.ran)
	}
	if !strings.Contains(stderr, `unknown command "serve"`) || !strings.Contains(stderr, "Usage:") || stdout != "" {
		t.Errorf("stderr %q, stdout %q; want the help on stderr", stderr, stdout)
	}
}

func TestDispatchHelp(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help"} {
		f := &fakeRunners{}
		code, stdout, _ := runDispatch(t, context.Background(), f, arg)
		if code != exitOK || !strings.Contains(stdout, "normalize") || len(f.ran) != 0 {
			t.Errorf("%s: code %d, ran %v, stdout %q", arg, code, f.ran, stdout)
		}
	}
}

func TestDispatchNormalize(t *testing.T) {
	f := &fakeRunners{}
	code, stdout, _ := runDispatch(t, context.Background(), f, "normalize", "--dry-run", "--limit", "10")
	if code != exitOK || stdout != "report\n" {
		t.Fatalf("code %d, stdout %q", code, stdout)
	}
	want := maintenance.NormalizeOptions{DryRun: true, Limit: 10, Examples: normalizeExamples}
	if f.normalize != want {
		t.Errorf("options = %+v, want %+v", f.normalize, want)
	}

	f = &fakeRunners{}
	if code, _, _ := runDispatch(t, context.Background(), f, "normalize"); code != exitOK || f.normalize.DryRun || f.normalize.Limit != 0 {
		t.Errorf("defaults: code %d, options %+v", code, f.normalize)
	}
}

func TestDispatchBadFlags(t *testing.T) {
	for _, args := range [][]string{
		{"normalize", "--limit", "x"},
		{"normalize", "--limit", "-1"},
		{"normalize", "--nope"},
		{"normalize", "extra"},
		{"reprocess", "--since", "yesterday"},
		{"reprocess", "--limit", "-5"},
		{"reprocess", "--scraper"},
		{"reprocess", "--dry-run", "--preview"},
		{"backfill-seen", "--limit", "-1"},
		{"backfill-seen", "extra"},
		{"dedupe", "--limit", "3"},
		{"dedupe", "extra"},
		{"dedupe", "--dry-run=maybe"},
		{"verify-listings", "--limit", "-1"},
		{"verify-listings", "--only", "delisted"},
		{"verify-listings", "--delay", "-1s"},
		{"verify-listings", "--delay", "1"},
		{"verify-listings", "extra"},
	} {
		f := &fakeRunners{}
		code, _, stderr := runDispatch(t, context.Background(), f, args...)
		if code != exitUsage || len(f.ran) != 0 || stderr == "" {
			t.Errorf("%v: code %d, ran %v, stderr %q", args, code, f.ran, stderr)
		}
	}
	f := &fakeRunners{}
	if code, _, _ := runDispatch(t, context.Background(), f, "normalize", "-h"); code != exitOK || len(f.ran) != 0 {
		t.Errorf("-h: code %d, ran %v", code, f.ran)
	}
}

func TestDispatchCommandErrors(t *testing.T) {
	f := &fakeRunners{err: errors.New("mongo down")}
	code, _, stderr := runDispatch(t, context.Background(), f, "normalize")
	if code != exitFailed || !strings.Contains(stderr, "mongo down") {
		t.Errorf("code %d, stderr %q", code, stderr)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f = &fakeRunners{err: context.Canceled}
	code, _, stderr = runDispatch(t, ctx, f, "reprocess")
	if code != exitInterrupted || !strings.Contains(stderr, "interrupted") {
		t.Errorf("cancelled: code %d, stderr %q", code, stderr)
	}

	// Finished before the signal arrived: success.
	f = &fakeRunners{}
	if code, _, stderr = runDispatch(t, ctx, f, "normalize"); code != exitOK || stderr != "" {
		t.Errorf("finished, signal afterwards: code %d, stderr %q", code, stderr)
	}

	// A failed normalize (e.g. failed updates) exits with 1.
	f = &fakeRunners{err: fmt.Errorf("%w: 1 of 3 changed jobs", maintenance.ErrJobsFailed)}
	if code, _, _ = runDispatch(t, context.Background(), f, "normalize"); code != exitFailed {
		t.Errorf("failed jobs: code %d, want %d", code, exitFailed)
	}
}

func TestDispatchReprocess(t *testing.T) {
	f := &fakeRunners{}
	code, _, _ := runDispatch(t, context.Background(), f,
		"reprocess", "--dry-run", "--limit", "50", "--since", "2026-11-01", "--scraper", "jobsch")
	want := maintenance.ReprocessOptions{
		DryRun: true, Limit: 50, Since: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Scraper: "jobsch",
	}
	if code != exitOK || f.reprocess != want {
		t.Fatalf("code %d, options %+v, want %+v", code, f.reprocess, want)
	}

	f = &fakeRunners{}
	code, _, _ = runDispatch(t, context.Background(), f, "reprocess", "--since", "2026-11-01T08:00:00+01:00")
	if code != exitOK || !f.reprocess.Since.Equal(time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC)) || f.reprocess.DryRun {
		t.Errorf("RFC 3339: code %d, options %+v", code, f.reprocess)
	}
}

func TestDispatchReprocessPreview(t *testing.T) {
	f := &fakeRunners{}
	code, _, _ := runDispatch(t, context.Background(), f, "reprocess", "--preview", "--allow-empty", "--limit", "3")
	want := maintenance.ReprocessOptions{Preview: true, AllowEmpty: true, Limit: 3}
	if code != exitOK || f.reprocess != want {
		t.Fatalf("code %d, options %+v, want %+v", code, f.reprocess, want)
	}
}

func TestDispatchBackfillSeen(t *testing.T) {
	f := &fakeRunners{}
	code, _, _ := runDispatch(t, context.Background(), f, "backfill-seen", "--dry-run", "--limit", "7")
	if code != exitOK || len(f.ran) != 1 || f.ran[0] != "backfill-seen" ||
		!f.backfill.DryRun || f.backfill.Limit != 7 {
		t.Fatalf("code %d, ran %v, options %+v", code, f.ran, f.backfill)
	}
	f = &fakeRunners{}
	if code, _, _ := runDispatch(t, context.Background(), f, "backfill-seen"); code != exitOK || f.backfill.DryRun || f.backfill.Limit != 0 {
		t.Errorf("defaults: code %d, options %+v", code, f.backfill)
	}
}

func TestDispatchDedupe(t *testing.T) {
	f := &fakeRunners{}
	code, stdout, _ := runDispatch(t, context.Background(), f, "dedupe", "--dry-run")
	want := maintenance.DedupeOptions{DryRun: true, Examples: dedupeExamples}
	if code != exitOK || len(f.ran) != 1 || f.ran[0] != "dedupe" || f.dedupe != want || stdout != "dedupe report\n" {
		t.Fatalf("code %d, ran %v, options %+v, stdout %q; want %+v", code, f.ran, f.dedupe, stdout, want)
	}
	f = &fakeRunners{}
	if code, _, _ := runDispatch(t, context.Background(), f, "dedupe"); code != exitOK || f.dedupe.DryRun {
		t.Errorf("defaults: code %d, options %+v", code, f.dedupe)
	}
	f = &fakeRunners{}
	if code, _, _ := runDispatch(t, context.Background(), f, "dedupe", "-h"); code != exitOK || len(f.ran) != 0 {
		t.Errorf("-h: code %d, ran %v", code, f.ran)
	}
	// A dedupe that leaves the unique index missing exits with 1.
	f = &fakeRunners{err: maintenance.ErrUniqueIndexMissing}
	code, _, stderr := runDispatch(t, context.Background(), f, "dedupe")
	if code != exitFailed || !strings.Contains(stderr, "uniq_url") {
		t.Errorf("index missing: code %d, stderr %q", code, stderr)
	}
}

func TestDispatchVerifyListings(t *testing.T) {
	f := &fakeRunners{}
	code, stdout, _ := runDispatch(t, context.Background(), f,
		"verify-listings", "--dry-run", "--limit", "20", "--only", "unknown", "--delay", "2s")
	want := maintenance.VerifyListingsOptions{DryRun: true, Limit: 20, Only: maintenance.VerifyUnknown, Delay: 2 * time.Second}
	if code != exitOK || len(f.ran) != 1 || f.ran[0] != "verify-listings" || !reflect.DeepEqual(f.verify, want) || stdout != "verify report\n" {
		t.Fatalf("code %d, ran %v, options %+v, stdout %q; want %+v", code, f.ran, f.verify, stdout, want)
	}
	f = &fakeRunners{}
	want = maintenance.VerifyListingsOptions{Only: maintenance.VerifyAll, Delay: time.Second}
	if code, _, _ := runDispatch(t, context.Background(), f, "verify-listings"); code != exitOK || !reflect.DeepEqual(f.verify, want) {
		t.Errorf("defaults: code %d, options %+v; want %+v (at most one request per second)", code, f.verify, want)
	}
	f = &fakeRunners{}
	if code, _, _ := runDispatch(t, context.Background(), f, "verify-listings", "-h"); code != exitOK || len(f.ran) != 0 {
		t.Errorf("-h: code %d, ran %v", code, f.ran)
	}
	// Stopped early to spare the portal: exit 1.
	f = &fakeRunners{err: maintenance.ErrVerifyAborted}
	code, _, stderr := runDispatch(t, context.Background(), f, "verify-listings")
	if code != exitFailed || !strings.Contains(stderr, "stopped early") {
		t.Errorf("aborted: code %d, stderr %q", code, stderr)
	}
	// Interrupted: exit 130, the work done is kept.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f = &fakeRunners{err: context.Canceled}
	if code, _, _ := runDispatch(t, ctx, f, "verify-listings"); code != exitInterrupted {
		t.Errorf("interrupted: code %d, want %d", code, exitInterrupted)
	}
}

func TestDispatchAlertsTest(t *testing.T) {
	tests := []struct {
		args []string
		want alerts.TestOptions
	}{
		{[]string{"alerts", "test", "--profile", "go-zurich", "--dry-run"}, alerts.TestOptions{Profile: "go-zurich", DryRun: true, Days: 7}},
		{[]string{"alerts", "test", "--profile=p", "--days", "30"}, alerts.TestOptions{Profile: "p", Days: 30}},
	}
	for _, tt := range tests {
		f := &fakeRunners{}
		code, stdout, _ := runDispatch(t, context.Background(), f, tt.args...)
		if code != exitOK || len(f.ran) != 1 || f.ran[0] != "alerts test" || f.alertTest != tt.want {
			t.Errorf("%v: code %d, ran %v, opts %+v; want %+v", tt.args, code, f.ran, f.alertTest, tt.want)
		}
		if !strings.Contains(stdout, "Profile x") {
			t.Errorf("%v: stdout %q", tt.args, stdout)
		}
	}
}

func TestDispatchAlertsTestRejectsBadUsage(t *testing.T) {
	for _, args := range [][]string{
		{"alerts"},
		{"alerts", "send", "--profile", "p"},
		{"alerts", "test"},
		{"alerts", "test", "--profile", "p", "--days", "0"},
		{"alerts", "test", "--profile", "p", "extra"},
	} {
		f := &fakeRunners{}
		code, _, stderr := runDispatch(t, context.Background(), f, args...)
		if code != exitUsage || len(f.ran) != 0 || stderr == "" {
			t.Errorf("%v: code %d, ran %v, stderr %q; want usage error", args, code, f.ran, stderr)
		}
	}
}

func TestDispatchAlertsTestFailure(t *testing.T) {
	f := &fakeRunners{err: alerts.ErrNoChannel}
	code, _, stderr := runDispatch(t, context.Background(), f, "alerts", "test", "--profile", "p")
	if code != exitFailed || !strings.Contains(stderr, "no alert channel configured") {
		t.Errorf("code %d, stderr %q", code, stderr)
	}
}
