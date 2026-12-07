package parser

import (
	"testing"
	"time"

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
