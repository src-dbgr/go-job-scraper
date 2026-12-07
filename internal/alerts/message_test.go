package alerts

import (
	"fmt"
	"strings"
	"testing"

	"job-scraper/internal/models"
)

// jobsN returns n invented jobs.
func jobsN(n int) []models.Job {
	jobs := make([]models.Job, n)
	for i := range jobs {
		jobs[i] = baseJob()
		jobs[i].URL = fmt.Sprintf("https://portal.example/api/job/%d", i)
		jobs[i].Link = fmt.Sprintf("https://portal.example/job/%d", i)
		jobs[i].Title = fmt.Sprintf("Engineer %d", i)
	}
	return jobs
}

func TestBuildMessageBundlesAndCountsTheRest(t *testing.T) {
	msg := BuildMessage("go-zurich", jobsN(13), 10)
	if len(msg.Items) != 10 || msg.More != 3 || msg.Total() != 13 {
		t.Fatalf("items %d, more %d, total %d; want 10, 3, 13", len(msg.Items), msg.More, msg.Total())
	}
	if got := msg.Title(); got != "13 new jobs for go-zurich" {
		t.Errorf("title = %q", got)
	}
	text := msg.Text()
	if !strings.HasSuffix(text, "… and 3 more") {
		t.Errorf("text does not end with the rest count:\n%s", text)
	}
	if !strings.Contains(text, "• Engineer 0 – Beispiel Software AG, Zürich, CHF 110'000–130'000 per year\n  https://portal.example/job/0") {
		t.Errorf("first entry not as expected:\n%s", text)
	}
	if strings.Contains(text, "Engineer 10") {
		t.Errorf("job 11 listed although max is 10:\n%s", text)
	}
}

func TestBuildMessageSingleJob(t *testing.T) {
	jobs := jobsN(1)
	jobs[0].Link = "" // falls back to the source URL
	jobs[0].SalaryMin, jobs[0].SalaryMax, jobs[0].SalaryCurrency, jobs[0].Salary = 0, 0, "", ""
	msg := BuildMessage("p", jobs, 10)
	if msg.Title() != "1 new job for p" || msg.More != 0 {
		t.Errorf("title %q, more %d", msg.Title(), msg.More)
	}
	if got := msg.Text(); got != "• Engineer 0 – Beispiel Software AG, Zürich\n  https://portal.example/api/job/0" {
		t.Errorf("text = %q", got)
	}
}

func TestTextStaysBelowNtfyLimit(t *testing.T) {
	jobs := jobsN(50)
	for i := range jobs {
		jobs[i].Title = strings.Repeat("Sehr langer Stellentitel ", 10)
	}
	msg := BuildMessage("p", jobs, 50)
	text := msg.Text()
	if len(text) > 4096 {
		t.Fatalf("text has %d bytes, more than ntfy takes", len(text))
	}
	if !strings.Contains(text, "more") {
		t.Errorf("cut entries are not counted:\n%s", text)
	}
}

func TestIdempotencyKeyDependsOnProfileAndJobs(t *testing.T) {
	a := BuildMessage("p", jobsN(3), 10).IdempotencyKey()
	if a != BuildMessage("p", jobsN(3), 2).IdempotencyKey() {
		t.Error("same jobs, other max: key changed")
	}
	if a == BuildMessage("q", jobsN(3), 10).IdempotencyKey() || a == BuildMessage("p", jobsN(2), 10).IdempotencyKey() {
		t.Error("other profile or jobs: same key")
	}
	test := BuildMessage("p", jobsN(3), 10)
	test.Test = true
	if a == test.IdempotencyKey() {
		t.Error("test message: same key as the real one")
	}
}

func TestFormatSalary(t *testing.T) {
	tests := []struct {
		min, max int
		cur, raw string
		want     string
	}{
		{110000, 130000, "CHF", "", "CHF 110'000–130'000 per year"},
		{95000, 95000, "CHF", "", "CHF 95'000 per year"},
		{80000, 0, "EUR", "", "from EUR 80'000 per year"},
		{0, 1200000, "CHF", "", "up to CHF 1'200'000 per year"},
		{0, 0, "", "  nach   Vereinbarung ", "nach Vereinbarung"},
		{0, 0, "", "", ""},
	}
	for _, tt := range tests {
		job := models.Job{SalaryMin: tt.min, SalaryMax: tt.max, SalaryCurrency: tt.cur, Salary: tt.raw}
		if got := FormatSalary(&job); got != tt.want {
			t.Errorf("FormatSalary(%d, %d, %q, %q) = %q, want %q", tt.min, tt.max, tt.cur, tt.raw, got, tt.want)
		}
	}
}

func TestTestMessageWithoutMatches(t *testing.T) {
	msg := BuildMessage("p", nil, 10)
	msg.Test = true
	if msg.Title() != "[Test] No matching jobs for p" || !strings.Contains(msg.Text(), "no stored job") {
		t.Errorf("title %q, text %q", msg.Title(), msg.Text())
	}
}
