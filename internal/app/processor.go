package app

import (
	"fmt"
	"job-scraper/internal/config"
	"job-scraper/internal/processor"
	"job-scraper/internal/processor/openai"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// defaultOpenAIConcurrency is a safety net for a config without openai.concurrency; the
// default lives in configs/config.yaml. Ollama falls back to 1 (openai.NewProcessor).
const defaultOpenAIConcurrency = 4

// fallbackPageSize mirrors the JobCloud scraper's page size for page_size 0.
const fallbackPageSize = 20

func initProcessor(cfg *config.Config) (processor.JobProcessor, error) {
	switch strings.ToLower(cfg.Processor.Type) {
	case "openai":
		return initOpenAIProcessor(cfg)
	case "ollama":
		return initOllamaProcessor(cfg)
	default:
		return nil, fmt.Errorf("unsupported processor type: %s (use ollama or openai)", cfg.Processor.Type)
	}
}

func initOpenAIProcessor(cfg *config.Config) (processor.JobProcessor, error) {
	if cfg.OpenAI.APIKey == "" {
		return nil, fmt.Errorf("openai.api_key is required when processor.type is openai")
	}
	if cfg.OpenAI.APIURL == "" {
		return nil, fmt.Errorf("openai.api_url is required when processor.type is openai")
	}

	openaiConfig := openai.Config{
		APIURL:      cfg.OpenAI.APIURL,
		APIKey:      cfg.OpenAI.APIKey,
		Model:       cfg.OpenAI.Model,
		Timeout:     cfg.OpenAI.Timeout,
		Concurrency: concurrencyOr(cfg.OpenAI.Concurrency, defaultOpenAIConcurrency),
		Temperature: cfg.OpenAI.Temperature,
		MaxTokens:   cfg.OpenAI.MaxTokens,
		TopP:        cfg.OpenAI.TopP,
		FreqPenalty: cfg.OpenAI.FreqPenalty,
		PresPenalty: cfg.OpenAI.PresPenalty,
		ForceJSON:   true,
		Provider:    "openai",

		StructuredOutput: cfg.Processor.StructuredOutput,
	}
	return newLLMProcessor(cfg, openaiConfig)
}

func initOllamaProcessor(cfg *config.Config) (processor.JobProcessor, error) {
	if cfg.Ollama.APIURL == "" {
		return nil, fmt.Errorf("ollama.api_url is required when processor.type is ollama")
	}
	if cfg.Ollama.Model == "" {
		return nil, fmt.Errorf("ollama.model is required when processor.type is ollama")
	}

	ollamaConfig := openai.Config{
		APIURL:       cfg.Ollama.APIURL,
		APIKey:       cfg.Ollama.APIKey,
		Model:        cfg.Ollama.Model,
		Timeout:      cfg.Ollama.Timeout,
		Concurrency:  cfg.Ollama.Concurrency,
		KeepAlive:    cfg.Ollama.KeepAlive,
		Temperature:  cfg.Ollama.Temperature,
		MaxTokens:    cfg.Ollama.MaxTokens,
		TopP:         cfg.Ollama.TopP,
		ForceJSON:    true,
		DisableThink: true,
		Provider:     "ollama",

		StructuredOutput: cfg.Processor.StructuredOutput,
	}
	return newLLMProcessor(cfg, ollamaConfig)
}

func concurrencyOr(n, fallback int) int {
	if n < 1 {
		return fallback
	}
	return n
}

// newLLMProcessor loads the prompt once at startup, so a missing prompt fails fast.
func newLLMProcessor(cfg *config.Config, llmConfig openai.Config) (processor.JobProcessor, error) {
	if cfg.Processor.PromptDir == "" {
		return nil, fmt.Errorf("processor.prompt_dir is required")
	}
	warnIfRunsMayTimeOut(cfg, llmConfig)
	log.Info().
		Str("provider", llmConfig.Provider).
		Bool("structured_output", llmConfig.StructuredOutput).
		Msg("LLM output format: JSON schema (response_format json_schema) if structured_output, else json_object")
	p, err := openai.NewProcessor(llmConfig, openai.NewFilePromptRepository(cfg.Processor.PromptDir))
	if err != nil {
		return nil, err
	}
	return p, nil
}

// slowScrapers returns, sorted, the scrapers whose largest run (max_pages * page_size
// jobs, each taking up to the LLM timeout, concurrency at a time) could outlast
// scrape_run_timeout. A rough worst case: real requests are mostly much faster, but
// slots are shared by all scrapers and the slot wait counts against the run timeout.
func slowScrapers(cfg *config.Config, timeout time.Duration, concurrency int) []string {
	if cfg.ScrapeRunTimeout <= 0 {
		return nil
	}
	if timeout <= 0 {
		timeout = openai.DefaultTimeout
	}
	concurrency = concurrencyOr(concurrency, 1)
	var slow []string
	for name, sc := range cfg.Scrapers {
		pageSize := sc.PageSize
		if pageSize <= 0 {
			pageSize = fallbackPageSize
		}
		jobs := sc.MaxPages * pageSize
		if time.Duration(jobs)*timeout/time.Duration(concurrency) > cfg.ScrapeRunTimeout {
			slow = append(slow, name)
		}
	}
	sort.Strings(slow)
	return slow
}

// warnIfRunsMayTimeOut logs a hint at startup if a run at max_pages could hit
// scrape_run_timeout with the LLM limits of llmConfig.
func warnIfRunsMayTimeOut(cfg *config.Config, llmConfig openai.Config) {
	slow := slowScrapers(cfg, llmConfig.Timeout, llmConfig.Concurrency)
	if len(slow) == 0 {
		return
	}
	// Info, not Warn: with the shipped defaults (300 s timeout, one Ollama slot) the
	// worst case always exceeds scrape_run_timeout, while real runs take ~30-45 s per job.
	log.Info().
		Strs("scrapers", slow).
		Str("provider", llmConfig.Provider).
		Dur("llm_timeout", llmConfig.Timeout).
		Int("llm_concurrency", llmConfig.Concurrency).
		Dur("scrape_run_timeout", cfg.ScrapeRunTimeout).
		Msg("A run at max_pages could exceed scrape_run_timeout in the worst case " +
			"(max_pages * page_size * timeout / concurrency; slots are shared by all scrapers); " +
			"jobs not processed by then are cancelled")
}
