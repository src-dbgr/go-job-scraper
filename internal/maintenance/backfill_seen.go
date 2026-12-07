package maintenance

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"job-scraper/internal/models"

	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
)

// BackfillSeenOptions configure BackfillSeen.
type BackfillSeenOptions struct {
	DryRun bool  // count the changes, write nothing
	Limit  int64 // look at no more than this many jobs; 0 = all
	// BaseURLs maps scraper keys to their base_url from the config. A job without
	// source whose URL starts with exactly one of them gets that key.
	BaseURLs map[string]string
}

// BackfillSeenResult sums up a backfill-seen run.
type BackfillSeenResult struct {
	Scanned int64 // jobs looked at
	Changed int64 // jobs with at least one field to fill
	Updated int64 // jobs written (0 in a dry run)
	// Concurrent counts jobs not written because a field was filled in the meantime
	// (e.g. lastSeen by a scrape run) or the job was deleted.
	Concurrent int64
	Failed     int64            // jobs whose update failed
	Fields     map[string]int64 // filled jobs per field
	// NoSource counts jobs without source whose URL matches no (or more than one)
	// scraper base_url; their source stays empty.
	NoSource int64
}

// Fields written by BackfillSeen, in output order.
const (
	fieldFirstSeen = "firstSeen"
	fieldSource    = "source"
)

var backfilledFields = []string{fieldFirstSeen, fieldSource}

// backfillReadFields are the fields BackfillSeen reads.
var backfillReadFields = []string{fieldFirstSeen, fieldSource, "postingDate"}

// seenBackfill returns the fields BackfillSeen fills for job, with the condition that
// each is still empty, and whether the job lacks a source that cannot be derived. Only
// empty fields are filled; set values are never changed:
//   - firstSeen: the creation time of the job's ObjectID, i.e. when a scrape run stored
//     it, the first time it was seen; postingDate if the ID holds no time;
//   - source: the scraper key whose base URL the job URL starts with, if exactly one
//     does.
//
// lastSeen is left empty: when an old job was last listed is unknown. A scrape run that
// finds it again sets it; until then it counts neither as listed nor as delisted.
func seenBackfill(job models.Job, baseURLs map[string]string) (set, match bson.D, noSource bool) {
	if job.FirstSeen == nil {
		var t time.Time
		switch {
		case !job.ID.IsZero():
			t = job.ID.Timestamp().UTC()
		case !job.PostingDate.IsZero():
			t = job.PostingDate.UTC()
		}
		if !t.IsZero() {
			set = append(set, bson.E{Key: fieldFirstSeen, Value: t})
			match = append(match, isUnset(fieldFirstSeen))
		}
	}
	if job.Source == "" {
		key := sourceOf(job.URL, baseURLs)
		if key == "" {
			return set, match, true
		}
		set = append(set, bson.E{Key: fieldSource, Value: key})
		match = append(match, bson.E{Key: fieldSource, Value: bson.D{{Key: "$in", Value: bson.A{nil, ""}}}})
	}
	return set, match, false
}

// isUnset is the filter condition that field is missing or null.
func isUnset(field string) bson.E {
	return bson.E{Key: field, Value: bson.D{{Key: "$in", Value: bson.A{nil}}}}
}

// sourceOf returns the scraper key whose base URL url starts with (followed by "/"),
// or "" if none or more than one does.
func sourceOf(url string, baseURLs map[string]string) string {
	found := ""
	for key, base := range baseURLs {
		base = strings.TrimRight(base, "/")
		if base == "" || !strings.HasPrefix(url, base+"/") {
			continue
		}
		if found != "" {
			return ""
		}
		found = key
	}
	return found
}

// BackfillSeen fills firstSeen and source of jobs stored before they existed,
// from data the jobs already hold (see seenBackfill); no LLM, no portal request. It is
// idempotent, and each update is conditional on the fields still being empty, so a
// value written meanwhile (e.g. by a scrape run) is counted, not overwritten.
// A summary is printed to out. It stops when ctx ends; jobs updated by then stay
// updated.
func BackfillSeen(ctx context.Context, store NormalizeStore, opts BackfillSeenOptions, out io.Writer) (BackfillSeenResult, error) {
	res := BackfillSeenResult{Fields: map[string]int64{}}
	err := store.ForEachJob(ctx, opts.Limit, backfillReadFields, func(job models.Job) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		res.Scanned++
		set, match, noSource := seenBackfill(job, opts.BaseURLs)
		if noSource {
			res.NoSource++
		}
		if len(set) == 0 {
			return nil
		}
		res.Changed++
		for _, e := range set {
			res.Fields[e.Key]++
		}
		if opts.DryRun {
			return nil
		}
		matched, err := store.UpdateJobFields(ctx, job.ID, match, set)
		switch {
		case err != nil && ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			res.Failed++
			log.Error().Err(err).Str("job_url", job.URL).Msg("Failed to backfill seen fields")
		case !matched:
			res.Concurrent++
			log.Warn().Str("job_url", job.URL).Msg("Job changed concurrently, not backfilled; run backfill-seen again")
		default:
			res.Updated++
		}
		return nil
	})
	if err == nil && res.Failed > 0 {
		err = fmt.Errorf("%w: %d of %d jobs to fill", ErrJobsFailed, res.Failed, res.Changed)
	}
	printBackfillSummary(out, res, opts.DryRun)
	log.Info().
		Bool("dry_run", opts.DryRun).
		Int64("scanned", res.Scanned).
		Int64("changed", res.Changed).
		Int64("updated", res.Updated).
		Int64("changed_concurrently", res.Concurrent).
		Int64("failed", res.Failed).
		Int64("no_source", res.NoSource).
		Msg("Backfill of seen fields finished")
	return res, err
}

func printBackfillSummary(out io.Writer, res BackfillSeenResult, dryRun bool) {
	if dryRun {
		_, _ = fmt.Fprintf(out, "backfill-seen (dry run, nothing written): %d jobs scanned, %d would change\n",
			res.Scanned, res.Changed)
	} else {
		_, _ = fmt.Fprintf(out, "backfill-seen: %d jobs scanned, %d changed, %d updated, %d changed concurrently, %d failed\n",
			res.Scanned, res.Changed, res.Updated, res.Concurrent, res.Failed)
	}
	for _, f := range backfilledFields {
		if n := res.Fields[f]; n > 0 {
			_, _ = fmt.Fprintf(out, "  %-10s %d\n", f, n)
		}
	}
	if res.NoSource > 0 {
		_, _ = fmt.Fprintf(out, "  %d jobs without source match no scraper base_url (source stays empty)\n", res.NoSource)
	}
}
