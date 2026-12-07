package app

import (
	"testing"

	"job-scraper/internal/config"
)

func TestAlertsOptionNeedsProfilesAndAChannel(t *testing.T) {
	profile := config.AlertProfile{Name: "a", Keywords: []string{"Go"}}
	tests := []struct {
		name     string
		profiles []config.AlertProfile
		topic    string
		want     bool
	}{
		{"nothing configured", nil, "", false},
		{"channel without profiles", nil, "jobs-t", false},
		{"profiles without channel", []config.AlertProfile{profile}, "", false},
		{"profiles and channel", []config.AlertProfile{profile}, "jobs-t", true},
	}
	for _, tt := range tests {
		cfg := &config.Config{}
		cfg.Alerts.Profiles = tt.profiles
		cfg.Alerts.MaxItems = 10
		cfg.Alerts.Ntfy = config.NtfyConfig{URL: "https://ntfy.example", Topic: tt.topic}
		if got := alertsOption(cfg, nil) != nil; got != tt.want {
			t.Errorf("%s: option set = %v, want %v", tt.name, got, tt.want)
		}
	}
}
