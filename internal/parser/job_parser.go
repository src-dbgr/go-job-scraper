package parser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"job-scraper/internal/apperrors"
	"job-scraper/internal/models"
	"math"
	"regexp"
	"sort"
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

// ParseJob parses an LLM result; see ParseJobFrom.
func (jp *JobParser) ParseJob(data []byte) (*models.Job, error) {
	return jp.ParseJobFrom(data, "")
}

// ParseJobFrom parses an LLM result for the posting text source (the LLM input; "" if
// unknown). source is only used to check that salary amounts the LLM reports are
// written in the posting.
func (jp *JobParser) ParseJobFrom(data []byte, source string) (*models.Job, error) {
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
		JobCategories:     asStringList("jobCategories", fields["jobCategories"]),
		MustSkills:        asStringList("mustSkills", fields["mustSkills"]),
		OptionalSkills:    asStringList("optionalSkills", fields["optionalSkills"]),
		Salary:            asString(fields["salary"]),
		YearsOfExperience: asInt("yearsOfExperience", fields["yearsOfExperience"]),
		EducationLevel:    asString(fields["educationLevel"]),
		Benefits:          asStringList("benefits", fields["benefits"]),
		CompanySize:       asInt("companySize", fields["companySize"]),
		WorkCulture:       asString(fields["workCulture"]),
		Remote:            asBool(fields["remote"]),
		WorkModel:         asString(fields["workModel"]),
		Languages:         asStringList("languages", fields["languages"]),
	}
	resolveSalary(job, fields, source)
	return job, nil
}

// resolveSalary sets the structured salary of job from the LLM result and source, the
// text the LLM read (the posting): the amounts, currency and period the LLM reported
// (salaryAmountMin, salaryAmountMax as stated, per salaryPeriod, converted by
// AnnualSalary), else what ParseSalary reads from the salary text. A net salary text
// yields no structured salary at all. The LLM amounts count only if every stated bound
// is written in source or in the salary text (a model that fills in numbers for
// "competitive salary" is guessing), and if ParseSalary reads the salary text, only if
// they agree with it within salaryAgreement; otherwise the parsed value wins.
func resolveSalary(job *models.Job, fields map[string]json.RawMessage, source string) {
	if IsNetSalary(job.Salary) {
		return
	}
	parsed, parsedOK := ParseSalary(job.Salary, job.Benefits)
	lo, hi := asAmount("salaryAmountMin", fields["salaryAmountMin"]), asAmount("salaryAmountMax", fields["salaryAmountMax"])
	if lo > 0 || hi > 0 {
		thirteenth := HasThirteenthSalary(append([]string{job.Salary}, job.Benefits...)...)
		llm, ok := AnnualSalary(lo, hi, asString(fields["salaryCurrency"]), asString(fields["salaryPeriod"]), thirteenth)
		stated := append(AmountsIn(source), AmountsIn(job.Salary)...)
		switch {
		case !ok:
			logIgnored("salaryAmountMin", fields["salaryAmountMin"], "implausible salary; parsing the salary text instead")
		case !writtenIn(lo, stated) || !writtenIn(hi, stated):
			logIgnored("salaryAmountMin", fields["salaryAmountMin"], "salary amount not written in the posting; parsing the salary text instead")
		case parsedOK && !agrees(llm, parsed):
			logIgnored("salaryAmountMin", fields["salaryAmountMin"], "salary amounts differ from the salary text; using the text")
		default:
			SetSalary(job, llm, SalarySourceLLM)
			return
		}
	}
	if parsedOK {
		SetSalary(job, parsed, SalarySourceParsed)
	}
}

// salaryAgreement is how far (relative) an LLM bound may lie from the parsed one.
const salaryAgreement = 0.10

// writtenIn reports whether the bound v is 0 (not stated) or one of the amounts stated.
func writtenIn(v float64, stated []float64) bool {
	if v == 0 {
		return true
	}
	for _, a := range stated {
		if math.Abs(a-v) < 0.01 {
			return true
		}
	}
	return false
}

// agrees reports whether both bounds of a and b are known alike and differ by at most
// salaryAgreement.
func agrees(a, b SalaryRange) bool {
	for _, p := range [][2]int{{a.Min, b.Min}, {a.Max, b.Max}} {
		x, y := float64(p[0]), float64(p[1])
		if (x == 0) != (y == 0) {
			return false
		}
		if x != 0 && math.Abs(x-y)/math.Max(x, y) > salaryAgreement {
			return false
		}
	}
	return true
}

// asAmount accepts a number or a string such as "8'500" or "8500.50"; anything else is 0.
func asAmount(field string, raw json.RawMessage) float64 {
	if isNull(raw) {
		return 0
	}
	var v interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0
	}
	switch value := v.(type) {
	case float64:
		return value
	case string:
		cleaned := strings.NewReplacer("'", "", "’", "", ",", "", "_", "", " ", "").Replace(strings.TrimSpace(value))
		if cleaned == "" || isPlaceholder(value) {
			return 0
		}
		f, err := strconv.ParseFloat(cleaned, 64)
		if err != nil {
			logIgnored(field, raw, "not a number")
			return 0
		}
		return f
	}
	logIgnored(field, raw, "not a number")
	return 0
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
// Objects are kept as compact JSON so no information is lost. Placeholders such as
// "Not specified" become "", so they never overwrite real data or pass as a title.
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
		if isPlaceholder(value) {
			return ""
		}
		return value
	case []interface{}:
		return strings.Join(asStringList("", raw), ", ")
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

// listItemKeys are tried in order to name an object inside a list.
var listItemKeys = []string{"name", "title", "value", "language", "skill", "label"}

// asStringList accepts a list (of strings, numbers or objects), a map (its keys) or a
// single comma-separated string. Commas inside brackets do not split. Entries that
// cannot be read are logged under field (no log when field is "").
func asStringList(field string, raw json.RawMessage) []string {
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
	ignore := func(item interface{}, reason string) {
		if field != "" {
			b, _ := json.Marshal(item)
			logIgnored(field, b, reason)
		}
	}
	switch value := v.(type) {
	case string:
		for _, part := range splitOutsideBrackets(value) {
			add(part)
		}
	case []interface{}:
		for _, item := range value {
			switch it := item.(type) {
			case string:
				add(it)
			case float64, bool:
				add(scalarString(it))
			case map[string]interface{}:
				if name := objectName(it); name != "" {
					add(name)
				} else {
					ignore(it, "list entry without a string value")
				}
			default:
				ignore(it, "unsupported list entry")
			}
		}
	case map[string]interface{}:
		keys := make([]string, 0, len(value))
		for k := range value {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			add(k)
		}
	default:
		add(scalarString(value))
	}
	return out
}

// objectName returns the first known name key, else the first string value (by key).
func objectName(obj map[string]interface{}) string {
	for _, key := range listItemKeys {
		if s, ok := obj[key].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// splitOutsideBrackets splits on commas that are not inside (), [] or {}.
func splitOutsideBrackets(s string) []string {
	var parts []string
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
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

// leadingNumber matches strings that start (after at most 12 non-digits such as "ca."
// or "approx.") with a number or a range and contain no further digits afterwards.
// Thousands separators are ' ’ , or _ (never a space, so "3 000" is not 3000).
// The first number wins: for a range "5-10" that is the lower bound.
var leadingNumber = regexp.MustCompile(`^\D{0,12}?(\d{1,3}(?:['’,_]\d{3})+|\d+)(?:[.,]\d+)?(?:\s*(?:-|–|to|bis)\s*(?:\d{1,3}(?:['’,_]\d{3})+|\d+)(?:[.,]\d+)?)?\D*$`)

// asInt accepts numbers and strings such as "3", "3+ years", "ca. 200" or "1'000-5'000".
// Anything else (e.g. "Seit 1995, rund 200 Mitarbeitende") yields 0 and is logged.
func asInt(field string, raw json.RawMessage) int {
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
		if isPlaceholder(value) {
			return 0
		}
		m := leadingNumber.FindStringSubmatch(strings.TrimSpace(value))
		if m == nil {
			logIgnored(field, raw, "no single leading number or range")
			return 0
		}
		i, err := strconv.Atoi(strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, m[1]))
		if err != nil {
			logIgnored(field, raw, err.Error())
			return 0
		}
		return i
	default:
		logIgnored(field, raw, "not a number")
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
		case "yes", "true", "ja", "oui", "y", "1", "active", "aktiv", "actif":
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
