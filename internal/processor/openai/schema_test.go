package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"job-scraper/internal/models"
	"job-scraper/internal/parser"
	"job-scraper/internal/processor"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// schemaJSON returns JobSchema as it goes over the wire, decoded into plain values.
func schemaJSON(t *testing.T) map[string]interface{} {
	t.Helper()
	b, err := json.Marshal(JobSchema(nil))
	require.NoError(t, err)
	var s map[string]interface{}
	require.NoError(t, json.Unmarshal(b, &s))
	return s
}

// checkSchema validates s against the JSON schema subset OpenAI accepts with strict:
// true: known keywords and types only, every object closed and fully required, enums of
// the declared type, array items given.
func checkSchema(t *testing.T, path string, s map[string]interface{}) {
	t.Helper()
	allowed := map[string]bool{"type": true, "properties": true, "required": true,
		"additionalProperties": true, "items": true, "enum": true, "description": true}
	for k := range s {
		assert.True(t, allowed[k], "%s: keyword %q", path, k)
	}
	typ, _ := s["type"].(string)
	switch typ {
	case "object":
		props, ok := s["properties"].(map[string]interface{})
		require.True(t, ok, "%s: properties", path)
		required, ok := s["required"].([]interface{})
		require.True(t, ok, "%s: required", path)
		var names, req []string
		for name, sub := range props {
			names = append(names, name)
			subSchema, ok := sub.(map[string]interface{})
			require.True(t, ok, "%s.%s is no schema", path, name)
			checkSchema(t, path+"."+name, subSchema)
		}
		for _, r := range required {
			req = append(req, r.(string))
		}
		sort.Strings(names)
		sort.Strings(req)
		assert.Equal(t, names, req, "%s: strict mode needs every property required", path)
		assert.Equal(t, false, s["additionalProperties"], "%s: additionalProperties", path)
	case "array":
		items, ok := s["items"].(map[string]interface{})
		require.True(t, ok, "%s: items", path)
		checkSchema(t, path+"[]", items)
	case "string", "integer", "number", "boolean":
	default:
		t.Errorf("%s: type %q", path, typ)
	}
	if enum, ok := s["enum"].([]interface{}); ok {
		assert.NotEmpty(t, enum, path)
		for _, v := range enum {
			_, isString := v.(string)
			assert.True(t, typ == "string" && isString, "%s: enum value %v does not match type %s", path, v, typ)
		}
	}
}

func TestJobSchema_IsValidStrictSchema(t *testing.T) {
	checkSchema(t, "$", schemaJSON(t))
}

// Every field of models.Job the LLM fills is in the schema with a matching type.
func TestJobSchema_CoversJobFields(t *testing.T) {
	props := schemaJSON(t)["properties"].(map[string]interface{})
	notFromLLM := map[string]bool{
		"id": true, "url": true, "link": true, "sourceTitle": true,
		"source": true, "firstSeen": true, "lastSeen": true, "lastSeenPage": true, // set by the scrape run
		"delistedAt": true, // set by verify-listings
		// derived in Go from salaryAmountMin/Max (parser.AnnualSalary) or the salary text
		"salaryMin": true, "salaryMax": true, "salarySource": true,
	}
	// LLM-only properties: the salary amounts as stated, before the conversion to a year.
	llmOnly := map[string]bool{"relevant": true, "salaryAmountMin": true, "salaryAmountMax": true}

	jobType := reflect.TypeOf(models.Job{})
	covered := map[string]bool{}
	for i := 0; i < jobType.NumField(); i++ {
		f := jobType.Field(i)
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if notFromLLM[name] || name == "-" { // "-": never serialised (SourceData)
			continue
		}
		prop, ok := props[name].(map[string]interface{})
		if !assert.True(t, ok, "models.Job.%s (%s) missing in the schema", f.Name, name) {
			continue
		}
		covered[name] = true
		want := map[reflect.Kind]string{
			reflect.String: "string", reflect.Bool: "boolean", reflect.Int: "integer",
			reflect.Slice: "array", reflect.Struct: "string", // time.Time: a date string
		}[f.Type.Kind()]
		assert.Equal(t, want, prop["type"], name)
	}
	for name := range props {
		assert.True(t, covered[name] || llmOnly[name], "schema property %q is no models.Job field", name)
	}
}

func TestJobSchema_Enums(t *testing.T) {
	props := schemaJSON(t)["properties"].(map[string]interface{})
	enum := func(prop map[string]interface{}) []string {
		var out []string
		for _, v := range prop["enum"].([]interface{}) {
			out = append(out, v.(string))
		}
		return out
	}
	assert.Equal(t, append(append([]string{}, parser.EmploymentTypes...), ""), enum(props["employmentType"].(map[string]interface{})))
	assert.Equal(t, []string{"onsite", "hybrid", "remote", ""}, enum(props["workModel"].(map[string]interface{})))
	items := props["jobCategories"].(map[string]interface{})["items"].(map[string]interface{})
	assert.Equal(t, models.ValidJobCategories, enum(items))
	assert.Equal(t, []string{"CHF", "EUR", "USD", "GBP", ""}, enum(props["salaryCurrency"].(map[string]interface{})))
	assert.Equal(t, []string{"year", "month", "day", "hour", ""}, enum(props["salaryPeriod"].(map[string]interface{})))
	for _, name := range []string{"salaryAmountMin", "salaryAmountMax"} {
		assert.Equal(t, "number", props[name].(map[string]interface{})["type"], name)
	}
	assert.Subset(t, schemaJSON(t)["required"], []interface{}{"salaryAmountMin", "salaryAmountMax", "salaryCurrency", "salaryPeriod"},
		"strict mode: every property is required")
}

// relevant comes first in the wire format: a grammar-constrained model writes the
// fields in schema order and should decide on a skip before anything else.
func TestJobSchema_RelevantFirst(t *testing.T) {
	b, err := json.Marshal(JobSchema(nil))
	require.NoError(t, err)
	assert.Contains(t, string(b), `"properties":{"relevant":{"type":"boolean"},"title":`)
}

// captureLLM answers every request with content and keeps the decoded request bodies.
func captureLLM(t *testing.T, content string) (*httptest.Server, *[]map[string]json.RawMessage) {
	t.Helper()
	var bodies []map[string]json.RawMessage
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &body))
		bodies = append(bodies, body)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{"message": map[string]string{"content": content}}},
		})
	}))
	t.Cleanup(ts.Close)
	return ts, &bodies
}

func TestRequest_ResponseFormat(t *testing.T) {
	for _, tc := range []struct {
		name       string
		structured bool
		forceJSON  bool
		want       string // response_format type; "" = not sent
	}{
		{"structured output", true, true, "json_schema"},
		{"structured output without ForceJSON", true, false, "json_schema"},
		{"fallback json_object", false, true, "json_object"},
		{"neither", false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, bodies := captureLLM(t, `{"relevant": true, "title": "Go Developer"}`)
			p, err := NewProcessor(Config{
				APIURL: ts.URL, Timeout: 5 * time.Second,
				StructuredOutput: tc.structured, ForceJSON: tc.forceJSON,
			}, &countingPromptRepo{prompt: "%s"})
			require.NoError(t, err)
			_, err = p.Process(context.Background(), models.Job{Description: jobCloudJSON})
			require.NoError(t, err)
			require.Len(t, *bodies, 1)

			raw, sent := (*bodies)[0]["response_format"]
			if tc.want == "" {
				assert.False(t, sent, "response_format must not be sent")
				return
			}
			require.True(t, sent)
			var rf struct {
				Type       string `json:"type"`
				JSONSchema *struct {
					Name   string                 `json:"name"`
					Strict bool                   `json:"strict"`
					Schema map[string]interface{} `json:"schema"`
				} `json:"json_schema"`
			}
			require.NoError(t, json.Unmarshal(raw, &rf))
			assert.Equal(t, tc.want, rf.Type)
			if tc.want != "json_schema" {
				assert.Nil(t, rf.JSONSchema)
				return
			}
			require.NotNil(t, rf.JSONSchema)
			assert.Equal(t, "job_extraction", rf.JSONSchema.Name)
			assert.True(t, rf.JSONSchema.Strict)
			assert.Equal(t, schemaJSON(t), rf.JSONSchema.Schema)
		})
	}
}

// A schema-conforming skip carries every field, left empty: still a plain skip.
func TestProcess_SchemaShapedSkipIsSkipped(t *testing.T) {
	ts, _ := captureLLM(t, `{"relevant":false,"title":"","company":"","location":"","employmentType":"",
		"workModel":"","remote":false,"jobCategories":[],"mustSkills":[],"optionalSkills":[],"languages":[],
		"yearsOfExperience":0,"educationLevel":"","salary":"","benefits":[],"companySize":0,"isActive":false,
		"postingDate":"","expirationDate":"","description":"","workCulture":""}`)
	p, err := NewProcessor(Config{APIURL: ts.URL, Timeout: 5 * time.Second, StructuredOutput: true},
		&countingPromptRepo{prompt: "%s"})
	require.NoError(t, err)
	_, err = p.Process(context.Background(), models.Job{Description: jobCloudJSON})
	require.ErrorIs(t, err, processor.ErrSkipped)
}

// The schema offers exactly the categories of the shipped prompt's list.
func TestPromptCategories_ShippedPrompt(t *testing.T) {
	repo := NewFilePromptRepository(filepath.Join("..", "..", "..", "prompts"))
	prompt, err := repo.GetPrompt(promptName)
	require.NoError(t, err)
	cats := promptCategories(prompt)
	assert.Contains(t, cats, "SOFTWARE_DEVELOPER")
	assert.Contains(t, cats, "IOT_ENGINEER", "the prompt writes IoT_ENGINEER")
	assert.NotContains(t, cats, "SALES_CONSULTANT", "not in the prompt's list")
	assert.Len(t, cats, strings.Count(prompt[strings.Index(prompt, "jobCategories"):strings.Index(prompt, "]")], ",")+1)
	for _, c := range cats {
		assert.True(t, models.IsValidJobCategory(c), c)
	}

	assert.Nil(t, promptCategories("Extract %s"))
	assert.Equal(t, []string{"DEVOPS_ENGINEER", "DATA_ENGINEER"},
		promptCategories("jobCategories: one of [devops_engineer, DATA_ENGINEER, NO_SUCH] %s"), "valid ones, in model order")
}

// fallbackLLM rejects json_schema with a 400 like an endpoint without support for it and
// answers json_object requests; it records the response_format type of every request.
type fallbackLLM struct {
	mu      sync.Mutex
	formats []string
	reject  string // 400 body for json_schema requests
}

func (f *fallbackLLM) server(t *testing.T) *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ResponseFormat *struct {
				Type string `json:"type"`
			} `json:"response_format"`
		}
		raw, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(raw, &body))
		format := ""
		if body.ResponseFormat != nil {
			format = body.ResponseFormat.Type
		}
		f.mu.Lock()
		f.formats = append(f.formats, format)
		f.mu.Unlock()
		if format == "json_schema" {
			http.Error(w, f.reject, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{"message": map[string]string{"content": `{"title":"Go Developer"}`}}},
		})
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestProcess_FallsBackToJSONObjectWhenSchemaIsRejected(t *testing.T) {
	var buf bytes.Buffer
	oldLogger := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = oldLogger })

	llm := &fallbackLLM{reject: `{"error":{"message":"invalid response_format type: json_schema"}}`}
	p, err := NewProcessor(Config{APIURL: llm.server(t).URL, Timeout: 5 * time.Second, StructuredOutput: true},
		&countingPromptRepo{prompt: "%s"})
	require.NoError(t, err)

	for i := 0; i < 3; i++ {
		job, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
		require.NoError(t, err)
		assert.Equal(t, "Go Developer", job.Title)
	}
	assert.Equal(t, []string{"json_schema", "json_object", "json_object", "json_object"}, llm.formats,
		"one rejected attempt, then json_object for the rest of the process")
	assert.Equal(t, 1, strings.Count(buf.String(), "falling back to json_object"), "warned once")
	assert.Contains(t, buf.String(), `"level":"warn"`)
}

func TestProcess_OtherBadRequestIsNoSchemaFallback(t *testing.T) {
	llm := &fallbackLLM{reject: `{"error":{"message":"model 'x' not found"}}`}
	p, err := NewProcessor(Config{APIURL: llm.server(t).URL, Timeout: 5 * time.Second, StructuredOutput: true},
		&countingPromptRepo{prompt: "%s"})
	require.NoError(t, err)
	_, err = p.Process(context.Background(), models.Job{Description: jobCloudJSON})
	require.Error(t, err)
	assert.Equal(t, []string{"json_schema"}, llm.formats, "a 400 for another reason is not retried")
	assert.False(t, p.schemaRejected.Load())
}

// Concurrent jobs that all hit the rejection switch over once and all succeed.
func TestProcess_SchemaFallbackIsRaceFree(t *testing.T) {
	llm := &fallbackLLM{reject: `json_schema is not supported`}
	p, err := NewProcessor(Config{APIURL: llm.server(t).URL, Timeout: 5 * time.Second, StructuredOutput: true, Concurrency: 4},
		&countingPromptRepo{prompt: "%s"})
	require.NoError(t, err)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	assert.True(t, p.schemaRejected.Load())
}

// The structured salary goes from the LLM's stated amounts to gross per year.
func TestProcess_StructuredSalary(t *testing.T) {
	ts, _ := captureLLM(t, `{"relevant":true,"title":"Go Dev","salary":"CHF 9'000 pro Monat, 13 Monatslöhne",
		"salaryAmountMin":9000,"salaryAmountMax":9000,"salaryCurrency":"CHF","salaryPeriod":"month"}`)
	p, err := NewProcessor(Config{APIURL: ts.URL, Timeout: 5 * time.Second, StructuredOutput: true},
		&countingPromptRepo{prompt: "%s"})
	require.NoError(t, err)
	job, err := p.Process(context.Background(), models.Job{Description: jobCloudJSON})
	require.NoError(t, err)
	assert.Equal(t, 117000, job.SalaryMin)
	assert.Equal(t, 117000, job.SalaryMax)
	assert.Equal(t, "CHF", job.SalaryCurrency)
	assert.Equal(t, "month", job.SalaryPeriod)
	assert.Equal(t, "llm", job.SalarySource)
}
