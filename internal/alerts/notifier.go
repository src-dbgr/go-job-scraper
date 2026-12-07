package alerts

import (
	"context"
	"errors"
	"fmt"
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
}

// New builds a notifier for the profiles of a, sending to channels; store may be nil.
func New(a config.AlertsConfig, channels []Channel, store storage.AlertStore) *Notifier {
	n := &Notifier{channels: channels, store: store, maxItems: a.MaxItems, now: time.Now}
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

// NotifyNewJobs reports the jobs a scrape run of scraper key has just saved. Per
// profile, the matches not reported before are sent as one message to each channel.
// Failures are logged and counted (jobscraper_alerts_sent_total{result="error"}),
// never returned: an alert must not fail the run.
func (n *Notifier) NotifyNewJobs(ctx context.Context, key string, jobs []models.Job) {
	if len(jobs) == 0 || len(n.channels) == 0 {
		return
	}
	for _, m := range n.matchers {
		matched := Filter(m, jobs)
		if len(matched) == 0 {
			continue
		}
		domains.AlertsMatched.WithLabelValues(m.Name()).Add(float64(len(matched)))
		fresh, claimed := n.claim(ctx, m.Name(), matched)
		if len(fresh) == 0 {
			log.Info().Str("profile", m.Name()).Int("matched", len(matched)).Msg("Matching jobs were reported before; no alert")
			continue
		}
		msg := BuildMessage(m.Name(), fresh, n.maxItems)
		sent := n.send(ctx, msg)
		log.Info().Str("scraper", key).Str("profile", m.Name()).Int("matched", len(matched)).
			Int("reported", len(fresh)).Int("channels_ok", sent).Msg("Job alert processed")
		if sent == 0 {
			// Not reported on any channel: drop the records so they tell the truth.
			n.release(ctx, m.Name(), claimed)
		}
	}
}

// claim records the jobs as reported for profile and returns those not reported
// before, and the URLs it recorded. If the store fails, the job is reported anyway
// (a rare duplicate is better than a lost alert).
func (n *Notifier) claim(ctx context.Context, profile string, jobs []models.Job) (fresh []models.Job, claimed []string) {
	if n.store == nil {
		return jobs, nil
	}
	at := n.now()
	for _, job := range jobs {
		ok, err := n.store.ClaimAlert(ctx, profile, job.URL, at)
		if err != nil {
			log.Warn().Err(err).Str("profile", profile).Str("job_url", job.URL).
				Msg("Could not record the alert; reporting the job anyway")
			fresh = append(fresh, job)
			continue
		}
		if ok {
			fresh = append(fresh, job)
			claimed = append(claimed, job.URL)
		}
	}
	return fresh, claimed
}

func (n *Notifier) release(ctx context.Context, profile string, urls []string) {
	for _, u := range urls {
		if err := n.store.ReleaseAlert(ctx, profile, u); err != nil {
			log.Warn().Err(err).Str("profile", profile).Str("job_url", u).Msg("Could not release the alert record")
		}
	}
}

// send delivers msg to every channel and returns on how many it succeeded.
func (n *Notifier) send(ctx context.Context, msg Message) int {
	ok := 0
	for _, ch := range n.channels {
		if err := ch.Send(ctx, msg); err != nil {
			domains.AlertsSent.WithLabelValues(msg.Profile, ch.Name(), resultError).Inc()
			log.Error().Err(err).Str("profile", msg.Profile).Str("channel", ch.Name()).Msg("Failed to send job alert")
			continue
		}
		domains.AlertsSent.WithLabelValues(msg.Profile, ch.Name(), resultSuccess).Inc()
		ok++
	}
	return ok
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
