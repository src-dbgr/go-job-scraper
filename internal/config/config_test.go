package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clearEnv pins every variable the tests rely on, so values from the developer's shell
// cannot leak in (empty values are ignored by LoadConfig).
func clearEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"API_PORT", "API_TOKEN", "SCRAPE_RUN_TIMEOUT", "SCRAPE_FAILURE_THRESHOLD", "SCRAPE_FAILURE_MIN_JOBS", "LISTING_STALE_AFTER", "LISTING_SAFE_PAGE_MARGIN", "MONGODB_URI", "MONGODB_DATABASE", "PROCESSOR_TYPE", "PROMETHEUS_PORT",
		"OLLAMA_MODEL", "OLLAMA_API_URL", "OLLAMA_API_KEY",
		"SCRAPERS_JOBSCH_QUERY", "SCRAPERS_JOBSCH_PAGE_SIZE", "SCRAPERS_JOBSCH_API_KEY",
		"PROCESSOR_PROMPT_DIR", "JOBSCRAPER_PROMPT_PATH", "PROCESSOR_STRUCTURED_OUTPUT",
		"SCRAPERS_JOBSCH_REQUEST_DELAY", "SCRAPERS_JOBUP_REQUEST_DELAY",
		"HTTP_CLIENT_TIMEOUT", "HTTP_CLIENT_USER_AGENT", "HTTP_CLIENT_MAX_ATTEMPTS",
		"HTTP_CLIENT_BACKOFF_BASE", "HTTP_CLIENT_MAX_RETRY_AFTER",
		"SCRAPERS_JOBSCH_MAX_CONSECUTIVE_FAILURES",
		"OLLAMA_TIMEOUT", "OLLAMA_CONCURRENCY", "OLLAMA_KEEP_ALIVE", KeepAliveEnv, "OPENAI_TIMEOUT", "OPENAI_CONCURRENCY",
		LocalConfigEnv,
	} {
		t.Setenv(name, "")
	}
}

// writeConfig writes config.yaml into a new directory, points JOBSCRAPER_CONFIG_PATH at
// it and returns the directory.
func writeConfig(t *testing.T, yaml string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JOBSCRAPER_CONFIG_PATH", dir)
	return dir
}

// useShippedConfig loads a copy of the shipped configs/config.yaml, so that a developer's
// git-ignored configs/config.local.yaml cannot change the result.
func useShippedConfig(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "configs", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return writeConfig(t, string(data))
}

const testYAML = `
api:
  port: 8080
mongodb:
  uri: mongodb://localhost:27017
  database: jobsdb
processor:
  type: ollama
scrapers:
  jobsch:
    base_url: https://example.test/api/v1
    default_pages: 2
    max_pages: 4
    page_size: 7
    query: golang
    schedule: "0 */6 * * *"
prometheus:
  port: 0
ollama:
  api_url: http://localhost:11434/v1/chat/completions
  model: yaml-model
  timeout: 30s
scrape_run_timeout: 90m
`

func TestLoadConfigReadsScraperQueryAndPageSizeFromYAML(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	sc := cfg.Scrapers["jobsch"]
	if sc == nil {
		t.Fatal("scraper jobsch missing")
	}
	if sc.Query != "golang" || sc.PageSize != 7 {
		t.Errorf("query/page_size = %q/%d, want golang/7", sc.Query, sc.PageSize)
	}
	if sc.APIKey != "" {
		t.Errorf("api_key should be optional and empty, got %q", sc.APIKey)
	}
	if cfg.Ollama.Model != "yaml-model" {
		t.Errorf("ollama.model = %q, want yaml-model", cfg.Ollama.Model)
	}
	if cfg.Prometheus.Port != 0 {
		t.Errorf("prometheus.port = %d, want 0 (free port)", cfg.Prometheus.Port)
	}
}

func TestLoadConfigEnvOverridesYAML(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML)
	t.Setenv("OLLAMA_MODEL", "env-model")
	t.Setenv("SCRAPERS_JOBSCH_QUERY", "java")
	t.Setenv("SCRAPERS_JOBSCH_PAGE_SIZE", "50")
	t.Setenv("MONGODB_URI", "mongodb://db.example.test:27017")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Ollama.Model != "env-model" {
		t.Errorf("ollama.model = %q, want env-model", cfg.Ollama.Model)
	}
	if sc := cfg.Scrapers["jobsch"]; sc.Query != "java" || sc.PageSize != 50 {
		t.Errorf("query/page_size = %q/%d, want java/50", sc.Query, sc.PageSize)
	}
	if cfg.MongoDB.URI != "mongodb://db.example.test:27017" {
		t.Errorf("mongodb.uri = %q", cfg.MongoDB.URI)
	}
}

func TestLoadConfigStructuredOutputEnvOverride(t *testing.T) {
	clearEnv(t)
	useShippedConfig(t)
	t.Setenv("PROCESSOR_STRUCTURED_OUTPUT", "false")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Processor.StructuredOutput {
		t.Errorf("processor.structured_output = true, want false from PROCESSOR_STRUCTURED_OUTPUT")
	}
}

func TestLoadConfigEmptyEnvKeepsYAMLValue(t *testing.T) {
	clearEnv(t) // sets OLLAMA_MODEL="" among others, like docker-compose's ${VAR:-}
	writeConfig(t, testYAML)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Ollama.Model != "yaml-model" {
		t.Errorf("ollama.model = %q, want yaml-model", cfg.Ollama.Model)
	}
}

// The shipped configs/config.yaml must load on its own and carry the defaults.
func TestShippedConfigDefaults(t *testing.T) {
	clearEnv(t)
	useShippedConfig(t)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	for _, name := range []string{"jobsch", "jobup"} {
		sc := cfg.Scrapers[name]
		if sc == nil {
			t.Fatalf("scraper %s missing", name)
		}
		if sc.Query != "software" || sc.PageSize != 20 {
			t.Errorf("%s query/page_size = %q/%d, want software/20", name, sc.Query, sc.PageSize)
		}
	}
	if cfg.Ollama.Model == "" || cfg.Ollama.APIURL == "" || cfg.OpenAI.APIURL == "" {
		t.Errorf("ollama/openai defaults missing: %+v %+v", cfg.Ollama, cfg.OpenAI)
	}
	if cfg.Processor.PromptDir != "prompts" {
		t.Errorf("processor.prompt_dir = %q, want prompts", cfg.Processor.PromptDir)
	}
	if !cfg.Processor.StructuredOutput {
		t.Errorf("processor.structured_output = false, want true")
	}
	for _, name := range []string{"jobsch", "jobup"} {
		if d := cfg.Scrapers[name].RequestDelay; d != 500*time.Millisecond {
			t.Errorf("%s request_delay = %v, want 500ms", name, d)
		}
		if k := cfg.Scrapers[name].MaxConsecutiveFailures; k != 5 {
			t.Errorf("%s max_consecutive_failures = %d, want 5", name, k)
		}
	}
	hc := cfg.HTTPClient
	if hc.Timeout != 20*time.Second || hc.MaxAttempts != 3 || hc.BackoffBase <= 0 || hc.MaxRetryAfter <= 0 {
		t.Errorf("http_client defaults = %+v", hc)
	}
	if !strings.HasPrefix(hc.UserAgent, "job-scraper/") || strings.Contains(hc.UserAgent, "Mozilla") {
		t.Errorf("http_client.user_agent = %q, want honest job-scraper identification", hc.UserAgent)
	}
	if cfg.API.Token != "" {
		t.Errorf("api.token must ship empty, got a value")
	}
	if cfg.ScrapeRunTimeout != 2*time.Hour {
		t.Errorf("scrape_run_timeout = %v, want 2h", cfg.ScrapeRunTimeout)
	}
	if cfg.ScrapeFailureThreshold != 0.2 || cfg.ScrapeFailureMinJobs != 5 {
		t.Errorf("scrape_failure_threshold/min_jobs = %v/%d, want 0.2/5", cfg.ScrapeFailureThreshold, cfg.ScrapeFailureMinJobs)
	}
	if cfg.ListingStaleAfter != 7*24*time.Hour {
		t.Errorf("listing_stale_after = %v, want 7d", cfg.ListingStaleAfter)
	}
	if cfg.ListingSafePageMargin != 1 || DefaultListingSafePageMargin != 1 {
		t.Errorf("listing_safe_page_margin = %d (fallback %d), want 1", cfg.ListingSafePageMargin, DefaultListingSafePageMargin)
	}
	if DefaultListingStaleAfter != 7*24*time.Hour {
		t.Errorf("config.yaml and the listing_stale_after fallback differ")
	}
	if cfg.ScrapeFailureThreshold != DefaultScrapeFailureThreshold || cfg.ScrapeFailureMinJobs != DefaultScrapeFailureMinJobs {
		t.Errorf("config.yaml and the code fallbacks differ")
	}
	if cfg.Ollama.Timeout != 300*time.Second || cfg.Ollama.Concurrency != 1 || cfg.Ollama.KeepAlive != "30m0s" {
		t.Errorf("ollama timeout/concurrency/keep_alive = %v/%d/%q, want 300s/1/30m0s",
			cfg.Ollama.Timeout, cfg.Ollama.Concurrency, cfg.Ollama.KeepAlive)
	}
	if cfg.OpenAI.Timeout != 300*time.Second || cfg.OpenAI.Concurrency != 4 {
		t.Errorf("openai timeout/concurrency = %v/%d, want 300s/4", cfg.OpenAI.Timeout, cfg.OpenAI.Concurrency)
	}
}

func TestLoadConfigLLMLimits(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML) // no concurrency or keep_alive keys
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Ollama.Timeout != 30*time.Second || cfg.Ollama.Concurrency != 0 || cfg.Ollama.KeepAlive != "" {
		t.Errorf("unset keys: ollama = %v/%d/%q, want 30s/0/empty",
			cfg.Ollama.Timeout, cfg.Ollama.Concurrency, cfg.Ollama.KeepAlive)
	}

	t.Setenv("OLLAMA_CONCURRENCY", "2")
	t.Setenv("OLLAMA_TIMEOUT", "5m")
	t.Setenv(KeepAliveEnv, "1h")
	t.Setenv("OPENAI_CONCURRENCY", "8")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Ollama.Concurrency != 2 || cfg.Ollama.Timeout != 5*time.Minute || cfg.Ollama.KeepAlive != "1h0m0s" ||
		cfg.OpenAI.Concurrency != 8 {
		t.Errorf("env overrides: ollama %v/%d/%q, openai concurrency %d",
			cfg.Ollama.Timeout, cfg.Ollama.Concurrency, cfg.Ollama.KeepAlive, cfg.OpenAI.Concurrency)
	}
}

// OLLAMA_KEEP_ALIVE belongs to the Ollama server and is ignored; the app reads
// JOBSCRAPER_OLLAMA_KEEP_ALIVE, else the file.
func TestKeepAliveIgnoresOllamaServerEnv(t *testing.T) {
	clearEnv(t)
	writeConfig(t, strings.Replace(testYAML, "  timeout: 30s\n", "  timeout: 30s\n  keep_alive: 15m\n", 1))
	t.Setenv("OLLAMA_KEEP_ALIVE", "-1")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Ollama.KeepAlive != "15m0s" {
		t.Errorf("keep_alive = %q, want 15m0s from the file", cfg.Ollama.KeepAlive)
	}
	t.Setenv(KeepAliveEnv, "-1")
	if cfg, err = LoadConfig(); err != nil || cfg.Ollama.KeepAlive != "-1" {
		t.Errorf("keep_alive = %v, err %v; want -1 from %s", cfg, err, KeepAliveEnv)
	}
}

func TestLoadConfigValidatesLLMLimits(t *testing.T) {
	cases := []struct {
		env, value string
		wantErr    bool
	}{
		{"OLLAMA_TIMEOUT", "300", true}, // bare number would be 300ns
		{"OLLAMA_TIMEOUT", "500ms", true},
		{"OLLAMA_TIMEOUT", "soon", true},
		{"OLLAMA_TIMEOUT", "1s", false},
		{"OPENAI_TIMEOUT", "120", true},
		{"OPENAI_TIMEOUT", "2m", false},
		{"OLLAMA_CONCURRENCY", "0", true},
		{"OLLAMA_CONCURRENCY", "-1", true},
		{"OLLAMA_CONCURRENCY", "65", true},
		{"OLLAMA_CONCURRENCY", "two", true},
		{"OLLAMA_CONCURRENCY", "1.5", true},
		{"OLLAMA_CONCURRENCY", "64", false},
		{"OPENAI_CONCURRENCY", "0", true},
		{"OPENAI_CONCURRENCY", "4", false},
		{KeepAliveEnv, "1800", true},
		{KeepAliveEnv, "-5", true},
		{KeepAliveEnv, "500ms", true},
		{KeepAliveEnv, "forever", true},
		{KeepAliveEnv, "-1", false},
		{KeepAliveEnv, "0", false},
		{KeepAliveEnv, "10m", false},
		// The Ollama server's own variable must not reach the app.
		{"OLLAMA_KEEP_ALIVE", "-1", false},
		{"OLLAMA_KEEP_ALIVE", "garbage", false},
	}
	for _, tc := range cases {
		t.Run(tc.env+"="+tc.value, func(t *testing.T) {
			clearEnv(t)
			writeConfig(t, testYAML)
			t.Setenv(tc.env, tc.value)
			_, err := LoadConfig()
			if tc.wantErr && err == nil {
				t.Fatal("expected error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// Precedence: PROCESSOR_PROMPT_DIR > JOBSCRAPER_PROMPT_PATH > config.yaml.

func TestPromptDirPrecedence(t *testing.T) {
	clearEnv(t)
	useShippedConfig(t)
	t.Setenv("JOBSCRAPER_PROMPT_PATH", "/from/container-env")
	t.Setenv("PROCESSOR_PROMPT_DIR", "/from/processor-env")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Processor.PromptDir != "/from/processor-env" {
		t.Errorf("processor.prompt_dir = %q, want /from/processor-env", cfg.Processor.PromptDir)
	}
}

// Dockerfile, docker-compose and Kubernetes set JOBSCRAPER_PROMPT_PATH.
func TestPromptDirFromContainerEnv(t *testing.T) {
	clearEnv(t)
	useShippedConfig(t)
	t.Setenv("JOBSCRAPER_PROMPT_PATH", "/app/prompts")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Processor.PromptDir != "/app/prompts" {
		t.Errorf("processor.prompt_dir = %q, want /app/prompts", cfg.Processor.PromptDir)
	}
}

func TestLoadConfigRejectsInvalidSchedule(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML)
	t.Setenv("SCRAPERS_JOBSCH_SCHEDULE", "@daily") // the scheduler only accepts five fields

	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected error for descriptor schedule")
	}

}

func TestLoadConfigHTTPClientAndRequestDelay(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML+`
http_client:
  timeout: 7s
  user_agent: yaml-agent
  max_attempts: 2
`)
	t.Setenv("HTTP_CLIENT_USER_AGENT", "env-agent")
	t.Setenv("SCRAPERS_JOBSCH_REQUEST_DELAY", "250ms")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.HTTPClient.Timeout != 7*time.Second || cfg.HTTPClient.MaxAttempts != 2 {
		t.Errorf("http_client = %+v", cfg.HTTPClient)
	}
	if cfg.HTTPClient.UserAgent != "env-agent" {
		t.Errorf("user_agent = %q, want env-agent", cfg.HTTPClient.UserAgent)
	}
	if d := cfg.Scrapers["jobsch"].RequestDelay; d != 250*time.Millisecond {
		t.Errorf("request_delay = %v, want 250ms", d)
	}
}

func TestLoadConfigValidatesHTTPSettings(t *testing.T) {
	cases := []struct {
		env, value string
		wantErr    bool
	}{
		{"HTTP_CLIENT_TIMEOUT", "20", true}, // bare number would be 20ns
		{"HTTP_CLIENT_TIMEOUT", "abc", true},
		{"HTTP_CLIENT_TIMEOUT", "500ms", true}, // below 1s
		{"HTTP_CLIENT_TIMEOUT", "1s", false},
		{"HTTP_CLIENT_BACKOFF_BASE", "5ms", true},
		{"HTTP_CLIENT_BACKOFF_BASE", "10ms", false},
		{"HTTP_CLIENT_MAX_RETRY_AFTER", "999ms", true},
		{"HTTP_CLIENT_MAX_RETRY_AFTER", "1s", false},
		{"HTTP_CLIENT_MAX_ATTEMPTS", "0", true},
		{"HTTP_CLIENT_MAX_ATTEMPTS", "11", true},
		{"HTTP_CLIENT_MAX_ATTEMPTS", "abc", true},
		{"HTTP_CLIENT_MAX_ATTEMPTS", "1", false},
		{"HTTP_CLIENT_MAX_ATTEMPTS", "10", false},
		{"SCRAPERS_JOBSCH_REQUEST_DELAY", "-1s", true},
		{"SCRAPERS_JOBSCH_REQUEST_DELAY", "500", true},
		{"SCRAPERS_JOBSCH_REQUEST_DELAY", "5ms", true},
		{"SCRAPERS_JOBSCH_REQUEST_DELAY", "0", false},
		{"SCRAPERS_JOBSCH_REQUEST_DELAY", "0s", false},
		{"SCRAPERS_JOBSCH_REQUEST_DELAY", "10ms", false},
		{"SCRAPERS_JOBSCH_MAX_CONSECUTIVE_FAILURES", "-1", true},
	}
	for _, tc := range cases {
		t.Run(tc.env+"="+tc.value, func(t *testing.T) {
			clearEnv(t)
			writeConfig(t, testYAML)
			t.Setenv(tc.env, tc.value)
			_, err := LoadConfig()
			if tc.wantErr && err == nil {
				t.Fatal("expected error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestLoadConfigRejectsDurationWithoutUnitInYAML(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML+`
http_client:
  timeout: 20
`)
	_, err := LoadConfig()
	if err == nil || !strings.Contains(err.Error(), "missing unit") {
		t.Fatalf("err = %v, want missing unit error", err)
	}
}

func TestLoadConfigAPITokenFromEnv(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML)
	if cfg, err := LoadConfig(); err != nil || cfg.API.Token != "" {
		t.Fatalf("without API_TOKEN: token set=%v, err=%v", cfg != nil && cfg.API.Token != "", err)
	}

	t.Setenv("API_TOKEN", " env-secret\n")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.API.Token != "env-secret" {
		t.Errorf("api.token not taken from API_TOKEN")
	}
}

func TestLoadConfigScrapeRunTimeout(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.ScrapeRunTimeout != 90*time.Minute {
		t.Errorf("scrape_run_timeout = %v, want 90m", cfg.ScrapeRunTimeout)
	}

	t.Setenv("SCRAPE_RUN_TIMEOUT", "3h")
	if cfg, err := LoadConfig(); err != nil || cfg.ScrapeRunTimeout != 3*time.Hour {
		t.Errorf("env override: %v, %v", cfg, err)
	}

	for _, bad := range []string{"7200", "0s", "-5m", "two hours"} {
		t.Setenv("SCRAPE_RUN_TIMEOUT", bad)
		if _, err := LoadConfig(); err == nil {
			t.Errorf("SCRAPE_RUN_TIMEOUT=%q accepted", bad)
		}
	}
}

func TestLoadConfigScrapeFailureThreshold(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.ScrapeFailureThreshold != 0.2 || cfg.ScrapeFailureMinJobs != 5 {
		t.Errorf("unset keys: threshold/min_jobs = %v/%d, want the fallbacks 0.2/5",
			cfg.ScrapeFailureThreshold, cfg.ScrapeFailureMinJobs)
	}

	writeConfig(t, testYAML+"scrape_failure_threshold: 0.35\n")
	if cfg, err := LoadConfig(); err != nil || cfg.ScrapeFailureThreshold != 0.35 {
		t.Errorf("yaml value: %v, %v", cfg, err)
	}

	for _, tc := range []struct {
		raw  string
		want float64
	}{{"0", 0}, {"1", 1}, {"0.5", 0.5}, {" 0.1 ", 0.1}} {
		t.Setenv("SCRAPE_FAILURE_THRESHOLD", tc.raw)
		cfg, err := LoadConfig()
		if err != nil || cfg.ScrapeFailureThreshold != tc.want {
			t.Errorf("SCRAPE_FAILURE_THRESHOLD=%q: %v, %v", tc.raw, cfg, err)
		}
	}
	for _, bad := range []string{"-0.1", "1.01", "20%", "NaN", "Inf", "abc"} {
		t.Setenv("SCRAPE_FAILURE_THRESHOLD", bad)
		_, err := LoadConfig()
		if err == nil || !strings.Contains(err.Error(), "scrape_failure_threshold") {
			t.Errorf("SCRAPE_FAILURE_THRESHOLD=%q: err = %v, want a scrape_failure_threshold error", bad, err)
		}
	}
}

func TestLoadConfigScrapeFailureMinJobs(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML+"scrape_failure_min_jobs: 12\n")
	if cfg, err := LoadConfig(); err != nil || cfg.ScrapeFailureMinJobs != 12 {
		t.Errorf("yaml value: %v, %v", cfg, err)
	}
	t.Setenv("SCRAPE_FAILURE_MIN_JOBS", "1")
	if cfg, err := LoadConfig(); err != nil || cfg.ScrapeFailureMinJobs != 1 {
		t.Errorf("env override: %v, %v", cfg, err)
	}
	for _, bad := range []string{"0", "-3", "2.5", "five"} {
		t.Setenv("SCRAPE_FAILURE_MIN_JOBS", bad)
		_, err := LoadConfig()
		if err == nil || !strings.Contains(err.Error(), "scrape_failure_min_jobs") {
			t.Errorf("SCRAPE_FAILURE_MIN_JOBS=%q: err = %v, want a scrape_failure_min_jobs error", bad, err)
		}
	}
}

func TestLoadConfigListingStaleAfter(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML)
	cfg, err := LoadConfig()
	if err != nil || cfg.ListingStaleAfter != DefaultListingStaleAfter {
		t.Fatalf("unset key: %v, %v; want the fallback %v", cfg, err, DefaultListingStaleAfter)
	}

	writeConfig(t, testYAML+"listing_stale_after: 14d\n")
	if cfg, err := LoadConfig(); err != nil || cfg.ListingStaleAfter != 14*24*time.Hour {
		t.Errorf("yaml value 14d: %v, %v", cfg, err)
	}

	for _, tc := range []struct {
		raw  string
		want time.Duration
	}{{"1d", 24 * time.Hour}, {"36h", 36 * time.Hour}, {"1h", time.Hour}, {" 3d ", 72 * time.Hour}, {"90m", 90 * time.Minute}} {
		t.Setenv("LISTING_STALE_AFTER", tc.raw)
		cfg, err := LoadConfig()
		if err != nil || cfg.ListingStaleAfter != tc.want {
			t.Errorf("LISTING_STALE_AFTER=%q: %v, %v; want %v", tc.raw, cfg, err, tc.want)
		}
	}
	for _, bad := range []string{"7", "14 days", "0d", "-1d", "1.5d", "59m", "0s", "-3h", "d", "9999d", "two weeks"} {
		t.Setenv("LISTING_STALE_AFTER", bad)
		_, err := LoadConfig()
		if err == nil || !strings.Contains(err.Error(), "listing_stale_after") {
			t.Errorf("LISTING_STALE_AFTER=%q: err = %v, want a listing_stale_after error", bad, err)
		}
	}
}

func TestLoadConfigListingSafePageMargin(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML)
	if cfg, err := LoadConfig(); err != nil || cfg.ListingSafePageMargin != DefaultListingSafePageMargin {
		t.Fatalf("unset key: %v, %v", cfg, err)
	}
	writeConfig(t, testYAML+"listing_safe_page_margin: 2\n")
	if cfg, err := LoadConfig(); err != nil || cfg.ListingSafePageMargin != 2 {
		t.Errorf("yaml value 2: %v, %v", cfg, err)
	}
	t.Setenv("LISTING_SAFE_PAGE_MARGIN", "0")
	if cfg, err := LoadConfig(); err != nil || cfg.ListingSafePageMargin != 0 {
		t.Errorf("env 0: %v, %v", cfg, err)
	}
	for _, bad := range []string{"-1", "1.5", "one", "101"} {
		t.Setenv("LISTING_SAFE_PAGE_MARGIN", bad)
		_, err := LoadConfig()
		if err == nil || !strings.Contains(err.Error(), "listing_safe_page_margin") {
			t.Errorf("LISTING_SAFE_PAGE_MARGIN=%q: err = %v", bad, err)
		}
	}
}

func TestParseDaysOrDuration(t *testing.T) {
	for raw, want := range map[string]time.Duration{"180d": 180 * 24 * time.Hour, "36h": 36 * time.Hour} {
		if d, err := ParseDaysOrDuration(raw); err != nil || d != want {
			t.Errorf("%q = %v, %v; want %v", raw, d, err, want)
		}
	}
	for _, bad := range []string{"180", "0d", "1.5d", "3651d", "half a year", ""} {
		if _, err := ParseDaysOrDuration(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
