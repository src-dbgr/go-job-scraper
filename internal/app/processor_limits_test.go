package app

import (
	"reflect"
	"testing"
	"time"

	"job-scraper/internal/config"
)

func TestSlowScrapers(t *testing.T) {
	cfg := &config.Config{
		ScrapeRunTimeout: 2 * time.Hour,
		Scrapers: map[string]*config.ScraperConfig{
			"small": {MaxPages: 1, PageSize: 20},  // 20 jobs * 300s = 100m
			"large": {MaxPages: 20, PageSize: 20}, // 400 jobs
			"zero":  {MaxPages: 2, PageSize: 0},   // page size falls back to 20: 40 jobs
		},
	}
	cases := []struct {
		timeout     time.Duration
		concurrency int
		want        []string
	}{
		{300 * time.Second, 1, []string{"large", "zero"}},
		{0, 0, []string{"large", "zero"}}, // unset: 300s, 1
		{300 * time.Second, 4, []string{"large"}},
		{10 * time.Second, 4, nil},
	}
	for _, tc := range cases {
		got := slowScrapers(cfg, tc.timeout, tc.concurrency)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("timeout %v, concurrency %d: %v, want %v", tc.timeout, tc.concurrency, got, tc.want)
		}
	}
	if got := slowScrapers(&config.Config{Scrapers: cfg.Scrapers}, time.Hour, 1); got != nil {
		t.Errorf("without scrape_run_timeout: %v, want none", got)
	}
}

// A config without openai.concurrency still gets the documented default of 4.
func TestOpenAIConcurrencyFallback(t *testing.T) {
	cfg := &config.Config{}
	cfg.Processor.PromptDir = "../../prompts"
	cfg.OpenAI.APIKey = "test-key"
	cfg.OpenAI.APIURL = "http://localhost:1/v1/chat/completions"

	p, err := initOpenAIProcessor(cfg)
	if err != nil {
		t.Fatalf("initOpenAIProcessor: %v", err)
	}
	l, ok := p.(interface{ Concurrency() int })
	if !ok || l.Concurrency() != defaultOpenAIConcurrency {
		t.Fatalf("concurrency = %v, want %d", p, defaultOpenAIConcurrency)
	}

	cfg.OpenAI.Concurrency = 2
	if p, err = initOpenAIProcessor(cfg); err != nil || p.(interface{ Concurrency() int }).Concurrency() != 2 {
		t.Fatalf("configured concurrency not used: %v", err)
	}
}
