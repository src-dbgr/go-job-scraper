package openai

import (
	"bytes"
	"encoding/json"
	"job-scraper/internal/models"
	"job-scraper/internal/parser"
	"strings"

	"github.com/rs/zerolog/log"
)

// schemaName names the output schema in response_format.json_schema.
const schemaName = "job_extraction"

// schemaProperty is one field of the output schema; the slice order is the order in
// which a grammar-constrained model (Ollama) writes the fields.
type schemaProperty struct {
	name   string
	schema map[string]interface{}
}

// orderedSchema marshals properties in slice order (a Go map would sort them).
type orderedSchema []schemaProperty

func (o orderedSchema) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, p := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		name, err := json.Marshal(p.name)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(p.schema)
		if err != nil {
			return nil, err
		}
		buf.Write(name)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func stringField() map[string]interface{} { return map[string]interface{}{"type": "string"} }

func enumField(values []string) map[string]interface{} {
	// "" stands for "not stated" so the model never has to guess.
	return map[string]interface{}{"type": "string", "enum": append(append([]string{}, values...), "")}
}

func listField(items map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{"type": "array", "items": items}
}

// jobSchemaProperties lists the fields of models.Job the LLM fills, plus the relevant
// flag. relevant comes first so the model decides on a skip before writing anything
// else; the short fields come before the long free texts.
func jobSchemaProperties(categories []string) orderedSchema {
	return orderedSchema{
		{"relevant", map[string]interface{}{"type": "boolean"}},
		{"title", stringField()},
		{"company", stringField()},
		{"location", stringField()},
		{"employmentType", enumField(parser.EmploymentTypes)},
		{"workModel", enumField(parser.WorkModels)},
		{"remote", map[string]interface{}{"type": "boolean"}},
		{"jobCategories", listField(map[string]interface{}{"type": "string", "enum": categories})},
		{"mustSkills", listField(stringField())},
		{"optionalSkills", listField(stringField())},
		{"languages", listField(stringField())},
		{"yearsOfExperience", map[string]interface{}{"type": "integer"}},
		{"educationLevel", stringField()},
		{"salary", stringField()},
		// The salary as stated (amounts per salaryPeriod); parser.AnnualSalary turns it
		// into models.Job.SalaryMin/SalaryMax per year. 0 / "" = not stated.
		{"salaryAmountMin", map[string]interface{}{"type": "number"}},
		{"salaryAmountMax", map[string]interface{}{"type": "number"}},
		{"salaryCurrency", enumField(parser.SalaryCurrencies)},
		{"salaryPeriod", enumField(parser.SalaryPeriods)},
		{"benefits", listField(stringField())},
		{"companySize", map[string]interface{}{"type": "integer"}},
		{"isActive", map[string]interface{}{"type": "boolean"}},
		{"postingDate", stringField()},
		{"expirationDate", stringField()},
		{"description", stringField()},
		{"workCulture", stringField()},
	}
}

// JobSchema returns the JSON schema of the extraction result; jobCategories may hold the
// given categories (nil = all of models.ValidJobCategories). It keeps to the subset
// OpenAI accepts with strict: true (every property required, no additional
// properties); Ollama turns it into a grammar that constrains the output.
func JobSchema(categories []string) map[string]interface{} {
	if len(categories) == 0 {
		categories = models.ValidJobCategories
	}
	props := jobSchemaProperties(categories)
	required := make([]string, 0, len(props))
	for _, p := range props {
		required = append(required, p.name)
	}
	return map[string]interface{}{
		"type":                 "object",
		"properties":           props,
		"required":             required,
		"additionalProperties": false,
	}
}

// promptCategories returns the valid job categories of the prompt's jobCategories list
// ("**jobCategories**: ... [A, B, ...]"), in models.ValidJobCategories order, so the
// schema offers exactly the categories the prompt names (case-insensitive: the prompt
// writes IoT_ENGINEER). nil if the prompt has no such list.
func promptCategories(prompt string) []string {
	i := strings.Index(prompt, "jobCategories")
	if i < 0 {
		log.Warn().Msg("Prompt has no jobCategories list; the output schema allows every valid category")
		return nil
	}
	rest := prompt[i:]
	open, end := strings.Index(rest, "["), strings.Index(rest, "]")
	if open < 0 || end < open {
		log.Warn().Msg("Prompt has no [..] list after jobCategories; the output schema allows every valid category")
		return nil
	}
	named := map[string]bool{}
	for _, c := range strings.Split(rest[open+1:end], ",") {
		c = strings.ToUpper(strings.TrimSpace(c))
		if c == "" {
			continue
		}
		if !models.IsValidJobCategory(c) {
			log.Warn().Str("category", c).Msg("Prompt names an unknown job category; it is left out of the output schema")
			continue
		}
		named[c] = true
	}
	var out []string
	for _, c := range models.ValidJobCategories {
		if named[c] {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		log.Warn().Msg("Prompt's jobCategories list names no valid category; the output schema allows every valid category")
	}
	return out
}

// schemaResponseFormat is the response_format asking for JobSchema in strict mode.
func schemaResponseFormat(categories []string) map[string]interface{} {
	return map[string]interface{}{
		"type": "json_schema",
		"json_schema": map[string]interface{}{
			"name":   schemaName,
			"strict": true,
			"schema": JobSchema(categories),
		},
	}
}
