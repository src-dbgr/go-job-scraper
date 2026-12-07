package maintenance

import (
	"bytes"
	"context"
	"errors"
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

func (m *memJobs) UpdateJobFields(_ context.Context, id primitive.ObjectID, set bson.D) error {
	if id == m.failFor {
		return errors.New("write conflict")
	}
	if m.updates == nil {
		m.updates = map[primitive.ObjectID]bson.D{}
	}
	m.updates[id] = append(m.updates[id], set...)
	for i := range m.jobs {
		if m.jobs[i].ID == id {
			applySet(&m.jobs[i], set)
			return nil
		}
	}
	return errors.New("no such job")
}

// applySet writes set into job through BSON, like $set on the stored document.
func applySet(job *models.Job, set bson.D) {
	raw, err := bson.Marshal(job)
	if err != nil {
		panic(err)
	}
	var doc bson.M
	if err := bson.Unmarshal(raw, &doc); err != nil {
		panic(err)
	}
	for _, e := range set {
		doc[e.Key] = e.Value
	}
	raw, err = bson.Marshal(doc)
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
	require.NoError(t, err)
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
