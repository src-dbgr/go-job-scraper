package parser

import (
	"job-scraper/internal/models"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Employment types and work models stored after NormalizeJob. Values the rules do not
// recognise are kept as the LLM wrote them, so no information is lost.
const (
	EmploymentFullTime   = "full-time"
	EmploymentPartTime   = "part-time"
	EmploymentContract   = "contract"
	EmploymentInternship = "internship"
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

// maxUnknownSkillWords is the longest entry (in words) kept as a skill when it names no
// known skill: short labels such as "Clean Code" stay, sentences are dropped.
const maxUnknownSkillWords = 4

// maxUnknownPartWords is the same limit for a part of a compound entry ("Java, Spring,
// Clean Code") that also names known skills.
const maxUnknownPartWords = 2

// NormalizeJob cleans up an LLM result independently of the model and prompt: skills
// are split into single canonical names (see skillTaxonomy), spoken languages move from
// the skill lists to Languages, duplicates are removed (case-insensitive; a must skill
// is not repeated as optional), employment type and work model are mapped to their
// canonical values and list fields are never nil. Remote is true only for a fully
// remote job once the work model is known.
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
		job.Remote = wm == WorkModelRemote
	}
}

// NormalizeSkills turns raw skill entries into canonical single skills and returns the
// spoken languages found among them separately.
func NormalizeSkills(raw []string) (skills, languages []string) {
	skills = []string{}
	for _, entry := range raw {
		entry = cleanEntry(entry)
		if entry == "" {
			continue
		}
		if canon, ok := lookupSkill(entry); ok {
			skills = append(skills, canon)
			continue
		}
		if langs := findLanguages(entry); len(langs) > 0 && len(findSkills(entry)) == 0 {
			languages = append(languages, langs...)
			continue
		}
		skills = append(skills, splitSkillEntry(entry)...)
	}
	return dedupeFold(skills), languages
}

// NormalizeLanguages maps language entries ("German C1", "Deutsch (fliessend)", "en")
// to English language names; entries naming no known language are kept trimmed.
func NormalizeLanguages(raw []string) []string {
	out := []string{}
	for _, entry := range raw {
		entry = cleanEntry(entry)
		if entry == "" {
			continue
		}
		if langs := findLanguages(entry); len(langs) > 0 {
			out = append(out, langs...)
			continue
		}
		if canon, ok := languageCodes[strings.ToLower(entry)]; ok {
			out = append(out, canon)
			continue
		}
		out = append(out, entry)
	}
	return dedupeFold(out)
}

// NormalizeEmploymentType maps free text such as "Full-time/Part-time (80-100%)",
// "Vollzeit", "Festanstellung" or "Praktikum" to one of EmploymentTypes. A workload range
// counts by its upper bound (100 % = full-time). Unrecognised text is returned trimmed.
func NormalizeEmploymentType(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// A permanent contract is a permanent job, not contract work.
	l := permanentContract.Replace(strings.ToLower(s))
	switch {
	case containsAny(l, "internship", "praktik", "stagiaire", "trainee"):
		return EmploymentInternship
	case containsAny(l, "contract", "freelance", "freiberuf", "mandat", "self-employed"):
		return EmploymentContract
	case !strings.Contains(l, "unbefristet") && containsAny(l, "temporary", "befristet", "temporär", "temporaer", "interim", "temps limité", "cdd"):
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
	case containsAny(l, "permanent", "festanstellung", "unbefristet", "cdi"):
		return EmploymentFullTime
	}
	return s
}

// NormalizeWorkModel maps "On-site", "Hybrid (2 Tage Homeoffice)", "fully remote" etc. to
// one of WorkModels; anything else (including "") yields "".
func NormalizeWorkModel(s string) string {
	l := strings.ToLower(strings.TrimSpace(s))
	switch {
	case l == "":
		return ""
	case containsAny(l, "hybrid", "home office", "homeoffice", "home-office"):
		// "2 Tage Homeoffice": partly at home, partly in the office.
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

// splitSkillEntry handles an entry that is no known skill as a whole: a compound ("Ruby
// or Golang or C++ (deep experience in at least one)", "Java/Kotlin") or a sentence.
func splitSkillEntry(entry string) []string {
	main, notes := splitParentheses(entry)
	parts := splitCompound(main)

	var known, unknown []string
	for _, part := range parts {
		if canon, ok := lookupSkill(part); ok {
			known = append(known, canon)
			continue
		}
		if found := findSkills(part); len(found) > 0 {
			known = append(known, found...)
			continue
		}
		if part != "" {
			unknown = append(unknown, part)
		}
	}
	// Parenthesised notes only contribute known skills ("Cloud (AWS, Azure)").
	for _, note := range notes {
		for _, part := range splitCompound(note) {
			if canon, ok := lookupSkill(part); ok {
				known = append(known, canon)
			} else {
				known = append(known, findSkills(part)...)
			}
		}
	}

	if len(known) == 0 {
		// Nothing recognised: keep a short label as written, drop a sentence.
		if main = cleanEntry(main); main != "" && wordCount(main) <= maxUnknownSkillWords {
			return []string{main}
		}
		return nil
	}
	for _, part := range unknown {
		if wordCount(part) <= maxUnknownPartWords {
			known = append(known, part)
		}
	}
	return known
}

var compoundSep = regexp.MustCompile(`(?i)\s*[,;|]\s*|\s+(?:or|oder|ou|and|und|et|&|as well as|sowie|plus)\s+|\s*/\s*`)

// splitCompound splits on , ; | / and list words, keeping aliases that contain a
// separator themselves (CI/CD, PL/SQL, TCP/IP) whole.
func splitCompound(s string) []string {
	lower := strings.ToLower(s)
	var protected []string
	if len(lower) != len(s) {
		// Lower-casing changed byte offsets (rare letters); split without protection.
		lower = ""
	}
	for _, alias := range separatorAliases {
		if lower == "" {
			break
		}
		for {
			i := indexWord(lower, alias)
			if i < 0 {
				break
			}
			ph := "\x00" + strconv.Itoa(len(protected)) + "\x00"
			protected = append(protected, s[i:i+len(alias)])
			s = s[:i] + ph + s[i+len(alias):]
			lower = lower[:i] + ph + lower[i+len(alias):]
		}
	}
	var out []string
	for _, part := range compoundSep.Split(s, -1) {
		for i, p := range protected {
			part = strings.ReplaceAll(part, "\x00"+strconv.Itoa(i)+"\x00", p)
		}
		if part = cleanEntry(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// splitParentheses returns s without (...) and [...] groups, and the groups' contents.
func splitParentheses(s string) (string, []string) {
	var main strings.Builder
	var notes []string
	var note strings.Builder
	depth := 0
	for _, r := range s {
		switch {
		case r == '(' || r == '[':
			if depth == 0 {
				note.Reset()
			} else {
				note.WriteRune(r)
			}
			depth++
		case (r == ')' || r == ']') && depth > 0:
			depth--
			if depth == 0 {
				notes = append(notes, note.String())
			} else {
				note.WriteRune(r)
			}
		case depth > 0:
			note.WriteRune(r)
		default:
			main.WriteRune(r)
		}
	}
	if depth > 0 {
		notes = append(notes, note.String())
	}
	return main.String(), notes
}

var (
	spaceRe = regexp.MustCompile(`\s+`)
	// versionRe strips a trailing version: "Java 17", "Python 3.x", "HTML5", "Java 8+".
	versionRe = regexp.MustCompile(`^(.+?)[\s-]*v?\d+(?:\.(?:\d+|x))*\+?$`)
)

// cleanEntry trims whitespace, list bullets and trailing punctuation.
func cleanEntry(s string) string {
	s = spaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
	s = strings.TrimLeft(s, "-•*· ")
	s = strings.TrimRight(s, ".:;,!… ")
	return strings.TrimSpace(s)
}

// lookupSkill finds the canonical name of a whole entry, also without a trailing version.
func lookupSkill(entry string) (string, bool) {
	key := strings.ToLower(cleanEntry(entry))
	if canon, ok := skillAliases[key]; ok {
		return canon, true
	}
	if m := versionRe.FindStringSubmatch(key); m != nil {
		if canon, ok := skillAliases[strings.TrimSpace(m[1])]; ok {
			return canon, true
		}
	}
	return "", false
}

// match is a found alias in a text.
type match struct {
	start, end int
	canon      string
}

// findSkills returns the known skills named inside a longer text, in order. Ambiguous
// aliases (see ambiguousSkillAliases) are not searched.
func findSkills(text string) []string {
	var found []match
	lower := strings.ToLower(text)
	for _, alias := range scanAliases {
		found = append(found, findWord(lower, alias, skillAliases[alias], false)...)
	}
	return canonOf(nonOverlapping(found))
}

// findLanguages returns the spoken languages named in text, in order.
func findLanguages(text string) []string {
	var found []match
	lower := strings.ToLower(text)
	for _, lw := range languageWords {
		found = append(found, findWord(lower, lw.word, lw.canon, lw.prefix)...)
	}
	return canonOf(nonOverlapping(found))
}

// findWord finds word in lower at word boundaries; with prefix the end may run on into a
// compound word.
func findWord(lower, word, canon string, prefix bool) []match {
	var out []match
	for from := 0; from < len(lower); {
		i := strings.Index(lower[from:], word)
		if i < 0 {
			break
		}
		start := from + i
		end := start + len(word)
		if boundaryBefore(lower, start) && (prefix || boundaryAfter(lower, end)) {
			out = append(out, match{start: start, end: end, canon: canon})
		}
		from = start + 1
	}
	return out
}

// indexWord returns the first index of word in lower at word boundaries, or -1.
func indexWord(lower, word string) int {
	if m := findWord(lower, word, "", false); len(m) > 0 {
		return m[0].start
	}
	return -1
}

func boundaryBefore(s string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	return !isWordRune(r)
}

func boundaryAfter(s string, i int) bool {
	if i >= len(s) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return !isWordRune(r) && r != '+' && r != '#'
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

// nonOverlapping keeps, left to right, the longest match at each position.
func nonOverlapping(ms []match) []match {
	sort.Slice(ms, func(i, j int) bool {
		if ms[i].start != ms[j].start {
			return ms[i].start < ms[j].start
		}
		return ms[i].end > ms[j].end
	})
	var out []match
	end := -1
	for _, m := range ms {
		if m.start >= end {
			out = append(out, m)
			end = m.end
		}
	}
	return out
}

func canonOf(ms []match) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.canon)
	}
	return out
}

func wordCount(s string) int { return len(strings.Fields(s)) }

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

// Lookup tables built from skillTaxonomy.
var (
	// skillAliases maps every lowercase alias (and canonical name) to the canonical name.
	skillAliases = map[string]string{}
	// scanAliases are the aliases searched inside sentences, longest first.
	scanAliases []string
	// separatorAliases are aliases containing a compound separator, longest first.
	separatorAliases []string
)

func init() {
	for canon, aliases := range skillTaxonomy {
		for _, a := range append([]string{canon}, aliases...) {
			skillAliases[strings.ToLower(a)] = canon
		}
	}
	for alias := range skillAliases {
		if !ambiguousSkillAliases[alias] && len(alias) >= 2 {
			scanAliases = append(scanAliases, alias)
		}
		if compoundSep.MatchString(alias) {
			separatorAliases = append(separatorAliases, alias)
		}
	}
	byLength := func(list []string) {
		sort.Slice(list, func(i, j int) bool {
			if len(list[i]) != len(list[j]) {
				return len(list[i]) > len(list[j])
			}
			return list[i] < list[j]
		})
	}
	byLength(scanAliases)
	byLength(separatorAliases)
}
