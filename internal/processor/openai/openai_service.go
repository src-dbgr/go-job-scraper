package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"job-scraper/internal/apperrors"
	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/models"
	"job-scraper/internal/parser"
	"job-scraper/internal/processor"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
)

// promptName is the prompt file (without .txt) used for job extraction.
const promptName = "job_extraction"

// promptPlaceholder marks where the job posting goes in the prompt. It is replaced
// literally (no fmt verbs), so a % in the prompt or the posting is harmless.
const promptPlaceholder = "%s"

// maxLoggedResponseRunes caps how much of an unusable LLM response is logged.
const maxLoggedResponseRunes = 500

// maxAttempts is the number of attempts per job: one retry after a connection error, a
// 5xx or a 429. defaultRetryBackoff is the pause before that retry; a 429's Retry-After
// replaces it, capped at defaultMaxRetryAfter. A client timeout is not retried: at
// temperature 0 the same request would most likely run as long again, holding a slot
// (and costing twice with a paid API).
const (
	maxAttempts          = 2
	defaultRetryBackoff  = 2 * time.Second
	defaultMaxRetryAfter = 30 * time.Second
)

// DefaultTimeout is the request timeout when Config.Timeout is unset (a safety net; the
// defaults live in configs/config.yaml).
const DefaultTimeout = 300 * time.Second

// maxErrorBodyBytes caps how much of an error response is read.
const maxErrorBodyBytes = 64 << 10

type Processor struct {
	client    HTTPClient
	config    Config
	prompt    string
	jobParser *parser.JobParser
	// sem limits the LLM requests in flight (Config.Concurrency). Jobs wait for a slot
	// before the request starts, so the HTTP timeout covers only the request itself.
	sem chan struct{}
	// schemaFormat is the marshalled json_schema response_format (nil = structured
	// output off); fallbackFormat the json_object one (nil = none sent).
	schemaFormat   json.RawMessage
	fallbackFormat json.RawMessage
	// schemaRejected is set once the endpoint has rejected schemaFormat; from then on
	// fallbackFormat is sent for the rest of the process.
	schemaRejected atomic.Bool
	retryBackoff   time.Duration
	maxRetryAfter  time.Duration
}

type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

type Config struct {
	APIURL string
	APIKey string
	Model  string
	// Timeout bounds one request (headers and body); the wait for a free slot is not
	// part of it.
	Timeout time.Duration
	// Concurrency is the maximum number of requests in flight (< 1 = 1). Ollama serves
	// one request per loaded model by default (OLLAMA_NUM_PARALLEL=1), so more only
	// queue up inside Ollama.
	Concurrency int
	// KeepAlive is sent as Ollama's keep_alive so the model stays loaded between jobs:
	// a duration such as "30m0s", "-1" (for good) or "0" (unload at once); empty = not
	// sent.
	KeepAlive   string
	Temperature float64
	MaxTokens   int
	TopP        float64
	FreqPenalty float64
	PresPenalty float64
	// ForceJSON asks the provider for JSON-only output (Ollama / OpenAI json_object).
	ForceJSON bool
	// StructuredOutput sends the output schema (JobSchema) as response_format json_schema
	// instead of json_object; it takes precedence over ForceJSON.
	StructuredOutput bool
	// DisableThink turns off reasoning/thinking modes (needed for Gemma etc. on Ollama).
	DisableThink bool
	Provider     string // for logs: "openai", "ollama", ...
}

type PromptRepository interface {
	GetPrompt(name string) (string, error)
}

// NewProcessor loads the extraction prompt once; it fails if the prompt is missing or
// has no placeholder for the job posting.
func NewProcessor(config Config, promptRepo PromptRepository) (*Processor, error) {
	prompt, err := promptRepo.GetPrompt(promptName)
	if err != nil {
		return nil, fmt.Errorf("load prompt %q: %w", promptName, err)
	}
	if !strings.Contains(prompt, promptPlaceholder) {
		return nil, fmt.Errorf("prompt %q has no %s placeholder for the job posting", promptName, promptPlaceholder)
	}
	timeout := config.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if config.Provider == "" {
		config.Provider = "openai"
	}
	if config.Concurrency < 1 {
		config.Concurrency = 1
	}
	var schemaFormat, fallbackFormat json.RawMessage
	if config.StructuredOutput {
		if schemaFormat, err = json.Marshal(schemaResponseFormat(promptCategories(prompt))); err != nil {
			return nil, fmt.Errorf("marshal response_format: %w", err)
		}
	}
	if config.StructuredOutput || config.ForceJSON {
		fallbackFormat = json.RawMessage(`{"type":"json_object"}`)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = config.Concurrency // keep one connection per slot
	return &Processor{
		// The timeout starts with Do, i.e. after the slot has been acquired.
		client:         &http.Client{Timeout: timeout, Transport: transport},
		config:         config,
		prompt:         prompt,
		jobParser:      parser.NewJobParser(),
		sem:            make(chan struct{}, config.Concurrency),
		schemaFormat:   schemaFormat,
		fallbackFormat: fallbackFormat,
		retryBackoff:   defaultRetryBackoff,
		maxRetryAfter:  defaultMaxRetryAfter,
	}, nil
}

// Concurrency returns the maximum number of LLM requests in flight.
func (p *Processor) Concurrency() int { return p.config.Concurrency }

func (p *Processor) Process(ctx context.Context, job models.Job) (models.Job, error) {
	posting := buildLLMInput(job.Description)
	updatedJob, err := p.extractJobInfo(ctx, posting.Input)
	var skip *processor.SkipError
	if errors.As(err, &skip) {
		// A deliberate skip, not a failure: the caller counts and logs it.
		skip.SourceTitle = posting.Title
		if updatedJob != nil && (strings.TrimSpace(updatedJob.Title) != "" || len(updatedJob.JobCategories) > 0) {
			// The prompt asks for nothing but the flag; a filled result hints at a model
			// that skips IT jobs it has understood.
			log.Warn().
				Str("provider", p.config.Provider).
				Str("job_url", job.URL).
				Str("source_title", posting.Title).
				Str("llm_title", updatedJob.Title).
				Strs("job_categories", updatedJob.JobCategories).
				Msg("LLM marked a job as not relevant but filled in title or categories")
		}
		return job, skip
	}
	if err != nil {
		return job, apperrors.NewProcessingError(
			job.ID.Hex(),
			fmt.Sprintf("failed to process job with %s", p.config.Provider),
			err,
		)
	}

	// Preserve the original URL and any other fields that should not be overwritten
	updatedJob.URL = job.URL
	updatedJob.Link = job.Link // public posting page, set by the scraper
	// Dates from the source data are authoritative; the LLM only copies (or guesses) them.
	if !posting.PostingDate.IsZero() {
		updatedJob.PostingDate = posting.PostingDate
	}
	if !posting.ExpirationDate.IsZero() {
		updatedJob.ExpirationDate = posting.ExpirationDate
	}
	// Company, place and status from the source data win as well; the LLM fills gaps.
	if posting.Company != "" {
		updatedJob.Company = posting.Company
	}
	if posting.Location != "" {
		updatedJob.Location = posting.Location
	}
	if posting.IsActive != nil {
		updatedJob.IsActive = *posting.IsActive
	}
	updatedJob.SourceTitle = posting.Title

	log.Info().
		Str("provider", p.config.Provider).
		Str("job_title", updatedJob.Title).
		Strs("extracted_skills", updatedJob.MustSkills).
		Msg("Processed job with LLM")

	return *updatedJob, nil
}

// extractJobInfo sends the compact posting text (see buildLLMInput) to the LLM.
func (p *Processor) extractJobInfo(ctx context.Context, posting string) (*models.Job, error) {
	log.Debug().
		Str("provider", p.config.Provider).
		Str("model", p.config.Model).
		Int("input_runes", utf8.RuneCountInString(posting)).
		Msg("Sending job to LLM")

	payload := map[string]interface{}{
		"model": p.config.Model,
		"messages": []map[string]string{
			{
				"role":    "user",
				"content": strings.Replace(p.prompt, promptPlaceholder, posting, 1),
			},
		},
		"temperature": p.config.Temperature,
		"max_tokens":  p.config.MaxTokens,
		"top_p":       p.config.TopP,
	}

	// OpenAI-style penalties; Ollama ignores unknown fields but we skip when unused.
	if p.config.FreqPenalty != 0 {
		payload["frequency_penalty"] = p.config.FreqPenalty
	}
	if p.config.PresPenalty != 0 {
		payload["presence_penalty"] = p.config.PresPenalty
	}
	if p.config.DisableThink {
		payload["think"] = false
		// Ollama's OpenAI-compatible endpoint ignores "think" (0.40: the model still
		// reasons); reasoning_effort "none" turns it off there.
		payload["reasoning_effort"] = "none"
	}
	if p.config.KeepAlive != "" {
		// Ollama reads a number as seconds (-1 = for good) and a string as a duration.
		if n, err := strconv.Atoi(p.config.KeepAlive); err == nil {
			payload["keep_alive"] = n
		} else {
			payload["keep_alive"] = p.config.KeepAlive
		}
	}

	format := p.fallbackFormat
	useSchema := p.schemaFormat != nil && !p.schemaRejected.Load()
	if useSchema {
		format = p.schemaFormat
	}
	content, err := p.completeWith(ctx, payload, format)
	if err != nil && useSchema && schemaRejected(err) {
		// An endpoint without json_schema support: retry once in JSON mode and keep that
		// mode for the rest of the process.
		if p.schemaRejected.CompareAndSwap(false, true) {
			log.Warn().Err(err).
				Str("provider", p.config.Provider).
				Str("model", p.config.Model).
				Msg("LLM endpoint rejected response_format json_schema; falling back to json_object " +
					"for the rest of the process (set processor.structured_output: false to skip the attempt)")
		}
		content, err = p.completeWith(ctx, payload, p.fallbackFormat)
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(content) == "" {
		p.countError(errKindEmpty)
		return nil, apperrors.NewProcessingError("", "LLM returned empty content (increase max_tokens or disable thinking)", fmt.Errorf("empty message content"))
	}

	raw := []byte(extractJSONFromContent(content))
	job, err := p.jobParser.ParseJobFrom(raw, posting)
	if err != nil {
		p.countError(errKindParse)
		p.logUnusableResponse(err, content)
		return nil, apperrors.NewProcessingError("", "Failed to parse job information", err)
	}
	if markedNotRelevant(raw) {
		// A deliberate skip, not an error: it is counted by the caller (job results), not
		// in the processor error metric. The parsed job goes along for a plausibility check.
		return job, &processor.SkipError{Reason: "LLM marked the job as not relevant"}
	}
	if strings.TrimSpace(job.Title) == "" {
		// Only the explicit flag is a skip: a result without a title is unusable, and a
		// broken model must show up as failed jobs.
		p.countError(errKindNoTitle)
		err := fmt.Errorf("LLM result has no title")
		p.logUnusableResponse(err, content)
		return nil, apperrors.NewProcessingError("", "Failed to parse job information", err)
	}

	// Canonical skills, languages, employment type and work model, whatever the model wrote.
	parser.NormalizeJob(job)
	return job, nil
}

// completeWith sends payload with response_format (none if nil) and returns the content.
func (p *Processor) completeWith(ctx context.Context, payload map[string]interface{}, format json.RawMessage) (string, error) {
	if format != nil {
		payload["response_format"] = format
	} else {
		delete(payload, "response_format")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", apperrors.NewProcessingError("", "Failed marshalling payload", err)
	}
	return p.complete(ctx, body)
}

// schemaRejected reports whether err is a 400 whose body blames the response format,
// e.g. an OpenAI-compatible endpoint that does not know json_schema.
func schemaRejected(err error) bool {
	var re *requestError
	if !errors.As(err, &re) || re.status != http.StatusBadRequest {
		return false
	}
	body := strings.ToLower(re.body)
	return containsAnyOf(body, "response_format", "json_schema", "json schema", "structured output", "invalid format")
}

func containsAnyOf(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// requestError is a failed LLM request; kind is its error class (see the errKind
// constants).
type requestError struct {
	kind       string
	err        error
	retryAfter time.Duration // from a 429's Retry-After; 0 = none
	status     int           // HTTP status of an error response; 0 = none
	body       string        // start of an error response body
}

func (e *requestError) Error() string { return e.err.Error() }
func (e *requestError) Unwrap() error { return e.err }

// Error classes of a failed LLM request or an unusable result; the error_type label of
// jobscraper_processor_errors_total. Cancelled requests are not counted.
const (
	errKindTimeout    = "timeout"
	errKindConnection = "connection"
	errKindHTTP5xx    = "http_5xx"
	errKindHTTP4xx    = "http_4xx"
	errKindHTTP429    = "http_429"
	errKindHTTPStatus = "http_status" // unexpected non-error status (1xx, 3xx)
	errKindDecode     = "decode"
	errKindOther      = "other"
	errKindEmpty      = "empty"
	errKindParse      = "parse"
	errKindNoTitle    = "no_title" // a result without a title (unusable)
	errKindCancelled  = "cancelled"
)

func (p *Processor) countError(kind string) {
	domains.ProcessorErrors.WithLabelValues(p.config.Provider, kind).Inc()
}

// retryable reports whether a failed request is worth one more attempt.
func retryable(err error) bool {
	var re *requestError
	if !errors.As(err, &re) {
		return false
	}
	switch re.kind {
	case errKindConnection, errKindHTTP5xx, errKindHTTP429:
		return true
	}
	return false
}

// complete sends body to the LLM and returns the message content. After a connection
// error, a 5xx or a 429 it retries once after retryBackoff (a 429: after its
// Retry-After, capped at maxRetryAfter); a cancelled ctx ends it at once.
func (p *Processor) complete(ctx context.Context, body []byte) (string, error) {
	for attempt := 1; ; attempt++ {
		content, err := p.request(ctx, body)
		if err == nil {
			return content, nil
		}
		if ctx.Err() != nil || attempt >= maxAttempts || !retryable(err) {
			return "", err
		}
		backoff := p.backoff(err)
		log.Warn().Err(err).
			Str("provider", p.config.Provider).
			Dur("backoff", backoff).
			Msg("LLM request failed, retrying once")
		domains.ProcessorRetries.WithLabelValues(p.config.Provider).Inc()
		timer := time.NewTimer(backoff)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return "", &requestError{kind: errKindCancelled, err: fmt.Errorf("retry of LLM request: %w", ctx.Err())}
		}
	}
}

// backoff is the pause before retrying after err.
func (p *Processor) backoff(err error) time.Duration {
	var re *requestError
	if errors.As(err, &re) && re.retryAfter > 0 {
		return min(re.retryAfter, p.maxRetryAfter)
	}
	return p.retryBackoff
}

// parseRetryAfter reads a Retry-After header (seconds or HTTP date); 0 = none or invalid.
func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if secs, err := strconv.Atoi(value); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

// acquire waits for a free request slot or the end of ctx and returns the time waited.
func (p *Processor) acquire(ctx context.Context) (time.Duration, error) {
	waiting := domains.ProcessorSlotsWaiting.WithLabelValues(p.config.Provider)
	waiting.Inc()
	defer waiting.Dec()
	start := time.Now()
	select {
	case p.sem <- struct{}{}:
		wait := time.Since(start)
		domains.ProcessorSlotWait.WithLabelValues(p.config.Provider).Observe(wait.Seconds())
		return wait, nil
	case <-ctx.Done():
		return 0, &requestError{kind: errKindCancelled, err: fmt.Errorf("waiting for an LLM slot: %w", ctx.Err())}
	}
}

func (p *Processor) release() { <-p.sem }

// completion is the usable part of an LLM response.
type completion struct {
	content          string
	promptTokens     int
	completionTokens int
}

// request makes one LLM request while holding a slot and records it.
func (p *Processor) request(ctx context.Context, body []byte) (string, error) {
	wait, err := p.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer p.release()
	inFlight := domains.ProcessorInFlight.WithLabelValues(p.config.Provider)
	inFlight.Inc()
	defer inFlight.Dec()

	start := time.Now()
	c, err := p.send(ctx, body)
	p.record(ctx, time.Since(start), wait, c, err)
	return c.content, err
}

// record puts one finished request into the metrics, the run's RunStats and the debug
// log. A request ended by its context is left out: it says nothing about the LLM.
func (p *Processor) record(ctx context.Context, elapsed, wait time.Duration, c completion, err error) {
	var re *requestError
	hasKind := errors.As(err, &re)
	if hasKind && re.kind == errKindCancelled {
		return
	}
	provider := p.config.Provider
	status := "success"
	if err != nil {
		status = "error"
		kind := errKindOther
		if hasKind {
			kind = re.kind
		}
		p.countError(kind)
	}
	domains.ProcessorDuration.WithLabelValues(provider, status).Observe(elapsed.Seconds())
	if c.promptTokens > 0 {
		domains.ProcessorTokens.WithLabelValues(provider, p.config.Model, "prompt").Add(float64(c.promptTokens))
	}
	if c.completionTokens > 0 {
		domains.ProcessorTokens.WithLabelValues(provider, p.config.Model, "completion").Add(float64(c.completionTokens))
	}
	if stats := processor.RunStatsFrom(ctx); stats != nil {
		stats.AddRequest(elapsed, wait, c.promptTokens, c.completionTokens, err != nil)
	}

	ev := log.Debug().
		Str("provider", provider).
		Str("status", status).
		Dur("llm_duration", elapsed).
		Dur("slot_wait", wait).
		Int("prompt_tokens", c.promptTokens).
		Int("completion_tokens", c.completionTokens)
	if c.completionTokens > 0 && elapsed > 0 {
		ev = ev.Float64("completion_tokens_per_s", float64(c.completionTokens)/elapsed.Seconds())
	}
	ev.Msg("LLM request finished")
}

// send makes the HTTP request and reads the response.
func (p *Processor) send(ctx context.Context, body []byte) (completion, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.config.APIURL, bytes.NewReader(body))
	if err != nil {
		return completion{}, apperrors.NewProcessingError("", "Failed to create request", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if p.config.APIKey != "" {
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", p.config.APIKey))
	}

	response, err := p.client.Do(req)
	if err != nil {
		return completion{}, apperrors.NewProcessingError("", "Failed to make request",
			&requestError{kind: transportErrorKind(ctx, err), err: err})
	}
	defer func() { _ = response.Body.Close() }() // a Close error on a client response body is not actionable

	if response.StatusCode < 200 || response.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, maxErrorBodyBytes))
		snippet := truncateForLog(string(body), maxLoggedResponseRunes)
		re := &requestError{err: fmt.Errorf("body: %s", snippet), status: response.StatusCode, body: snippet}
		switch {
		case response.StatusCode == http.StatusTooManyRequests:
			re.kind = errKindHTTP429
			re.retryAfter = parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
		case response.StatusCode >= 500:
			re.kind = errKindHTTP5xx
		case response.StatusCode >= 400:
			re.kind = errKindHTTP4xx
		default:
			re.kind = errKindHTTPStatus
		}
		return completion{}, apperrors.NewProcessingError(
			"",
			fmt.Sprintf("Unexpected status code: %d", response.StatusCode),
			re,
		)
	}

	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		// The client timeout also covers reading the body.
		kind := transportErrorKind(ctx, err)
		if kind == errKindConnection {
			kind = errKindDecode
		}
		return completion{}, apperrors.NewProcessingError("", "Error decoding response", &requestError{kind: kind, err: err})
	}
	if len(result.Choices) == 0 {
		return completion{}, &requestError{kind: errKindDecode, err: fmt.Errorf("no choices in response")}
	}
	return completion{
		content:          result.Choices[0].Message.Content,
		promptTokens:     result.Usage.PromptTokens,
		completionTokens: result.Usage.CompletionTokens,
	}, nil
}

// transportErrorKind classifies an error of Do or of reading the body.
func transportErrorKind(ctx context.Context, err error) string {
	if ctx.Err() != nil {
		return errKindCancelled
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return errKindTimeout
	}
	return errKindConnection
}

func (p *Processor) logUnusableResponse(err error, content string) {
	log.Debug().
		Err(err).
		Str("provider", p.config.Provider).
		Str("llm_response", truncateForLog(content, maxLoggedResponseRunes)).
		Msg("Unusable LLM response")
}

// markedNotRelevant reports whether the LLM result raw carries "relevant": false. A
// missing or non-boolean flag does not count: then the title decides.
func markedNotRelevant(raw []byte) bool {
	var flag struct {
		Relevant *bool `json:"relevant"`
	}
	if err := json.Unmarshal(raw, &flag); err != nil || flag.Relevant == nil {
		return false
	}
	return !*flag.Relevant
}

// extractJSONFromContent returns the outermost {...} of the response, dropping code
// fences or prose the model put around it.
func extractJSONFromContent(content string) string {
	start := strings.Index(content, "{")
	end := strings.LastIndex(content, "}")
	if start < 0 || end < start {
		return strings.TrimSpace(content)
	}
	return content[start : end+1]
}
