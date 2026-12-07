package parser

import (
	"strings"
	"testing"

	"job-scraper/internal/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeSkills_RealExamples(t *testing.T) {
	// Answers of qwen3.8:27b from a real run.
	skills, langs := NormalizeSkills([]string{
		"Ruby or Golang or C++ (deep experience in at least one)",
		"Stilsicheres und fehlerfreies Deutsch in Wort und Schrift …",
		"German C1",
	})
	assert.Equal(t, []string{"Ruby", "Go", "C++"}, skills)
	assert.Equal(t, []string{"German", "German"}, langs, "deduplicated later by NormalizeLanguages")
}

func TestNormalizeSkills_Synonyms(t *testing.T) {
	cases := map[string]string{
		"golang":              "Go",
		"Golang":              "Go",
		"k8s":                 "Kubernetes",
		"js":                  "JavaScript",
		"ts":                  "TypeScript",
		"java 17":             "Java",
		"Java 8+":             "Java",
		".net core":           ".NET",
		".NET 8":              ".NET",
		"postgres":            "PostgreSQL",
		"Python 3.x":          "Python",
		"HTML5":               "HTML",
		"ReactJS":             "React",
		"node.js":             "Node.js",
		"Spring-Boot":         "Spring Boot",
		"amazon web services": "AWS",
		"Google Cloud":        "GCP",
		"ci/cd":               "CI/CD",
		"RESTful APIs":        "REST",
		"C#":                  "C#",
		"c++20":               "C++",
		"  docker.  ":         "Docker",
		"- Terraform":         "Terraform",
	}
	for in, want := range cases {
		got, langs := NormalizeSkills([]string{in})
		assert.Equal(t, []string{want}, got, in)
		assert.Empty(t, langs, in)
	}
}

func TestNormalizeSkills_SplitsCompounds(t *testing.T) {
	cases := map[string][]string{
		"Java/Kotlin":                    {"Java", "Kotlin"},
		"C/C++":                          {"C", "C++"},
		"Docker, Kubernetes; Helm":       {"Docker", "Kubernetes", "Helm"},
		"Spring Boot und Hibernate":      {"Spring Boot", "Hibernate"},
		"CI/CD pipelines with GitLab CI": {"CI/CD", "GitLab CI"},
		"PL/SQL or T-SQL":                {"PL/SQL", "T-SQL"},
		"Cloud (AWS, Azure)":             {"Cloud", "AWS", "Azure"},
		"Experience with AWS or Azure":   {"AWS", "Azure"},
		"Deep knowledge of Kubernetes and microservices in production": {"Kubernetes", "Microservices"},
		"Java, Spring, Clean Code":                                     {"Java", "Spring", "Clean Code"},
		"React Native":                                                 {"React Native"},
	}
	for in, want := range cases {
		got, _ := NormalizeSkills([]string{in})
		assert.Equal(t, want, got, in)
	}
}

func TestNormalizeSkills_UnknownEntries(t *testing.T) {
	got, langs := NormalizeSkills([]string{
		"Teamwork",
		"UX/UI",
		"Strong analytical thinking",
		"Freude an der Arbeit in einem dynamischen und agilen Umfeld mit vielen Kunden",
	})
	assert.Equal(t, []string{"Teamwork", "UX/UI", "Strong analytical thinking"}, got,
		"short labels stay as written, sentences without a known skill are dropped")
	assert.Empty(t, langs)
}

func TestNormalizeSkills_DuplicatesAndCase(t *testing.T) {
	got, _ := NormalizeSkills([]string{"Go", "golang", "GO", "kubernetes", "K8s", "Teamwork", "teamwork", "", "  "})
	assert.Equal(t, []string{"Go", "Kubernetes", "Teamwork"}, got)
}

func TestNormalizeSkills_AmbiguousWordsNotFoundInSentences(t *testing.T) {
	// "go", "rest" and "spring" are ordinary words inside a sentence.
	got, _ := NormalizeSkills([]string{"Ready to go the extra mile and rest assured in spring time"})
	assert.Empty(t, got)
}

func TestNormalizeLanguages(t *testing.T) {
	got := NormalizeLanguages([]string{
		"German C1", "Deutsch (fliessend)", "english", "Englischkenntnisse", "fr",
		"Schweizerdeutsch", "Swiss German", "Esperanto", "Italien (B2)", "IT", "langue française",
		"Hochdeutsch", "deutschsprachig",
	})
	assert.Equal(t, []string{"German", "English", "French", "Swiss German", "Esperanto", "Italian", "IT"}, got)
	assert.Equal(t, []string{}, NormalizeLanguages(nil))
}

func TestNormalizeEmploymentType(t *testing.T) {
	cases := map[string]string{
		"Full-time/Part-time (80-100%)": EmploymentFullTime,
		"80-100%":                       EmploymentFullTime,
		"60 - 80 %":                     EmploymentPartTime,
		"Teilzeit":                      EmploymentPartTime,
		"Vollzeit":                      EmploymentFullTime,
		"Full-time, Permanent":          EmploymentFullTime,
		"Festanstellung":                EmploymentFullTime,
		"Permanent contract":            EmploymentFullTime,
		"unbefristet, 100%":             EmploymentFullTime,
		"Contract":                      EmploymentContract,
		"Freelance":                     EmploymentContract,
		"befristet (12 Monate)":         EmploymentTemporary,
		"Temporary":                     EmploymentTemporary,
		"Praktikum":                     EmploymentInternship,
		"Lehrstelle":                    EmploymentInternship,
		"Apprentissage":                 EmploymentInternship,
		"CDI":                           EmploymentFullTime,
		"CDD 6 mois":                    EmploymentTemporary,
		"Internship":                    EmploymentInternship,
		"International team":            "International team",
		"part-time":                     EmploymentPartTime,
		"":                              "",
	}
	for in, want := range cases {
		assert.Equal(t, want, NormalizeEmploymentType(in), in)
	}
}

func TestNormalizeWorkModel(t *testing.T) {
	cases := map[string]string{
		"remote":            WorkModelRemote,
		"Fully remote":      WorkModelRemote,
		"hybrid":            WorkModelHybrid,
		"2 Tage Homeoffice": WorkModelHybrid,
		"On-site":           WorkModelOnsite,
		"onsite":            WorkModelOnsite,
		"vor Ort":           WorkModelOnsite,
		"":                  "",
		"flexible":          "",
	}
	for in, want := range cases {
		assert.Equal(t, want, NormalizeWorkModel(in), in)
	}
}

func TestNormalizeJob(t *testing.T) {
	job := &models.Job{
		MustSkills:     []string{"golang", "German C1", "Kubernetes"},
		OptionalSkills: []string{"k8s", "Terraform", "English"},
		Languages:      []string{"Deutsch"},
		JobCategories:  []string{"software_developer", "SOFTWARE_DEVELOPER"},
		Benefits:       nil,
		EmploymentType: "Full-time/Part-time (80-100%)",
		WorkModel:      "Hybrid",
		Remote:         true,
	}
	NormalizeJob(job)
	assert.Equal(t, []string{"Go", "Kubernetes"}, job.MustSkills)
	assert.Equal(t, []string{"Terraform"}, job.OptionalSkills, "a must skill is not repeated as optional")
	assert.Equal(t, []string{"German", "English"}, job.Languages)
	assert.Equal(t, []string{"SOFTWARE_DEVELOPER"}, job.JobCategories)
	assert.NotNil(t, job.Benefits, "lists are stored as [] instead of null")
	assert.Empty(t, job.Benefits)
	assert.Equal(t, EmploymentFullTime, job.EmploymentType)
	assert.Equal(t, WorkModelHybrid, job.WorkModel)
	assert.True(t, job.Remote, "remote keeps its meaning: remote work possible (hybrid or remote)")
}

func TestNormalizeJob_KeepsRemoteWithoutWorkModel(t *testing.T) {
	// Answers of the old prompt have no workModel: remote stays as the LLM said.
	job := &models.Job{Remote: true}
	NormalizeJob(job)
	assert.True(t, job.Remote)
	assert.Empty(t, job.WorkModel)
	for _, list := range [][]string{job.MustSkills, job.OptionalSkills, job.Languages, job.Benefits, job.JobCategories} {
		assert.NotNil(t, list)
	}
	NormalizeJob(nil) // must not panic
}

func TestNormalizeJob_AfterParse(t *testing.T) {
	job, err := NewJobParser().ParseJob([]byte(`{
		"title": "Backend Engineer",
		"mustSkills": ["Ruby or Golang or C++ (deep experience in at least one)", "German C1"],
		"optionalSkills": "postgres, js",
		"benefits": null,
		"workModel": "remote",
		"remote": false
	}`))
	require.NoError(t, err)
	NormalizeJob(job)
	assert.Equal(t, []string{"Ruby", "Go", "C++"}, job.MustSkills)
	assert.Equal(t, []string{"PostgreSQL", "JavaScript"}, job.OptionalSkills)
	assert.Equal(t, []string{"German"}, job.Languages)
	assert.Equal(t, []string{}, job.Benefits)
	assert.True(t, job.Remote)
}

func TestSkillTaxonomy_CanonicalNamesAreUnique(t *testing.T) {
	owner := map[string]string{}
	for canon, aliases := range skillTaxonomy {
		for _, a := range append([]string{canon}, aliases...) {
			key := strings.ToLower(a)
			if prev, ok := owner[key]; ok && prev != canon {
				t.Errorf("alias %q belongs to %q and %q", a, prev, canon)
			}
			owner[key] = canon
			assert.Equal(t, strings.TrimSpace(a), a)
		}
	}
	assert.GreaterOrEqual(t, len(skillTaxonomy), 60)
}

func TestSkillTaxonomy_DevWhitelistStillMatches(t *testing.T) {
	// Canonical names of whitelisted skills must still pass the Dev chart whitelist.
	allowed := map[string]bool{}
	for _, s := range models.TechSkillWhitelistNorm {
		allowed[s] = true
	}
	for _, s := range models.TechSkillWhitelistNorm {
		got, _ := NormalizeSkills([]string{s})
		require.Len(t, got, 1, s)
		assert.True(t, allowed[strings.ToLower(got[0])], "%q normalises to %q, which the whitelist drops", s, got[0])
	}
}

// Examples from the review of the first version.
func TestNormalizeSkills_ReviewExamples(t *testing.T) {
	cases := []struct {
		in        []string
		skills    []string
		languages []string
	}{
		{[]string{"Figma, Sketch, Adobe XD, InVision"}, []string{"Figma", "Sketch", "Adobe XD", "InVision"}, nil},
		{[]string{"Camunda, Abacus, OutSystems"}, []string{"Camunda", "Abacus", "OutSystems"}, nil},
		{[]string{"Erfahrung mit Camunda und BPMN"}, []string{"Camunda", "BPMN"}, nil},
		{[]string{"Java, Camunda BPM Platform"}, []string{"Java", "Camunda BPM Platform"}, nil},
		{[]string{"Kenntnisse in Abacus ERP"}, []string{"Abacus ERP"}, nil},
		{[]string{"Azure DevOps", "AWS Lambda", "Kafka Streams", "Terraform Cloud", "Docker Compose"},
			[]string{"Azure DevOps", "AWS Lambda", "Kafka Streams", "Terraform Cloud", "Docker Compose"}, nil},
		{[]string{"Azure DevOps pipelines"}, []string{"Azure DevOps pipelines"}, nil},
		{[]string{"NoSQL databases like MongoDB"}, []string{"NoSQL", "MongoDB"}, nil},
		{[]string{"SWIFT/SEPA"}, []string{"SWIFT/SEPA"}, nil},
		{[]string{"SWIFT"}, []string{"SWIFT"}, nil},
		{[]string{"Swift", "swift"}, []string{"Swift"}, nil},
		{[]string{"S/4 HANA", "SAP FI/CO", "UI/UX", "A/B Testing", "R&D"},
			[]string{"SAP S/4HANA", "SAP FI/CO", "UX/UI", "A/B Testing", "R&D"}, nil},
		{[]string{"Sales & Marketing"}, []string{"Sales & Marketing"}, nil},
		{[]string{"Java, Deutsch und Englisch"}, []string{"Java"}, []string{"German", "English"}},
		{[]string{"Deutsches Arbeitsrecht", "German labour law"}, []string{"Deutsches Arbeitsrecht", "German labour law"}, nil},
		{[]string{"Sehr gute Deutsch- und Englischkenntnisse in Wort und Schrift"}, []string{}, []string{"German", "English"}},
		{[]string{"IT"}, []string{"IT"}, nil},
		{[]string{"Oracle"}, []string{"Oracle"}, nil},
		{[]string{"mindestens 3 Jahre Erfahrung mit Kubernetes"}, []string{"Kubernetes"}, nil},
		{[]string{"5+ years of experience with Java"}, []string{"Java"}, nil},
		{[]string{"connaissance de Python"}, []string{"Python"}, nil},
		{[]string{"Kubernetes Kenntnisse"}, []string{"Kubernetes"}, nil},
		{[]string{"Wissenschaftliches Arbeiten"}, []string{"Wissenschaftliches Arbeiten"}, nil},
	}
	for _, tc := range cases {
		skills, langs := NormalizeSkills(tc.in)
		if tc.skills == nil {
			tc.skills = []string{}
		}
		assert.Equal(t, tc.skills, skills, "%q", tc.in)
		assert.Equal(t, tc.languages, langs, "%q", tc.in)
	}
}

func TestCanonicalSkill(t *testing.T) {
	canon, aliases := CanonicalSkill("golang")
	assert.Equal(t, "Go", canon)
	assert.Contains(t, aliases, "go")
	assert.Contains(t, aliases, "golang")
	canon, aliases = CanonicalSkill(" Camunda BPM ")
	assert.Equal(t, "Camunda BPM", canon)
	assert.Nil(t, aliases)
}
