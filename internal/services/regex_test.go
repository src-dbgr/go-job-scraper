package services

import (
	"regexp"
	"testing"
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
