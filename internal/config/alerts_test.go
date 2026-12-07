package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestLoadConfigWithoutAlertsHasNoProfiles(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.Alerts.Profiles) != 0 {
		t.Errorf("profiles = %+v, want none", cfg.Alerts.Profiles)
	}
}

func TestLoadConfigReadsAlertProfiles(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML+`
alerts:
  profiles:
    - name: go-zurich
      scrapers: [JobsCH]
      categories: [backend_developer, SOFTWARE_DEVELOPER]
      mustSkills: [golang]
      anySkills: [Kubernetes, AWS]
      locations: [Zürich, Winterthur]
      workModel: [Hybrid, remote]
      salaryMinCHF: 120000
      includeWithoutSalary: true
      experienceMax: 6
      keywords: [Senior, senior, Backend]
    - name: remote-only
      workModel: remote
`)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.Alerts.Profiles) != 2 {
		t.Fatalf("profiles = %+v, want 2", cfg.Alerts.Profiles)
	}
	six := 6
	want := AlertProfile{
		Name:                 "go-zurich",
		Scrapers:             []string{"jobsch"},
		Categories:           []string{"BACKEND_DEVELOPER", "SOFTWARE_DEVELOPER"},
		MustSkills:           []string{"golang"},
		AnySkills:            []string{"Kubernetes", "AWS"},
		Locations:            []string{"Zürich", "Winterthur"},
		WorkModels:           []string{"hybrid", "remote"},
		SalaryMinCHF:         120000,
		IncludeWithoutSalary: true,
		ExperienceMax:        &six,
		Keywords:             []string{"Senior", "Backend"},
	}
	if got := cfg.Alerts.Profiles[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("profile 0 =\n%+v\nwant\n%+v", got, want)
	}
	if got := cfg.Alerts.Profiles[1].WorkModels; !reflect.DeepEqual(got, []string{"remote"}) {
		t.Errorf("a single workModel string = %v, want [remote]", got)
	}
}

func TestLoadConfigRejectsInvalidAlertProfiles(t *testing.T) {
	tests := []struct {
		name, profiles, wantErr string
	}{
		{"unknown category", "- name: a\n      categories: [GARDENER]", `unknown category "GARDENER"`},
		{"unknown work model", "- name: a\n      workModel: [office]", `workModel: unknown value "office"`},
		{"unknown scraper", "- name: a\n      scrapers: [indeed]", `unknown scraper "indeed"`},
		{"unknown key", "- name: a\n      mustSkill: [Go]", `unknown key "mustskill"`},
		{"missing name", "- categories: [SOFTWARE_DEVELOPER]", "name is required"},
		{"bad name", "- name: \"a b\"\n      keywords: [x]", "must be 1-64 characters"},
		{"duplicate name", "- name: a\n      keywords: [x]\n    - name: A\n      keywords: [y]", `duplicate name "A"`},
		{"no criterion", "- name: a", "at least one criterion"},
		{"negative salary", "- name: a\n      salaryMinCHF: -1", "salaryMinCHF must be between"},
		{"salary not a number", "- name: a\n      salaryMinCHF: viel", "salaryMinCHF must be a whole number"},
		{"flag without salary", "- name: a\n      keywords: [x]\n      includeWithoutSalary: true", "includeWithoutSalary needs salaryMinCHF"},
		{"experience too high", "- name: a\n      experienceMax: 99", "experienceMax must be between"},
		{"skills not a list", "- name: a\n      mustSkills: {go: 1}", "mustSkills must be a list"},
		{"profile not a mapping", "- just-a-string", "must be a mapping"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			writeConfig(t, testYAML+"\nalerts:\n  profiles:\n    "+tt.profiles+"\n")
			_, err := LoadConfig()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfigRejectsProfilesThatAreNoList(t *testing.T) {
	clearEnv(t)
	writeConfig(t, testYAML+"\nalerts:\n  profiles:\n    name: a\n")
	if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), "must be a list") {
		t.Fatalf("err = %v, want a list error", err)
	}
}

// clearAlertEnv pins the alert variables.
func clearAlertEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"ALERTS_MAX_ITEMS", "ALERTS_TIMEOUT", "ALERTS_MAX_ATTEMPTS", "ALERTS_NTFY_URL", "ALERTS_NTFY_TOPIC",
		NtfyTokenEnv, "ALERTS_WEBHOOK_URL", "ALERTS_WEBHOOK_SECRET_HEADER", WebhookSecretEnv,
	} {
		t.Setenv(name, "")
	}
}

func TestLoadConfigAlertChannelsDefaultOff(t *testing.T) {
	clearEnv(t)
	clearAlertEnv(t)
	writeConfig(t, testYAML)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Alerts
	if a.HasChannel() || a.Enabled() {
		t.Errorf("channels on by default: %+v", a)
	}
	if a.MaxItems != DefaultAlertMaxItems || a.Timeout != DefaultAlertTimeout || a.MaxAttempts != DefaultAlertMaxAttempts ||
		a.Webhook.SecretHeader != DefaultWebhookHeader {
		t.Errorf("defaults = %+v", a)
	}
}

func TestLoadConfigAlertChannelsWithSecretsFromEnv(t *testing.T) {
	clearEnv(t)
	clearAlertEnv(t)
	writeConfig(t, testYAML+`
alerts:
  max_items: 5
  timeout: 3s
  max_attempts: 2
  ntfy:
    url: https://ntfy.example/
  webhook:
    url: https://hooks.example/jobs
    secret_header: X-Hook-Token
  profiles:
    - name: a
      keywords: [Go]
`)
	t.Setenv("ALERTS_NTFY_TOPIC", "jobs-q8ZtR3")
	t.Setenv(NtfyTokenEnv, "tk_from_env")
	t.Setenv(WebhookSecretEnv, "secret-from-env")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Alerts
	want := NtfyConfig{URL: "https://ntfy.example", Topic: "jobs-q8ZtR3", Token: "tk_from_env"}
	if a.Ntfy != want {
		t.Errorf("ntfy = %+v, want %+v", a.Ntfy, want)
	}
	if a.Webhook != (WebhookConfig{URL: "https://hooks.example/jobs", SecretHeader: "X-Hook-Token", Secret: "secret-from-env"}) {
		t.Errorf("webhook = %+v", a.Webhook)
	}
	if a.MaxItems != 5 || a.Timeout.String() != "3s" || a.MaxAttempts != 2 || !a.Enabled() {
		t.Errorf("alerts = %+v", a)
	}
}

func TestLoadConfigRejectsInvalidAlertChannels(t *testing.T) {
	tests := []struct {
		name, yaml, wantErr string
	}{
		{"token in file", "ntfy:\n    token: abc", "must not be in the config file"},
		{"secret in file", "webhook:\n    secret: abc", "must not be in the config file"},
		{"bad topic", "ntfy:\n    url: https://ntfy.example\n    topic: \"my topic\"", "alerts.ntfy.topic"},
		{"ntfy url not http", "ntfy:\n    url: ftp://ntfy.example\n    topic: t", "alerts.ntfy.url must be an absolute"},
		{"webhook url relative", "webhook:\n    url: /hook", "alerts.webhook.url must be an absolute"},
		{"bad header", "webhook:\n    url: https://h.example\n    secret_header: \"X Bad\"", "no valid header name"},
		{"max items", "max_items: 0", "alerts.max_items must be"},
		{"max attempts", "max_attempts: 11", "alerts.max_attempts must be"},
		{"timeout without unit", "timeout: 10", "alerts.timeout"},
		{"attempts exceed the budget", "timeout: 11s\n  max_attempts: 3", "must not exceed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			clearAlertEnv(t)
			writeConfig(t, testYAML+"\nalerts:\n  "+tt.yaml+"\n")
			_, err := LoadConfig()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestShippedConfigHasNoAlertsEnabled(t *testing.T) {
	clearEnv(t)
	clearAlertEnv(t)
	t.Setenv("JOBSCRAPER_CONFIG_PATH", "../../configs")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("shipped config: %v", err)
	}
	if cfg.Alerts.Enabled() || len(cfg.Alerts.Profiles) != 0 || cfg.Alerts.Ntfy.URL != "https://ntfy.sh" {
		t.Errorf("shipped alerts = %+v; want off, ntfy.sh as server", cfg.Alerts)
	}
}
