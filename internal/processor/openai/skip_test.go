package openai

import (
	"bytes"
	"context"
	"errors"
	"job-scraper/internal/models"
	"job-scraper/internal/processor"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Only an explicit {"relevant": false} is a skip: a result without a title is a failure,
// so that a broken model does not go unnoticed.
func TestProcess_ResultWithoutTitleIsAFailure(t *testing.T) {
	for _, content := range []string{`{}`, `{"title":""}`, `{"title":"Not specified"}`, `{"relevant": true}`} {
		p := newTestProcessor(t, &fakeLLM{content: content}, &countingPromptRepo{prompt: "%s"})
		_, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
		require.Error(t, err, content)
		assert.NotErrorIs(t, err, processor.ErrSkipped, content)
		assert.ErrorContains(t, err, "no title", content)
	}
}

func TestProcess_RelevantFalseIsSkippedEvenWithTitle(t *testing.T) {
	p := newTestProcessor(t, &fakeLLM{content: "```json\n{\"relevant\": false, \"title\": \"Koch\"}\n```"},
		&countingPromptRepo{prompt: "%s"})
	_, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
	require.ErrorIs(t, err, processor.ErrSkipped)
	var skip *processor.SkipError
	require.True(t, errors.As(err, &skip))
	assert.Contains(t, skip.Reason, "not relevant")
	assert.Equal(t, "Senior Go Entwickler (m/w/d)", skip.SourceTitle)
}

func TestProcess_RelevantTrueOrUnparsableFlagIsProcessed(t *testing.T) {
	for _, content := range []string{
		`{"relevant": true, "title": "Go Developer"}`,
		`{"relevant": "maybe", "title": "Go Developer"}`, // unusable flag: the title decides
	} {
		p := newTestProcessor(t, &fakeLLM{content: content}, &countingPromptRepo{prompt: "%s"})
		job, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
		require.NoError(t, err, content)
		assert.Equal(t, "Go Developer", job.Title)
	}
}

// The shipped prompt asks for the explicit flag, and the reply it asks for is a skip.
func TestShippedPromptAsksForRelevantFlag(t *testing.T) {
	repo := NewFilePromptRepository(filepath.Join("..", "..", "..", "prompts"))
	prompt, err := repo.GetPrompt(promptName)
	require.NoError(t, err)
	require.Contains(t, prompt, `{"relevant": false}`)
	// relevant:false is only for clearly unrelated postings: roles of the category list
	// such as product managers, business analysts and SAP consultants count as IT.
	for _, role := range []string{"product and project managers", "business analysts", "ERP, SAP and CRM", "When in doubt, extract"} {
		require.Contains(t, prompt, role)
	}

	llm := &fakeLLM{content: `{"relevant": false}`}
	p := newTestProcessor(t, llm, repo)
	_, err = p.Process(context.Background(), models.Job{Description: jobCloudJSON})
	require.ErrorIs(t, err, processor.ErrSkipped)
	require.Len(t, llm.prompts, 1)
	assert.True(t, strings.Contains(llm.prompts[0], "Senior Go Entwickler"), "posting is in the prompt")
}

// A skip with a filled title or categories is suspicious and logged at warn level.
func TestProcess_FilledResultMarkedNotRelevantWarns(t *testing.T) {
	var buf bytes.Buffer
	oldLogger := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = oldLogger })

	for _, tc := range []struct {
		content string
		warn    bool
	}{
		{`{"relevant": false}`, false},
		{`{"relevant": false, "title": ""}`, false},
		{`{"relevant": false, "title": "Product Manager"}`, true},
		{`{"relevant": false, "jobCategories": ["PRODUCT_MANAGER"]}`, true},
	} {
		buf.Reset()
		p := newTestProcessor(t, &fakeLLM{content: tc.content}, &countingPromptRepo{prompt: "%s"})
		_, err := p.Process(context.Background(), models.Job{URL: "https://example.test/job/1", Description: jobCloudJSON})
		require.ErrorIs(t, err, processor.ErrSkipped, tc.content)
		warned := strings.Contains(buf.String(), `"level":"warn"`) &&
			strings.Contains(buf.String(), "not relevant but filled in") &&
			strings.Contains(buf.String(), "https://example.test/job/1")
		assert.Equal(t, tc.warn, warned, "%s: log %s", tc.content, buf.String())
	}
}
