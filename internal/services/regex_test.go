package services

import (
	"regexp"
	"slices"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestExactMatchPattern(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"Go", `^Go$`},
		{"C++", `^C\+\+$`},
		{"C#", `^C#$`},
		{".NET", `^\.NET$`},
		{"(a+)+$", `^\(a\+\)\+\$$`},
	}
	for _, tt := range tests {
		got := exactMatchPattern(tt.in)
		if got != tt.want {
			t.Errorf("exactMatchPattern(%q) = %q, want %q", tt.in, got, tt.want)
		}
		re := regexp.MustCompile("(?i)" + got)
		if !re.MatchString(tt.in) {
			t.Errorf("pattern %q does not match its input %q", got, tt.in)
		}
	}
	if regexp.MustCompile(exactMatchPattern(".NET")).MatchString("xNET") {
		t.Error(`".NET" pattern must not match "xNET"`)
	}
}

func TestExactMatchRegexIsCaseInsensitive(t *testing.T) {
	r := exactMatchRegex("C++")
	if r.Pattern != `^C\+\+$` || r.Options != "i" {
		t.Errorf("exactMatchRegex(%q) = %+v", "C++", r)
	}
}

func TestSkillMatchIncludesSynonyms(t *testing.T) {
	m := skillMatch("golang")
	in, ok := m[0].Value.(bson.A)
	if m[0].Key != "$in" || !ok {
		t.Fatalf("skillMatch(golang) = %+v, want $in", m)
	}
	var patterns []string
	for _, v := range in {
		patterns = append(patterns, v.(primitive.Regex).Pattern)
	}
	for _, want := range []string{"^Go$", "^golang$"} {
		if !slices.Contains(patterns, want) {
			t.Errorf("patterns %v lack %s", patterns, want)
		}
	}

	// Outside the taxonomy: the skill alone, escaped.
	m = skillMatch("Camunda BPM.*")
	if r, ok := m[0].Value.(primitive.Regex); m[0].Key != "$regex" || !ok || r.Pattern != `^Camunda BPM\.\*$` {
		t.Errorf("skillMatch(unknown) = %+v", m)
	}
}
