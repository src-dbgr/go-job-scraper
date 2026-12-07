package parser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"job-scraper/internal/apperrors"
	"job-scraper/internal/models"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// JobParser turns the JSON an LLM returns into a models.Job. It is deliberately
// tolerant: a field with an unexpected type or an unparseable value is left empty and
// logged instead of failing the whole job. Only input that is not a JSON object fails.
type JobParser struct{}

func NewJobParser() *JobParser {
	return &JobParser{}
}

func (jp *JobParser) ParseJob(data []byte) (*models.Job, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeParser, "Failed to parse job data", err)
	}
	if fields == nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeParser, "Failed to parse job data", fmt.Errorf("expected a JSON object"))
	}

	job := &models.Job{
		URL:               asString(fields["url"]),
		Title:             asString(fields["title"]),
		Description:       asString(fields["description"]),
		Company:           asString(fields["company"]),
		Location:          asString(fields["location"]),
		EmploymentType:    asString(fields["employmentType"]),
		PostingDate:       asDate("postingDate", fields["postingDate"]),
		ExpirationDate:    asDate("expirationDate", fields["expirationDate"]),
		IsActive:          asBool(fields["isActive"]),
		JobCategories:     asStringList(fields["jobCategories"]),
		MustSkills:        asStringList(fields["mustSkills"]),
		OptionalSkills:    asStringList(fields["optionalSkills"]),
		Salary:            asString(fields["salary"]),
		YearsOfExperience: asInt(fields["yearsOfExperience"]),
		EducationLevel:    asString(fields["educationLevel"]),
		Benefits:          asStringList(fields["benefits"]),
		CompanySize:       asInt(fields["companySize"]),
		WorkCulture:       asString(fields["workCulture"]),
		Remote:            asBool(fields["remote"]),
		Languages:         asStringList(fields["languages"]),
	}
	return job, nil
}

// ParseDate parses the date formats LLMs and the JobCloud API return. Empty values and
// placeholders such as "Not specified" yield the zero time without an error.
func ParseDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if isPlaceholder(s) {
		return time.Time{}, nil
	}
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
		"02.01.2006",
		"2.1.2006",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unable to parse date %q", s)
}

func isPlaceholder(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "not specified", "n/a", "na", "unknown", "none", "null", "-":
		return true
	}
	return false
}

func asDate(field string, raw json.RawMessage) time.Time {
	if isNull(raw) {
		return time.Time{}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		logIgnored(field, raw, "not a string")
		return time.Time{}
	}
	t, err := ParseDate(s)
	if err != nil {
		logIgnored(field, raw, err.Error())
		return time.Time{}
	}
	return t
}

// asString accepts strings, numbers, booleans and lists of those (joined with ", ").
// Objects are kept as compact JSON so no information is lost.
func asString(raw json.RawMessage) string {
	if isNull(raw) {
		return ""
	}
	var v interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		return ""
	}
	switch value := v.(type) {
	case string:
		return value
	case []interface{}:
		return strings.Join(asStringList(raw), ", ")
	case map[string]interface{}:
		var buf bytes.Buffer
		if err := json.Compact(&buf, raw); err != nil {
			return ""
		}
		return buf.String()
	default:
		return scalarString(value)
	}
}

// asStringList accepts a list (of strings, numbers or objects with a name/title) or a
// single comma-separated string.
func asStringList(raw json.RawMessage) []string {
	if isNull(raw) {
		return nil
	}
	var v interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	var out []string
	add := func(s string) {
		if s = strings.TrimSpace(s); !isPlaceholder(s) {
			out = append(out, s)
		}
	}
	switch value := v.(type) {
	case string:
		for _, part := range strings.Split(value, ",") {
			add(part)
		}
	case []interface{}:
		for _, item := range value {
			switch it := item.(type) {
			case string:
				add(it)
			case map[string]interface{}:
				for _, key := range []string{"name", "title", "value"} {
					if s, ok := it[key].(string); ok && s != "" {
						add(s)
						break
					}
				}
			default:
				add(scalarString(it))
			}
		}
	default:
		add(scalarString(value))
	}
	return out
}

func scalarString(v interface{}) string {
	switch value := v.(type) {
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(value)
	default:
		return ""
	}
}

var (
	thousandsSep = regexp.MustCompile(`(\d)['’,_ ](\d{3})`)
	firstNumber  = regexp.MustCompile(`\d+`)
)

// asInt accepts numbers and strings such as "3", "3+ years" or "1'000-5'000" (first
// number wins).
func asInt(raw json.RawMessage) int {
	if isNull(raw) {
		return 0
	}
	var v interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0
	}
	switch value := v.(type) {
	case float64:
		return int(value)
	case string:
		s := thousandsSep.ReplaceAllString(value, "$1$2")
		if m := firstNumber.FindString(s); m != "" {
			i, _ := strconv.Atoi(m)
			return i
		}
	}
	return 0
}

func asBool(raw json.RawMessage) bool {
	if isNull(raw) {
		return false
	}
	var v interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		return false
	}
	switch value := v.(type) {
	case bool:
		return value
	case float64:
		return value != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "yes", "true", "ja", "oui", "y", "1":
			return true
		}
	}
	return false
}

func isNull(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

func logIgnored(field string, raw json.RawMessage, reason string) {
	value := string(raw)
	if r := []rune(value); len(r) > 100 {
		value = string(r[:100]) + "…"
	}
	log.Warn().Str("field", field).Str("value", value).Str("reason", reason).
		Msg("Ignoring unparseable field in LLM result; job is kept")
}
