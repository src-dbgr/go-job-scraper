package openai

import (
	"context"
	"job-scraper/internal/models"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The result is normalised after parsing, whatever the model wrote (real qwen3.8 output).
func TestProcess_NormalizesLLMResult(t *testing.T) {
	llm := &fakeLLM{content: `{
		"title": "Backend Engineer",
		"mustSkills": ["Ruby or Golang or C++ (deep experience in at least one)",
			"Stilsicheres und fehlerfreies Deutsch in Wort und Schrift", "German C1"],
		"optionalSkills": ["k8s", "golang"],
		"employmentType": "Full-time/Part-time (80-100%)",
		"benefits": null,
		"workModel": "hybrid",
		"remote": true,
		"languages": ["English"]
	}`}
	p := newTestProcessor(t, llm, &countingPromptRepo{prompt: "%s"})
	job, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
	require.NoError(t, err)
	assert.Equal(t, []string{"Ruby", "Go", "C++"}, job.MustSkills)
	assert.Equal(t, []string{"Kubernetes"}, job.OptionalSkills)
	assert.Equal(t, []string{"English", "German"}, job.Languages)
	assert.Equal(t, "full-time", job.EmploymentType)
	assert.Equal(t, []string{}, job.Benefits)
	assert.Equal(t, "hybrid", job.WorkModel)
	assert.True(t, job.Remote, "hybrid counts as remote work possible")
}
