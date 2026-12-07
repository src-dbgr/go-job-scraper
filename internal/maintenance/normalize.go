// Package maintenance holds the batch commands that rework stored jobs: normalize
// (apply parser.NormalizeJob to stored jobs) and reprocess (run the stored source data
// through the LLM processor again). They are started from the command line, never by
// the server.
package maintenance

import (
	"context"
	"fmt"
	"io"
	"slices"

	"job-scraper/internal/models"
	"job-scraper/internal/parser"

	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// NormalizeStore is the storage the normalize command needs.
type NormalizeStore interface {
	// ForEachJob calls fn for every stored job (at most limit, 0 = all) in _id order,
	// with at least _id, url and the given fields filled.
	ForEachJob(ctx context.Context, limit int64, fields []string, fn func(models.Job) error) error
	// UpdateJobFields sets the fields in set of the job with id and nothing else, if the
	// job also matches match (nil = no condition); matched reports whether it did.
	UpdateJobFields(ctx context.Context, id primitive.ObjectID, match, set bson.D) (matched bool, err error)
}

// NormalizeOptions configure Normalize.
type NormalizeOptions struct {
	DryRun   bool  // count and show changes, write nothing
	Limit    int64 // look at no more than this many jobs; 0 = all
	Examples int   // changed jobs to print as examples; 0 = none
}

// NormalizeResult sums up a normalize run.
type NormalizeResult struct {
	Scanned int64 // jobs looked at
	Changed int64 // jobs with at least one changed field
	Updated int64 // jobs written (0 in a dry run)
	// Concurrent counts changed jobs not written because they changed in the meantime
	// (or were deleted); a later run picks them up.
	Concurrent int64
	Failed     int64            // jobs whose update failed
	Fields     map[string]int64 // changed jobs per field
}

// Fields written by Normalize; workModel and remote are left alone on purpose: for old
// jobs they are not known from the stored data and must not be guessed.
const (
	fieldMustSkills     = "mustSkills"
	fieldOptionalSkills = "optionalSkills"
	fieldLanguages      = "languages"
	fieldBenefits       = "benefits"
	fieldJobCategories  = "jobCategories"
	fieldEmploymentType = "employmentType"
)

// normalizedFields are the job fields Normalize reads and may write, in output order.
var normalizedFields = []string{
	fieldMustSkills, fieldOptionalSkills, fieldLanguages, fieldBenefits, fieldJobCategories, fieldEmploymentType,
}

// fieldChange is one field Normalize changes.
type fieldChange struct {
	field         string
	before, after any
}

// normalizeChanges returns the fields of job that parser.NormalizeJob changes. A nil list
// and an empty one count as equal, so that old jobs are not rewritten only for that.
func normalizeChanges(job models.Job) []fieldChange {
	norm := job
	// NormalizeJob writes into the slices it gets; give it copies.
	norm.MustSkills = slices.Clone(job.MustSkills)
	norm.OptionalSkills = slices.Clone(job.OptionalSkills)
	norm.Languages = slices.Clone(job.Languages)
	norm.Benefits = slices.Clone(job.Benefits)
	norm.JobCategories = slices.Clone(job.JobCategories)
	parser.NormalizeJob(&norm)

	var changes []fieldChange
	list := func(field string, before, after []string) {
		if !slices.Equal(before, after) {
			changes = append(changes, fieldChange{field, before, after})
		}
	}
	list(fieldMustSkills, job.MustSkills, norm.MustSkills)
	list(fieldOptionalSkills, job.OptionalSkills, norm.OptionalSkills)
	list(fieldLanguages, job.Languages, norm.Languages)
	list(fieldBenefits, job.Benefits, norm.Benefits)
	list(fieldJobCategories, job.JobCategories, norm.JobCategories)
	if job.EmploymentType != norm.EmploymentType {
		changes = append(changes, fieldChange{fieldEmploymentType, job.EmploymentType, norm.EmploymentType})
	}
	return changes
}

// unchangedSince is the filter condition that field still holds before. An empty value
// may be stored as missing, null or empty.
func unchangedSince(field string, before any) bson.E {
	switch v := before.(type) {
	case []string:
		if len(v) == 0 {
			return bson.E{Key: field, Value: bson.D{{Key: "$in", Value: bson.A{nil, bson.A{}}}}}
		}
	case string:
		if v == "" {
			return bson.E{Key: field, Value: bson.D{{Key: "$in", Value: bson.A{nil, ""}}}}
		}
	}
	return bson.E{Key: field, Value: before}
}

// Normalize applies parser.NormalizeJob to stored jobs and writes back only the fields
// it changes among mustSkills, optionalSkills, languages, benefits, jobCategories and
// employmentType. It needs no source data, so it works for old jobs as well, and it is
// idempotent. Each update is conditional on the fields still holding what was read; a
// job changed in the meantime is counted, not overwritten. A summary and up to opts.Examples changed jobs are printed to out. It
// stops when ctx ends; jobs updated by then stay updated.
func Normalize(ctx context.Context, store NormalizeStore, opts NormalizeOptions, out io.Writer) (NormalizeResult, error) {
	res := NormalizeResult{Fields: map[string]int64{}}
	examples := 0
	err := store.ForEachJob(ctx, opts.Limit, normalizedFields, func(job models.Job) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		res.Scanned++
		changes := normalizeChanges(job)
		if len(changes) == 0 {
			return nil
		}
		res.Changed++
		set := make(bson.D, 0, len(changes))
		match := make(bson.D, 0, len(changes))
		for _, c := range changes {
			res.Fields[c.field]++
			set = append(set, bson.E{Key: c.field, Value: c.after})
			match = append(match, unchangedSince(c.field, c.before))
		}
		if examples < opts.Examples {
			examples++
			printExample(out, job, changes)
		}
		if opts.DryRun {
			return nil
		}
		// Optimistic: only write if the fields still hold what was read.
		matched, err := store.UpdateJobFields(ctx, job.ID, match, set)
		switch {
		case err != nil && ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			res.Failed++
			log.Error().Err(err).Str("job_url", job.URL).Msg("Failed to update normalized fields")
		case !matched:
			res.Concurrent++
			log.Warn().Str("job_url", job.URL).Msg("Job changed concurrently, not normalized; run normalize again")
		default:
			res.Updated++
		}
		return nil
	})
	if err == nil && res.Failed > 0 {
		err = fmt.Errorf("%w: %d of %d changed jobs", ErrJobsFailed, res.Failed, res.Changed)
	}
	printNormalizeSummary(out, res, opts.DryRun)
	log.Info().
		Bool("dry_run", opts.DryRun).
		Int64("scanned", res.Scanned).
		Int64("changed", res.Changed).
		Int64("updated", res.Updated).
		Int64("changed_concurrently", res.Concurrent).
		Int64("failed", res.Failed).
		Msg("Normalize finished")
	return res, err
}

func printExample(out io.Writer, job models.Job, changes []fieldChange) {
	_, _ = fmt.Fprintf(out, "%s %s\n", job.ID.Hex(), job.URL)
	for _, c := range changes {
		_, _ = fmt.Fprintf(out, "  %s: %v -> %v\n", c.field, c.before, c.after)
	}
}

func printNormalizeSummary(out io.Writer, res NormalizeResult, dryRun bool) {
	if dryRun {
		_, _ = fmt.Fprintf(out, "normalize (dry run, nothing written): %d jobs scanned, %d would change\n",
			res.Scanned, res.Changed)
	} else {
		_, _ = fmt.Fprintf(out, "normalize: %d jobs scanned, %d changed, %d updated, %d changed concurrently, %d failed\n",
			res.Scanned, res.Changed, res.Updated, res.Concurrent, res.Failed)
	}
	for _, f := range normalizedFields {
		if n := res.Fields[f]; n > 0 {
			_, _ = fmt.Fprintf(out, "  %-15s %d\n", f, n)
		}
	}
}
