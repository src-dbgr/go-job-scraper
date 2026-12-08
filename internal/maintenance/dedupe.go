package maintenance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// DedupeStore is the storage the dedupe command needs.
type DedupeStore interface {
	// DuplicateJobs returns the non-empty URLs stored in more than one job, each with
	// its jobs (_id, url and fields filled), in one read.
	DuplicateJobs(ctx context.Context, fields []string) ([]storage.DuplicateURL, error)
	// CountJobsWithoutURL returns the number of jobs whose url is missing or empty.
	CountJobsWithoutURL(ctx context.Context) (int64, error)
	// UpdateJobFields: see NormalizeStore.
	UpdateJobFields(ctx context.Context, id primitive.ObjectID, match, set bson.D) (matched bool, err error)
	// DeleteJob deletes the job with id if it also matches match (nil = no condition);
	// deleted reports whether it did.
	DeleteJob(ctx context.Context, id primitive.ObjectID, match bson.D) (deleted bool, err error)
	// EnsureJobIndexes creates the missing indexes of the jobs collection and reports
	// whether the unique url index exists afterwards; err says why an index could not
	// be created.
	EnsureJobIndexes(ctx context.Context) (uniqueURL bool, err error)
}

// DedupeOptions configure Dedupe.
type DedupeOptions struct {
	DryRun   bool // count the duplicates, write nothing
	Examples int  // duplicated URLs a dry run prints; 0 = none
}

// DedupeResult sums up a dedupe run.
type DedupeResult struct {
	URLs      int64 // URLs stored in more than one job
	Extra     int64 // jobs beyond one per URL: the jobs to delete
	MaxCopies int64 // most jobs stored under one URL
	Merged    int64 // URLs reduced to one job (0 in a dry run)
	Deleted   int64 // jobs deleted (0 in a dry run)
	// Concurrent counts URLs not (fully) merged because one of their jobs changed,
	// appeared or vanished between read and write; a later run picks them up.
	Concurrent int64
	Failed     int64            // URLs whose read, update or delete failed
	Fields     map[string]int64 // kept jobs whose field was updated, per field
	WithoutURL int64            // jobs without url; never touched
	// IndexesChecked reports whether the job indexes were created and checked after
	// the run (not in a dry run or after an interrupt).
	IndexesChecked bool
	// UniqueIndex reports whether the unique url index exists after the run.
	UniqueIndex bool
}

// ErrUniqueIndexMissing is returned by Dedupe when the unique url index still cannot be
// created after the run.
var ErrUniqueIndexMissing = errors.New("unique index uniq_url still missing")

// ErrIndexesFailed is returned by Dedupe when uniq_url exists but another job index could
// not be created.
var ErrIndexesFailed = errors.New("job indexes could not be created")

const (
	fieldLastSeen     = "lastSeen"
	fieldLastSeenPage = "lastSeenPage"
)

// dedupeFields are the lifecycle fields Dedupe reads and merges, in output order.
var dedupeFields = []string{fieldFirstSeen, fieldLastSeen, fieldLastSeenPage, fieldSource}

// newerID reports whether a was created after b (ObjectIDs start with their time).
func newerID(a, b primitive.ObjectID) bool {
	return bytes.Compare(a[:], b[:]) > 0
}

// mergeDuplicates picks the job to keep among the jobs stored under one URL and the
// fields to write into it:
//   - kept is the job with the newest _id (the most recent processing); its content
//     fields stay as they are, the other jobs are to be deleted;
//   - firstSeen becomes the earliest firstSeen of all jobs;
//   - lastSeen becomes the latest lastSeen of all jobs, and lastSeenPage the page of the
//     job that has it (removed if that job has none), so both describe one sighting; on
//     a tie the kept job wins;
//   - source is taken from the newest job that has one, if kept has none.
//
// Unset values never replace set ones; set holds only fields that change. jobs must hold
// at least one job.
func mergeDuplicates(jobs []models.Job) (kept models.Job, others []models.Job, set bson.D) {
	byNewest := append([]models.Job(nil), jobs...)
	sort.SliceStable(byNewest, func(i, j int) bool { return newerID(byNewest[i].ID, byNewest[j].ID) })
	kept, others = byNewest[0], byNewest[1:]

	var first, last *time.Time
	lastPage := kept.LastSeenPage
	source := kept.Source
	for _, j := range byNewest { // kept first, so it wins ties
		if j.FirstSeen != nil && (first == nil || j.FirstSeen.Before(*first)) {
			first = j.FirstSeen
		}
		if j.LastSeen != nil && (last == nil || j.LastSeen.After(*last)) {
			last, lastPage = j.LastSeen, j.LastSeenPage
		}
		if source == "" {
			source = j.Source
		}
	}

	if first != nil && (kept.FirstSeen == nil || !first.Equal(*kept.FirstSeen)) {
		set = append(set, bson.E{Key: fieldFirstSeen, Value: first.UTC()})
	}
	if last != nil && (kept.LastSeen == nil || !last.Equal(*kept.LastSeen)) {
		set = append(set, bson.E{Key: fieldLastSeen, Value: last.UTC()})
		if lastPage != kept.LastSeenPage {
			var page any = lastPage
			if lastPage <= 0 {
				page = nil // removed: the page of that sighting is unknown
			}
			set = append(set, bson.E{Key: fieldLastSeenPage, Value: page})
		}
	}
	if source != kept.Source {
		set = append(set, bson.E{Key: fieldSource, Value: source})
	}
	return kept, others, set
}

// unchangedLifecycle is the filter condition that the lifecycle fields of job are still
// as read: a write under it fails if the job changed meanwhile.
func unchangedLifecycle(job models.Job) bson.D {
	return bson.D{
		sameTime(fieldFirstSeen, job.FirstSeen),
		sameTime(fieldLastSeen, job.LastSeen),
		unchangedSince(fieldLastSeenPage, job.LastSeenPage),
		unchangedSince(fieldSource, job.Source),
	}
}

// sameTime is the filter condition that field still holds t (unset if t is nil).
func sameTime(field string, t *time.Time) bson.E {
	if t == nil {
		return isUnset(field)
	}
	return bson.E{Key: field, Value: t.UTC()}
}

// dedupeOutcome is the result of deduplicating one URL.
type dedupeOutcome int

const (
	dedupeMerged dedupeOutcome = iota
	dedupeConcurrent
	dedupeFailed
)

// dedupeURL reduces jobs, the jobs read for url, to one (see mergeDuplicates). The kept
// job is updated first, by its _id and under the condition that its lifecycle fields
// (firstSeen, lastSeen, lastSeenPage, source) are as read; then each other job is
// deleted by its _id and url under the same condition on its own lifecycle fields. Its
// content fields are not checked: they are discarded by design. So no lifecycle value
// written meanwhile is lost: if the kept job changed (or vanished), nothing is written;
// if another job changed (or vanished), it is not deleted, and the kept job already
// holds the merged values, which a later run merges again.
func dedupeURL(ctx context.Context, store DedupeStore, url string, jobs []models.Job, res *DedupeResult) (dedupeOutcome, error) {
	if len(jobs) < 2 {
		return dedupeConcurrent, nil // cannot happen with a consistent read
	}
	kept, others, set := mergeDuplicates(jobs)
	if len(set) > 0 {
		matched, err := store.UpdateJobFields(ctx, kept.ID, unchangedLifecycle(kept), set)
		if err != nil {
			return dedupeFailed, fmt.Errorf("update kept job: %w", err)
		}
		if !matched {
			log.Warn().Str("job_url", url).Msg("Kept job changed concurrently, nothing written; run dedupe again")
			return dedupeConcurrent, nil
		}
		for _, e := range set {
			res.Fields[e.Key]++
		}
	}
	outcome := dedupeMerged
	for _, o := range others {
		match := append(bson.D{{Key: "url", Value: url}}, unchangedLifecycle(o)...)
		deleted, err := store.DeleteJob(ctx, o.ID, match)
		if err != nil {
			return dedupeFailed, fmt.Errorf("delete job %s: %w", o.ID.Hex(), err)
		}
		if !deleted {
			log.Warn().Str("job_url", url).Str("job_id", o.ID.Hex()).
				Msg("Duplicate job changed concurrently, not deleted; run dedupe again")
			outcome = dedupeConcurrent
			continue
		}
		res.Deleted++
	}
	log.Debug().Str("job_url", url).Str("kept_id", kept.ID.Hex()).Int("copies", len(jobs)).Msg("Deduplicated job URL")
	return outcome, nil
}

// Dedupe reduces the jobs stored under the same URL to one each, so that the unique url
// index can be created: it keeps the job with the newest _id, merges the lifecycle
// fields of all copies into it (see mergeDuplicates) and deletes the others; content
// fields are not merged. Jobs without url are counted, never touched. Every write is
// conditional (see dedupeURL), so a change made meanwhile is counted as "changed
// concurrently", not overwritten; the run is idempotent. Afterwards it creates the
// missing job indexes and reports whether the unique url index exists; if not, it
// returns ErrUniqueIndexMissing. A dry run only counts the duplicates and prints
// examples. A summary is printed to out. It stops when ctx ends; URLs merged by then
// stay merged.
func Dedupe(ctx context.Context, store DedupeStore, opts DedupeOptions, out io.Writer) (DedupeResult, error) {
	res := DedupeResult{Fields: map[string]int64{}}
	dups, err := store.DuplicateJobs(ctx, dedupeFields)
	if err != nil {
		return res, fmt.Errorf("find duplicate job URLs: %w", err)
	}
	if res.WithoutURL, err = store.CountJobsWithoutURL(ctx); err != nil {
		return res, fmt.Errorf("count jobs without URL: %w", err)
	}
	res.URLs = int64(len(dups))
	for _, d := range dups {
		res.Extra += d.Copies - 1
		res.MaxCopies = max(res.MaxCopies, d.Copies)
	}
	if opts.DryRun {
		printDedupeDryRun(out, res, dups, opts.Examples)
		return res, nil
	}

	for _, d := range dups {
		if ctx.Err() != nil {
			break
		}
		outcome, err := dedupeURL(ctx, store, d.URL, d.Jobs, &res)
		if err != nil && ctx.Err() != nil {
			break // interrupted: not counted as failed
		}
		switch {
		case err != nil:
			res.Failed++
			log.Error().Err(err).Str("job_url", d.URL).Msg("Failed to deduplicate job URL")
		case outcome == dedupeConcurrent:
			res.Concurrent++
		default:
			res.Merged++
		}
	}

	var indexErr error
	if ctx.Err() == nil {
		res.UniqueIndex, indexErr = store.EnsureJobIndexes(ctx)
		res.IndexesChecked = true
	}
	printDedupeSummary(out, res, indexErr)
	log.Info().
		Int64("duplicate_urls", res.URLs).
		Int64("extra_jobs", res.Extra).
		Int64("merged", res.Merged).
		Int64("deleted", res.Deleted).
		Int64("changed_concurrently", res.Concurrent).
		Int64("failed", res.Failed).
		Int64("without_url", res.WithoutURL).
		Bool("unique_index", res.UniqueIndex).
		Msg("Dedupe finished")

	switch {
	case ctx.Err() != nil:
		return res, ctx.Err()
	case res.Failed > 0:
		return res, fmt.Errorf("%w: %d of %d duplicated URLs", ErrJobsFailed, res.Failed, res.URLs)
	case !res.UniqueIndex && indexErr != nil:
		return res, fmt.Errorf("%w: %w", ErrUniqueIndexMissing, indexErr)
	case !res.UniqueIndex:
		return res, ErrUniqueIndexMissing
	case indexErr != nil:
		return res, fmt.Errorf("%w (uniq_url exists): %w", ErrIndexesFailed, indexErr)
	}
	return res, nil
}

func printDedupeDryRun(out io.Writer, res DedupeResult, dups []storage.DuplicateURL, examples int) {
	_, _ = fmt.Fprintf(out, "dedupe (dry run, nothing written): %d duplicated URLs, %d jobs would be deleted, at most %d copies per URL\n",
		res.URLs, res.Extra, res.MaxCopies)
	for i, d := range dups {
		if i >= examples {
			break
		}
		_, _ = fmt.Fprintf(out, "  %d copies  %s\n", d.Copies, d.URL)
	}
	printWithoutURL(out, res.WithoutURL)
}

func printDedupeSummary(out io.Writer, res DedupeResult, indexErr error) {
	_, _ = fmt.Fprintf(out, "dedupe: %d duplicated URLs, %d merged, %d jobs deleted, %d changed concurrently, %d failed\n",
		res.URLs, res.Merged, res.Deleted, res.Concurrent, res.Failed)
	for _, f := range dedupeFields {
		if n := res.Fields[f]; n > 0 {
			_, _ = fmt.Fprintf(out, "  %-12s %d\n", f, n)
		}
	}
	printWithoutURL(out, res.WithoutURL)
	switch {
	case !res.IndexesChecked:
		_, _ = fmt.Fprintln(out, "  unique index uniq_url not checked (run interrupted)")
	case res.UniqueIndex && indexErr != nil:
		_, _ = fmt.Fprintf(out, "  unique index uniq_url exists; other job indexes failed: %v\n", indexErr)
	case res.UniqueIndex:
		_, _ = fmt.Fprintln(out, "  unique index uniq_url exists")
	case indexErr != nil:
		_, _ = fmt.Fprintf(out, "  unique index uniq_url missing: %v\n", indexErr)
	default:
		_, _ = fmt.Fprintln(out, "  unique index uniq_url missing")
	}
}

func printWithoutURL(out io.Writer, n int64) {
	if n > 0 {
		_, _ = fmt.Fprintf(out, "  %d jobs without url (left alone; more than one blocks the unique index)\n", n)
	}
}
