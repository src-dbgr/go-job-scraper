package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"job-scraper/internal/parser"
	"strings"
	"time"
	_ "time/tzdata" // the alpine runtime image ships no zoneinfo
	"unicode/utf8"

	"github.com/rs/zerolog/log"
	"golang.org/x/net/html"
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
	IsActive       *bool
	PostingDate    time.Time
	ExpirationDate time.Time
}

// statsLocation is the time zone whose calendar day a source date belongs to. Dates
// are stored as midnight UTC of that day so per-day statistics (computed in UTC) match
// the day shown on the portal.
var statsLocation = mustLoadLocation("Europe/Zurich")

func mustLoadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err) // cannot happen: time/tzdata is embedded
	}
	return loc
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
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) {
			// Not JSON at all: treat it as plain text or HTML.
			return jobPosting{Input: truncateRunes(htmlToText(description), maxDescriptionRunes)}
		}
		// Valid JSON with an unexpected type somewhere: the other fields are filled.
		log.Debug().Err(err).Msg("Unexpected field type in job source data; using the remaining fields")
	}

	posting := jobPosting{
		Title:    firstNonEmpty(raw.Title, raw.TemplateProfession),
		Company:  strings.TrimSpace(raw.CompanyName),
		Location: strings.TrimSpace(raw.Place),
		IsActive: raw.IsActive,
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

	body := htmlToText(raw.TemplateText)
	if body == "" {
		// The full page repeats lead and text plus the contact block; only a fallback.
		body = htmlToText(raw.Template)
	}
	text := strings.TrimSpace(htmlToText(raw.TemplateLeadText) + "\n" + body)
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

// skippedElements hold no posting text.
var skippedElements = map[string]bool{"script": true, "style": true, "head": true, "noscript": true, "template": true}

// blockElements start a new line; all other tags are inline and add nothing.
var blockElements = map[string]bool{
	"br": true, "p": true, "div": true, "ul": true, "ol": true, "li": true, "tr": true,
	"table": true, "section": true, "article": true, "header": true, "footer": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "hr": true,
	"blockquote": true, "dl": true, "dt": true, "dd": true,
}

// cellElements are separated by a space so table cells do not run together.
var cellElements = map[string]bool{"td": true, "th": true}

// htmlToText returns the visible text with one line per paragraph or list item.
// Entities are decoded; comments, scripts and styles are dropped.
func htmlToText(s string) string {
	var b strings.Builder
	z := html.NewTokenizer(strings.NewReader(s))
	skipDepth := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		switch tt {
		case html.TextToken:
			if skipDepth == 0 {
				b.Write(z.Text())
			}
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if skippedElements[tag] {
				if tt == html.StartTagToken {
					skipDepth++
				} else if tt == html.EndTagToken && skipDepth > 0 {
					skipDepth--
				}
				continue
			}
			if skipDepth > 0 {
				continue
			}
			switch {
			case tag == "li" && tt == html.StartTagToken:
				b.WriteString("\n- ")
			case blockElements[tag]:
				b.WriteString("\n")
			case cellElements[tag]:
				b.WriteString(" ")
			}
		}
	}

	lines := strings.Split(b.String(), "\n")
	out := lines[:0]
	for _, l := range lines {
		l = strings.Join(strings.Fields(l), " ")
		if l != "" && l != "-" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// parseSourceDate parses a source date and keeps only its calendar day in Zurich.
func parseSourceDate(s string) time.Time {
	t, err := parser.ParseDate(s)
	if err != nil || t.IsZero() {
		return time.Time{}
	}
	y, m, d := t.In(statsLocation).Date()
	if len(strings.TrimSpace(s)) <= len("2006-01-02") {
		y, m, d = t.Date() // date without time: already the local day
	}
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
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
