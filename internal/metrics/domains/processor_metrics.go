package domains

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Label "processor" is the LLM provider (ollama, openai).
var (
	// ProcessorDuration is the time of one LLM request (headers and body), without the
	// wait for a free slot; status is success or error.
	ProcessorDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "jobscraper",
			Subsystem: "processor",
			Name:      "operation_duration_seconds",
			Help:      "Duration of one LLM request, without the wait for a free slot",
			Buckets:   []float64{1, 2, 5, 10, 20, 30, 45, 60, 90, 120, 180, 300, 600},
		},
		[]string{"processor", "status"},
	)

	// ProcessorErrors counts failed LLM requests and unusable results by error_type:
	// timeout, connection, http_5xx, http_429, http_4xx, http_status (other non-2xx),
	// decode (response not readable), empty (no content), parse (content is no valid job
	// JSON), no_title (the prompt skipped the job, mostly non-IT postings).
	ProcessorErrors = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "jobscraper",
			Subsystem: "processor",
			Name:      "errors_total",
			Help:      "Failed LLM requests and unusable LLM results by error type",
		},
		[]string{"processor", "error_type"},
	)

	// ProcessorRetries counts LLM requests sent again after a transient failure.
	ProcessorRetries = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "jobscraper",
			Subsystem: "processor",
			Name:      "retries_total",
			Help:      "LLM requests retried after a connection error, 5xx or 429",
		},
		[]string{"processor"},
	)

	// ProcessorTokens counts the tokens reported in the usage of LLM responses; type is
	// prompt or completion.
	ProcessorTokens = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "jobscraper",
			Subsystem: "processor",
			Name:      "tokens_total",
			Help:      "Tokens reported by the LLM (usage of the response)",
		},
		[]string{"processor", "model", "type"},
	)

	// ProcessorSlotWait is the time a job waited for a free LLM request slot.
	ProcessorSlotWait = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "jobscraper",
			Subsystem: "processor",
			Name:      "slot_wait_seconds",
			Help:      "Time a job waited for a free LLM request slot",
			Buckets:   []float64{0.01, 0.1, 1, 5, 10, 30, 60, 120, 300, 600, 1200},
		},
		[]string{"processor"},
	)

	// ProcessorSlotsWaiting is the number of jobs waiting for a free LLM request slot.
	ProcessorSlotsWaiting = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: "jobscraper",
			Subsystem: "processor",
			Name:      "slot_waiting",
			Help:      "Jobs waiting for a free LLM request slot",
		},
		[]string{"processor"},
	)

	// ProcessorInFlight is the number of LLM requests in flight.
	ProcessorInFlight = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: "jobscraper",
			Subsystem: "processor",
			Name:      "requests_in_flight",
			Help:      "LLM requests in flight",
		},
		[]string{"processor"},
	)
)
