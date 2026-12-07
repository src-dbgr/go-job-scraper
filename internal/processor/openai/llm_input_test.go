package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"job-scraper/internal/models"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingPromptRepo returns a fixed prompt and counts how often it was read.
type countingPromptRepo struct {
	prompt string
	calls  int
}

func (r *countingPromptRepo) GetPrompt(string) (string, error) {
	r.calls++
	return r.prompt, nil
}

// fakeLLM answers every chat completion with content and records the prompts it got.
type fakeLLM struct {
	mu      sync.Mutex
	content string
	prompts []string
}

func (f *fakeLLM) server(t *testing.T) *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		body, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(body, &req))
		f.mu.Lock()
		f.prompts = append(f.prompts, req.Messages[0].Content)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{"message": map[string]string{"content": f.content}}},
		})
	}))
	t.Cleanup(ts.Close)
	return ts
}

func newTestProcessor(t *testing.T, llm *fakeLLM, repo PromptRepository) *Processor {
	t.Helper()
	p, err := NewProcessor(Config{APIURL: llm.server(t).URL, Timeout: 5 * time.Second}, repo)
	require.NoError(t, err)
	p.retryBackoff = time.Millisecond
	return p
}

const jobCloudJSON = `{
	"title": "Senior Go Entwickler (m/w/d)",
	"company_name": "Müller & Söhne AG",
	"place": "Zürich",
	"publication_date": "2026-11-03T08:15:00+01:00",
	"publication_end_date": "2026-12-03T08:15:00+01:00",
	"is_active": true,
	"employment_grades": [80, 100],
	"language_skills": [{"language": "Deutsch"}, {"language": "Englisch"}],
	"skills": [{"name": "Go"}, "Kubernetes"],
	"benefits": [],
	"template_lead_text": "<p>Wir sind ein KMU mit 50 Mitarbeitenden.</p>",
	"template": "<html><body>Kontakt: Herr Muster, 044 000 00 00</body></html>",
	"template_text": "<h2>Ihre Aufgaben</h2><ul><li>Microservices in <b>Go</b> entwickeln</li><li>100% remote m&ouml;glich</li></ul><p>Wir freuen uns&nbsp;auf Sie!</p><script>track()</script>",
	"logo": "https://example.test/logo.png",
	"tracking": {"a": 1, "b": [1, 2, 3]}
}`

func TestBuildLLMInput_JobCloudJSONBecomesCompactText(t *testing.T) {
	posting := buildLLMInput(jobCloudJSON)

	want := "Title: Senior Go Entwickler (m/w/d)\n" +
		"Company: Müller & Söhne AG\n" +
		"Location: Zürich\n" +
		"Published: 2026-11-03\n" +
		"Expires: 2026-12-03\n" +
		"Active: yes\n" +
		"Workload: 80-100%\n" +
		"Languages: Deutsch, Englisch\n" +
		"Skills: Go, Kubernetes\n" +
		"\nDescription:\n" +
		"Wir sind ein KMU mit 50 Mitarbeitenden.\n" +
		"Ihre Aufgaben\n" +
		"- Microservices in Go entwickeln\n" +
		"- 100% remote möglich\n" +
		"Wir freuen uns auf Sie!"
	assert.Equal(t, want, posting.Input)
	assert.Equal(t, "Müller & Söhne AG", posting.Company)
	assert.Equal(t, "Zürich", posting.Location)
	assert.Equal(t, "2026-11-03", posting.PostingDate.Format("2006-01-02"))
	assert.Equal(t, "2026-12-03", posting.ExpirationDate.Format("2006-01-02"))
}

func TestBuildLLMInput_PlainTextAndUnknownJSON(t *testing.T) {
	assert.Equal(t, "Plain posting", buildLLMInput("<p>Plain posting</p>").Input)

	// JSON without template_text: keep the raw content instead of losing the posting.
	posting := buildLLMInput(`{"title":"Ops","body":"Linux admin"}`)
	assert.Contains(t, posting.Input, "Title: Ops")
	assert.Contains(t, posting.Input, "Linux admin")

	// Only the full page template: use it.
	posting = buildLLMInput(`{"title":"Ops","template":"<div>Bash &amp; Ansible</div>"}`)
	assert.True(t, strings.HasSuffix(posting.Input, "Description:\nBash & Ansible"), posting.Input)
}

func TestTruncateRunes_CutsOnRuneBoundaries(t *testing.T) {
	assert.Equal(t, "äö", truncateRunes("äöü", 2))
	assert.Equal(t, "a😀", truncateRunes("a😀b", 2))
	assert.Equal(t, "äöü", truncateRunes("äöü", 3))
	assert.Equal(t, "äöü", truncateRunes("äöü", 10))
	assert.Equal(t, "", truncateRunes("äöü", 0))

	// A cut right at a multi-byte character must still yield valid UTF-8.
	long := strings.Repeat("a", maxDescriptionRunes-1) + "ü😀ä"
	posting := buildLLMInput(long)
	assert.True(t, utf8.ValidString(posting.Input))
	assert.Equal(t, maxDescriptionRunes, utf8.RuneCountInString(posting.Input))
	assert.True(t, strings.HasSuffix(posting.Input, "aü"))

	text := strings.Repeat("Größe 😀 ", 3000)
	raw, _ := json.Marshal(map[string]string{"title": "x", "template_text": text})
	posting = buildLLMInput(string(raw))
	assert.True(t, utf8.ValidString(posting.Input))
	desc := posting.Input[strings.Index(posting.Input, "Description:\n")+len("Description:\n"):]
	assert.LessOrEqual(t, utf8.RuneCountInString(desc), maxDescriptionRunes)
}

func TestProcess_SendsCompactInputAndKeepsSourceDates(t *testing.T) {
	llm := &fakeLLM{content: "Here you go:\n```json\n" +
		`{"title":"Senior Go Developer","company":"","postingDate":"Not specified","expirationDate":"","isActive":"yes"}` +
		"\n```"}
	p := newTestProcessor(t, llm, &countingPromptRepo{prompt: "Extract:\n%s\nReturn JSON."})

	job, err := p.Process(context.Background(), models.Job{URL: "https://example.test/job/1", Description: jobCloudJSON})
	require.NoError(t, err)

	assert.Equal(t, "Senior Go Developer", job.Title)
	assert.Equal(t, "https://example.test/job/1", job.URL)
	assert.Equal(t, "Müller & Söhne AG", job.Company, "company falls back to the source data")
	assert.Equal(t, "Zürich", job.Location)
	assert.Equal(t, "2026-11-03", job.PostingDate.Format("2006-01-02"))
	assert.Equal(t, "2026-12-03", job.ExpirationDate.Format("2006-01-02"))
	assert.True(t, job.IsActive)

	require.Len(t, llm.prompts, 1)
	sent := llm.prompts[0]
	assert.True(t, strings.HasPrefix(sent, "Extract:\nTitle: Senior Go Entwickler"))
	assert.NotContains(t, sent, "<")
	assert.NotContains(t, sent, "logo.png")
	assert.NotContains(t, sent, "tracking")
	assert.NotContains(t, sent, "Kontakt", "the full page template only serves as fallback")
}

func TestProcess_PercentSignsSurvivePromptAssembly(t *testing.T) {
	llm := &fakeLLM{content: `{"title":"Dev"}`}
	p := newTestProcessor(t, llm, &countingPromptRepo{prompt: "Rate 0-100% of fit.\n%s\nDone 100%."})

	_, err := p.Process(context.Background(), models.Job{Description: "Pensum 80%-100%, %d %s %v Bonus"})
	require.NoError(t, err)

	require.Len(t, llm.prompts, 1)
	assert.Equal(t, "Rate 0-100% of fit.\nPensum 80%-100%, %d %s %v Bonus\nDone 100%.", llm.prompts[0])
	assert.NotContains(t, llm.prompts[0], "%!")
}

func TestProcess_ReadsPromptOnlyOnce(t *testing.T) {
	repo := &countingPromptRepo{prompt: "%s"}
	p := newTestProcessor(t, &fakeLLM{content: `{"title":"Dev"}`}, repo)

	for i := 0; i < 3; i++ {
		_, err := p.Process(context.Background(), models.Job{Description: "job"})
		require.NoError(t, err)
	}
	assert.Equal(t, 1, repo.calls)
}

func TestNewProcessor_RejectsPromptWithoutPlaceholder(t *testing.T) {
	_, err := NewProcessor(Config{}, &countingPromptRepo{prompt: "no placeholder"})
	assert.ErrorContains(t, err, "placeholder")
}

func TestProcess_RejectsResultWithoutTitle(t *testing.T) {
	p := newTestProcessor(t, &fakeLLM{content: `{}`}, &countingPromptRepo{prompt: "%s"})
	_, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
	assert.ErrorContains(t, err, "no title")
}

func TestProcess_LogsUnusableResponseAtDebugTruncated(t *testing.T) {
	var buf bytes.Buffer
	oldLogger, oldLevel := log.Logger, zerolog.GlobalLevel()
	log.Logger = zerolog.New(&buf)
	zerolog.SetGlobalLevel(zerolog.DebugLevel)
	t.Cleanup(func() { log.Logger = oldLogger; zerolog.SetGlobalLevel(oldLevel) })

	response := "not json " + strings.Repeat("ä", 2000)
	p := newTestProcessor(t, &fakeLLM{content: response}, &countingPromptRepo{prompt: "%s"})
	_, err := p.Process(context.Background(), models.Job{Description: "job"})
	require.Error(t, err)

	var entry struct {
		Level       string `json:"level"`
		LLMResponse string `json:"llm_response"`
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		assert.NotEqual(t, "error", entry.Level, line)
		if entry.LLMResponse != "" {
			found = true
			assert.Equal(t, "debug", entry.Level)
			assert.Equal(t, maxLoggedResponseRunes+1, utf8.RuneCountInString(entry.LLMResponse)) // + "…"
			assert.True(t, utf8.ValidString(entry.LLMResponse))
		}
	}
	assert.True(t, found, "response not logged: %s", buf.String())
}

func TestFilePromptRepository(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "job_extraction.txt"), []byte("hi %s"), 0o600))

	got, err := NewFilePromptRepository(dir).GetPrompt("job_extraction")
	require.NoError(t, err)
	assert.Equal(t, "hi %s", got)

	_, err = NewFilePromptRepository(filepath.Join(dir, "missing")).GetPrompt("job_extraction")
	assert.ErrorContains(t, err, "prompt file not found")
	assert.ErrorContains(t, err, filepath.Join(dir, "missing", "job_extraction.txt"))
}

// The shipped prompt must load and contain the placeholder.
func TestShippedPromptLoads(t *testing.T) {
	_, err := NewProcessor(Config{}, NewFilePromptRepository(filepath.Join("..", "..", "..", "prompts")))
	assert.NoError(t, err)
}

func TestBuildLLMInput_LeadWithoutTemplateTextUsesFullTemplate(t *testing.T) {
	posting := buildLLMInput(`{
		"title": "Ops",
		"template_lead_text": "<p>Wir sind ein KMU.</p>",
		"template_text": "",
		"template": "<div><h1>Ops</h1><ul><li>Linux betreiben</li></ul></div>"
	}`)
	assert.True(t, strings.HasSuffix(posting.Input, "Description:\nWir sind ein KMU.\nOps\n- Linux betreiben"), posting.Input)
}

func TestBuildLLMInput_TypeMismatchKeepsOtherFields(t *testing.T) {
	posting := buildLLMInput(`{
		"title": "Ops",
		"company_name": "ACME",
		"employment_grades": ["80", "100"],
		"template_text": "<p>Kubernetes betreiben</p>"
	}`)
	assert.Equal(t, "ACME", posting.Company)
	assert.True(t, strings.HasSuffix(posting.Input, "Description:\nKubernetes betreiben"), posting.Input)
	assert.NotContains(t, posting.Input, "employment_grades")
}

func TestHTMLToText(t *testing.T) {
	cases := map[string]string{
		"<p>Go<b>lang</b> &amp; <i>Rust</i></p>":                     "Golang & Rust",
		"<!-- intern --><p>sichtbar</p>":                             "sichtbar",
		"<head><title>T</title></head><style>p{}</style><p>Text</p>": "Text",
		"<p>a < b und c > d</p>":                                     "a < b und c > d",
		"<link rel=x><p>Text</p><li>Punkt</li>":                      "Text\n- Punkt",
		"<table><tr><td>A</td><td>B</td></tr></table>":               "A B",
		"Zeile 1<br>Zeile 2<br/>Zeile 3":                             "Zeile 1\nZeile 2\nZeile 3",
	}
	for in, want := range cases {
		assert.Equal(t, want, htmlToText(in), in)
	}
}

func TestParseSourceDate_UsesZurichCalendarDay(t *testing.T) {
	cases := map[string]string{
		"2026-12-07T00:30:00+01:00": "2026-12-07", // UTC would be the 6th
		"2026-12-06T23:30:00Z":      "2026-12-07", // already the 7th in Zurich
		"2026-07-01T23:30:00+02:00": "2026-07-01", // summer time
		"2027-01-07":                "2027-01-07", // date only stays as is
	}
	for in, want := range cases {
		got := parseSourceDate(in)
		assert.Equal(t, want+"T00:00:00Z", got.Format(time.RFC3339), in)
	}
	assert.True(t, parseSourceDate("Not specified").IsZero())
}

func TestProcess_SourceDataWinsOverLLM(t *testing.T) {
	llm := &fakeLLM{content: `{"title":"Go Developer","company":"Other AG","location":"Remote","isActive":false}`}
	p := newTestProcessor(t, llm, &countingPromptRepo{prompt: "%s"})

	job, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
	require.NoError(t, err)
	assert.Equal(t, "Go Developer", job.Title)
	assert.Equal(t, "Senior Go Entwickler (m/w/d)", job.SourceTitle)
	assert.Equal(t, "Müller & Söhne AG", job.Company)
	assert.Equal(t, "Zürich", job.Location)
	assert.True(t, job.IsActive)
}

func TestProcess_PlaceholderTitleIsRejected(t *testing.T) {
	p := newTestProcessor(t, &fakeLLM{content: `{"title":"Not specified"}`}, &countingPromptRepo{prompt: "%s"})
	_, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
	assert.ErrorContains(t, err, "no title")
}

func TestProcess_TruncatesErrorBody(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, strings.Repeat("ü", 5000), http.StatusBadGateway)
	}))
	t.Cleanup(ts.Close)
	p, err := NewProcessor(Config{APIURL: ts.URL, Timeout: 5 * time.Second}, &countingPromptRepo{prompt: "%s"})
	require.NoError(t, err)
	p.retryBackoff = time.Millisecond // the 502 is retried once

	_, err = p.Process(context.Background(), models.Job{Description: "job"})
	require.Error(t, err)
	assert.Less(t, utf8.RuneCountInString(err.Error()), 700)
	assert.True(t, utf8.ValidString(err.Error()))
}
