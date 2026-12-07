package alerts

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
)

// TestOptions selects what "alerts test" checks.
type TestOptions struct {
	Profile string
	Days    int  // jobs first seen in the last Days days (>= 1)
	DryRun  bool // only show the matches, send nothing
}

// JobLister is the part of storage.Storage the test command reads.
type JobLister interface {
	ListJobs(ctx context.Context, opts storage.JobListOptions) ([]models.Job, int64, error)
}

// testPageSize is the page size the test command reads the stored jobs with.
const testPageSize = 500

// RunTest checks the stored jobs of the last opts.Days days against a profile and
// prints the matches to out. Without DryRun it also sends them as a test message to
// every channel (not recorded as reported); it fails with ErrNoChannel before reading
// anything if no channel is configured.
func RunTest(ctx context.Context, jobs JobLister, n *Notifier, opts TestOptions, now time.Time, out io.Writer) error {
	m := n.Matcher(opts.Profile)
	if m == nil {
		return fmt.Errorf("unknown profile %q (configured: %s)", opts.Profile, n.profileNames())
	}
	if !opts.DryRun && !n.HasChannels() {
		return ErrNoChannel
	}
	since := now.Add(-time.Duration(opts.Days) * 24 * time.Hour).UTC()
	recent, err := recentJobs(ctx, jobs, since)
	if err != nil {
		return err
	}
	matched := Filter(m, recent)
	_, _ = fmt.Fprintf(out, "Profile %s: %d of %d jobs first seen since %s match\n",
		m.Name(), len(matched), len(recent), since.Format(time.DateOnly))
	for i := range matched {
		it := itemOf(&matched[i])
		line := "- " + it.Title
		var parts []string
		for _, p := range []string{it.Company, it.Location, it.Salary, it.WorkModel} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		if len(parts) > 0 {
			line += " – " + strings.Join(parts, ", ")
		}
		_, _ = fmt.Fprintf(out, "%s\n  %s\n", line, it.Link)
	}
	if opts.DryRun {
		_, _ = fmt.Fprintln(out, "Dry run: nothing sent.")
		return nil
	}
	if err := n.SendTest(ctx, m.Name(), matched); err != nil {
		return fmt.Errorf("send test message: %w", err)
	}
	_, _ = fmt.Fprintf(out, "Test message sent to %s.\n", strings.Join(n.channelNames(), ", "))
	return nil
}

// recentJobs reads the jobs first seen at or after since, newest first; jobs stored
// before firstSeen existed count by their posting date.
func recentJobs(ctx context.Context, jobs JobLister, since time.Time) ([]models.Job, error) {
	filter := bson.D{{Key: "$or", Value: bson.A{
		bson.D{{Key: "firstSeen", Value: bson.D{{Key: "$gte", Value: since}}}},
		bson.D{
			{Key: "firstSeen", Value: bson.D{{Key: "$exists", Value: false}}},
			{Key: "postingDate", Value: bson.D{{Key: "$gte", Value: since}}},
		},
	}}}
	var all []models.Job
	for skip := int64(0); ; skip += testPageSize {
		page, total, err := jobs.ListJobs(ctx, storage.JobListOptions{
			Limit: testPageSize, Skip: skip, SortBy: storage.SortFirstSeen, Filter: filter,
		})
		if err != nil {
			return nil, fmt.Errorf("list jobs: %w", err)
		}
		all = append(all, page...)
		if len(page) == 0 || int64(len(all)) >= total {
			return all, nil
		}
	}
}

func (n *Notifier) profileNames() string {
	names := make([]string, 0, len(n.matchers))
	for _, m := range n.matchers {
		names = append(names, m.Name())
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "none, see alerts.profiles"
	}
	return strings.Join(names, ", ")
}

func (n *Notifier) channelNames() []string {
	names := make([]string, 0, len(n.channels))
	for _, ch := range n.channels {
		names = append(names, ch.Name())
	}
	return names
}
