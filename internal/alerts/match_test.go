package alerts

import (
	"testing"

	"job-scraper/internal/config"
	"job-scraper/internal/models"
)

func intp(n int) *int { return &n }

// baseJob is an invented posting that the test profiles start from.
func baseJob() models.Job {
	return models.Job{
		URL:            "https://portal.example/api/job/1",
		Link:           "https://portal.example/job/1",
		Title:          "Senior Backend Engineer (Go)",
		SourceTitle:    "Senior Backend Engineer Go/Kubernetes 80-100%",
		Company:        "Beispiel Software AG",
		Location:       "Zürich",
		JobCategories:  []string{"BACKEND_DEVELOPER", "SOFTWARE_DEVELOPER"},
		MustSkills:     []string{"Go", "PostgreSQL"},
		OptionalSkills: []string{"Kubernetes", "AWS"},
		SalaryMin:      110000,
		SalaryMax:      130000,
		SalaryCurrency: "CHF",
		WorkModel:      "hybrid",
		Source:         "jobsch",

		YearsOfExperience: 5,
	}
}

func TestMatcher(t *testing.T) {
	tests := []struct {
		name    string
		profile config.AlertProfile
		job     func(*models.Job)
		want    bool
	}{
		{"category matches", config.AlertProfile{Categories: []string{"BACKEND_DEVELOPER"}}, nil, true},
		{"category lower case in job", config.AlertProfile{Categories: []string{"BACKEND_DEVELOPER"}},
			func(j *models.Job) { j.JobCategories = []string{"backend_developer"} }, true},
		{"category any of several", config.AlertProfile{Categories: []string{"DATA_ENGINEER", "SOFTWARE_DEVELOPER"}}, nil, true},
		{"category missing", config.AlertProfile{Categories: []string{"DATA_ENGINEER"}}, nil, false},
		{"must skills all present", config.AlertProfile{MustSkills: []string{"Go", "Kubernetes"}}, nil, true},
		{"must skill synonym golang", config.AlertProfile{MustSkills: []string{"golang"}}, nil, true},
		{"must skill synonym k8s from optional skills", config.AlertProfile{MustSkills: []string{"k8s", "postgres"}}, nil, true},
		{"must skill upper case", config.AlertProfile{MustSkills: []string{"GO"}}, nil, true},
		{"must skill version stripped", config.AlertProfile{MustSkills: []string{"Java 17"}},
			func(j *models.Job) { j.MustSkills = []string{"Java"} }, true},
		{"one must skill missing", config.AlertProfile{MustSkills: []string{"Go", "Rust"}}, nil, false},
		{"any skill one present", config.AlertProfile{AnySkills: []string{"Rust", "amazon web services"}}, nil, true},
		{"any skill none present", config.AlertProfile{AnySkills: []string{"Rust", "Scala"}}, nil, false},
		{"must and any skills", config.AlertProfile{MustSkills: []string{"Go"}, AnySkills: []string{"Rust"}}, nil, false},
		{"location part of a word", config.AlertProfile{Locations: []string{"zür"}}, nil, false},
		{"location not inside a longer name", config.AlertProfile{Locations: []string{"Bern"}},
			func(j *models.Job) { j.Location = "Bernex" }, false},
		{"location word in a longer location", config.AlertProfile{Locations: []string{"Bern"}},
			func(j *models.Job) { j.Location = "3018 Bern-Bümpliz" }, true},
		{"location of several words", config.AlertProfile{Locations: []string{"St. Gallen"}},
			func(j *models.Job) { j.Location = "9000 St. Gallen, Schweiz" }, true},
		{"location later occurrence is a word", config.AlertProfile{Locations: []string{"Bern"}},
			func(j *models.Job) { j.Location = "Bernex oder Bern" }, true},
		{"location decomposed umlaut (NFD)", config.AlertProfile{Locations: []string{"Zürich"}},
			func(j *models.Job) { j.Location = "Zu\u0308rich" }, true},
		{"keyword decomposed accent (NFD)", config.AlertProfile{Keywords: []string{"ingénieur"}},
			func(j *models.Job) { j.Title = "Inge\u0301nieur logiciel" }, true},
		{"location without umlaut", config.AlertProfile{Locations: []string{"Zurich"}}, nil, true},
		{"location accent fold", config.AlertProfile{Locations: []string{"geneve"}},
			func(j *models.Job) { j.Location = "Genève" }, true},
		{"location any of several", config.AlertProfile{Locations: []string{"Bern", "Zürich"}}, nil, true},
		{"location other city", config.AlertProfile{Locations: []string{"Basel"}}, nil, false},
		{"location regex characters literal", config.AlertProfile{Locations: []string{"Z.rich"}}, nil, false},
		{"location regex characters in job", config.AlertProfile{Locations: []string{"(ZH)"}},
			func(j *models.Job) { j.Location = "Winterthur (ZH)" }, true},
		{"work model hybrid", config.AlertProfile{WorkModels: []string{"hybrid", "remote"}}, nil, true},
		{"work model onsite only", config.AlertProfile{WorkModels: []string{"onsite"}}, nil, false},
		{"work model empty but remote flag", config.AlertProfile{WorkModels: []string{"remote"}},
			func(j *models.Job) { j.WorkModel = ""; j.Remote = true }, true},
		{"work model unknown", config.AlertProfile{WorkModels: []string{"onsite"}},
			func(j *models.Job) { j.WorkModel = "" }, false},
		{"salary upper bound reaches minimum", config.AlertProfile{SalaryMinCHF: 125000}, nil, true},
		{"salary below minimum", config.AlertProfile{SalaryMinCHF: 140000}, nil, false},
		{"salary lower bound only", config.AlertProfile{SalaryMinCHF: 100000},
			func(j *models.Job) { j.SalaryMax = 0 }, true},
		{"salary in EUR is not converted", config.AlertProfile{SalaryMinCHF: 100000},
			func(j *models.Job) { j.SalaryCurrency = "EUR" }, false},
		{"no salary excluded", config.AlertProfile{SalaryMinCHF: 100000},
			func(j *models.Job) {
				j.SalaryMin, j.SalaryMax, j.SalaryCurrency, j.Salary = 0, 0, "", "nach Vereinbarung"
			}, false},
		{"no salary included by flag", config.AlertProfile{SalaryMinCHF: 100000, IncludeWithoutSalary: true},
			func(j *models.Job) { j.SalaryMin, j.SalaryMax, j.SalaryCurrency = 0, 0, "" }, true},
		{"flag keeps too low salary out", config.AlertProfile{SalaryMinCHF: 140000, IncludeWithoutSalary: true}, nil, false},
		{"experience within maximum", config.AlertProfile{ExperienceMax: intp(5)}, nil, true},
		{"experience above maximum", config.AlertProfile{ExperienceMax: intp(3)}, nil, false},
		{"experience not stated passes", config.AlertProfile{ExperienceMax: intp(0)},
			func(j *models.Job) { j.YearsOfExperience = 0 }, true},
		{"keyword in title", config.AlertProfile{Keywords: []string{"senior"}}, nil, true},
		{"keyword only in source title", config.AlertProfile{Keywords: []string{"kubernetes"}}, nil, true},
		{"keyword missing", config.AlertProfile{Keywords: []string{"Lead", "Principal"}}, nil, false},
		{"scraper matches", config.AlertProfile{Scrapers: []string{"jobsch"}, Keywords: []string{"engineer"}}, nil, true},
		{"scraper other", config.AlertProfile{Scrapers: []string{"jobup"}}, nil, false},
		{"all criteria combined", config.AlertProfile{
			Scrapers: []string{"jobsch"}, Categories: []string{"BACKEND_DEVELOPER"}, MustSkills: []string{"golang"},
			AnySkills: []string{"AWS", "GCP"}, Locations: []string{"Zurich"}, WorkModels: []string{"hybrid"},
			SalaryMinCHF: 120000, ExperienceMax: intp(6), Keywords: []string{"backend"},
		}, nil, true},
		{"all criteria but one", config.AlertProfile{
			Categories: []string{"BACKEND_DEVELOPER"}, MustSkills: []string{"golang"}, Locations: []string{"Zurich"},
			WorkModels: []string{"remote"},
		}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := baseJob()
			if tt.job != nil {
				tt.job(&job)
			}
			tt.profile.Name = "test"
			if got := NewMatcher(tt.profile).Match(&job); got != tt.want {
				t.Errorf("Match = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMatcherCopiesExperienceMax(t *testing.T) {
	n := 3
	m := NewMatcher(config.AlertProfile{Name: "x", ExperienceMax: &n})
	n = 10
	job := baseJob()
	if m.Match(&job) {
		t.Error("changing the profile after NewMatcher changed the matcher")
	}
}
