package services

import (
	"job-scraper/internal/parser"
	"regexp"

	"strings"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// exactMatchPattern returns an anchored regex that matches s literally.
// User input must never reach a Mongo $regex unescaped (injection, ReDoS,
// and skills such as "C++" or ".NET" would otherwise match wrongly).
func exactMatchPattern(s string) string {
	return "^" + regexp.QuoteMeta(s) + "$"
}

// exactMatchRegex is a case-insensitive Mongo regex matching s literally.
func exactMatchRegex(s string) primitive.Regex {
	return primitive.Regex{Pattern: exactMatchPattern(s), Options: "i"}
}

// containsRegex is a case-insensitive Mongo regex matching s literally anywhere.
func containsRegex(s string) primitive.Regex {
	return primitive.Regex{Pattern: regexp.QuoteMeta(s), Options: "i"}
}

// skillMatch matches a skill list holding skill or one of its synonyms (exact,
// case-insensitive): "golang" finds "Go" in normalised jobs and "golang" in older ones.
// A skill outside the taxonomy is matched by itself alone.
func skillMatch(skill string) bson.D {
	canon, aliases := parser.CanonicalSkill(skill)
	if len(aliases) == 0 {
		return bson.D{{Key: "$regex", Value: exactMatchRegex(skill)}}
	}
	seen := map[string]bool{}
	values := bson.A{}
	for _, s := range append([]string{canon}, aliases...) {
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		values = append(values, exactMatchRegex(s))
	}
	return bson.D{{Key: "$in", Value: values}}
}
