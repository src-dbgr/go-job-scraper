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
