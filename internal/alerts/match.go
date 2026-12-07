// Package alerts reports newly saved jobs that match a saved search (a profile from
// alerts.profiles) to notification channels (ntfy, generic webhook).
//
// Matching works on the normalised job fields only (categories, canonical skills,
// location, workModel, structured salary, years of experience, title); it never calls
// the LLM and needs no database query.
package alerts

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"job-scraper/internal/config"
	"job-scraper/internal/models"
	"job-scraper/internal/parser"

	"golang.org/x/text/unicode/norm"
)

// Matcher decides whether a job matches one profile. Build it with NewMatcher; it is
// safe for concurrent use.
type Matcher struct {
	name       string
	scrapers   map[string]bool
	categories map[string]bool
	mustSkills []string // canonical skill keys, all required
	anySkills  []string // canonical skill keys, one required
	locations  []string // folded substrings
	workModels map[string]bool
	salaryMin  int
	withoutSal bool
	expMax     *int
	keywords   []string // folded substrings
}

// NewMatcher compiles a validated profile (see config.AlertProfile).
func NewMatcher(p config.AlertProfile) *Matcher {
	m := &Matcher{
		name:       p.Name,
		scrapers:   lowerSet(p.Scrapers),
		categories: upperSet(p.Categories),
		mustSkills: skillKeys(p.MustSkills),
		anySkills:  skillKeys(p.AnySkills),
		locations:  foldAll(p.Locations),
		workModels: lowerSet(p.WorkModels),
		salaryMin:  p.SalaryMinCHF,
		withoutSal: p.IncludeWithoutSalary,
		keywords:   foldAll(p.Keywords),
	}
	if p.ExperienceMax != nil {
		n := *p.ExperienceMax
		m.expMax = &n
	}
	return m
}

// Name is the profile's name.
func (m *Matcher) Name() string { return m.name }

// Match reports whether job meets every criterion of the profile.
func (m *Matcher) Match(job *models.Job) bool {
	return m.matchScraper(job) &&
		m.matchCategories(job) &&
		m.matchSkills(job) &&
		m.matchLocation(job) &&
		m.matchWorkModel(job) &&
		m.matchSalary(job) &&
		m.matchExperience(job) &&
		m.matchKeywords(job)
}

func (m *Matcher) matchScraper(job *models.Job) bool {
	return len(m.scrapers) == 0 || m.scrapers[strings.ToLower(job.Source)]
}

func (m *Matcher) matchCategories(job *models.Job) bool {
	if len(m.categories) == 0 {
		return true
	}
	for _, c := range job.JobCategories {
		if m.categories[strings.ToUpper(strings.TrimSpace(c))] {
			return true
		}
	}
	return false
}

// matchSkills compares canonical skill names: "golang" in a profile matches "Go" in a
// job, also "GO". Both mustSkills and optionalSkills of the job count.
func (m *Matcher) matchSkills(job *models.Job) bool {
	if len(m.mustSkills) == 0 && len(m.anySkills) == 0 {
		return true
	}
	have := map[string]bool{}
	for _, list := range [][]string{job.MustSkills, job.OptionalSkills} {
		for _, s := range list {
			have[skillKey(s)] = true
		}
	}
	for _, s := range m.mustSkills {
		if !have[s] {
			return false
		}
	}
	if len(m.anySkills) == 0 {
		return true
	}
	for _, s := range m.anySkills {
		if have[s] {
			return true
		}
	}
	return false
}

// matchWorkModel uses workModel; a job processed before workModel existed counts as
// remote if its remote flag is set and as unknown (no match) otherwise.
func (m *Matcher) matchWorkModel(job *models.Job) bool {
	if len(m.workModels) == 0 {
		return true
	}
	wm := strings.ToLower(strings.TrimSpace(job.WorkModel))
	if wm == "" && job.Remote {
		wm = parser.WorkModelRemote
	}
	return wm != "" && m.workModels[wm]
}

// matchSalary compares salaryMinCHF with the upper bound of the job's structured CHF
// salary (the lower bound if no upper one is known). Free-text salaries and other
// currencies (never converted) count as no salary.
func (m *Matcher) matchSalary(job *models.Job) bool {
	if m.salaryMin == 0 {
		return true
	}
	amount, ok := CHFSalary(job)
	if !ok {
		return m.withoutSal
	}
	return amount >= m.salaryMin
}

// CHFSalary returns the upper bound of the job's structured yearly CHF salary (the
// lower bound if no upper one is known); ok is false without one.
func CHFSalary(job *models.Job) (int, bool) {
	if !strings.EqualFold(job.SalaryCurrency, "CHF") {
		return 0, false
	}
	amount := job.SalaryMax
	if amount <= 0 {
		amount = job.SalaryMin
	}
	return amount, amount > 0
}

// matchLocation finds a location as whole words: "Bern" matches "Bern" and
// "Bern-Bümpliz", but not "Bernex".
func (m *Matcher) matchLocation(job *models.Job) bool {
	if len(m.locations) == 0 {
		return true
	}
	folded := fold(job.Location)
	for _, n := range m.locations {
		if containsWord(folded, n) {
			return true
		}
	}
	return false
}

// containsWord reports whether needle occurs in text with no letter or digit right
// before or after it. Plain search, no regular expression.
func containsWord(text, needle string) bool {
	for from := 0; from <= len(text)-len(needle); {
		i := strings.Index(text[from:], needle)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(needle)
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if (start == 0 || !isWordRune(before)) && (end == len(text) || !isWordRune(after)) {
			return true
		}
		_, size := utf8.DecodeRuneInString(text[start:])
		from = start + size
	}
	return false
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func (m *Matcher) matchExperience(job *models.Job) bool {
	return m.expMax == nil || job.YearsOfExperience <= *m.expMax
}

func (m *Matcher) matchKeywords(job *models.Job) bool {
	if len(m.keywords) == 0 {
		return true
	}
	return containsAnyFolded(job.Title, m.keywords) ||
		(job.SourceTitle != "" && containsAnyFolded(job.SourceTitle, m.keywords))
}

// containsAnyFolded reports whether text contains one of the folded needles; no
// needles match everything. Plain substring search: no regular expression is built,
// so any character in a profile value is taken literally.
func containsAnyFolded(text string, needles []string) bool {
	if len(needles) == 0 {
		return true
	}
	folded := fold(text)
	for _, n := range needles {
		if strings.Contains(folded, n) {
			return true
		}
	}
	return false
}

// folder maps accented letters common in Swiss place names and titles to their base
// letter, so "Zurich" finds "Zürich" and "Geneve" finds "Genève".
var folder = strings.NewReplacer(
	"ä", "a", "à", "a", "â", "a", "á", "a",
	"ö", "o", "ô", "o", "ó", "o",
	"ü", "u", "ù", "u", "û", "u", "ú", "u",
	"é", "e", "è", "e", "ê", "e", "ë", "e",
	"î", "i", "ï", "i", "í", "i",
	"ç", "c",
)

// fold brings s into NFC (a decomposed "u" + combining diaeresis becomes "ü"),
// lower-cases it, removes accents (see folder) and collapses whitespace.
func fold(s string) string {
	return strings.Join(strings.Fields(folder.Replace(strings.ToLower(norm.NFC.String(s)))), " ")
}

func foldAll(list []string) []string {
	var out []string
	for _, s := range list {
		if f := fold(s); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// skillKey is the comparison key of a skill: its canonical name in lower case.
func skillKey(s string) string {
	canon, _ := parser.CanonicalSkill(s)
	return strings.ToLower(canon)
}

func skillKeys(list []string) []string {
	var out []string
	for _, s := range list {
		if k := skillKey(s); k != "" {
			out = append(out, k)
		}
	}
	return out
}

func lowerSet(list []string) map[string]bool {
	set := make(map[string]bool, len(list))
	for _, s := range list {
		set[strings.ToLower(strings.TrimSpace(s))] = true
	}
	return set
}

func upperSet(list []string) map[string]bool {
	set := make(map[string]bool, len(list))
	for _, s := range list {
		set[strings.ToUpper(strings.TrimSpace(s))] = true
	}
	return set
}
