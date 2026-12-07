package app

import (
	"context"
	"fmt"
	"job-scraper/internal/config"
	"job-scraper/internal/models"
	"job-scraper/internal/processor"
	"job-scraper/internal/processor/openai"
	"strings"
)

func initProcessor(cfg *config.Config) (processor.JobProcessor, error) {
	p, err := newProcessor(cfg)
	if err != nil {
		return nil, err
	}
	return keepSourceFields{p}, nil
}

func newProcessor(cfg *config.Config) (processor.JobProcessor, error) {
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
		Concurrency: cfg.OpenAI.Concurrency,
		Temperature: cfg.OpenAI.Temperature,
		MaxTokens:   cfg.OpenAI.MaxTokens,
		TopP:        cfg.OpenAI.TopP,
		FreqPenalty: cfg.OpenAI.FreqPenalty,
		PresPenalty: cfg.OpenAI.PresPenalty,
		ForceJSON:   true,
		Provider:    "openai",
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
	}
	return newLLMProcessor(cfg, ollamaConfig)
}

// newLLMProcessor loads the prompt once at startup, so a missing prompt fails fast.
func newLLMProcessor(cfg *config.Config, llmConfig openai.Config) (processor.JobProcessor, error) {
	if cfg.Processor.PromptDir == "" {
		return nil, fmt.Errorf("processor.prompt_dir is required")
	}
	p, err := openai.NewProcessor(llmConfig, openai.NewFilePromptRepository(cfg.Processor.PromptDir))
	if err != nil {
		return nil, err
	}
	return p, nil
}

// keepSourceFields copies fields that the scraper sets and the LLM processor does not
// carry over (today the public posting Link) from the scraped to the processed job.
// It passes Concurrency through, so the ScraperService still sizes its workers by it.
type keepSourceFields struct {
	processor.JobProcessor
}

func (p keepSourceFields) Process(ctx context.Context, job models.Job) (models.Job, error) {
	out, err := p.JobProcessor.Process(ctx, job)
	if out.Link == "" {
		out.Link = job.Link
	}
	return out, err
}

// Concurrency returns the inner processor's concurrency, or 0 if it has none.
func (p keepSourceFields) Concurrency() int {
	if l, ok := p.JobProcessor.(interface{ Concurrency() int }); ok {
		return l.Concurrency()
	}
	return 0
}
