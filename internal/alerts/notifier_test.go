package alerts

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/config"
	"job-scraper/internal/metrics/domains"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// memStore is an in-memory storage.AlertStore.
type memStore struct {
	mu       sync.Mutex
	claimed  map[string]bool
	failNext bool
}

func newMemStore() *memStore { return &memStore{claimed: map[string]bool{}} }

func (s *memStore) ClaimAlert(_ context.Context, profile, url string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext {
		s.failNext = false
		return false, errors.New("mongo down")
	}
	k := profile + "|" + url
	if s.claimed[k] {
		return false, nil
	}
	s.claimed[k] = true
	return true, nil
}

func (s *memStore) ReleaseAlert(_ context.Context, profile, url string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.claimed, profile+"|"+url)
	return nil
}

func (s *memStore) has(profile, url string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.claimed[profile+"|"+url]
}

// fakeChannel records messages; err makes Send fail.
type fakeChannel struct {
	name string
	err  error
	mu   sync.Mutex
	msgs []Message
}

func (c *fakeChannel) Name() string { return c.name }
func (c *fakeChannel) Send(_ context.Context, msg Message) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, msg)
	return c.err
}

func alertsConfig(profiles ...config.AlertProfile) config.AlertsConfig {
	return config.AlertsConfig{Profiles: profiles, MaxItems: 10}
}

func TestNotifySendsOneBundlePerProfile(t *testing.T) {
	ch := &fakeChannel{name: "ntfy"}
	n := New(alertsConfig(
		config.AlertProfile{Name: "nt-go", MustSkills: []string{"golang"}},
		config.AlertProfile{Name: "nt-basel", Locations: []string{"Basel"}},
		config.AlertProfile{Name: "nt-rust", MustSkills: []string{"Rust"}},
	), []Channel{ch}, newMemStore())

	jobs := jobsN(3)
	jobs[2].Location = "Basel"
	before := testutil.ToFloat64(domains.AlertsMatched.WithLabelValues("nt-go"))
	sentBefore := testutil.ToFloat64(domains.AlertsSent.WithLabelValues("nt-go", "ntfy", "success"))
	n.NotifyNewJobs(context.Background(), "jobsch", jobs)

	if len(ch.msgs) != 2 {
		t.Fatalf("%d messages, want 2 (go: 3 jobs, basel: 1 job, rust: none)", len(ch.msgs))
	}
	if ch.msgs[0].Profile != "nt-go" || ch.msgs[0].Total() != 3 || ch.msgs[1].Profile != "nt-basel" || ch.msgs[1].Total() != 1 {
		t.Errorf("messages = %+v", ch.msgs)
	}
	if got := testutil.ToFloat64(domains.AlertsMatched.WithLabelValues("nt-go")) - before; got != 3 {
		t.Errorf("matched_total{nt-go} grew by %v, want 3", got)
	}
	if got := testutil.ToFloat64(domains.AlertsSent.WithLabelValues("nt-go", "ntfy", "success")) - sentBefore; got != 1 {
		t.Errorf("sent_total{nt-go,ntfy,success} grew by %v, want 1", got)
	}
}

func TestNotifyReportsAJobOncePerProfile(t *testing.T) {
	store := newMemStore()
	ch := &fakeChannel{name: "ntfy"}
	cfg := alertsConfig(config.AlertProfile{Name: "dd-a", Keywords: []string{"engineer"}},
		config.AlertProfile{Name: "dd-b", Keywords: []string{"engineer"}})
	jobs := jobsN(2)

	New(cfg, []Channel{ch}, store).NotifyNewJobs(context.Background(), "jobsch", jobs[:1])
	// A new notifier (restart) on the same store: job 0 again, job 1 new.
	New(cfg, []Channel{ch}, store).NotifyNewJobs(context.Background(), "jobsch", jobs)
	// Everything again: nothing new.
	New(cfg, []Channel{ch}, store).NotifyNewJobs(context.Background(), "jobsch", jobs)

	if len(ch.msgs) != 4 {
		t.Fatalf("%d messages, want 4 (2 profiles x 2 runs with news)", len(ch.msgs))
	}
	for _, m := range ch.msgs[2:] {
		if m.Total() != 1 || m.Items[0].Link != jobs[1].Link {
			t.Errorf("second run reported %+v, want only job 1", m.Items)
		}
	}
}

func TestNotifyFailureIsCountedAndReleasesTheRecords(t *testing.T) {
	store := newMemStore()
	bad := &fakeChannel{name: "webhook", err: errors.New("status 500 after 3 attempts")}
	n := New(alertsConfig(config.AlertProfile{Name: "fail-a", Keywords: []string{"engineer"}}), []Channel{bad}, store)
	before := testutil.ToFloat64(domains.AlertsSent.WithLabelValues("fail-a", "webhook", "error"))

	jobs := jobsN(1)
	n.NotifyNewJobs(context.Background(), "jobsch", jobs) // must not panic or block

	if got := testutil.ToFloat64(domains.AlertsSent.WithLabelValues("fail-a", "webhook", "error")) - before; got != 1 {
		t.Errorf("sent_total{result=error} grew by %v, want 1", got)
	}
	if store.has("fail-a", jobs[0].URL) {
		t.Error("record kept although no channel sent the alert")
	}
}

func TestNotifyKeepsRecordsIfOneChannelSucceeds(t *testing.T) {
	store := newMemStore()
	good, bad := &fakeChannel{name: "ntfy"}, &fakeChannel{name: "webhook", err: errors.New("down")}
	n := New(alertsConfig(config.AlertProfile{Name: "mix-a", Keywords: []string{"engineer"}}), []Channel{bad, good}, store)
	jobs := jobsN(1)
	n.NotifyNewJobs(context.Background(), "jobsch", jobs)
	if len(good.msgs) != 1 || !store.has("mix-a", jobs[0].URL) {
		t.Errorf("good channel got %d messages, record kept %v; want 1 and true", len(good.msgs), store.has("mix-a", jobs[0].URL))
	}
}

func TestNotifyReportsAnywayIfTheStoreFails(t *testing.T) {
	store := newMemStore()
	store.failNext = true
	ch := &fakeChannel{name: "ntfy"}
	New(alertsConfig(config.AlertProfile{Name: "sf-a", Keywords: []string{"engineer"}}), []Channel{ch}, store).
		NotifyNewJobs(context.Background(), "jobsch", jobsN(1))
	if len(ch.msgs) != 1 {
		t.Errorf("%d messages, want 1 despite the store error", len(ch.msgs))
	}
}

func TestNotifyWithoutChannelsDoesNothing(t *testing.T) {
	store := newMemStore()
	n := New(alertsConfig(config.AlertProfile{Name: "nc-a", Keywords: []string{"engineer"}}), nil, store)
	jobs := jobsN(1)
	n.NotifyNewJobs(context.Background(), "jobsch", jobs)
	if n.HasChannels() || store.has("nc-a", jobs[0].URL) {
		t.Error("a notifier without channels recorded or claims channels")
	}
	if err := n.SendTest(context.Background(), "nc-a", nil); !errors.Is(err, ErrNoChannel) {
		t.Errorf("SendTest err = %v, want ErrNoChannel", err)
	}
}

func TestSendTestDoesNotRecord(t *testing.T) {
	store := newMemStore()
	ch := &fakeChannel{name: "ntfy"}
	n := New(alertsConfig(config.AlertProfile{Name: "st-a", Keywords: []string{"engineer"}}), []Channel{ch}, store)
	jobs := jobsN(2)
	if err := n.SendTest(context.Background(), "st-a", jobs); err != nil {
		t.Fatal(err)
	}
	if len(ch.msgs) != 1 || !ch.msgs[0].Test || store.has("st-a", jobs[0].URL) {
		t.Errorf("msgs %+v, recorded %v", ch.msgs, store.has("st-a", jobs[0].URL))
	}
}

func TestFilterKeepsOrder(t *testing.T) {
	jobs := jobsN(4)
	jobs[1].Location = "Basel"
	got := Filter(NewMatcher(config.AlertProfile{Name: "f", Locations: []string{"zurich"}}), jobs)
	if len(got) != 3 || got[0].URL != jobs[0].URL || got[1].URL != jobs[2].URL {
		t.Errorf("Filter = %v", got)
	}
}
