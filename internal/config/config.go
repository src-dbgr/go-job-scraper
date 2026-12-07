package config

import (
	"fmt"
	"os"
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
	}
	MongoDB struct {
		URI      string
		Database string
	}
	Scrapers   map[string]*ScraperConfig
	HTTPClient HTTPClientConfig
	Processor  struct {
		Type string // "openai", "ollama", etc.
	}
	OpenAI struct {
		APIKey      string
		APIURL      string
		Model       string
		Timeout     time.Duration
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
		Timeout     time.Duration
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
}

// LoadConfig reads config.yaml (the single place for defaults) and lets environment
// variables override any key. The env name is the key path in upper case with dots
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

	config := &Config{}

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

	config.Processor.Type = v.GetString("processor.type")

	config.OpenAI.APIKey = v.GetString("openai.api_key")
	config.OpenAI.APIURL = v.GetString("openai.api_url")
	config.OpenAI.Model = v.GetString("openai.model")
	config.OpenAI.Timeout = v.GetDuration("openai.timeout")
	config.OpenAI.Temperature = v.GetFloat64("openai.temperature")
	config.OpenAI.MaxTokens = v.GetInt("openai.max_tokens")
	config.OpenAI.TopP = v.GetFloat64("openai.top_p")
	config.OpenAI.FreqPenalty = v.GetFloat64("openai.frequency_penalty")
	config.OpenAI.PresPenalty = v.GetFloat64("openai.presence_penalty")

	// Ollama configuration (OpenAI-compatible local endpoint)
	config.Ollama.APIKey = v.GetString("ollama.api_key")
	config.Ollama.APIURL = v.GetString("ollama.api_url")
	config.Ollama.Model = v.GetString("ollama.model")
	config.Ollama.Timeout = v.GetDuration("ollama.timeout")
	config.Ollama.Temperature = v.GetFloat64("ollama.temperature")
	config.Ollama.MaxTokens = v.GetInt("ollama.max_tokens")
	config.Ollama.TopP = v.GetFloat64("ollama.top_p")

	config.Logging.Level = v.GetString("logging.level")

	config.Prometheus.Port = v.GetInt("prometheus.port")
	if config.Prometheus.Port < 0 || config.Prometheus.Port > 65535 {
		return nil, fmt.Errorf("prometheus.port must be between 0 and 65535, got %d", config.Prometheus.Port)
	}

	config.HTTPClient = HTTPClientConfig{
		Timeout:       v.GetDuration("http_client.timeout"),
		UserAgent:     v.GetString("http_client.user_agent"),
		MaxAttempts:   v.GetInt("http_client.max_attempts"),
		BackoffBase:   v.GetDuration("http_client.backoff_base"),
		MaxRetryAfter: v.GetDuration("http_client.max_retry_after"),
	}
	if config.HTTPClient.Timeout < 0 || config.HTTPClient.MaxAttempts < 0 ||
		config.HTTPClient.BackoffBase < 0 || config.HTTPClient.MaxRetryAfter < 0 {
		return nil, fmt.Errorf("http_client values must not be negative: %+v", config.HTTPClient)
	}

	config.Scrapers = make(map[string]*ScraperConfig)
	for name := range v.GetStringMap("scrapers") {
		cfg, err := loadScraper(v, name)
		if err != nil {
			return nil, err
		}
		config.Scrapers[name] = cfg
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
		RequestDelay: v.GetDuration(key("request_delay")),
	}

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
	if cfg.RequestDelay < 0 {
		return nil, fmt.Errorf("%s must not be negative", key("request_delay"))
	}

	return cfg, nil
}

// RequiredConfigError repräsentiert einen fehlenden Required Config Wert
type RequiredConfigError struct {
	Field string
}

func (e *RequiredConfigError) Error() string {
	return fmt.Sprintf("required configuration field missing: %s", e.Field)
}
