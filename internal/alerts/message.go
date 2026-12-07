package alerts

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"job-scraper/internal/models"
)

// Item is one job in an alert message.
type Item struct {
	Title     string `json:"title"`
	Company   string `json:"company,omitempty"`
	Location  string `json:"location,omitempty"`
	Salary    string `json:"salary,omitempty"` // formatted; empty if the posting states none
	WorkModel string `json:"workModel,omitempty"`
	Source    string `json:"source,omitempty"`
	Link      string `json:"link"` // public posting page, else the source URL
}

// Message is the bundled alert of one profile: the first jobs as Items, the rest
// counted in More.
type Message struct {
	Profile string
	Items   []Item
	More    int
	// Test marks a message sent by "alerts test", not by a scrape run.
	Test bool
	// urls are the URLs of all reported jobs (see IdempotencyKey).
	urls []string
}

// Total is the number of jobs the message reports.
func (m Message) Total() int { return len(m.Items) + m.More }

// BuildMessage bundles jobs for profile: at most maxItems listed, the rest counted.
func BuildMessage(profile string, jobs []models.Job, maxItems int) Message {
	if maxItems < 1 {
		maxItems = 1
	}
	msg := Message{Profile: profile}
	for i := range jobs {
		msg.urls = append(msg.urls, jobs[i].URL)
		if len(msg.Items) == maxItems {
			msg.More++
			continue
		}
		msg.Items = append(msg.Items, itemOf(&jobs[i]))
	}
	return msg
}

// IdempotencyKey is the same for the same profile, jobs and test flag: a webhook
// receiver may use it to drop a message delivered twice (a retry after a lost
// response).
func (m Message) IdempotencyKey() string {
	h := sha256.New()
	h.Write([]byte(m.Profile))
	if m.Test {
		h.Write([]byte{0, 't'})
	}
	for _, u := range m.urls {
		h.Write([]byte{0})
		h.Write([]byte(u))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

func itemOf(job *models.Job) Item {
	link := job.Link
	if link == "" {
		link = job.URL
	}
	title := job.Title
	if title == "" {
		title = job.SourceTitle
	}
	return Item{
		Title:     clip(title, 120),
		Company:   clip(job.Company, 80),
		Location:  clip(job.Location, 80),
		Salary:    FormatSalary(job),
		WorkModel: job.WorkModel,
		Source:    job.Source,
		Link:      link,
	}
}

// Title is the headline of the message, e.g. "3 new jobs for go-zurich".
func (m Message) Title() string {
	prefix := ""
	if m.Test {
		prefix = "[Test] "
	}
	switch n := m.Total(); n {
	case 0:
		return prefix + "No matching jobs for " + m.Profile
	case 1:
		return prefix + "1 new job for " + m.Profile
	default:
		return fmt.Sprintf("%s%d new jobs for %s", prefix, n, m.Profile)
	}
}

// maxTextBytes keeps the text below ntfy's message limit (4096 bytes).
const maxTextBytes = 3900

// Text is the plain-text body: per job a line with title, company, location and
// salary and a line with the link, then "and N more".
func (m Message) Text() string {
	var b strings.Builder
	if m.Test && m.Total() == 0 {
		b.WriteString("Test message: no stored job of the last days matches this profile.\n")
	}
	for _, it := range m.Items {
		line := "• " + it.Title
		var parts []string
		for _, p := range []string{it.Company, it.Location, it.Salary} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		if len(parts) > 0 {
			line += " – " + strings.Join(parts, ", ")
		}
		entry := line + "\n  " + it.Link + "\n"
		if b.Len()+len(entry) > maxTextBytes {
			m.More++ // listed items that do not fit count as more; m is a copy
			continue
		}
		b.WriteString(entry)
	}
	if m.More > 0 {
		fmt.Fprintf(&b, "… and %d more\n", m.More)
	}
	return strings.TrimRight(b.String(), "\n")
}

// FormatSalary formats the structured salary ("CHF 110'000–130'000 per year"), else
// the stated free text (clipped); empty if the posting states none.
func FormatSalary(job *models.Job) string {
	cur := job.SalaryCurrency
	if cur == "" && (job.SalaryMin > 0 || job.SalaryMax > 0) {
		cur = "?"
	}
	switch {
	case job.SalaryMin > 0 && job.SalaryMax > 0 && job.SalaryMin != job.SalaryMax:
		return fmt.Sprintf("%s %s–%s per year", cur, swissAmount(job.SalaryMin), swissAmount(job.SalaryMax))
	case job.SalaryMin > 0 && job.SalaryMax > 0:
		return fmt.Sprintf("%s %s per year", cur, swissAmount(job.SalaryMin))
	case job.SalaryMin > 0:
		return fmt.Sprintf("from %s %s per year", cur, swissAmount(job.SalaryMin))
	case job.SalaryMax > 0:
		return fmt.Sprintf("up to %s %s per year", cur, swissAmount(job.SalaryMax))
	}
	return clip(strings.TrimSpace(job.Salary), 60)
}

// swissAmount formats n with ' as thousands separator: 110000 -> 110'000.
func swissAmount(n int) string {
	s := strconv.Itoa(n)
	var out []byte
	for i := range len(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, '\'')
		}
		out = append(out, s[i])
	}
	return string(out)
}

// clip shortens s to at most n runes, marking a cut with "…", and collapses whitespace.
func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}
