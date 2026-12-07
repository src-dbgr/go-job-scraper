package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"github.com/spf13/viper"
)

// scheduleParser accepts the same five-field cron expressions as the scheduler (internal/app/scheduler.go).
var scheduleParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

type ScraperConfig struct {
	BaseURL      string `mapstructure:"base_url"`
	APIKey       string `mapstructure:"api_key"` // optional; the JobCloud API needs none today
	Schedule     string `mapstructure:"schedule"`
	DefaultPages int    `mapstructure:"default_pages"`
	MaxPages     int    `mapstructure:"max_pages"`
	Query        string `mapstructure:"query"`     // search term; empty = all listed jobs
	PageSize     int    `mapstructure:"page_size"` // search hits per page
	// RequestDelay is the minimum gap between two HTTP requests of this scraper; 0 = none.
	RequestDelay time.Duration `mapstructure:"request_delay"`
	// MaxConsecutiveFailures stops a run after this many failed search/detail fetches in
	// a row (portal down or blocking us); 0 = scraper default.
	MaxConsecutiveFailures int `mapstructure:"max_consecutive_failures"`
}

// HTTPClientConfig configures the outbound HTTP client shared by all scrapers
// (internal/httpx). Zero values fall back to the httpx defaults.
type HTTPClientConfig struct {
	Timeout       time.Duration // per attempt
	UserAgent     string        // "{version}" is replaced by the build version
	MaxAttempts   int           // total attempts for 429/502/503/504 and network errors
	BackoffBase   time.Duration // first retry backoff; doubles per retry, with jitter
	MaxRetryAfter time.Duration // cap for a server's Retry-After
}

type Config struct {
	API struct {
		Port int
		// Token, if set, is required as "Authorization: Bearer <token>" on every
		// state-changing request (POST, ...). Empty = API open (local use only).
		Token string
	}
	MongoDB struct {
		URI      string
		Database string
	}
	Scrapers   map[string]*ScraperConfig
	HTTPClient HTTPClientConfig
	// ScrapeRunTimeout is the deadline of every scrape run (scheduled or API-triggered).
	ScrapeRunTimeout time.Duration
	// ScrapeFailureThreshold is the share of failed jobs (of those neither known nor
	// skipped as not relevant) above which a run ends as CompletedWithErrors, or Failed
	// if it saved nothing; 0..1.
	ScrapeFailureThreshold float64
	// ScrapeFailureMinJobs is the number of relevant jobs from which on the share is
	// judged; below it any failed job means CompletedWithErrors; >= 1.
	ScrapeFailureMinJobs int
	// ListingStaleAfter is how long a job may go unseen by the scrape runs (lastSeen)
	// before it counts as no longer listed (GET /jobs?active=, /stats/listing-duration).
	ListingStaleAfter time.Duration
	// ListingSafePageMargin is how many pages before the last page of a scraper's
	// window (default_pages) a job must have been last seen on to count as safely
	// delisted rather than uncertain; >= 0.
	ListingSafePageMargin int

	Processor struct {
		Type      string // "openai", "ollama", etc.
		PromptDir string // directory holding job_extraction.txt; relative to the working dir
		// StructuredOutput sends the result's JSON schema as response_format json_schema;
		// false = the plain json_object mode.
		StructuredOutput bool
	}
	OpenAI struct {
		APIKey  string
		APIURL  string
		Model   string
		Timeout time.Duration // per LLM request, without the wait for a free slot
		// Concurrency is the maximum number of LLM requests in flight; 0 = unset (1).
		Concurrency int
		Temperature float64
		MaxTokens   int
		TopP        float64
		FreqPenalty float64
		PresPenalty float64
	}
	Ollama struct {
		APIKey      string
		APIURL      string
		Model       string
		Timeout     time.Duration // per LLM request, without the wait for a free slot
		Concurrency int           // maximum LLM requests in flight; 0 = unset (1)
		KeepAlive   string        // Ollama keep_alive, e.g. "30m"; empty = Ollama default
		Temperature float64
		MaxTokens   int
		TopP        float64
	}
	Logging struct {
		Level string
	}
	Prometheus struct {
		Port int // 0 = pick a free port
	}
	// Alerts are the saved searches and the channels new matching jobs are reported to.
	Alerts AlertsConfig
	// LocalConfigFile is the local override file merged over config.yaml; empty = none.
	LocalConfigFile string
}

// LocalConfigEnv names an explicit local override file. Unset, the loader looks for
// LocalConfigName next to the config.yaml in use and skips it if it does not exist; an
// explicit file must exist.
const LocalConfigEnv = "JOBSCRAPER_CONFIG_LOCAL"

// LocalConfigName is the optional, git-ignored override file next to config.yaml.
const LocalConfigName = "config.local.yaml"

// localConfigPath returns the local override file for the config file base and whether
// it was named explicitly by LocalConfigEnv.
func localConfigPath(base string) (string, bool) {
	if p := strings.TrimSpace(os.Getenv(LocalConfigEnv)); p != "" {
		return p, true
	}
	return filepath.Join(filepath.Dir(base), LocalConfigName), false
}

// mergeLocalConfig merges the local override file (see localConfigPath) into v: maps are
// merged key by key, every other value (lists included) replaces the one of config.yaml.
// It returns the merged file, or "" if there is none.
func mergeLocalConfig(v *viper.Viper) (string, error) {
	path, explicit := localConfigPath(v.ConfigFileUsed())
	if err := mergeFile(v, path); err != nil {
		if !explicit && errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("local config %s: %w", path, err)
	}
	return path, nil
}

// mergeFile merges the YAML file at path into v.
func mergeFile(v *viper.Viper, path string) error {
	f, err := os.Open(path) // #nosec G304 -- operator-chosen config path
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return v.MergeConfig(f)
}

// LoadConfig reads config.yaml (the single place for defaults), merges the optional
// local override file config.local.yaml next to it (or LocalConfigEnv) and lets
// environment variables override any key of both. The env name is the key path in upper case with dots
// replaced by underscores, e.g. ollama.model -> OLLAMA_MODEL,
// scrapers.jobsch.base_url -> SCRAPERS_JOBSCH_BASE_URL. Empty env variables are
// ignored, so the YAML value stays in effect.
func LoadConfig() (*Config, error) {
	v := viper.New()
	if configPath := os.Getenv("JOBSCRAPER_CONFIG_PATH"); configPath != "" {
		v.AddConfigPath(configPath)
	}
	v.SetConfigName("config")
	v.AddConfigPath("./configs")
	v.SetConfigType("yaml")

	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	if err := v.ReadInConfig(); err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	localFile, err := mergeLocalConfig(v)
	if err != nil {
		return nil, err
	}

	config := &Config{LocalConfigFile: localFile}

	config.MongoDB.URI = v.GetString("mongodb.uri")
	config.MongoDB.Database = v.GetString("mongodb.database")
	if !strings.HasPrefix(config.MongoDB.URI, "mongodb://") &&
		!strings.HasPrefix(config.MongoDB.URI, "mongodb+srv://") {
		return nil, fmt.Errorf("invalid mongodb URI format")
	}

	config.API.Port = v.GetInt("api.port")
	if config.API.Port < 1 || config.API.Port > 65535 {
		return nil, fmt.Errorf("api.port must be between 1 and 65535, got %d", config.API.Port)
	}
	config.API.Token = strings.TrimSpace(v.GetString("api.token"))

	// Parsed by hand: viper's GetDuration reads a number without unit as nanoseconds.
	timeout := v.GetString("scrape_run_timeout")
	if timeout == "" {
		return nil, &RequiredConfigError{Field: "scrape_run_timeout"}
	}
	runTimeout, err := time.ParseDuration(timeout)
	if err != nil || runTimeout <= 0 {
		return nil, fmt.Errorf("scrape_run_timeout must be a positive duration with unit (e.g. 2h), got %q", timeout)
	}
	config.ScrapeRunTimeout = runTimeout

	if config.ScrapeFailureThreshold, err = loadFailureThreshold(v); err != nil {
		return nil, err
	}
	if config.ScrapeFailureMinJobs, err = loadFailureMinJobs(v); err != nil {
		return nil, err
	}
	if config.ListingStaleAfter, err = loadListingStaleAfter(v); err != nil {
		return nil, err
	}
	if config.ListingSafePageMargin, err = loadSafePageMargin(v); err != nil {
		return nil, err
	}

	config.Processor.Type = v.GetString("processor.type")
	// JOBSCRAPER_PROMPT_PATH is the name Dockerfile, docker-compose and Kubernetes use.
	if err := v.BindEnv("processor.prompt_dir", "PROCESSOR_PROMPT_DIR", "JOBSCRAPER_PROMPT_PATH"); err != nil {
		return nil, fmt.Errorf("bind processor.prompt_dir: %w", err)
	}
	config.Processor.PromptDir = v.GetString("processor.prompt_dir")
	config.Processor.StructuredOutput = v.GetBool("processor.structured_output")

	config.OpenAI.APIKey = v.GetString("openai.api_key")
	config.OpenAI.APIURL = v.GetString("openai.api_url")
	config.OpenAI.Model = v.GetString("openai.model")
	if err := loadLLMLimits(v, "openai", &config.OpenAI.Timeout, &config.OpenAI.Concurrency); err != nil {
		return nil, err
	}
	config.OpenAI.Temperature = v.GetFloat64("openai.temperature")
	config.OpenAI.MaxTokens = v.GetInt("openai.max_tokens")
	config.OpenAI.TopP = v.GetFloat64("openai.top_p")
	config.OpenAI.FreqPenalty = v.GetFloat64("openai.frequency_penalty")
	config.OpenAI.PresPenalty = v.GetFloat64("openai.presence_penalty")

	// Ollama configuration (OpenAI-compatible local endpoint)
	config.Ollama.APIKey = v.GetString("ollama.api_key")
	config.Ollama.APIURL = v.GetString("ollama.api_url")
	config.Ollama.Model = v.GetString("ollama.model")
	if err := loadLLMLimits(v, "ollama", &config.Ollama.Timeout, &config.Ollama.Concurrency); err != nil {
		return nil, err
	}
	keepAlive, err := loadKeepAlive(v, localFile)
	if err != nil {
		return nil, err
	}
	config.Ollama.KeepAlive = keepAlive
	config.Ollama.Temperature = v.GetFloat64("ollama.temperature")
	config.Ollama.MaxTokens = v.GetInt("ollama.max_tokens")
	config.Ollama.TopP = v.GetFloat64("ollama.top_p")

	config.Logging.Level = v.GetString("logging.level")

	config.Prometheus.Port = v.GetInt("prometheus.port")
	if config.Prometheus.Port < 0 || config.Prometheus.Port > 65535 {
		return nil, fmt.Errorf("prometheus.port must be between 0 and 65535, got %d", config.Prometheus.Port)
	}

	hc, err := loadHTTPClient(v)
	if err != nil {
		return nil, err
	}
	config.HTTPClient = hc

	config.Scrapers = make(map[string]*ScraperConfig)
	for name := range v.GetStringMap("scrapers") {
		cfg, err := loadScraper(v, name)
		if err != nil {
			return nil, err
		}
		config.Scrapers[name] = cfg
	}

	if config.Alerts, err = loadAlerts(v, config.Scrapers); err != nil {
		return nil, err
	}

	return config, nil
}

func loadScraper(v *viper.Viper, name string) (*ScraperConfig, error) {
	key := func(field string) string { return "scrapers." + name + "." + field }

	cfg := &ScraperConfig{
		BaseURL:      v.GetString(key("base_url")),
		APIKey:       v.GetString(key("api_key")),
		Schedule:     v.GetString(key("schedule")),
		DefaultPages: v.GetInt(key("default_pages")),
		MaxPages:     v.GetInt(key("max_pages")),
		Query:        v.GetString(key("query")),
		PageSize:     v.GetInt(key("page_size")),

		MaxConsecutiveFailures: v.GetInt(key("max_consecutive_failures")),
	}
	delay, err := durationKey(v, key("request_delay"), 10*time.Millisecond, true)
	if err != nil {
		return nil, err
	}
	cfg.RequestDelay = delay

	if cfg.BaseURL == "" {
		return nil, &RequiredConfigError{Field: key("base_url")}
	}
	if cfg.Schedule == "" {
		return nil, &RequiredConfigError{Field: key("schedule")}
	}
	if _, err := scheduleParser.Parse(cfg.Schedule); err != nil {
		return nil, fmt.Errorf("invalid schedule format for scraper %s: %w", name, err)
	}
	if cfg.DefaultPages <= 0 || cfg.MaxPages <= 0 {
		return nil, fmt.Errorf("%s and %s must be > 0", key("default_pages"), key("max_pages"))
	}
	if cfg.DefaultPages > cfg.MaxPages {
		return nil, fmt.Errorf("%s must not exceed %s", key("default_pages"), key("max_pages"))
	}
	if cfg.PageSize < 0 {
		return nil, fmt.Errorf("%s must not be negative", key("page_size"))
	}
	if cfg.MaxConsecutiveFailures < 0 {
		return nil, fmt.Errorf("%s must not be negative", key("max_consecutive_failures"))
	}

	return cfg, nil
}

// Fallbacks for a config file without the keys; the defaults live in
// configs/config.yaml and match these.
const (
	DefaultScrapeFailureThreshold = 0.2
	DefaultScrapeFailureMinJobs   = 5
	DefaultListingStaleAfter      = 7 * 24 * time.Hour
	DefaultListingSafePageMargin  = 1
)

// maxSafePageMargin caps listing_safe_page_margin (max_pages is at most a few dozen).
const maxSafePageMargin = 100

// loadSafePageMargin reads listing_safe_page_margin, an integer 0..maxSafePageMargin.
// An unset or empty key yields DefaultListingSafePageMargin.
func loadSafePageMargin(v *viper.Viper) (int, error) {
	raw := strings.TrimSpace(v.GetString("listing_safe_page_margin"))
	if raw == "" {
		return DefaultListingSafePageMargin, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > maxSafePageMargin {
		return 0, fmt.Errorf("listing_safe_page_margin must be an integer between 0 and %d, got %q", maxSafePageMargin, raw)
	}
	return n, nil
}

// minListingStaleAfter is the smallest listing_stale_after: below it a single late or
// failed run would mark every job as no longer listed.
const minListingStaleAfter = time.Hour

// loadListingStaleAfter reads listing_stale_after: a whole number of days ("7d") or a
// duration with unit ("36h"), at least minListingStaleAfter. A bare number is an error.
// An unset or empty key yields DefaultListingStaleAfter.
func loadListingStaleAfter(v *viper.Viper) (time.Duration, error) {
	raw := strings.TrimSpace(v.GetString("listing_stale_after"))
	if raw == "" {
		return DefaultListingStaleAfter, nil
	}
	d, err := ParseDaysOrDuration(raw)
	if err != nil || d < minListingStaleAfter {
		return 0, fmt.Errorf("listing_stale_after must be whole days (e.g. 7d) or a duration with unit (e.g. 36h), at least %v, got %q",
			minListingStaleAfter, raw)
	}
	return d, nil
}

// ParseDaysOrDuration parses "<n>d" (n whole days, 1..3650) or a time.ParseDuration
// value (a unit is required; a bare number is an error).
func ParseDaysOrDuration(raw string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(raw, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 1 || n > 3650 {
			return 0, fmt.Errorf("invalid number of days %q", raw)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(raw)
}

// loadFailureThreshold reads scrape_failure_threshold, a share between 0 and 1. An
// unset or empty key yields DefaultScrapeFailureThreshold.
func loadFailureThreshold(v *viper.Viper) (float64, error) {
	raw := strings.TrimSpace(v.GetString("scrape_failure_threshold"))
	if raw == "" {
		return DefaultScrapeFailureThreshold, nil
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || f < 0 || f > 1 {
		return 0, fmt.Errorf("scrape_failure_threshold must be a number between 0 and 1 (e.g. 0.2), got %q", raw)
	}
	return f, nil
}

// loadFailureMinJobs reads scrape_failure_min_jobs, an integer >= 1. An unset or empty
// key yields DefaultScrapeFailureMinJobs.
func loadFailureMinJobs(v *viper.Viper) (int, error) {
	raw := strings.TrimSpace(v.GetString("scrape_failure_min_jobs"))
	if raw == "" {
		return DefaultScrapeFailureMinJobs, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("scrape_failure_min_jobs must be an integer >= 1, got %q", raw)
	}
	return n, nil
}

// KeepAliveEnv overrides ollama.keep_alive. The automatic name OLLAMA_KEEP_ALIVE is not
// used: the Ollama server reads it itself, often with values like -1 that mean
// something else there.
const KeepAliveEnv = "JOBSCRAPER_OLLAMA_KEEP_ALIVE"

// loadKeepAlive reads ollama.keep_alive from KeepAliveEnv or else from the config file,
// never from OLLAMA_KEEP_ALIVE. Ollama semantics: "-1" keeps the model loaded for good,
// "0" unloads it after each request, otherwise a duration with unit (>= 1s). Empty =
// not sent (the server default applies). The result is normalised ("30m" -> "30m0s").
// localFile is the merged local override file, if any.
func loadKeepAlive(v *viper.Viper, localFile string) (string, error) {
	raw := strings.TrimSpace(os.Getenv(KeepAliveEnv))
	source := KeepAliveEnv
	if raw == "" {
		// AutomaticEnv would map the key to OLLAMA_KEEP_ALIVE; read the file alone.
		file := viper.New()
		file.SetConfigFile(v.ConfigFileUsed())
		if err := file.ReadInConfig(); err != nil {
			return "", fmt.Errorf("read ollama.keep_alive: %w", err)
		}
		if localFile != "" {
			file.SetConfigType("yaml")
			if err := mergeFile(file, localFile); err != nil {
				return "", fmt.Errorf("read ollama.keep_alive from %s: %w", localFile, err)
			}
		}
		raw = strings.TrimSpace(file.GetString("ollama.keep_alive"))
		source = "ollama.keep_alive"
	}
	switch raw {
	case "", "-1", "0":
		return raw, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < time.Second {
		return "", fmt.Errorf("%s must be -1 (keep loaded), 0 (unload at once) or a duration with unit >= 1s, got %q",
			source, raw)
	}
	return d.String(), nil
}

// maxLLMConcurrency caps <provider>.concurrency.
const maxLLMConcurrency = 64

// loadLLMLimits reads <provider>.timeout (a duration with unit, >= 1s) and
// <provider>.concurrency (1..maxLLMConcurrency). Unset keys stay 0; the processor then
// uses 300s and 1.
func loadLLMLimits(v *viper.Viper, provider string, timeout *time.Duration, concurrency *int) error {
	var err error
	if *timeout, err = durationKey(v, provider+".timeout", time.Second, false); err != nil {
		return err
	}
	key := provider + ".concurrency"
	raw := strings.TrimSpace(v.GetString(key))
	if raw == "" {
		*concurrency = 0
		return nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxLLMConcurrency {
		return fmt.Errorf("%s must be an integer between 1 and %d, got %q", key, maxLLMConcurrency, raw)
	}
	*concurrency = n
	return nil
}

// loadHTTPClient reads http_client.*. An unset key stays 0 and falls back to the httpx
// default; a set key must be valid.
func loadHTTPClient(v *viper.Viper) (HTTPClientConfig, error) {
	hc := HTTPClientConfig{
		UserAgent:   v.GetString("http_client.user_agent"),
		MaxAttempts: v.GetInt("http_client.max_attempts"),
	}
	var err error
	if hc.Timeout, err = durationKey(v, "http_client.timeout", time.Second, false); err != nil {
		return hc, err
	}
	if hc.BackoffBase, err = durationKey(v, "http_client.backoff_base", 10*time.Millisecond, false); err != nil {
		return hc, err
	}
	if hc.MaxRetryAfter, err = durationKey(v, "http_client.max_retry_after", time.Second, false); err != nil {
		return hc, err
	}
	if v.IsSet("http_client.max_attempts") && (hc.MaxAttempts < 1 || hc.MaxAttempts > 10) {
		return hc, fmt.Errorf("http_client.max_attempts must be between 1 and 10, got %q",
			v.GetString("http_client.max_attempts"))
	}
	return hc, nil
}

// durationKey parses a duration strictly with time.ParseDuration: a bare number such as
// "20" is an error (viper would read it as 20ns), as is any unparsable value. An unset or
// empty key yields 0. A set value must be >= minimum; allowZero also accepts exactly 0.
func durationKey(v *viper.Viper, key string, minimum time.Duration, allowZero bool) (time.Duration, error) {
	raw := strings.TrimSpace(v.GetString(key))
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid duration %q (use a unit, e.g. 500ms or 20s): %w", key, raw, err)
	}
	if allowZero && d == 0 {
		return 0, nil
	}
	if d < minimum {
		if allowZero {
			return 0, fmt.Errorf("%s must be 0 or at least %v, got %v", key, minimum, d)
		}
		return 0, fmt.Errorf("%s must be at least %v, got %v", key, minimum, d)
	}
	return d, nil
}

// RequiredConfigError repräsentiert einen fehlenden Required Config Wert
type RequiredConfigError struct {
	Field string
}

func (e *RequiredConfigError) Error() string {
	return fmt.Sprintf("required configuration field missing: %s", e.Field)
}
