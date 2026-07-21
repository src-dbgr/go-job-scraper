package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"job-scraper/internal/apperrors"
	"job-scraper/internal/models"
	"job-scraper/internal/parser"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

type Processor struct {
	client     HTTPClient
	config     Config
	promptRepo PromptRepository
	jobParser  *parser.JobParser
}

type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

type Config struct {
	APIURL      string
	APIKey      string
	Model       string
	Timeout     time.Duration
	Temperature float64
	MaxTokens   int
	TopP        float64
	FreqPenalty float64
	PresPenalty float64
	// ForceJSON asks the provider for JSON-only output (Ollama / OpenAI json_object).
	ForceJSON bool
	// DisableThink turns off reasoning/thinking modes (needed for Gemma etc. on Ollama).
	DisableThink bool
	Provider     string // for logs: "openai", "ollama", ...
}

type PromptRepository interface {
	GetPrompt(name string) (string, error)
}

func NewProcessor(config Config, promptRepo PromptRepository) *Processor {
	timeout := config.Timeout
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	if config.Provider == "" {
		config.Provider = "openai"
	}
	return &Processor{
		client:     &http.Client{Timeout: timeout},
		config:     config,
		promptRepo: promptRepo,
		jobParser:  parser.NewJobParser(),
	}
}

func (p *Processor) Process(ctx context.Context, job models.Job) (models.Job, error) {
	updatedJob, err := p.extractJobInfo(ctx, job.Description)
	if err != nil {
		return job, apperrors.NewProcessingError(
			job.ID.Hex(),
			fmt.Sprintf("failed to process job with %s", p.config.Provider),
			err,
		)
	}

	// Preserve the original URL and any other fields that should not be overwritten
	updatedJob.URL = job.URL

	log.Info().
		Str("provider", p.config.Provider).
		Str("job_title", updatedJob.Title).
		Strs("extracted_skills", updatedJob.MustSkills).
		Msg("Processed job with LLM")

	return *updatedJob, nil
}

func (p *Processor) extractJobInfo(ctx context.Context, jobDescription string) (*models.Job, error) {
	// Cap prompt size so local models stay responsive.
	const maxDescriptionChars = 12000
	if len(jobDescription) > maxDescriptionChars {
		jobDescription = jobDescription[:maxDescriptionChars]
	}

	prompt, err := p.promptRepo.GetPrompt("job_extraction")
	if err != nil {
		return nil, apperrors.NewProcessingError("", "Failed to get prompt", err)
	}

	log.Debug().
		Str("provider", p.config.Provider).
		Str("model", p.config.Model).
		Int("description_chars", len(jobDescription)).
		Msg("Sending job to LLM")

	payload := map[string]interface{}{
		"model": p.config.Model,
		"messages": []map[string]string{
			{
				"role":    "user",
				"content": fmt.Sprintf(prompt, jobDescription),
			},
		},
		"temperature": p.config.Temperature,
		"max_tokens":  p.config.MaxTokens,
		"top_p":       p.config.TopP,
	}

	// OpenAI-style penalties; Ollama ignores unknown fields but we skip when unused.
	if p.config.FreqPenalty != 0 {
		payload["frequency_penalty"] = p.config.FreqPenalty
	}
	if p.config.PresPenalty != 0 {
		payload["presence_penalty"] = p.config.PresPenalty
	}
	if p.config.ForceJSON {
		payload["response_format"] = map[string]string{"type": "json_object"}
	}
	if p.config.DisableThink {
		payload["think"] = false
	}

	jsonPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, apperrors.NewProcessingError("", "Failed marshalling payload", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", p.config.APIURL, bytes.NewBuffer(jsonPayload))
	if err != nil {
		return nil, apperrors.NewProcessingError("", "Failed to create request", err)
	}

	req.Header.Set("Content-Type", "application/json")
	if p.config.APIKey != "" {
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", p.config.APIKey))
	}

	response, err := p.client.Do(req)
	if err != nil {
		return nil, apperrors.NewProcessingError("", "Failed to make request", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		return nil, apperrors.NewProcessingError(
			"",
			fmt.Sprintf("Unexpected status code: %d", response.StatusCode),
			fmt.Errorf("body: %s", string(body)),
		)
	}

	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}

	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return nil, apperrors.NewProcessingError("", "Error decoding response", err)
	}

	if len(result.Choices) == 0 {
		return nil, fmt.Errorf("no choices in response")
	}

	content := result.Choices[0].Message.Content
	if strings.TrimSpace(content) == "" {
		return nil, apperrors.NewProcessingError("", "LLM returned empty content (increase max_tokens or disable thinking)", fmt.Errorf("empty message content"))
	}

	jsonContent, err := extractJSONFromContent(content)
	if err != nil {
		return nil, apperrors.NewProcessingError("", "Failed to extract JSON from LLM response", err)
	}

	job, err := p.jobParser.ParseJob([]byte(jsonContent))
	if err != nil {
		log.Info().Msg("---------------------------------------------------------------------------------")
		var prettyJSON bytes.Buffer
		if indentErr := json.Indent(&prettyJSON, []byte(result.Choices[0].Message.Content), "", "    "); indentErr != nil {
			log.Error().
				Err(err).
				Msgf("\n\n%s\n\n", result.Choices[0].Message.Content)
		} else {
			log.Error().
				Err(err).
				Msgf("\n\n%s\n\n", prettyJSON.String())
		}
		log.Info().Msg("---------------------------------------------------------------------------------")
		return nil, apperrors.NewProcessingError("", "Failed to parse job information", err)
	}

	return job, nil
}

func extractJSONFromContent(content string) (string, error) {
	content = strings.TrimSpace(content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	return strings.TrimSpace(content), nil
}
