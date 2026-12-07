package services

import (
	"regexp"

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
