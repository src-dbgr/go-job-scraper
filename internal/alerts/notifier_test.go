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
	failNext bool          // the next claim fails
	block    chan struct{} // claims wait for it or their context
	// releaseCtxLive records whether release contexts were live.
	releaseCtxLive []bool
}

func newMemStore() *memStore { return &memStore{claimed: map[string]bool{}} }

func key(profile, channel, url string) string { return profile + "|" + channel + "|" + url }

func (s *memStore) ClaimAlerts(ctx context.Context, profile, channel string, urls []string, _ time.Time) ([]string, error) {
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext {
		s.failNext = false
		return nil, errors.New("mongo down")
	}
	var claimed []string
	for _, u := range urls {
		if !s.claimed[key(profile, channel, u)] {
			s.claimed[key(profile, channel, u)] = true
			claimed = append(claimed, u)
		}
	}
	return claimed, nil
}

func (s *memStore) ReleaseAlerts(ctx context.Context, profile, channel string, urls []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseCtxLive = append(s.releaseCtxLive, ctx.Err() == nil)
	for _, u := range urls {
		delete(s.claimed, key(profile, channel, u))
	}
	return nil
}

func (s *memStore) has(profile, channel, url string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.claimed[key(profile, channel, url)]
}

func (s *memStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.claimed)
}

// fakeChannel records messages; err makes Send fail, block makes it wait for ctx.
type fakeChannel struct {
	name  string
	err   error
	block bool
	mu    sync.Mutex
	msgs  []Message
	// budgets are the times left until the context deadline when Send was called.
	budgets []time.Duration
}

func (c *fakeChannel) Name() string { return c.name }
func (c *fakeChannel) Send(ctx context.Context, msg Message) error {
	c.mu.Lock()
	c.msgs = append(c.msgs, msg)
	if d, ok := ctx.Deadline(); ok {
		c.budgets = append(c.budgets, time.Until(d))
	}
	c.mu.Unlock()
	if c.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return c.err
}

func (c *fakeChannel) messages() []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Message(nil), c.msgs...)
}

// fastLimits shortens the time limits of n for tests.
func fastLimits(n *Notifier) *Notifier {
	n.limits = limits{runBudget: time.Second, minProfile: 200 * time.Millisecond, claim: 100 * time.Millisecond, release: time.Second}
	return n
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

	msgs := ch.messages()
	if len(msgs) != 2 {
		t.Fatalf("%d messages, want 2 (go: 3 jobs, basel: 1 job, rust: none)", len(msgs))
	}
	if msgs[0].Profile != "nt-go" || msgs[0].Total() != 3 || msgs[1].Profile != "nt-basel" || msgs[1].Total() != 1 {
		t.Errorf("messages = %+v", msgs)
	}
	if got := testutil.ToFloat64(domains.AlertsMatched.WithLabelValues("nt-go")) - before; got != 3 {
		t.Errorf("matched_total{nt-go} grew by %v, want 3", got)
	}
	if got := testutil.ToFloat64(domains.AlertsSent.WithLabelValues("nt-go", "ntfy", "success")) - sentBefore; got != 1 {
		t.Errorf("sent_total{nt-go,ntfy,success} grew by %v, want 1", got)
	}
}

func TestNotifyReportsAJobOncePerProfileAndChannel(t *testing.T) {
	store := newMemStore()
	ntfy, hook := &fakeChannel{name: "ntfy"}, &fakeChannel{name: "webhook"}
	cfg := alertsConfig(config.AlertProfile{Name: "dd-a", Keywords: []string{"engineer"}},
		config.AlertProfile{Name: "dd-b", Keywords: []string{"engineer"}})
	jobs := jobsN(2)

	New(cfg, []Channel{ntfy, hook}, store).NotifyNewJobs(context.Background(), "jobsch", jobs[:1])
	// A new notifier (restart) on the same store: job 0 again, job 1 new.
	New(cfg, []Channel{ntfy, hook}, store).NotifyNewJobs(context.Background(), "jobsch", jobs)
	// Everything again: nothing new.
	New(cfg, []Channel{ntfy, hook}, store).NotifyNewJobs(context.Background(), "jobsch", jobs)

	for _, ch := range []*fakeChannel{ntfy, hook} {
		msgs := ch.messages()
		if len(msgs) != 4 {
			t.Fatalf("%s: %d messages, want 4 (2 profiles x 2 runs with news)", ch.name, len(msgs))
		}
		for _, m := range msgs[2:] {
			if m.Total() != 1 || m.Items[0].Link != jobs[1].Link {
				t.Errorf("%s: second run reported %+v, want only job 1", ch.name, m.Items)
			}
		}
	}
}

func TestNotifyFailedChannelReleasesOnlyItsRecords(t *testing.T) {
	store := newMemStore()
	good, bad := &fakeChannel{name: "ntfy"}, &fakeChannel{name: "webhook", err: errors.New("status 500 after 3 attempts")}
	n := New(alertsConfig(config.AlertProfile{Name: "mix-a", Keywords: []string{"engineer"}}), []Channel{bad, good}, store)
	errBefore := testutil.ToFloat64(domains.AlertsSent.WithLabelValues("mix-a", "webhook", "error"))
	jobs := jobsN(1)
	n.NotifyNewJobs(context.Background(), "jobsch", jobs) // must not panic or block

	if len(good.messages()) != 1 || !store.has("mix-a", "ntfy", jobs[0].URL) {
		t.Errorf("good channel: %d messages, record %v; want 1 and kept", len(good.messages()), store.has("mix-a", "ntfy", jobs[0].URL))
	}
	if store.has("mix-a", "webhook", jobs[0].URL) {
		t.Error("record of the failed channel kept")
	}
	if got := testutil.ToFloat64(domains.AlertsSent.WithLabelValues("mix-a", "webhook", "error")) - errBefore; got != 1 {
		t.Errorf("sent_total{result=error} grew by %v, want 1", got)
	}
}

func TestNotifyBlockingChannelGetsOnlyItsShare(t *testing.T) {
	store := newMemStore()
	stuck := &fakeChannel{name: "webhook", block: true}
	n := fastLimits(New(alertsConfig(
		config.AlertProfile{Name: "bl-a", Keywords: []string{"engineer"}},
		config.AlertProfile{Name: "bl-b", Keywords: []string{"engineer"}},
	), []Channel{stuck}, store))
	minProfileBudget := n.limits.minProfile
	jobs := jobsN(1)

	// Budget of the run: about 2 x minProfileBudget, so each profile gets the minimum.
	ctx, cancel := context.WithTimeout(context.Background(), 2*minProfileBudget+50*time.Millisecond)
	defer cancel()
	start := time.Now()
	n.NotifyNewJobs(ctx, "jobsch", jobs)
	took := time.Since(start)

	msgs := stuck.messages()
	if len(msgs) != 2 || msgs[1].Profile != "bl-b" {
		t.Fatalf("messages = %+v; the second profile was not tried", msgs)
	}
	stuck.mu.Lock()
	second := stuck.budgets[1]
	stuck.mu.Unlock()
	if second < minProfileBudget/2 {
		t.Errorf("second profile got %v, want its own share (about %v)", second, minProfileBudget)
	}
	if took > 2*minProfileBudget+500*time.Millisecond {
		t.Errorf("took %v, more than the run budget", took)
	}
	for _, p := range []string{"bl-a", "bl-b"} {
		if store.has(p, "webhook", jobs[0].URL) {
			t.Errorf("%s: record kept after the channel timed out", p)
		}
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.releaseCtxLive) != 2 {
		t.Errorf("%d releases, want 2", len(store.releaseCtxLive))
	}
	for i, live := range store.releaseCtxLive {
		if !live {
			t.Errorf("release %d ran with an ended context", i)
		}
	}
}

func TestProfileBudget(t *testing.T) {
	n := New(alertsConfig(), nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if got := n.profileBudget(ctx, 3); got < 9*time.Second || got > 10*time.Second {
		t.Errorf("3 profiles in 30 s: %v, want about 10 s", got)
	}
	if got := n.profileBudget(ctx, 100); got != minProfileBudget {
		t.Errorf("100 profiles: %v, want the minimum %v", got, minProfileBudget)
	}
	if got := n.profileBudget(context.Background(), 2); got != defaultRunBudget/2 {
		t.Errorf("no deadline: %v, want %v", got, defaultRunBudget/2)
	}
}

func TestNotifyReportsAnywayIfTheStoreFails(t *testing.T) {
	store := newMemStore()
	store.failNext = true
	ch := &fakeChannel{name: "ntfy"}
	New(alertsConfig(config.AlertProfile{Name: "sf-a", Keywords: []string{"engineer"}}), []Channel{ch}, store).
		NotifyNewJobs(context.Background(), "jobsch", jobsN(1))
	if len(ch.messages()) != 1 {
		t.Errorf("%d messages, want 1 despite the store error", len(ch.messages()))
	}
}

func TestNotifyHangingStoreDelaysOnlyBriefly(t *testing.T) {
	store := newMemStore()
	store.block = make(chan struct{}) // never closed: MongoDB unreachable
	ch := &fakeChannel{name: "ntfy"}
	n := fastLimits(New(alertsConfig(config.AlertProfile{Name: "hs-a", Keywords: []string{"engineer"}}), []Channel{ch}, store))
	start := time.Now()
	n.NotifyNewJobs(context.Background(), "jobsch", jobsN(1))
	if took := time.Since(start); len(ch.messages()) != 1 || took > n.limits.claim+500*time.Millisecond {
		t.Errorf("%d messages after %v; want 1 after about %v", len(ch.messages()), took, n.limits.claim)
	}
}

func TestNotifyWithoutChannelsDoesNothing(t *testing.T) {
	store := newMemStore()
	n := New(alertsConfig(config.AlertProfile{Name: "nc-a", Keywords: []string{"engineer"}}), nil, store)
	n.NotifyNewJobs(context.Background(), "jobsch", jobsN(1))
	if n.HasChannels() || store.count() != 0 {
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
	if err := n.SendTest(context.Background(), "st-a", jobsN(2)); err != nil {
		t.Fatal(err)
	}
	msgs := ch.messages()
	if len(msgs) != 1 || !msgs[0].Test || store.count() != 0 {
		t.Errorf("msgs %+v, records %d", msgs, store.count())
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
