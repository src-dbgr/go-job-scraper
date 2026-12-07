package maintenance

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/processor"
	"job-scraper/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// memStore is an in-memory ReprocessStore; ListJobSourceURLs applies the filter like
// the MongoDB query (newest first, then limit).
type memStore struct {
	mu      sync.Mutex
	memJobs // guarded by mu in UpdateJobFields
	sources []models.JobSource
	filters []storage.SourceFilter
}

func (m *memStore) ListJobSourceURLs(_ context.Context, f storage.SourceFilter) ([]string, error) {
	m.filters = append(m.filters, f)
	var srcs []models.JobSource
	for _, s := range m.sources {
		if (f.Source == "" || s.Source == f.Source) && !s.FetchedAt.Before(f.Since) {
			srcs = append(srcs, s)
		}
	}
	sort.SliceStable(srcs, func(i, j int) bool { return srcs[i].FetchedAt.After(srcs[j].FetchedAt) })
	if f.Limit > 0 && int64(len(srcs)) > f.Limit {
		srcs = srcs[:f.Limit]
	}
	urls := make([]string, len(srcs))
	for i, s := range srcs {
		urls[i] = s.URL
	}
	return urls, nil
}

func (m *memStore) GetJobSource(_ context.Context, url string) (*models.JobSource, error) {
	for _, s := range m.sources {
		if s.URL == url {
			s := s
			return &s, nil
		}
	}
	return nil, nil
}

func (m *memStore) GetJobByURL(_ context.Context, url string) (*models.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.URL == url {
			j := cloneJob(j)
			return &j, nil
		}
	}
	return nil, nil
}

func (m *memStore) UpdateJobFields(ctx context.Context, id primitive.ObjectID, match, set bson.D) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.memJobs.UpdateJobFields(ctx, id, match, set)
}

func (m *memStore) job(url string) models.Job {
	j, _ := m.GetJobByURL(context.Background(), url)
	return *j
}

// fakeLLM processes the source data "title=<title>" into a new job; the titles "skip",
// "fail" and "block" make it skip, fail or wait for ctx.
type fakeLLM struct {
	mu      sync.Mutex
	inputs  []models.Job
	started chan struct{}
}

func (f *fakeLLM) Process(ctx context.Context, job models.Job) (models.Job, error) {
	f.mu.Lock()
	f.inputs = append(f.inputs, job)
	f.mu.Unlock()
	title := strings.TrimPrefix(job.Description, "title=")
	switch title {
	case "skip":
		return job, &processor.SkipError{Reason: "not IT"}
	case "fail":
		return job, errors.New("LLM timeout")
	case "block":
		f.started <- struct{}{}
		<-ctx.Done()
		return job, ctx.Err()
	}
	return models.Job{
		URL:            job.URL,
		Link:           job.Link,
		Title:          title,
		Description:    "new summary",
		MustSkills:     []string{"Go"},
		OptionalSkills: []string{},
		Languages:      []string{"German"},
		JobCategories:  []string{"DEVOPS_ENGINEER"},
		EmploymentType: "full-time",
		WorkModel:      "hybrid",
		Remote:         true,
	}, nil
}

var t0 = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func storedJob(url, title string) models.Job {
	return models.Job{
		ID:             primitive.NewObjectID(),
		URL:            url,
		Link:           url + "/page",
		Title:          title,
		SourceTitle:    "old source title",
		Description:    "old summary",
		MustSkills:     []string{"Java"},
		JobCategories:  []string{"SOFTWARE_DEVELOPER"},
		EmploymentType: "part-time",
		CompanySize:    500,
		WorkModel:      "onsite",
	}
}

func source(url, data, scraper string, fetchedAt time.Time) models.JobSource {
	return models.JobSource{URL: url, Link: url + "/source-page", Source: scraper, FetchedAt: fetchedAt, Data: data}
}

// newMemStore holds jobs a..e, each with a source fetched one day after the previous;
// a and b come from jobup, the rest from jobsch.
func newMemStore(titles ...string) *memStore {
	m := &memStore{}
	for i, title := range titles {
		url := "https://example.test/job/" + string(rune('a'+i))
		scraper := "jobsch"
		if i < 2 {
			scraper = "jobup"
		}
		m.jobs = append(m.jobs, storedJob(url, "Old "+title))
		m.sources = append(m.sources, source(url, "title="+title, scraper, t0.AddDate(0, 0, i)))
	}
	return m
}

func TestReprocessOverwritesStructuredFieldsAndKeepsIdentity(t *testing.T) {
	store := newMemStore("Go Dev", "SRE")
	before := store.job("https://example.test/job/a")
	llm := &fakeLLM{}
	var out bytes.Buffer

	res, err := Reprocess(context.Background(), store, llm, ReprocessOptions{}, &out)
	require.NoError(t, err)
	assert.Equal(t, ReprocessResult{Candidates: 2, Updated: 2}, res)
	assert.Contains(t, out.String(), "2 selected, 2 updated, 0 unchanged, 0 not relevant, 0 missing, 0 failed, 0 not done")

	got := store.job("https://example.test/job/a")
	assert.Equal(t, before.ID, got.ID)
	assert.Equal(t, before.URL, got.URL)
	assert.Equal(t, before.Link, got.Link, "the stored link stays")
	assert.Equal(t, "Go Dev", got.Title)
	assert.Equal(t, "new summary", got.Description)
	assert.Equal(t, []string{"Go"}, got.MustSkills)
	assert.Equal(t, "full-time", got.EmploymentType)
	assert.Equal(t, "hybrid", got.WorkModel)
	assert.Equal(t, []string{"German"}, got.Languages)
	assert.Equal(t, 500, got.CompanySize, "an empty result value does not replace a stored one")
	assert.Equal(t, "old source title", got.SourceTitle)

	// The LLM got the stored source data and the job's identity.
	require.Len(t, llm.inputs, 2)
	for _, in := range llm.inputs {
		assert.True(t, strings.HasPrefix(in.Description, "title="), "input is the source data: %q", in.Description)
		assert.Equal(t, in.URL+"/page", in.Link)
		assert.False(t, in.ID.IsZero())
	}
}

func TestReprocessPassesFilterAndLimit(t *testing.T) {
	store := newMemStore("A", "B", "C", "D", "E")
	llm := &fakeLLM{}
	since := t0.AddDate(0, 0, 1)

	res, err := Reprocess(context.Background(), store, llm,
		ReprocessOptions{Limit: 2, Since: since, Scraper: "jobsch"}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, storage.SourceFilter{Source: "jobsch", Since: since, Limit: 2}, store.filters[0])
	assert.Equal(t, int64(2), res.Updated)
	// jobsch sources are c, d, e; the newest two are processed.
	titles := map[string]string{}
	for _, j := range store.jobs {
		titles[j.URL[len(j.URL)-1:]] = j.Title
	}
	assert.Equal(t, map[string]string{"a": "Old A", "b": "Old B", "c": "Old C", "d": "D", "e": "E"}, titles)
}

func TestReprocessCountsSkipsAndFailures(t *testing.T) {
	store := newMemStore("ok", "skip", "fail", "gone")
	store.jobs = store.jobs[:3] // "gone": source still stored, job deleted
	llm := &fakeLLM{}
	var out bytes.Buffer

	res, err := Reprocess(context.Background(), store, llm, ReprocessOptions{}, &out)
	require.ErrorIs(t, err, ErrJobsFailed)
	assert.Equal(t, ReprocessResult{Candidates: 4, Updated: 1, NotRelevant: 1, Missing: 1, Failed: 1}, res)
	assert.Equal(t, "Old skip", store.job("https://example.test/job/b").Title, "a skipped job stays")
	assert.Equal(t, "Old fail", store.job("https://example.test/job/c").Title, "a failed job stays")
}

func TestReprocessDryRunCallsNoLLM(t *testing.T) {
	store := newMemStore("A", "B", "C")
	llm := &fakeLLM{}
	var out bytes.Buffer

	res, err := Reprocess(context.Background(), store, llm, ReprocessOptions{DryRun: true, Limit: 2}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(2), res.Candidates)
	assert.Empty(t, llm.inputs)
	assert.Empty(t, store.updates)
	assert.Contains(t, out.String(), "dry run")
	assert.Contains(t, out.String(), ": 2 jobs")
}

// limitedLLM is a fakeLLM with a request limit, like the LLM processor.
type limitedLLM struct {
	*fakeLLM
	n int
}

func (l limitedLLM) Concurrency() int { return l.n }

func TestReprocessStopsOnCancelAndKeepsProgress(t *testing.T) {
	store := newMemStore("block", "A", "B", "C")
	// Newest first: C, B, A are done before block, which waits for the cancel.
	llm := &fakeLLM{started: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type result struct {
		res ReprocessResult
		err error
	}
	done := make(chan result, 1)
	var out bytes.Buffer
	go func() {
		res, err := Reprocess(ctx, store, limitedLLM{llm, 1}, ReprocessOptions{}, &out)
		done <- result{res, err}
	}()
	<-llm.started
	cancel()

	var r result
	select {
	case r = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Reprocess did not return after the cancel")
	}
	require.ErrorIs(t, r.err, context.Canceled)
	assert.Equal(t, ReprocessResult{Candidates: 4, Updated: 3, NotDone: 1}, r.res)
	assert.Equal(t, "C", store.job("https://example.test/job/d").Title, "progress before the cancel stays")
	assert.Equal(t, "Old block", store.job("https://example.test/job/a").Title)
	assert.Contains(t, out.String(), "1 not done")
}

func TestReprocessUsesProcessorConcurrency(t *testing.T) {
	store := newMemStore("A", "B", "C", "D")
	gate := make(chan struct{})
	var inFlight, peak int
	var mu sync.Mutex
	proc := concurrentProc{n: 2, fn: func() {
		mu.Lock()
		inFlight++
		peak = max(peak, inFlight)
		mu.Unlock()
		<-gate
		mu.Lock()
		inFlight--
		mu.Unlock()
	}}
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(gate)
	}()
	_, err := Reprocess(context.Background(), store, proc, ReprocessOptions{}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, 2, peak, "one worker per LLM slot")
}

type concurrentProc struct {
	n  int
	fn func()
}

func (c concurrentProc) Concurrency() int { return c.n }
func (c concurrentProc) Process(_ context.Context, job models.Job) (models.Job, error) {
	c.fn()
	job.Title = "x"
	return job, nil
}

// Every stored field of models.Job is put either in reprocessedFields or in keptFields:
// a new field must be classified on purpose.
func TestEveryJobFieldIsClassified(t *testing.T) {
	allowed := map[string]bool{}
	for _, f := range reprocessedFields {
		assert.False(t, keptFields[f], "%s is both reprocessed and kept", f)
		_, known := jobFieldIndex[f]
		assert.True(t, known, "%s in reprocessedFields is no models.Job field", f)
		allowed[f] = true
	}
	typ := reflect.TypeOf(models.Job{})
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("bson"), ",")
		if name == "-" {
			continue // never stored
		}
		assert.True(t, allowed[name] || keptFields[name],
			"models.Job.%s (%s) is neither in reprocessedFields nor in keptFields", typ.Field(i).Name, name)
	}
}

func TestReprocessAllowEmptyClearsStoredValues(t *testing.T) {
	store := newMemStore("Go Dev")
	_, err := Reprocess(context.Background(), store, &fakeLLM{}, ReprocessOptions{AllowEmpty: true}, &bytes.Buffer{})
	require.NoError(t, err)
	got := store.job("https://example.test/job/a")
	assert.Equal(t, 0, got.CompanySize)
	assert.Equal(t, "", got.SourceTitle)
	assert.Equal(t, "https://example.test/job/a/page", got.Link, "kept fields stay even so")
}

func TestReprocessChangesOnlyWritesDifferences(t *testing.T) {
	stored := storedJob("u", "Go Dev")
	result := stored
	result.ID = primitive.NilObjectID
	result.Description = "new"
	result.MustSkills = nil // empty: kept
	result.WorkModel = ""   // empty: kept
	result.IsActive = true  // a bool is never empty: written
	result.Languages = []string{}
	changes, kept := reprocessChanges(stored, result, false, true)
	var names []string
	for _, c := range changes {
		names = append(names, c.field)
	}
	assert.ElementsMatch(t, []string{"description", "isActive"}, names)
	assert.ElementsMatch(t, []string{"mustSkills", "workModel"}, kept, "languages was empty before too")
}

func TestReprocessPreviewWritesNothing(t *testing.T) {
	store := newMemStore("A", "B", "C", "D", "E", "F", "G")
	llm := &fakeLLM{}
	var out bytes.Buffer

	res, err := Reprocess(context.Background(), store, llm, ReprocessOptions{Preview: true}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(defaultPreviewLimit), res.Candidates, "a preview takes 5 jobs by default")
	assert.Equal(t, int64(defaultPreviewLimit), res.Updated)
	assert.Len(t, llm.inputs, defaultPreviewLimit, "the LLM is called")
	assert.Empty(t, store.updates, "nothing is written")
	assert.Contains(t, out.String(), `title: "Old G" -> "G"`)
	assert.Contains(t, out.String(), "mustSkills: [Java] -> [Go]")
	assert.Contains(t, out.String(), "would update (preview, nothing written)")

	_, err = Reprocess(context.Background(), store, llm, ReprocessOptions{Preview: true, Limit: 2}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, int64(2), store.filters[1].Limit)
}

func TestReprocessGivesTheLLMTheCompactSource(t *testing.T) {
	store := newMemStore("A")
	store.sources[0].Data = `{"title":"Go Dev","template_text":"<p>Go</p>","template":"<div>page</div>"}`
	llm := &fakeLLM{}
	_, _ = Reprocess(context.Background(), store, llm, ReprocessOptions{}, &bytes.Buffer{})
	require.Len(t, llm.inputs, 1)
	assert.NotContains(t, llm.inputs[0].Description, "template\":", "CompactDetail is applied")
	assert.Contains(t, llm.inputs[0].Description, "template_text")
}

func TestReprocessBoolsOnlyFromStatedValues(t *testing.T) {
	stored := storedJob("u", "Go Dev")
	stored.IsActive = true
	stored.Remote = true
	result := stored
	result.IsActive = false // the LLM's default, unless the source states it
	result.Remote = false
	result.WorkModel = ""

	changes, kept := reprocessChanges(stored, result, false, false)
	assert.Empty(t, changes)
	assert.ElementsMatch(t, []string{"isActive", "remote", "workModel"}, kept)

	// The source states is_active, the result has a work model: both are written.
	result.WorkModel = "onsite"
	changes, _ = reprocessChanges(stored, result, false, true)
	var names []string
	for _, c := range changes {
		names = append(names, c.field)
	}
	assert.ElementsMatch(t, []string{"isActive", "remote"}, names)

	// --allow-empty writes them as before.
	result.WorkModel = ""
	changes, _ = reprocessChanges(stored, result, true, false)
	names = nil
	for _, c := range changes {
		names = append(names, c.field)
	}
	assert.ElementsMatch(t, []string{"isActive", "remote", "workModel"}, names)
}

func TestHasIsActive(t *testing.T) {
	assert.True(t, hasIsActive(`{"is_active":false}`))
	assert.True(t, hasIsActive(`{"is_active":true,"title":"x"}`))
	assert.False(t, hasIsActive(`{"is_active":null}`))
	assert.False(t, hasIsActive(`{"title":"x"}`))
	assert.False(t, hasIsActive(`title=plain text`))
}

func salaryStoredJob(source string) models.Job {
	stored := storedJob("u", "Go Dev")
	stored.Salary = "CHF 100'000 - 120'000"
	stored.SalaryMin, stored.SalaryMax = 100000, 120000
	stored.SalaryCurrency, stored.SalaryPeriod, stored.SalarySource = "CHF", "year", source
	return stored
}

func changeNames(changes []fieldChange) []string {
	var names []string
	for _, c := range changes {
		names = append(names, c.field)
	}
	return names
}

var allSalaryFields = []string{"salaryMin", "salaryMax", "salaryCurrency", "salaryPeriod", "salarySource"}

func TestReprocessSalaryFieldsAsOneGroup(t *testing.T) {
	stored := salaryStoredJob("parsed")

	// Same text, no structured salary in the new result: the stored one stays, all of it.
	result := stored
	result.SalaryMin, result.SalaryMax, result.SalaryCurrency, result.SalaryPeriod, result.SalarySource = 0, 0, "", "", ""
	changes, kept := reprocessChanges(stored, result, false, true)
	assert.Empty(t, changes)
	assert.ElementsMatch(t, allSalaryFields, kept)

	// An open range from the LLM replaces the whole group, unchanged fields included;
	// the old upper bound is removed.
	result.Salary = "ab CHF 110'000"
	result.SalaryMin, result.SalaryCurrency, result.SalaryPeriod, result.SalarySource = 110000, "CHF", "year", "llm"
	changes, kept = reprocessChanges(stored, result, false, true)
	assert.Empty(t, kept)
	assert.ElementsMatch(t, append([]string{"salary"}, allSalaryFields...), changeNames(changes))
	for _, c := range changes {
		if c.field == "salaryMax" {
			assert.Equal(t, 0, c.after, "written as $unset")
		}
	}
}

func TestReprocessSalaryTextChangedClearsGroup(t *testing.T) {
	stored := salaryStoredJob("parsed")
	result := stored
	result.Salary = "nach Vereinbarung" // new text, nothing structured in it
	result.SalaryMin, result.SalaryMax, result.SalaryCurrency, result.SalaryPeriod, result.SalarySource = 0, 0, "", "", ""
	changes, kept := reprocessChanges(stored, result, false, true)
	assert.Empty(t, kept)
	assert.ElementsMatch(t, append([]string{"salary"}, allSalaryFields...), changeNames(changes))

	// Through Reprocess: all five fields are removed from the stored job.
	store := newMemStore("Go Dev")
	store.jobs[0].Salary, store.jobs[0].SalaryMin, store.jobs[0].SalarySource = "CHF 100'000", 100000, "parsed"
	store.jobs[0].SalaryMax, store.jobs[0].SalaryCurrency, store.jobs[0].SalaryPeriod = 100000, "CHF", "year"
	_, err := Reprocess(context.Background(), store, &fakeLLM{}, ReprocessOptions{}, &bytes.Buffer{})
	require.NoError(t, err)
	// fakeLLM returns no salary text: the text is kept (empty result), so is the group.
	got := store.job("https://example.test/job/a")
	assert.Equal(t, 100000, got.SalaryMin)

	store.jobs[0].Salary = "older text"
	llm := &salaryLLM{salary: "nach Vereinbarung"}
	_, err = Reprocess(context.Background(), store, llm, ReprocessOptions{}, &bytes.Buffer{})
	require.NoError(t, err)
	got = store.job("https://example.test/job/a")
	assert.Equal(t, "nach Vereinbarung", got.Salary)
	assert.Zero(t, got.SalaryMin)
	assert.Zero(t, got.SalaryMax)
	assert.Empty(t, got.SalaryCurrency+got.SalaryPeriod+got.SalarySource)
	for _, f := range allSalaryFields {
		_, present := toDoc(store.jobs[0])[f]
		assert.False(t, present, "%s is removed, not set to an empty value", f)
	}
}

func TestReprocessKeepsPortalSalary(t *testing.T) {
	stored := salaryStoredJob("source")
	result := stored
	result.Salary = "CHF 90'000"
	result.SalaryMin, result.SalaryMax, result.SalarySource = 90000, 90000, "llm"
	changes, kept := reprocessChanges(stored, result, false, true)
	assert.Equal(t, []string{"salary"}, changeNames(changes))
	assert.ElementsMatch(t, []string{"salaryMin", "salaryMax", "salarySource"}, kept)
}

// A normalize run derives a salary while reprocess waits for the LLM: the reprocess
// update must not write its group on top (an open range would leave the parsed upper
// bound behind).
func TestReprocessSalaryDoesNotMixWithConcurrentNormalize(t *testing.T) {
	store := newMemStore("Go Dev")
	store.beforeUpdate = func(m *memJobs) {
		m.beforeUpdate = nil
		j := &m.jobs[0]
		j.Salary, j.SalaryMin, j.SalaryMax = "CHF 100'000 - 120'000", 100000, 120000
		j.SalaryCurrency, j.SalaryPeriod, j.SalarySource = "CHF", "year", "parsed"
	}
	llm := &salaryLLM{salary: "ab CHF 110'000", min: 110000, source: "llm"}
	res, err := Reprocess(context.Background(), store, llm, ReprocessOptions{}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, int64(0), res.Updated)
	got := store.job("https://example.test/job/a")
	assert.Equal(t, [2]int{100000, 120000}, [2]int{got.SalaryMin, got.SalaryMax}, "the parsed range stays whole")
	assert.Equal(t, "parsed", got.SalarySource)
}

// salaryLLM is fakeLLM with a salary in its result.
type salaryLLM struct {
	fakeLLM
	salary, source string
	min            int
}

func (s *salaryLLM) Process(ctx context.Context, job models.Job) (models.Job, error) {
	out, err := s.fakeLLM.Process(ctx, job)
	out.Salary = s.salary
	if s.source != "" {
		out.SalaryMin, out.SalaryCurrency, out.SalaryPeriod, out.SalarySource = s.min, "CHF", "year", s.source
	}
	return out, err
}
