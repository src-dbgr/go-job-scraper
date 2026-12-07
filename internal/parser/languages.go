package parser

import (
	"strings"
	"unicode/utf8"
)

// NormalizeLanguages maps entries of the languages field ("German C1", "Deutsch
// (fliessend)", "Englischkenntnisse", "en") to English language names; entries naming no
// known language are kept trimmed. "IT" in capitals is kept: it means IT, not Italian.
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
		if canon, ok := languageCodes[strings.ToLower(entry)]; ok && entry != "IT" {
			out = append(out, canon)
			continue
		}
		out = append(out, entry)
	}
	return dedupeFold(out)
}

// languageItem reports whether a skill item is only about spoken languages ("German
// C1", "Stilsicheres Deutsch in Wort und Schrift", "Deutsch und Englisch") and returns
// them. An item with any other word ("German labour law", "Deutsches Arbeitsrecht") is
// no language item.
func languageItem(item string) ([]string, bool) {
	ms := languageMatches(item)
	if len(ms) == 0 || !onlyFillersBesides(item, ms, languageContextWords) {
		return nil, false
	}
	return canonOf(ms), true
}

// findLanguages returns the spoken languages named in text, in order.
func findLanguages(text string) []string { return canonOf(languageMatches(text)) }

// languageMatches finds the language names of text: whole words, or a compound of a
// name and one of languageSuffixes (the match then spans the whole compound word).
func languageMatches(text string) []match {
	lower := strings.ToLower(text)
	if len(lower) != len(text) {
		return nil
	}
	var found []match
	for _, lw := range languageWords {
		for from := 0; from < len(lower); {
			i := strings.Index(lower[from:], lw.word)
			if i < 0 {
				break
			}
			start := from + i
			end := start + len(lw.word)
			from = start + 1
			if !boundaryBefore(lower, start) {
				continue
			}
			if boundaryAfter(lower, end) {
				found = append(found, match{start: start, end: end, canon: lw.canon})
				continue
			}
			for _, suffix := range languageSuffixes {
				if strings.HasPrefix(lower[end:], suffix) {
					wordEnd := end + len(suffix)
					for wordEnd < len(lower) {
						r, size := utf8.DecodeRuneInString(lower[wordEnd:])
						if !isWordRune(r) && r != '-' {
							break
						}
						wordEnd += size
					}
					found = append(found, match{start: start, end: wordEnd, canon: lw.canon})
					break
				}
			}
		}
	}
	return nonOverlapping(found)
}
