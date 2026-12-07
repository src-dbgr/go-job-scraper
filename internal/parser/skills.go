package parser

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxUnknownSkillWords is the longest item (in words, after filler phrases are cut off)
// kept as written when it is no known skill: names such as "Abacus ERP" or "Camunda BPM
// Platform" stay, sentences are reduced to the known skills they name.
const maxUnknownSkillWords = 4

// NormalizeSkills turns raw skill entries into canonical single skills and returns the
// spoken languages found among them separately.
//
// Each entry is split at , ; | (always). Each item then loses filler phrases such as
// "experience with" or "mindestens 3 Jahre"; it is a known skill (skillTaxonomy, also
// without a trailing version), a spoken language, a list of known skills joined by
// "or", "and", "/" (split only if every part is known), a short name kept as written,
// or a sentence reduced to the known skills it names.
func NormalizeSkills(raw []string) (skills, languages []string) {
	skills = []string{}
	for _, entry := range raw {
		s, l := normalizeSkillEntry(entry)
		skills = append(skills, s...)
		languages = append(languages, l...)
	}
	return dedupeFold(skills), languages
}

func normalizeSkillEntry(entry string) (skills, languages []string) {
	entry = cleanEntry(entry)
	if entry == "" {
		return nil, nil
	}
	if canon, ok := lookupSkill(entry); ok {
		return []string{canon}, nil
	}
	main, notes := splitParentheses(entry)
	for _, item := range listSep.Split(main, -1) {
		s, l := normalizeSkillItem(item)
		skills = append(skills, s...)
		languages = append(languages, l...)
	}
	// Parenthesised notes only contribute known skills ("Cloud (AWS, Azure)"); remarks
	// such as "(deep experience in at least one)" are dropped.
	for _, note := range notes {
		for _, item := range listSep.Split(note, -1) {
			item = stripFiller(item)
			if canon, ok := lookupSkill(item); ok {
				skills = append(skills, canon)
			} else {
				skills = append(skills, findSkills(item)...)
			}
		}
	}
	return skills, languages
}

// normalizeSkillItem handles one item of an entry split at , ; |.
func normalizeSkillItem(item string) (skills, languages []string) {
	item = stripFiller(item)
	if item == "" {
		return nil, nil
	}
	if canon, ok := lookupSkill(item); ok {
		return []string{canon}, nil
	}
	if langs, ok := languageItem(item); ok {
		return nil, langs
	}
	// "NoSQL databases like MongoDB": the category and its examples.
	if loc := exampleSep.FindStringIndex(item); loc != nil {
		s1, l1 := normalizeSkillItem(item[:loc[0]])
		s2, l2 := normalizeSkillItem(item[loc[1]:])
		return append(s1, s2...), append(l1, l2...)
	}
	// "Ruby or Go or C++", "Java/Kotlin", "Java und Deutsch": split only if every part
	// is a known skill or a language, so "SWIFT/SEPA" or "Sales & Marketing" stay whole.
	if parts := splitAlternatives(item); len(parts) > 1 {
		var ps, pl []string
		allKnown := true
		for _, part := range parts {
			part = stripFiller(part)
			if canon, ok := lookupSkill(part); ok {
				ps = append(ps, canon)
			} else if langs, ok := languageItem(part); ok {
				pl = append(pl, langs...)
			} else {
				allKnown = false
				break
			}
		}
		if allKnown {
			return ps, pl
		}
	}
	found := findSkillMatches(item)
	if wordCount(item) <= maxUnknownSkillWords {
		// A short name: reduced to its known skills only if the other words are fillers
		// ("Kubernetes knowledge"), else kept whole ("Azure DevOps", "Kafka Streams").
		if len(found) > 0 && onlyFillersBesides(item, found, skillFillerWords) {
			return canonOf(found), nil
		}
		return []string{item}, nil
	}
	return canonOf(found), nil
}

var (
	// listSep always separates items.
	listSep = regexp.MustCompile(`\s*[,;|]\s*`)
	// alternativeSep joins alternatives inside an item; see splitAlternatives.
	alternativeSep = regexp.MustCompile(`(?i)\s+(?:or|oder|ou|and|und|et|&|as well as|sowie|plus)\s+|\s*/\s*`)
	// exampleSep introduces examples: "NoSQL databases like MongoDB".
	exampleSep = regexp.MustCompile(`(?i)\s+(?:like|such as|e\.g\.|eg\.|z\.\s?b\.|wie|including|insbesondere|namely|incl\.)\s+`)
)

// fillerPatterns are cut off the start (or end) of an item, repeatedly.
var fillerPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(?:mindestens|min\.|at least|minimum)?\s*\d+\s*\+?\s*(?:-\s*\d+\s*)?(?:jahre|years?|yrs|ans)\b(?:\s+(?:of|an?|d'|de))?\s*`),
	regexp.MustCompile(`(?i)^(?:(?:sehr|very|fundierte|fundiertes|solide|vertiefte|mehrjährige|erste|gute|gutes|strong|solid|deep|good|proven|hands-on|practical|extensive|basic|advanced|in-depth|profound|bonne|bonnes|excellente?s?)\s+)*` +
		`(?:berufserfahrung|erfahrung|erfahrungen|kenntnisse|kenntnis|know-how|wissen|experience|knowledge|understanding|familiarity|expertise|proficiency|skills|connaissances?|maîtrise|expériences?)\b` +
		`(?:\s+(?:mit|in|im|von|über|with|in|of|on|using|de|du|des|en)\b|\s+d')?\s*`),
	regexp.MustCompile(`(?i)\s+(?:kenntnisse|erfahrung|experience|knowledge|skills)$`),
}

// stripFiller removes filler phrases and returns the cleaned rest.
func stripFiller(item string) string {
	item = cleanEntry(item)
	for changed := true; changed && item != ""; {
		changed = false
		for _, re := range fillerPatterns {
			if loc := re.FindStringIndex(item); loc != nil && loc[1] > loc[0] {
				item = cleanEntry(item[:loc[0]] + item[loc[1]:])
				changed = true
			}
		}
	}
	return item
}

// skillFillerWords may surround a known skill in a short item without making it a name
// of its own: "Kubernetes knowledge", "Python programming" -> the skill alone.
var skillFillerWords = wordSet(
	"experience", "knowledge", "skills", "skill", "kenntnisse", "erfahrung", "programming",
	"programmierung", "development", "entwicklung", "framework", "frameworks", "language",
	"database", "databases", "datenbank", "datenbanken", "technologies", "technology",
	"tools", "environment", "environments", "umgebung", "basics", "grundlagen", "concepts",
	"using", "with", "mit", "in", "and", "und", "of", "the", "good", "strong", "solid",
	"deep", "sehr", "gute", "fundierte", "advanced", "basic",
)

// splitAlternatives splits at "or", "and", "/" etc., keeping aliases that contain such a
// separator (CI/CD, PL/SQL, UI/UX, SAP FI/CO, R&D) whole.
func splitAlternatives(s string) []string {
	lower := strings.ToLower(s)
	if len(lower) != len(s) {
		// Lower-casing changed byte offsets (rare letters): leave the item whole.
		return []string{s}
	}
	var protected []string
	for _, alias := range separatorAliases {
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
	for _, part := range alternativeSep.Split(s, -1) {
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

// versionRe strips a trailing version: "Java 17", "Python 3.x", "HTML5", "Java 8+".
var versionRe = regexp.MustCompile(`^(.+?)[\s-]*v?\d+(?:\.(?:\d+|x))*\+?$`)

// lookupSkill finds the canonical name of a whole item, also without a trailing version.
// Case-sensitive exceptions (caseSensitiveSkills) come first: "SWIFT" is the banking
// network, "Swift" the language.
func lookupSkill(item string) (string, bool) {
	item = cleanEntry(item)
	if canon, ok := caseSensitiveSkills[item]; ok {
		return canon, true
	}
	key := strings.ToLower(item)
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

// CanonicalSkill returns the canonical name of skill and every alias (lowercase) that
// normalises to it, e.g. "golang" -> "Go", [go golang go lang go-lang]. An unknown skill
// is returned trimmed with no aliases.
func CanonicalSkill(skill string) (string, []string) {
	canon, ok := lookupSkill(skill)
	if !ok {
		return strings.TrimSpace(skill), nil
	}
	return canon, append([]string(nil), canonicalAliases[canon]...)
}

// match is a found alias in a text.
type match struct {
	start, end int
	canon      string
}

// findSkillMatches returns the known skills named inside a longer text, in order.
// Ambiguous aliases (see ambiguousSkillAliases) are not searched.
func findSkillMatches(text string) []match {
	var found []match
	lower := strings.ToLower(text)
	if len(lower) != len(text) {
		return nil
	}
	for _, alias := range scanAliases {
		found = append(found, findWord(lower, alias, skillAliases[alias])...)
	}
	return nonOverlapping(found)
}

func findSkills(text string) []string { return canonOf(findSkillMatches(text)) }

// onlyFillersBesides reports whether every word of text outside the matches is in fillers.
func onlyFillersBesides(text string, ms []match, fillers map[string]bool) bool {
	lower := strings.ToLower(text)
	var rest strings.Builder
	last := 0
	for _, m := range ms {
		rest.WriteString(lower[last:m.start])
		rest.WriteByte(' ')
		last = m.end
	}
	rest.WriteString(lower[last:])
	for _, w := range words(rest.String()) {
		if !fillers[w] {
			return false
		}
	}
	return true
}

// words splits s into lowercase words of letters and digits.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !isWordRune(r) })
}

func wordSet(ws ...string) map[string]bool {
	m := make(map[string]bool, len(ws))
	for _, w := range ws {
		m[w] = true
	}
	return m
}

// findWord finds word in lower at word boundaries.
func findWord(lower, word, canon string) []match {
	var out []match
	for from := 0; from < len(lower); {
		i := strings.Index(lower[from:], word)
		if i < 0 {
			break
		}
		start := from + i
		end := start + len(word)
		if boundaryBefore(lower, start) && boundaryAfter(lower, end) {
			out = append(out, match{start: start, end: end, canon: canon})
		}
		from = start + 1
	}
	return out
}

// indexWord returns the first index of word in lower at word boundaries, or -1.
func indexWord(lower, word string) int {
	if m := findWord(lower, word, ""); len(m) > 0 {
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

// Lookup tables built from skillTaxonomy.
var (
	// skillAliases maps every lowercase alias (and canonical name) to the canonical name.
	skillAliases = map[string]string{}
	// canonicalAliases lists, per canonical name, its lowercase aliases (sorted).
	canonicalAliases = map[string][]string{}
	// scanAliases are the aliases searched inside sentences, longest first.
	scanAliases []string
	// separatorAliases are aliases containing a separator, longest first.
	separatorAliases []string
)

func init() {
	for canon, aliases := range skillTaxonomy {
		for _, a := range append([]string{canon}, aliases...) {
			skillAliases[strings.ToLower(a)] = canon
		}
	}
	for alias, canon := range skillAliases {
		canonicalAliases[canon] = append(canonicalAliases[canon], alias)
		if !ambiguousSkillAliases[alias] && len(alias) >= 2 {
			scanAliases = append(scanAliases, alias)
		}
		if alternativeSep.MatchString(alias) || strings.Contains(alias, "&") {
			separatorAliases = append(separatorAliases, alias)
		}
	}
	for canon := range canonicalAliases {
		sort.Strings(canonicalAliases[canon])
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
