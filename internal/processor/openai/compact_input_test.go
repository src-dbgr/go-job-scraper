package openai

import (
	"testing"

	"job-scraper/internal/scraper/jobsch"

	"github.com/stretchr/testify/assert"
)

// The scraper drops the redundant page template before processing and storing a job
// (jobsch.CompactDetail); the LLM input and the source facts must not change by that.
func TestBuildLLMInput_SameForCompactedDetail(t *testing.T) {
	compact := string(jobsch.CompactDetail([]byte(jobCloudJSON)))
	assert.NotContains(t, compact, `"template":`, "the fixture has a redundant template")
	assert.Equal(t, buildLLMInput(jobCloudJSON), buildLLMInput(compact))
}
