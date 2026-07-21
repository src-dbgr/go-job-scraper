package app

import (
	"fmt"
	"job-scraper/internal/config"
	"job-scraper/internal/processor"
	"job-scraper/internal/processor/jobcloud"
	"job-scraper/internal/processor/openai"
	"strings"
	"time"
)

func initProcessor(cfg *config.Config) (processor.JobProcessor, error) {
	switch strings.ToLower(cfg.Processor.Type) {
	case "openai":
		return initOpenAIProcessor(cfg)
	case "ollama":
		return initOllamaProcessor(cfg)
	case "jobcloud", "passthrough", "raw":
		return jobcloud.NewProcessor(), nil
	default:
		return nil, fmt.Errorf("unsupported processor type: %s", cfg.Processor.Type)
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
		Temperature: cfg.OpenAI.Temperature,
		MaxTokens:   cfg.OpenAI.MaxTokens,
		TopP:        cfg.OpenAI.TopP,
		FreqPenalty: cfg.OpenAI.FreqPenalty,
		PresPenalty: cfg.OpenAI.PresPenalty,
		ForceJSON:   true,
		Provider:    "openai",
	}
	promptRepo := openai.NewFilePromptRepository()
	return openai.NewProcessor(openaiConfig, promptRepo), nil
}

func initOllamaProcessor(cfg *config.Config) (processor.JobProcessor, error) {
	apiURL := cfg.Ollama.APIURL
	if apiURL == "" {
		apiURL = "http://host.docker.internal:11434/v1/chat/completions"
	}
	model := cfg.Ollama.Model
	if model == "" || strings.HasPrefix(model, "${") {
		model = "qwen2.5:7b"
	}
	apiKey := cfg.Ollama.APIKey
	if apiKey == "" || strings.HasPrefix(apiKey, "${") {
		apiKey = "ollama"
	}
	timeout := cfg.Ollama.Timeout
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	maxTokens := cfg.Ollama.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 4096
	}

	ollamaConfig := openai.Config{
		APIURL:       apiURL,
		APIKey:       apiKey,
		Model:        model,
		Timeout:      timeout,
		Temperature:  cfg.Ollama.Temperature,
		MaxTokens:    maxTokens,
		TopP:         cfg.Ollama.TopP,
		ForceJSON:    true,
		DisableThink: true,
		Provider:     "ollama",
	}
	promptRepo := openai.NewFilePromptRepository()
	return openai.NewProcessor(ollamaConfig, promptRepo), nil
}
