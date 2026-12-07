package jobsch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"job-scraper/internal/httpx"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompactDetail(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		dropped  bool
		wantKeys []string
	}{
		{
			name:     "template repeats template_text",
			in:       `{"title":"Go Dev","template_text":"<p>Tasks &amp; profile</p>","template":"<html><p>Tasks</p><p>Contact</p></html>","company_name":"ACME"}`,
			dropped:  true,
			wantKeys: []string{"title", "template_text", "company_name"},
		},
		{name: "no template", in: `{"title":"Go Dev","template_text":"<p>x</p>"}`},
		{name: "template_text missing", in: `{"title":"Go Dev","template":"<p>all</p>"}`},
		{name: "template_text only tags", in: `{"template_text":"<p> </p>","template":"<p>all</p>"}`},
		{name: "template_text only a script", in: `{"template_text":"<script>track()</script>","template":"<p>all</p>"}`},
		{name: "template_text only symbols", in: `{"template_text":"<p>-</p><ul><li>&nbsp;</li><li>•</li></ul>","template":"<p>all</p>"}`},
		{name: "template_text not a string", in: `{"template_text":5,"template":"<p>all</p>"}`},
		{name: "not JSON", in: `<p>plain posting</p>`},
		{name: "JSON array", in: `[1,2]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CompactDetail([]byte(tt.in))
			if !tt.dropped {
				assert.Equal(t, tt.in, string(got), "unchanged")
				return
			}
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(got, &fields))
			assert.NotContains(t, fields, "template")
			for _, k := range tt.wantKeys {
				assert.Contains(t, fields, k)
			}
			assert.Contains(t, string(got), `"<p>Tasks &amp; profile</p>"`, "HTML is not escaped")
			assert.Less(t, len(got), len(tt.in))
		})
	}
}

func TestFetchJobCompactsDescriptionAndKeepsRawSource(t *testing.T) {
	const raw = `{"title":"Go Dev","template_text":"<p>Go</p>","template":"<div><p>Go</p></div>"}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(raw))
	}))
	defer ts.Close()

	job, err := NewJobsChFetcher(httpx.New(httpx.Options{}), ts.URL+"/api/v1").FetchJob(context.Background(), "abc-1")
	require.NoError(t, err)
	assert.JSONEq(t, `{"title":"Go Dev","template_text":"<p>Go</p>"}`, job.Description, "the processor gets the compact data")
	assert.Equal(t, raw, job.SourceData, "the source data stays as fetched")
}
