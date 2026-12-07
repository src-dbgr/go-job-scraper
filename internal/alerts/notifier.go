package alerts

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"job-scraper/internal/config"
	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/models"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
)

// Metric results of jobscraper_alerts_sent_total.
const (
	resultSuccess = "success"
	resultError   = "error"
)

// Notifier checks newly saved jobs against the profiles and sends one bundled message
// per profile to every channel. It is safe for concurrent use.
type Notifier struct {
	matchers []*Matcher
	channels []Channel
	// store records reported jobs (nil = no deduplication).
	store    storage.AlertStore
	maxItems int
	now      func() time.Time
	// limits are the time limits; tests shorten them.
	limits limits
}

// limits are the time limits of NotifyNewJobs (see the constants below).
type limits struct {
	runBudget, minProfile, claim, release time.Duration
}

// New builds a notifier for the profiles of a, sending to channels; store may be nil.
func New(a config.AlertsConfig, channels []Channel, store storage.AlertStore) *Notifier {
	n := &Notifier{channels: channels, store: store, maxItems: a.MaxItems, now: time.Now,
		limits: limits{runBudget: defaultRunBudget, minProfile: minProfileBudget, claim: claimTimeout, release: releaseTimeout}}
	for _, p := range a.Profiles {
		n.matchers = append(n.matchers, NewMatcher(p))
	}
	return n
}

// HasChannels reports whether the notifier can send at all.
func (n *Notifier) HasChannels() bool { return len(n.channels) > 0 }

// Matcher returns the matcher of the profile name, or nil.
func (n *Notifier) Matcher(name string) *Matcher {
	for _, m := range n.matchers {
		if m.Name() == name {
			return m
		}
	}
	return nil
}

// Filter returns the jobs that match m, in their order.
func Filter(m *Matcher, jobs []models.Job) []models.Job {
	var out []models.Job
	for i := range jobs {
		if m.Match(&jobs[i]) {
			out = append(out, jobs[i])
		}
	}
	return out
}

// Time limits of NotifyNewJobs. The run hands it a context with the budget of all
// profiles (internal/services newJobsTimeout); every profile with matches gets an equal
// share of what is left, at least minProfileBudget. Claims and releases get their own
// short limits, so that an unreachable MongoDB delays a message only briefly.
const (
	defaultRunBudget = config.AlertRunBudget // without a deadline in the context
	minProfileBudget = 5 * time.Second
	claimTimeout     = 3 * time.Second
	releaseTimeout   = 5 * time.Second
)

// NotifyNewJobs reports the jobs a scrape run of scraper key has just saved. Per
// profile with matches, every channel gets one message with the matches it has not
// reported before; the channels of a profile are sent to in parallel. Failures are
// logged and counted (jobscraper_alerts_sent_total{result="error"}), never returned:
// an alert must not fail the run.
func (n *Notifier) NotifyNewJobs(ctx context.Context, key string, jobs []models.Job) {
	if len(jobs) == 0 || len(n.channels) == 0 {
		return
	}
	type match struct {
		m    *Matcher
		jobs []models.Job
	}
	var todo []match
	for _, m := range n.matchers {
		if matched := Filter(m, jobs); len(matched) > 0 {
			domains.AlertsMatched.WithLabelValues(m.Name()).Add(float64(len(matched)))
			todo = append(todo, match{m, matched})
		}
	}
	for i, t := range todo {
		pctx, cancel := context.WithTimeout(ctx, n.profileBudget(ctx, len(todo)-i))
		n.notifyProfile(pctx, key, t.m.Name(), t.jobs)
		cancel()
	}
}

// profileBudget is the time of the next of left profiles: an equal share of what is
// left of ctx, at least minProfileBudget (still bounded by ctx itself).
func (n *Notifier) profileBudget(ctx context.Context, left int) time.Duration {
	total := n.limits.runBudget
	if deadline, ok := ctx.Deadline(); ok {
		total = time.Until(deadline)
	}
	return max(total/time.Duration(max(left, 1)), n.limits.minProfile)
}

// notifyProfile sends the matches of profile to every channel in parallel.
func (n *Notifier) notifyProfile(ctx context.Context, key, profile string, jobs []models.Job) {
	var wg sync.WaitGroup
	for _, ch := range n.channels {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Error().Interface("panic", r).Str("profile", profile).Str("channel", ch.Name()).Msg("Job alert panicked")
				}
			}()
			n.notifyChannel(ctx, key, profile, ch, jobs)
		}()
	}
	wg.Wait()
}

// notifyChannel claims the jobs for profile on ch, sends those not reported before
// and releases the claims again if the message could not be sent: the jobs then stay
// unreported on ch (they are not sent again later, the records just tell the truth).
func (n *Notifier) notifyChannel(ctx context.Context, key, profile string, ch Channel, jobs []models.Job) {
	fresh, claimed := n.claim(ctx, profile, ch.Name(), jobs)
	ev := log.Info().Str("scraper", key).Str("profile", profile).Str("channel", ch.Name()).Int("matched", len(jobs))
	if len(fresh) == 0 {
		ev.Msg("Matching jobs were reported on this channel before; no alert")
		return
	}
	msg := BuildMessage(profile, fresh, n.maxItems)
	if err := ch.Send(ctx, msg); err != nil {
		domains.AlertsSent.WithLabelValues(profile, ch.Name(), resultError).Inc()
		log.Error().Err(err).Str("profile", profile).Str("channel", ch.Name()).Int("jobs", len(fresh)).
			Msg("Failed to send job alert; these jobs are not reported on this channel")
		n.release(ctx, profile, ch.Name(), claimed)
		return
	}
	domains.AlertsSent.WithLabelValues(profile, ch.Name(), resultSuccess).Inc()
	ev.Int("reported", len(fresh)).Msg("Job alert sent")
}

// claim records the jobs as reported for profile on channel and returns those not
// reported before, and the URLs it recorded. If the store fails or takes longer than
// claimTimeout, the unrecorded jobs are reported anyway (a rare duplicate is better
// than a lost alert).
func (n *Notifier) claim(ctx context.Context, profile, channel string, jobs []models.Job) (fresh []models.Job, claimed []string) {
	if n.store == nil {
		return jobs, nil
	}
	urls := make([]string, len(jobs))
	for i := range jobs {
		urls[i] = jobs[i].URL
	}
	cctx, cancel := context.WithTimeout(ctx, n.limits.claim)
	defer cancel()
	claimed, err := n.store.ClaimAlerts(cctx, profile, channel, urls, n.now())
	if err != nil {
		log.Warn().Err(err).Str("profile", profile).Str("channel", channel).
			Msg("Could not record the alerts; reporting the jobs anyway")
		return jobs, claimed
	}
	ok := make(map[string]bool, len(claimed))
	for _, u := range claimed {
		ok[u] = true
	}
	for _, job := range jobs {
		if ok[job.URL] {
			fresh = append(fresh, job)
		}
	}
	return fresh, claimed
}

// release removes the records of urls, also after ctx has ended (the budget may be
// what made the message fail), within releaseTimeout.
func (n *Notifier) release(ctx context.Context, profile, channel string, urls []string) {
	if n.store == nil || len(urls) == 0 {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), n.limits.release)
	defer cancel()
	if err := n.store.ReleaseAlerts(rctx, profile, channel, urls); err != nil {
		log.Warn().Err(err).Str("profile", profile).Str("channel", channel).Msg("Could not release the alert records")
	}
}

// ErrNoChannel is returned by SendTest without a configured channel.
var ErrNoChannel = errors.New("no alert channel configured (set alerts.ntfy.topic or alerts.webhook.url)")

// SendTest sends jobs (matches of profile, possibly none) as a test message to every
// channel, without recording them as reported. It returns the errors of all channels.
func (n *Notifier) SendTest(ctx context.Context, profile string, jobs []models.Job) error {
	if len(n.channels) == 0 {
		return ErrNoChannel
	}
	msg := BuildMessage(profile, jobs, n.maxItems)
	msg.Test = true
	var errs []error
	for _, ch := range n.channels {
		if err := ch.Send(ctx, msg); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", ch.Name(), err))
		}
	}
	return errors.Join(errs...)
}
