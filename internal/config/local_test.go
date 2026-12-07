package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLocal(t *testing.T, dir, yaml string) string {
	t.Helper()
	path := filepath.Join(dir, LocalConfigName)
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const baseWithProfile = testYAML + `
alerts:
  max_items: 7
  ntfy:
    url: https://ntfy.example
  profiles:
    - name: base-profile
      keywords: [Base]
`

// Lists replace the base list, maps merge key by key, env beats both files.
func TestLocalConfigMergesOverBase(t *testing.T) {
	clearEnv(t)
	clearAlertEnv(t)
	dir := writeConfig(t, baseWithProfile)
	local := writeLocal(t, dir, `
ollama:
  model: local-model
scrapers:
  jobsch:
    query: rust
alerts:
  max_items: 3
  profiles:
    - name: local-a
      keywords: [Go]
    - name: local-b
      workModel: remote
`)
	t.Setenv("ALERTS_MAX_ITEMS", "4")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.LocalConfigFile != local {
		t.Errorf("LocalConfigFile = %q, want %q", cfg.LocalConfigFile, local)
	}
	var names []string
	for _, p := range cfg.Alerts.Profiles {
		names = append(names, p.Name)
	}
	if strings.Join(names, ",") != "local-a,local-b" {
		t.Errorf("profiles = %v, want the local list only (local-a, local-b)", names)
	}
	if cfg.Ollama.Model != "local-model" {
		t.Errorf("ollama.model = %q, want local-model", cfg.Ollama.Model)
	}
	sc := cfg.Scrapers["jobsch"]
	if sc.Query != "rust" || sc.PageSize != 7 || sc.BaseURL != "https://example.test/api/v1" {
		t.Errorf("jobsch = %+v; want query from local, page_size and base_url from base", sc)
	}
	if cfg.Ollama.APIURL != "http://localhost:11434/v1/chat/completions" || cfg.Ollama.Timeout.String() != "30s" {
		t.Errorf("ollama keys not in the local file were lost: %+v", cfg.Ollama)
	}
	if cfg.Alerts.Ntfy.URL != "https://ntfy.example" {
		t.Errorf("alerts.ntfy.url = %q, want the base value", cfg.Alerts.Ntfy.URL)
	}
	if cfg.Alerts.MaxItems != 4 {
		t.Errorf("alerts.max_items = %d, want 4 from ALERTS_MAX_ITEMS (env beats both files)", cfg.Alerts.MaxItems)
	}

	t.Setenv("OLLAMA_MODEL", "env-model")
	if cfg, err = LoadConfig(); err != nil || cfg.Ollama.Model != "env-model" {
		t.Fatalf("ollama.model = %v (err %v), want env-model", cfg, err)
	}
}

func TestLocalConfigMissingChangesNothing(t *testing.T) {
	clearEnv(t)
	writeConfig(t, baseWithProfile)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.LocalConfigFile != "" {
		t.Errorf("LocalConfigFile = %q, want empty", cfg.LocalConfigFile)
	}
	if len(cfg.Alerts.Profiles) != 1 || cfg.Alerts.Profiles[0].Name != "base-profile" || cfg.Alerts.MaxItems != 7 {
		t.Errorf("alerts = %+v, want the base values", cfg.Alerts)
	}
}

func TestLocalConfigEmptyFileChangesNothing(t *testing.T) {
	clearEnv(t)
	dir := writeConfig(t, baseWithProfile)
	writeLocal(t, dir, "# all commented out\n")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.Alerts.Profiles) != 1 || cfg.Ollama.Model != "yaml-model" {
		t.Errorf("an empty local file changed the config: %+v", cfg.Alerts.Profiles)
	}
}

func TestLocalConfigRejectsSecrets(t *testing.T) {
	for _, yaml := range []string{
		"alerts:\n  ntfy:\n    token: abc\n",
		"alerts:\n  webhook:\n    secret: abc\n",
	} {
		clearEnv(t)
		clearAlertEnv(t)
		dir := writeConfig(t, testYAML)
		writeLocal(t, dir, yaml)
		_, err := LoadConfig()
		if err == nil || !strings.Contains(err.Error(), "must not be in the config file") {
			t.Errorf("%q: err = %v, want the secret rejected", yaml, err)
		}
	}
}

func TestLocalConfigInvalidYAMLFails(t *testing.T) {
	clearEnv(t)
	dir := writeConfig(t, testYAML)
	writeLocal(t, dir, "alerts: [unclosed\n")
	if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), LocalConfigName) {
		t.Fatalf("err = %v, want an error naming %s", err, LocalConfigName)
	}
}

func TestLocalConfigExplicitPath(t *testing.T) {
	clearEnv(t)
	dir := writeConfig(t, baseWithProfile)
	// The file next to config.yaml is ignored once an explicit path is set.
	writeLocal(t, dir, "ollama:\n  model: next-to-base\n")
	other := filepath.Join(t.TempDir(), "mine.yaml")
	if err := os.WriteFile(other, []byte("ollama:\n  model: explicit\n  keep_alive: 5m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(LocalConfigEnv, other)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.LocalConfigFile != other || cfg.Ollama.Model != "explicit" {
		t.Errorf("file/model = %q/%q, want %q/explicit", cfg.LocalConfigFile, cfg.Ollama.Model, other)
	}
	if cfg.Ollama.KeepAlive != "5m0s" {
		t.Errorf("ollama.keep_alive = %q, want 5m0s from the local file", cfg.Ollama.KeepAlive)
	}

	t.Setenv(LocalConfigEnv, filepath.Join(t.TempDir(), "missing.yaml"))
	if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), "missing.yaml") {
		t.Fatalf("err = %v, want an error for the missing explicit file", err)
	}
}

// The versioned example must load as a local file and must not enable anything.
func TestLocalConfigExampleLoads(t *testing.T) {
	clearEnv(t)
	clearAlertEnv(t)
	useShippedConfig(t)
	t.Setenv(LocalConfigEnv, filepath.Join("..", "..", "configs", "config.local.example.yaml"))
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("example: %v", err)
	}
	if len(cfg.Alerts.Profiles) != 0 || cfg.Alerts.Enabled() {
		t.Errorf("example enabled alerts: %+v", cfg.Alerts)
	}
}
