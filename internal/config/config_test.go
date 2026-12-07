package config

import (
	"os"
	"path/filepath"
	"testing"
)

// clearEnv pins every variable the tests rely on, so values from the developer's shell
// cannot leak in (empty values are ignored by LoadConfig).
func clearEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"API_PORT", "MONGODB_URI", "MONGODB_DATABASE", "PROCESSOR_TYPE", "PROMETHEUS_PORT",
		"OLLAMA_MODEL", "OLLAMA_API_URL", "OLLAMA_API_KEY",
		"SCRAPERS_JOBSCH_QUERY", "SCRAPERS_JOBSCH_PAGE_SIZE", "SCRAPERS_JOBSCH_API_KEY",
		"PROCESSOR_PROMPT_DIR", "JOBSCRAPER_PROMPT_PATH",
	} {
		t.Setenv(name, "")
	}
}

func writeConfig(t *testing.T, yaml string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JOBSCRAPER_CONFIG_PATH", dir)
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
	t.Setenv("JOBSCRAPER_CONFIG_PATH", filepath.Join("..", "..", "configs"))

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
}

// Precedence: PROCESSOR_PROMPT_DIR > JOBSCRAPER_PROMPT_PATH > config.yaml.
func TestPromptDirPrecedence(t *testing.T) {
	clearEnv(t)
	t.Setenv("JOBSCRAPER_CONFIG_PATH", filepath.Join("..", "..", "configs"))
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
	t.Setenv("JOBSCRAPER_CONFIG_PATH", filepath.Join("..", "..", "configs"))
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
