package openai

import (
	"context"
	"errors"
	"job-scraper/internal/models"
	"job-scraper/internal/processor"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A job the LLM gives no title (the prompt skips non-IT postings) is a deliberate skip,
// not a failure; the error carries the title from the source data.
func TestProcess_ResultWithoutTitleIsSkipped(t *testing.T) {
	for _, content := range []string{`{}`, `{"title":""}`, `{"title":"Not specified"}`} {
		p := newTestProcessor(t, &fakeLLM{content: content}, &countingPromptRepo{prompt: "%s"})
		_, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
		require.ErrorIs(t, err, processor.ErrSkipped, content)
		var skip *processor.SkipError
		require.True(t, errors.As(err, &skip), content)
		assert.Equal(t, "Senior Go Entwickler (m/w/d)", skip.SourceTitle)
		assert.Contains(t, skip.Reason, "no title")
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

	llm := &fakeLLM{content: `{"relevant": false}`}
	p := newTestProcessor(t, llm, repo)
	_, err = p.Process(context.Background(), models.Job{Description: jobCloudJSON})
	require.ErrorIs(t, err, processor.ErrSkipped)
	require.Len(t, llm.prompts, 1)
	assert.True(t, strings.Contains(llm.prompts[0], "Senior Go Entwickler"), "posting is in the prompt")
}
