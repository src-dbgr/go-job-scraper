package maintenance

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"job-scraper/internal/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// memJobs is an in-memory NormalizeStore and ReprocessStore job side. It hands out
// copies, as a database would.
type memJobs struct {
	jobs    []models.Job
	updates map[primitive.ObjectID]bson.D
	failFor primitive.ObjectID // UpdateJobFields fails for this job
	// beforeUpdate runs at the start of UpdateJobFields, e.g. to change a job meanwhile.
	beforeUpdate func(m *memJobs)
}

func (m *memJobs) ForEachJob(ctx context.Context, limit int64, _ []string, fn func(models.Job) error) error {
	for i, j := range m.jobs {
		if limit > 0 && int64(i) >= limit {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(cloneJob(j)); err != nil {
			return err
		}
	}
	return nil
}

func (m *memJobs) UpdateJobFields(_ context.Context, id primitive.ObjectID, match, set bson.D) (bool, error) {
	if m.beforeUpdate != nil {
		m.beforeUpdate(m)
	}
	if id == m.failFor {
		return false, errors.New("write conflict")
	}
	for i := range m.jobs {
		if m.jobs[i].ID != id || !matches(m.jobs[i], match) {
			continue
		}
		if m.updates == nil {
			m.updates = map[primitive.ObjectID]bson.D{}
		}
		m.updates[id] = append(m.updates[id], set...)
		applySet(&m.jobs[i], set)
		return true, nil
	}
	return false, nil
}

// matches evaluates match on job like MongoDB for the conditions Normalize uses:
// equality and {$in: [...]}.
func matches(job models.Job, match bson.D) bool {
	doc := toDoc(job)
	for _, e := range match {
		got := doc[e.Key]
		if cond, ok := e.Value.(bson.D); ok && len(cond) == 1 && cond[0].Key == "$in" {
			found := false
			for _, want := range cond[0].Value.(bson.A) {
				found = found || sameBSON(got, want)
			}
			if !found {
				return false
			}
			continue
		}
		if !sameBSON(got, e.Value) {
			return false
		}
	}
	return true
}

// toDoc returns job as a stored document.
func toDoc(job models.Job) bson.M {
	raw, err := bson.Marshal(job)
	if err != nil {
		panic(err)
	}
	var doc bson.M
	if err := bson.Unmarshal(raw, &doc); err != nil {
		panic(err)
	}
	return doc
}

// sameBSON compares a stored value with a Go value by their BSON form.
func sameBSON(stored, want any) bool {
	return reflect.DeepEqual(toDoc2(stored), toDoc2(want))
}

func toDoc2(v any) any {
	raw, err := bson.Marshal(bson.M{"v": v})
	if err != nil {
		panic(err)
	}
	var doc bson.M
	if err := bson.Unmarshal(raw, &doc); err != nil {
		panic(err)
	}
	return doc["v"]
}

// applySet writes set into job through BSON, like $set on the stored document.
func applySet(job *models.Job, set bson.D) {
	doc := toDoc(*job)
	for _, e := range set {
		if e.Value == nil {
			delete(doc, e.Key) // $unset
			continue
		}
		doc[e.Key] = e.Value
	}
	raw, err := bson.Marshal(doc)
	if err != nil {
		panic(err)
	}
	var out models.Job
	if err := bson.Unmarshal(raw, &out); err != nil {
		panic(err)
	}
	*job = out
}

func cloneJob(j models.Job) models.Job {
	j.MustSkills = slices.Clone(j.MustSkills)
	j.OptionalSkills = slices.Clone(j.OptionalSkills)
	j.Languages = slices.Clone(j.Languages)
	j.Benefits = slices.Clone(j.Benefits)
	j.JobCategories = slices.Clone(j.JobCategories)
	return j
}

func oldJob() models.Job {
	return models.Job{
		ID:             primitive.NewObjectID(),
		URL:            "https://example.test/job/old-1",
		Title:          "Backend Dev",
		Description:    "kept",
		MustSkills:     []string{"golang", "Java/Kotlin", "Deutsch"},
		OptionalSkills: []string{"GO", "k8s"},
		Languages:      []string{"English"},
		Benefits:       []string{" Gym ", "gym"},
		JobCategories:  []string{"SOFTWARE_DEVELOPER"},
		EmploymentType: "Vollzeit",
		WorkModel:      "",
		Remote:         true,
		CompanySize:    42,
	}
}

func cleanJob() models.Job {
	return models.Job{
		ID:             primitive.NewObjectID(),
		URL:            "https://example.test/job/clean-1",
		Title:          "Ops",
		MustSkills:     []string{"Go"},
		Languages:      nil, // nil and [] count as equal: no rewrite only for that
		Benefits:       []string{},
		EmploymentType: "full-time",
	}
}

func setKeys(set bson.D) []string {
	keys := make([]string, 0, len(set))
	for _, e := range set {
		keys = append(keys, e.Key)
	}
	return keys
}

func TestNormalizeWritesOnlyChangedAllowedFields(t *testing.T) {
	old, clean := oldJob(), cleanJob()
	store := &memJobs{jobs: []models.Job{old, clean}}
	var out bytes.Buffer

	res, err := Normalize(context.Background(), store, NormalizeOptions{Examples: 5}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(2), res.Scanned)
	assert.Equal(t, int64(1), res.Changed)
	assert.Equal(t, int64(1), res.Updated)

	require.Len(t, store.updates, 1, "the clean job is not written")
	set := store.updates[old.ID]
	for _, k := range setKeys(set) {
		assert.Contains(t, normalizedFields, k, "only normalized fields are written")
	}
	assert.NotContains(t, setKeys(set), fieldJobCategories, "unchanged fields are not written")

	got := store.jobs[0]
	assert.Equal(t, []string{"Go", "Java", "Kotlin"}, got.MustSkills)
	assert.Equal(t, []string{"Kubernetes"}, got.OptionalSkills, "Go is a must skill already")
	assert.ElementsMatch(t, []string{"English", "German"}, got.Languages)
	assert.Equal(t, []string{"Gym"}, got.Benefits)
	assert.Equal(t, "full-time", got.EmploymentType)
	// Everything else stays, workModel and remote are not guessed.
	assert.Equal(t, old.Title, got.Title)
	assert.Equal(t, old.Description, got.Description)
	assert.Equal(t, old.CompanySize, got.CompanySize)
	assert.Equal(t, "", got.WorkModel)
	assert.True(t, got.Remote)

	assert.Contains(t, out.String(), old.URL, "example of a changed job")
	assert.Contains(t, out.String(), "mustSkills: [golang Java/Kotlin Deutsch] -> [Go Java Kotlin]")
	assert.Contains(t, out.String(), "1 changed, 1 updated")
}

func TestNormalizeIsIdempotent(t *testing.T) {
	store := &memJobs{jobs: []models.Job{oldJob(), cleanJob()}}
	_, err := Normalize(context.Background(), store, NormalizeOptions{}, &bytes.Buffer{})
	require.NoError(t, err)
	store.updates = nil

	res, err := Normalize(context.Background(), store, NormalizeOptions{}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, int64(0), res.Changed)
	assert.Empty(t, store.updates, "a second run writes nothing")
}

func TestNormalizeDryRunWritesNothing(t *testing.T) {
	old := oldJob()
	store := &memJobs{jobs: []models.Job{old, cleanJob()}}
	var out bytes.Buffer

	res, err := Normalize(context.Background(), store, NormalizeOptions{DryRun: true, Examples: 1}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(1), res.Changed)
	assert.Equal(t, int64(0), res.Updated)
	assert.Empty(t, store.updates)
	assert.Equal(t, old.MustSkills, store.jobs[0].MustSkills)
	assert.Contains(t, out.String(), "dry run")
	assert.Contains(t, out.String(), "mustSkills")
}

func TestNormalizeRespectsLimitAndCountsFailures(t *testing.T) {
	a, b := oldJob(), oldJob()
	store := &memJobs{jobs: []models.Job{a, b, oldJob()}, failFor: a.ID}

	res, err := Normalize(context.Background(), store, NormalizeOptions{Limit: 2}, &bytes.Buffer{})
	require.ErrorIs(t, err, ErrJobsFailed, "a failed job makes the command fail")
	assert.Equal(t, int64(2), res.Scanned)
	assert.Equal(t, int64(1), res.Failed)
	assert.Equal(t, int64(1), res.Updated)
	assert.Contains(t, store.updates, b.ID)
}

func TestNormalizeStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	store := &memJobs{jobs: []models.Job{oldJob()}}
	var out bytes.Buffer
	_, err := Normalize(ctx, store, NormalizeOptions{}, &out)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, store.updates)
	assert.True(t, strings.HasPrefix(out.String(), "normalize:"), "the summary is printed anyway")
}

func TestNormalizeSkipsJobsChangedConcurrently(t *testing.T) {
	a, b := oldJob(), oldJob()
	b.Languages = nil // an empty before value: matched as missing, null or []
	store := &memJobs{jobs: []models.Job{a, b}}
	store.beforeUpdate = func(m *memJobs) {
		m.beforeUpdate = nil
		m.jobs[0].MustSkills = []string{"Rust"} // someone else wrote job a meanwhile
	}
	var out bytes.Buffer

	res, err := Normalize(context.Background(), store, NormalizeOptions{}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(1), res.Concurrent)
	assert.Equal(t, int64(1), res.Updated)
	assert.Equal(t, []string{"Rust"}, store.jobs[0].MustSkills, "the concurrent write wins")
	assert.Equal(t, []string{"Go", "Java", "Kotlin"}, store.jobs[1].MustSkills)
	assert.Contains(t, out.String(), "1 changed concurrently")
}

func salaryJob(url, salary string) models.Job {
	j := cleanJob()
	j.ID = primitive.NewObjectID()
	j.URL = url
	j.Salary = salary
	return j
}

func TestNormalizeBackfillsStructuredSalary(t *testing.T) {
	monthly := salaryJob("https://example.test/job/s-1", "CHF 8'500 pro Monat")
	monthly.Benefits = []string{"13th month salary"}
	open := salaryJob("https://example.test/job/s-2", "ab CHF 100'000")
	vague := salaryJob("https://example.test/job/s-3", "nach Vereinbarung")
	llm := salaryJob("https://example.test/job/s-4", "CHF 90'000 - 110'000")
	llm.SalaryMin, llm.SalaryMax, llm.SalaryCurrency, llm.SalaryPeriod, llm.SalarySource = 95000, 105000, "CHF", "year", "llm"
	store := &memJobs{jobs: []models.Job{monthly, open, vague, llm}}
	var out bytes.Buffer

	res, err := Normalize(context.Background(), store, NormalizeOptions{Examples: 5}, &out)
	require.NoError(t, err)
	assert.Equal(t, int64(2), res.Changed)
	assert.Equal(t, int64(2), res.Updated)
	assert.Equal(t, int64(2), res.Fields[fieldSalarySource])

	got := store.jobs[0]
	assert.Equal(t, 110500, got.SalaryMin, "8'500 x 13")
	assert.Equal(t, 110500, got.SalaryMax)
	assert.Equal(t, "CHF", got.SalaryCurrency)
	assert.Equal(t, "month", got.SalaryPeriod)
	assert.Equal(t, "parsed", got.SalarySource)
	assert.Equal(t, "CHF 8'500 pro Monat", got.Salary, "the text stays")

	assert.Equal(t, 100000, store.jobs[1].SalaryMin)
	assert.Equal(t, 0, store.jobs[1].SalaryMax, "an open range keeps the unknown bound")
	assert.NotContains(t, setKeys(store.updates[open.ID]), fieldSalaryMax)

	assert.Empty(t, store.jobs[2].SalarySource, "an unreadable text is left alone")
	assert.Equal(t, 95000, store.jobs[3].SalaryMin, "a stored structured salary is never overwritten")
	assert.Equal(t, "llm", store.jobs[3].SalarySource)
	assert.Contains(t, out.String(), "salarySource:  -> parsed")

	store.updates = nil
	res, err = Normalize(context.Background(), store, NormalizeOptions{}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, int64(0), res.Changed, "idempotent")
}

func TestNormalizeSalaryNeedsUnchangedText(t *testing.T) {
	store := &memJobs{jobs: []models.Job{salaryJob("https://example.test/job/s-1", "CHF 100'000")}}
	store.beforeUpdate = func(m *memJobs) {
		m.beforeUpdate = nil
		m.jobs[0].Salary = "CHF 120'000" // reprocessed meanwhile
	}
	res, err := Normalize(context.Background(), store, NormalizeOptions{}, &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, int64(1), res.Concurrent)
	assert.Empty(t, store.jobs[0].SalarySource)
}
