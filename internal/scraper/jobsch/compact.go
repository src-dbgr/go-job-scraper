package jobsch

import (
	"bytes"
	"encoding/json"
	"strings"

	"golang.org/x/net/html"
)

// CompactDetail drops the redundant parts of a JobCloud job detail response before it
// is processed and stored as the job's source data. Today that is "template", the whole
// posting page as HTML: it repeats template_lead_text and template_text (which the LLM
// input is built from) plus the contact block, and is often the largest field. It is
// only dropped if template_text has visible text, because the LLM input falls back to
// it otherwise. Anything that is not a JSON object, or has nothing to drop, is returned
// unchanged.
func CompactDetail(body []byte) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return body
	}
	if _, ok := fields["template"]; !ok {
		return body
	}
	var text string
	if raw, ok := fields["template_text"]; !ok || json.Unmarshal(raw, &text) != nil || !hasVisibleText(text) {
		return body
	}
	delete(fields, "template")

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // keep <p> as is: escaped HTML would be up to six times longer
	if err := enc.Encode(fields); err != nil {
		return body
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// hasVisibleText reports whether the HTML fragment s contains text outside of tags,
// not counting script and style content (which the LLM input drops as well).
func hasVisibleText(s string) bool {
	z := html.NewTokenizer(strings.NewReader(s))
	hidden := 0
	for {
		switch z.Next() {
		case html.ErrorToken:
			return false
		case html.StartTagToken:
			if name, _ := z.TagName(); invisibleElements[string(name)] {
				hidden++
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); invisibleElements[string(name)] && hidden > 0 {
				hidden--
			}
		case html.TextToken:
			if hidden == 0 && strings.TrimSpace(string(z.Text())) != "" {
				return true
			}
		}
	}
}

// invisibleElements hold no posting text.
var invisibleElements = map[string]bool{"script": true, "style": true, "noscript": true, "template": true, "head": true}
