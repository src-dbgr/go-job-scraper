package alerts

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"job-scraper/internal/config"
	"job-scraper/internal/models"
	"job-scraper/internal/storage"
)

// pagedLister serves jobs in pages like the storage does and records the calls.
type pagedLister struct {
	jobs  []models.Job
	calls []storage.JobListOptions
}

func (l *pagedLister) ListJobs(_ context.Context, opts storage.JobListOptions) ([]models.Job, int64, error) {
	l.calls = append(l.calls, opts)
	end := min(int(opts.Skip+opts.Limit), len(l.jobs))
	if int(opts.Skip) >= len(l.jobs) {
		return nil, int64(len(l.jobs)), nil
	}
	return l.jobs[opts.Skip:end], int64(len(l.jobs)), nil
}

var testNow = time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

func testNotifier(channels ...Channel) *Notifier {
	return New(config.AlertsConfig{MaxItems: 10, Profiles: []config.AlertProfile{
		{Name: "go-zurich", MustSkills: []string{"golang"}, Locations: []string{"Zurich"}},
		{Name: "basel", Locations: []string{"Basel"}},
	}}, channels, nil)
}

func TestRunTestDryRunPrintsMatchesAndSendsNothing(t *testing.T) {
	jobs := jobsN(testPageSize + 3) // more than one page
	jobs[1].Location = "Basel"
	lister := &pagedLister{jobs: jobs}
	ch := &fakeChannel{name: "ntfy"}
	var out bytes.Buffer
	err := RunTest(context.Background(), lister, testNotifier(ch), TestOptions{Profile: "basel", Days: 7, DryRun: true}, testNow, &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.msgs) != 0 {
		t.Error("dry run sent a message")
	}
	if len(lister.calls) != 2 || lister.calls[0].Filter == nil || lister.calls[0].SortBy != storage.SortFirstSeen {
		t.Errorf("list calls = %+v, want 2 filtered pages", lister.calls)
	}
	got := out.String()
	for _, want := range []string{
		"Profile basel: 1 of 503 jobs first seen since 2026-12-01 match",
		"- Engineer 1 – Beispiel Software AG, Basel, CHF 110'000–130'000 per year, hybrid\n  https://portal.example/job/1",
		"Dry run: nothing sent.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
}

func TestRunTestDryRunWorksWithoutChannel(t *testing.T) {
	var out bytes.Buffer
	err := RunTest(context.Background(), &pagedLister{}, testNotifier(), TestOptions{Profile: "basel", Days: 1, DryRun: true}, testNow, &out)
	if err != nil || !strings.Contains(out.String(), "0 of 0 jobs") {
		t.Errorf("err %v, out %q", err, out.String())
	}
}

func TestRunTestSendsTestMessage(t *testing.T) {
	ch := &fakeChannel{name: "webhook"}
	var out bytes.Buffer
	err := RunTest(context.Background(), &pagedLister{jobs: jobsN(3)}, testNotifier(ch), TestOptions{Profile: "go-zurich", Days: 7}, testNow, &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.msgs) != 1 || !ch.msgs[0].Test || ch.msgs[0].Total() != 3 {
		t.Fatalf("messages = %+v", ch.msgs)
	}
	if !strings.Contains(out.String(), "Test message sent to webhook.") {
		t.Errorf("output = %q", out.String())
	}
}

func TestRunTestWithoutChannelFailsBeforeReading(t *testing.T) {
	lister := &pagedLister{jobs: jobsN(1)}
	err := RunTest(context.Background(), lister, testNotifier(), TestOptions{Profile: "basel", Days: 7}, testNow, &bytes.Buffer{})
	if !errors.Is(err, ErrNoChannel) || len(lister.calls) != 0 {
		t.Errorf("err %v, list calls %d; want ErrNoChannel without reading", err, len(lister.calls))
	}
}

func TestRunTestUnknownProfile(t *testing.T) {
	err := RunTest(context.Background(), &pagedLister{}, testNotifier(), TestOptions{Profile: "nope", Days: 7, DryRun: true}, testNow, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), `unknown profile "nope" (configured: basel, go-zurich)`) {
		t.Errorf("err = %v", err)
	}
}

func TestRunTestReportsSendErrors(t *testing.T) {
	ch := &fakeChannel{name: "ntfy", err: errors.New("status 403: forbidden")}
	err := RunTest(context.Background(), &pagedLister{}, testNotifier(ch), TestOptions{Profile: "basel", Days: 7}, testNow, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "ntfy: status 403") {
		t.Errorf("err = %v", err)
	}
}
