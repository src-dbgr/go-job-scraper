package jobcloud

import (
	"context"
	"encoding/json"
	"fmt"
	"job-scraper/internal/apperrors"
	"job-scraper/internal/models"
	"regexp"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

var htmlTagPattern = regexp.MustCompile(`(?s)<[^>]*>`)

// Processor maps raw JobCloud API JSON (stored in job.Description) into models.Job
// without calling an LLM. Used for fast backfills; skills may be sparse when the API
// does not provide them.
type Processor struct{}

func NewProcessor() *Processor {
	return &Processor{}
}

type rawJob struct {
	Title              string `json:"title"`
	CompanyName        string `json:"company_name"`
	Place              string `json:"place"`
	TemplateText       string `json:"template_text"`
	TemplateProfession string `json:"template_profession"`
	PublicationDate    string `json:"publication_date"`
	InitialPublication string `json:"initial_publication_date"`
	PublicationEndDate string `json:"publication_end_date"`
	IsActive           bool   `json:"is_active"`
	EmploymentGrades   []int  `json:"employment_grades"`
	EmploymentTypeIDs  []any  `json:"employment_type_ids"`
	LanguageSkills     []struct {
		Language string `json:"language"`
	} `json:"language_skills"`
	Skills   []any `json:"skills"`
	Benefits []any `json:"benefits"`
}

func (p *Processor) Process(ctx context.Context, job models.Job) (models.Job, error) {
	var raw rawJob
	if err := json.Unmarshal([]byte(job.Description), &raw); err != nil {
		return job, apperrors.NewProcessingError(job.ID.Hex(), "jobcloud: invalid API JSON", err)
	}

	out := models.Job{
		URL:            job.URL,
		Title:          firstNonEmpty(raw.Title, raw.TemplateProfession),
		Company:        raw.CompanyName,
		Location:       raw.Place,
		Description:    stripHTML(raw.TemplateText),
		IsActive:       raw.IsActive,
		Languages:      languages(raw.LanguageSkills),
		MustSkills:     asStrings(raw.Skills),
		Benefits:       asStrings(raw.Benefits),
		EmploymentType: employmentType(raw.EmploymentGrades, raw.EmploymentTypeIDs),
	}

	var err error
	out.PostingDate, err = parseTime(firstNonEmpty(raw.PublicationDate, raw.InitialPublication))
	if err != nil {
		return job, apperrors.NewProcessingError(job.ID.Hex(), "jobcloud: posting date", err)
	}
	if raw.PublicationEndDate != "" {
		if exp, expErr := parseTime(raw.PublicationEndDate); expErr == nil {
			out.ExpirationDate = exp
		}
	}

	log.Info().
		Str("provider", "jobcloud").
		Str("job_title", out.Title).
		Str("company", out.Company).
		Msg("Processed job from JobCloud API JSON")

	return out, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func parseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, fmt.Errorf("empty date")
	}
	layouts := []string{
		time.RFC3339,
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02",
		"2006-01-02T15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unable to parse date %q", s)
}

func languages(skills []struct {
	Language string `json:"language"`
}) []string {
	out := make([]string, 0, len(skills))
	for _, s := range skills {
		if s.Language != "" {
			out = append(out, s.Language)
		}
	}
	return out
}

func asStrings(values []any) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		switch t := v.(type) {
		case string:
			if t != "" {
				out = append(out, t)
			}
		case map[string]any:
			if name, ok := t["name"].(string); ok && name != "" {
				out = append(out, name)
			} else if name, ok := t["title"].(string); ok && name != "" {
				out = append(out, name)
			}
		}
	}
	return out
}

func employmentType(grades []int, typeIDs []any) string {
	if len(grades) > 0 {
		min, max := grades[0], grades[0]
		for _, g := range grades {
			if g < min {
				min = g
			}
			if g > max {
				max = g
			}
		}
		if min >= 80 && max >= 100 {
			return "Full-time"
		}
		if max < 80 {
			return "Part-time"
		}
		return fmt.Sprintf("%d-%d%%", min, max)
	}
	if len(typeIDs) > 0 {
		return fmt.Sprintf("%v", typeIDs[0])
	}
	return ""
}

func stripHTML(s string) string {
	if s == "" {
		return ""
	}
	plain := htmlTagPattern.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(plain), " ")
}
