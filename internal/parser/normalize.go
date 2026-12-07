package parser

import (
	"job-scraper/internal/models"
	"regexp"
	"strconv"
	"strings"
)

// Employment types and work models stored after NormalizeJob. Values the rules do not
// recognise are kept as the LLM wrote them, so no information is lost.
const (
	EmploymentFullTime   = "full-time"
	EmploymentPartTime   = "part-time"
	EmploymentContract   = "contract"
	EmploymentInternship = "internship" // also apprenticeships (Lehrstelle, apprentissage)
	EmploymentTemporary  = "temporary"

	WorkModelOnsite = "onsite"
	WorkModelHybrid = "hybrid"
	WorkModelRemote = "remote"
)

// EmploymentTypes and WorkModels are the canonical values, e.g. for an output schema.
var (
	EmploymentTypes = []string{EmploymentFullTime, EmploymentPartTime, EmploymentContract, EmploymentInternship, EmploymentTemporary}
	WorkModels      = []string{WorkModelOnsite, WorkModelHybrid, WorkModelRemote}
)

// NormalizeJob cleans up an LLM result independently of the model and prompt: skills
// are split into single canonical names (see NormalizeSkills), spoken languages move
// from the skill lists to Languages, duplicates are removed (case-insensitive; a must
// skill is not repeated as optional), employment type and work model are mapped to
// their canonical values and list fields are never nil.
//
// Remote keeps its original meaning "remote work possible": once the work model is
// known it is true for hybrid and remote jobs and false for onsite ones.
func NormalizeJob(job *models.Job) {
	if job == nil {
		return
	}
	must, mustLangs := NormalizeSkills(job.MustSkills)
	optional, optLangs := NormalizeSkills(job.OptionalSkills)
	job.MustSkills = must
	job.OptionalSkills = withoutDuplicatesOf(optional, must)

	langs := make([]string, 0, len(job.Languages)+len(mustLangs)+len(optLangs))
	langs = append(langs, job.Languages...)
	langs = append(langs, mustLangs...)
	langs = append(langs, optLangs...)
	job.Languages = NormalizeLanguages(langs)

	job.JobCategories = normalizeCategories(job.JobCategories)
	job.Benefits = dedupeFold(trimAll(job.Benefits))
	job.EmploymentType = NormalizeEmploymentType(job.EmploymentType)
	if wm := NormalizeWorkModel(job.WorkModel); wm != "" {
		job.WorkModel = wm
		job.Remote = wm != WorkModelOnsite
	}
}

// NormalizeEmploymentType maps free text such as "Full-time/Part-time (80-100%)",
// "Vollzeit", "CDI" or "Praktikum" to one of EmploymentTypes. A workload range counts by
// its upper bound (100 % = full-time). Unrecognised text is returned trimmed.
func NormalizeEmploymentType(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// A permanent contract is a permanent job, not contract work.
	l := permanentContract.Replace(strings.ToLower(s))
	switch {
	case containsAny(l, "internship", "praktik", "stagiaire", "trainee", "lehrstelle", "berufslehre",
		"apprenti", "apprentice"):
		return EmploymentInternship
	case containsAny(l, "contract", "freelance", "freiberuf", "mandat", "self-employed"):
		return EmploymentContract
	case !strings.Contains(l, "unbefristet") && (containsAny(l, "temporary", "befristet", "temporär", "temporaer", "interim", "temps limité") || hasWord(l, "cdd")):
		return EmploymentTemporary
	}
	if pct, ok := maxPercent(l); ok {
		if pct >= 100 {
			return EmploymentFullTime
		}
		return EmploymentPartTime
	}
	switch {
	case containsAny(l, "full-time", "full time", "fulltime", "vollzeit", "temps plein", "plein temps"):
		return EmploymentFullTime
	case containsAny(l, "part-time", "part time", "parttime", "teilzeit", "temps partiel"): //nolint:misspell // French "temps partiel"
		return EmploymentPartTime
	case containsAny(l, "permanent", "festanstellung", "unbefristet") || hasWord(l, "cdi"):
		return EmploymentFullTime
	}
	return s
}

// workModelNegation catches "no remote", "kein Homeoffice", "pas de télétravail": onsite.
var workModelNegation = regexp.MustCompile(`(?:^|[^\p{L}])(?:no|not|kein|keine|pas de|pas du|non)\s+(?:remote|home[\s-]?office|télétravail|mobile[ns]?\s+(?:arbeiten|office))`)

// NormalizeWorkModel maps "On-site", "Hybrid", "2 Tage Homeoffice", "remote possible",
// "fully remote" etc. to one of WorkModels; anything else (including "") yields "".
// Negations come first, then partial home office (hybrid), then full remote.
func NormalizeWorkModel(s string) string {
	l := strings.ToLower(strings.TrimSpace(s))
	switch {
	case l == "":
		return ""
	case workModelNegation.MatchString(l):
		return WorkModelOnsite
	case containsAny(l, "hybrid", "home office", "homeoffice", "home-office", "mobile office", "mobiles arbeiten",
		"partially", "partly", "teilweise", "possible", "möglich", "jours", "days", "tage"):
		return WorkModelHybrid
	case containsAny(l, "remote", "télétravail"):
		return WorkModelRemote
	case containsAny(l, "onsite", "on-site", "on site", "office", "vor ort", "präsenz", "sur site"):
		return WorkModelOnsite
	}
	return ""
}

var permanentContract = strings.NewReplacer(
	"permanent contract", "permanent", "unlimited contract", "permanent", "indefinite contract", "permanent",
)

var percentRe = regexp.MustCompile(`(\d{1,3})\s*%`)

// maxPercent returns the largest "NN %" in s.
func maxPercent(s string) (int, bool) {
	best, found := 0, false
	for _, m := range percentRe.FindAllStringSubmatch(s, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && n <= 100 {
			best, found = max(best, n), true
		}
	}
	return best, found
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// hasWord reports whether lower holds word at word boundaries.
func hasWord(lower, word string) bool { return indexWord(lower, word) >= 0 }

var spaceRe = regexp.MustCompile(`\s+`)

// cleanEntry trims whitespace, list bullets and trailing punctuation.
func cleanEntry(s string) string {
	s = spaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
	s = strings.TrimLeft(s, "-•*· ")
	s = strings.TrimRight(s, ".:;,!… ")
	return strings.TrimSpace(s)
}

func trimAll(list []string) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		if s = cleanEntry(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// dedupeFold removes case-insensitive duplicates, keeping the first spelling; never nil.
func dedupeFold(list []string) []string {
	out := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, s := range list {
		key := strings.ToLower(s)
		if s == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func withoutDuplicatesOf(list, other []string) []string {
	skip := make(map[string]bool, len(other))
	for _, s := range other {
		skip[strings.ToLower(s)] = true
	}
	out := make([]string, 0, len(list))
	for _, s := range list {
		if !skip[strings.ToLower(s)] {
			out = append(out, s)
		}
	}
	return out
}

func normalizeCategories(list []string) []string {
	out := make([]string, 0, len(list))
	for _, c := range list {
		out = append(out, strings.ToUpper(strings.TrimSpace(c)))
	}
	return dedupeFold(out)
}
