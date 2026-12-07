package domains

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// AlertsMatched counts newly saved jobs that matched an alert profile, before the
	// check for jobs already reported (alerts_sent).
	AlertsMatched = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "jobscraper",
			Subsystem: "alerts",
			Name:      "matched_total",
			Help:      "Newly saved jobs that matched an alert profile",
		},
		[]string{"profile"},
	)

	// AlertsSent counts alert messages (one per profile, run and channel) by result:
	// success or error (after all retries).
	AlertsSent = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "jobscraper",
			Subsystem: "alerts",
			Name:      "sent_total",
			Help:      "Alert messages sent per profile and channel, by result (success, error)",
		},
		[]string{"profile", "channel", "result"},
	)
)
