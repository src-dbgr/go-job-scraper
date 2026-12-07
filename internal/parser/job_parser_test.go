package parser

import (
	"bytes"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseJob_KeepsJobWithMissingOrUnknownDates(t *testing.T) {
	cases := map[string]string{
		"empty":         `{"title":"Go Dev","postingDate":"","expirationDate":""}`,
		"not specified": `{"title":"Go Dev","postingDate":"Not specified","expirationDate":"Not specified"}`,
		"null":          `{"title":"Go Dev","postingDate":null,"expirationDate":null}`,
		"missing":       `{"title":"Go Dev"}`,
		"garbage":       `{"title":"Go Dev","postingDate":"last week","expirationDate":42}`,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			job, err := NewJobParser().ParseJob([]byte(input))
			require.NoError(t, err)
			assert.Equal(t, "Go Dev", job.Title)
			assert.True(t, job.PostingDate.IsZero())
			assert.True(t, job.ExpirationDate.IsZero())
		})
	}
}

func TestParseJob_DateLayouts(t *testing.T) {
	want := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	for _, s := range []string{"2026-11-03", "2026-11-03T00:00:00Z", "2026-11-03T00:00:00", "03.11.2026", "2026-11-03 00:00:00"} {
		job, err := NewJobParser().ParseJob([]byte(`{"title":"x","postingDate":"` + s + `"}`))
		require.NoError(t, err, s)
		assert.True(t, want.Equal(job.PostingDate), "%s -> %v", s, job.PostingDate)
	}
}

func TestParseJob_ToleratesWrongTypes(t *testing.T) {
	input := `{
		"title": "Data Engineer",
		"company": "ACME",
		"isActive": "yes",
		"remote": "Ja",
		"mustSkills": "Go, SQL",
		"optionalSkills": [{"name":"Kafka"}, "Docker", 3],
		"jobCategories": "DATA_ENGINEER",
		"languages": null,
		"benefits": ["Gym"],
		"yearsOfExperience": "3+ years",
		"companySize": "1'000-5'000",
		"salary": {"min": 100000, "max": 120000},
		"employmentType": ["Full-time", "Permanent"],
		"educationLevel": 5
	}`
	job, err := NewJobParser().ParseJob([]byte(input))
	require.NoError(t, err)
	assert.Equal(t, "Data Engineer", job.Title)
	assert.True(t, job.IsActive)
	assert.True(t, job.Remote)
	assert.Equal(t, []string{"Go", "SQL"}, job.MustSkills)
	assert.Equal(t, []string{"Kafka", "Docker", "3"}, job.OptionalSkills)
	assert.Equal(t, []string{"DATA_ENGINEER"}, job.JobCategories)
	assert.Nil(t, job.Languages)
	assert.Equal(t, []string{"Gym"}, job.Benefits)
	assert.Equal(t, 3, job.YearsOfExperience)
	assert.Equal(t, 1000, job.CompanySize)
	assert.Equal(t, `{"min":100000,"max":120000}`, job.Salary)
	assert.Equal(t, "Full-time, Permanent", job.EmploymentType)
	assert.Equal(t, "5", job.EducationLevel)
}

func TestParseJob_RejectsInvalidJSON(t *testing.T) {
	_, err := NewJobParser().ParseJob([]byte(`not json`))
	assert.Error(t, err)
	_, err = NewJobParser().ParseJob([]byte(`["array"]`))
	assert.Error(t, err)
}

func TestParseJob_PlaceholdersBecomeEmpty(t *testing.T) {
	job, err := NewJobParser().ParseJob([]byte(`{
		"title": "Not specified", "company": "N/A", "location": "-",
		"employmentType": "unknown", "salary": "none", "educationLevel": "Not Specified"
	}`))
	require.NoError(t, err)
	assert.Empty(t, job.Title)
	assert.Empty(t, job.Company)
	assert.Empty(t, job.Location)
	assert.Empty(t, job.EmploymentType)
	assert.Empty(t, job.Salary)
	assert.Empty(t, job.EducationLevel)
}

func TestParseJob_ListsFromObjectsMapsAndStrings(t *testing.T) {
	var buf bytes.Buffer
	oldLogger := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = oldLogger })

	job, err := NewJobParser().ParseJob([]byte(`{
		"title": "Dev",
		"languages": [{"language": "German", "level": "C1"}, {"level": "B2", "code": "en"}],
		"mustSkills": [{"skill": "Go", "years": 3}, {"years": 2}, ["nested"]],
		"optionalSkills": {"Kafka": "nice", "Docker": true},
		"benefits": "Bonus (cash, shares), Gym, [a, b] Lunch"
	}`))
	require.NoError(t, err)
	assert.Equal(t, []string{"German", "en"}, job.Languages, "known key, else first string value by key")
	assert.Equal(t, []string{"Go"}, job.MustSkills)
	assert.Equal(t, []string{"Docker", "Kafka"}, job.OptionalSkills, "map: its keys, sorted")
	assert.Equal(t, []string{"Bonus (cash, shares)", "Gym", "[a, b] Lunch"}, job.Benefits)

	logged := buf.String()
	assert.Contains(t, logged, `"field":"mustSkills"`)
	assert.Contains(t, logged, `{\"years\":2}`)
	assert.Contains(t, logged, `[\"nested\"]`)
}

func TestParseJob_IntegersOnlyFromLeadingNumberOrRange(t *testing.T) {
	cases := map[string]int{
		`3`:                                    3,
		`"3"`:                                  3,
		`"3+ years"`:                           3,
		`"ca. 200 Mitarbeitende"`:              200,
		`"10'000+"`:                            10000,
		`"1,000-5,000"`:                        1000, // range: the lower bound is kept on purpose
		`"5-10 years"`:                         5,    // range: the lower bound is kept on purpose
		`"5 bis 10 Jahre"`:                     5,
		`"3.5 years"`:                          3,
		`"Seit 1995, rund 200 Mitarbeitende"`:  0, // two numbers: ambiguous, not 1995
		`"3 000"`:                              0, // a space is no thousands separator
		`"mindestens drei Jahre Erfahrung, 5"`: 0,
		`"Not specified"`:                      0,
		`"many"`:                               0,
		`true`:                                 0,
	}
	for input, want := range cases {
		job, err := NewJobParser().ParseJob([]byte(`{"title":"x","companySize":` + input + `}`))
		require.NoError(t, err)
		assert.Equal(t, want, job.CompanySize, input)
	}
}

func TestParseJob_ActiveWords(t *testing.T) {
	for _, s := range []string{"active", "Aktiv", "actif", "yes"} {
		job, err := NewJobParser().ParseJob([]byte(`{"title":"x","isActive":"` + s + `"}`))
		require.NoError(t, err)
		assert.True(t, job.IsActive, s)
	}
	job, err := NewJobParser().ParseJob([]byte(`{"title":"x","isActive":"inactive"}`))
	require.NoError(t, err)
	assert.False(t, job.IsActive)
}
