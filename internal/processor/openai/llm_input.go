package openai

import (
	"encoding/json"
	"fmt"
	"html"
	"job-scraper/internal/parser"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// maxDescriptionRunes caps the posting text sent to the LLM so local models stay
// responsive. Counted in runes, never bytes, so umlauts are not cut in half.
const maxDescriptionRunes = 8000

// jobPosting is the compact LLM input built from a scraped job plus the facts taken
// straight from the source data (preferred over what the LLM returns).
type jobPosting struct {
	Input          string
	Title          string
	Company        string
	Location       string
	PostingDate    time.Time
	ExpirationDate time.Time
}

// jobCloudJob holds the fields of a JobCloud (jobs.ch / jobup.ch) job detail response
// that are useful for the extraction prompt.
type jobCloudJob struct {
	Title                  string `json:"title"`
	CompanyName            string `json:"company_name"`
	Place                  string `json:"place"`
	TemplateLeadText       string `json:"template_lead_text"` // company intro
	TemplateText           string `json:"template_text"`      // tasks, profile, offer
	Template               string `json:"template"`           // whole page HTML incl. contact block
	TemplateProfession     string `json:"template_profession"`
	PublicationDate        string `json:"publication_date"`
	InitialPublicationDate string `json:"initial_publication_date"`
	PublicationEndDate     string `json:"publication_end_date"`
	IsActive               *bool  `json:"is_active"`
	EmploymentGrades       []int  `json:"employment_grades"`
	LanguageSkills         []struct {
		Language string `json:"language"`
	} `json:"language_skills"`
	Skills   []json.RawMessage `json:"skills"`
	Benefits []json.RawMessage `json:"benefits"`
}

// buildLLMInput turns the scraped description (raw JobCloud JSON today) into short plain
// text: a header with the structured facts and the posting text without HTML. Anything
// that is not JobCloud JSON is passed on as plain text.
func buildLLMInput(description string) jobPosting {
	description = strings.ToValidUTF8(description, "")

	var raw jobCloudJob
	if err := json.Unmarshal([]byte(description), &raw); err != nil {
		return jobPosting{Input: truncateRunes(htmlToText(description), maxDescriptionRunes)}
	}

	posting := jobPosting{
		Title:    firstNonEmpty(raw.Title, raw.TemplateProfession),
		Company:  strings.TrimSpace(raw.CompanyName),
		Location: strings.TrimSpace(raw.Place),
	}
	posting.PostingDate = parseSourceDate(firstNonEmpty(raw.PublicationDate, raw.InitialPublicationDate))
	posting.ExpirationDate = parseSourceDate(raw.PublicationEndDate)

	var b strings.Builder
	line := func(label, value string) {
		if value = strings.TrimSpace(value); value != "" {
			fmt.Fprintf(&b, "%s: %s\n", label, value)
		}
	}
	line("Title", posting.Title)
	line("Company", posting.Company)
	line("Location", posting.Location)
	line("Published", formatDate(posting.PostingDate))
	line("Expires", formatDate(posting.ExpirationDate))
	if raw.IsActive != nil {
		line("Active", map[bool]string{true: "yes", false: "no"}[*raw.IsActive])
	}
	line("Workload", workload(raw.EmploymentGrades))
	langs := make([]string, 0, len(raw.LanguageSkills))
	for _, l := range raw.LanguageSkills {
		langs = append(langs, l.Language)
	}
	line("Languages", joinNonEmpty(langs))
	line("Skills", joinNonEmpty(names(raw.Skills)))
	line("Benefits", joinNonEmpty(names(raw.Benefits)))

	text := strings.TrimSpace(htmlToText(raw.TemplateLeadText) + "\n" + htmlToText(raw.TemplateText))
	if text == "" {
		text = htmlToText(raw.Template)
	}
	if text == "" {
		// Unknown layout: keep everything rather than lose the posting text.
		text = htmlToText(description)
	}
	b.WriteString("\nDescription:\n")
	b.WriteString(truncateRunes(text, maxDescriptionRunes))
	posting.Input = b.String()
	return posting
}

// truncateRunes returns s cut to at most max runes, always on a rune boundary.
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

var (
	scriptOrStyle = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	listItem      = regexp.MustCompile(`(?i)<li[^>]*>`)
	blockEnd      = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|li|ul|ol|h[1-6]|tr|table|section)>`)
	anyTag        = regexp.MustCompile(`(?s)<[^>]*>`)
)

// htmlToText strips tags and entities and keeps one line per paragraph or list item.
func htmlToText(s string) string {
	s = scriptOrStyle.ReplaceAllString(s, " ")
	s = listItem.ReplaceAllString(s, "\n- ")
	s = blockEnd.ReplaceAllString(s, "\n")
	s = anyTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)

	lines := strings.Split(s, "\n")
	out := lines[:0]
	for _, l := range lines {
		l = strings.Join(strings.Fields(l), " ")
		if l != "" && l != "-" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func parseSourceDate(s string) time.Time {
	t, err := parser.ParseDate(s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func formatDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02")
}

func workload(grades []int) string {
	if len(grades) == 0 {
		return ""
	}
	lo, hi := grades[0], grades[0]
	for _, g := range grades {
		lo, hi = min(lo, g), max(hi, g)
	}
	if lo == hi {
		return fmt.Sprintf("%d%%", lo)
	}
	return fmt.Sprintf("%d-%d%%", lo, hi)
}

// names reads entries that are plain strings or objects with a name or title.
func names(values []json.RawMessage) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		var s string
		if json.Unmarshal(v, &s) == nil {
			out = append(out, s)
			continue
		}
		var obj struct {
			Name  string `json:"name"`
			Title string `json:"title"`
		}
		if json.Unmarshal(v, &obj) == nil {
			out = append(out, firstNonEmpty(obj.Name, obj.Title))
		}
	}
	return out
}

func joinNonEmpty(values []string) string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return strings.Join(out, ", ")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// truncateForLog shortens s for log output and marks the cut.
func truncateForLog(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return truncateRunes(s, max) + "…"
}
