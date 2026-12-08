package maintenance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"job-scraper/internal/models"
	"job-scraper/internal/scraper"

	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// VerifyStore is the storage the verify-listings command needs.
type VerifyStore interface {
	// CountJobs returns the number of jobs that match filter.
	CountJobs(ctx context.Context, filter bson.D) (int64, error)
	// FindJobs returns the jobs that match filter, newest stored first, at most limit
	// (0 = all), with only _id, url and fields read.
	FindJobs(ctx context.Context, filter bson.D, limit int64, fields []string) ([]models.Job, error)
	// UpdateJobFields: see NormalizeStore.
	UpdateJobFields(ctx context.Context, id primitive.ObjectID, match, set bson.D) (matched bool, err error)
}

// VerifyScope selects the candidates of verify-listings.
type VerifyScope string

// Scopes of verify-listings.
const (
	VerifyAll       VerifyScope = "all"       // uncertain and unknown jobs
	VerifyUncertain VerifyScope = "uncertain" // not seen lately, maybe beyond the scraped pages
	VerifyUnknown   VerifyScope = "unknown"   // without lastSeen
)

// ParseVerifyScope reads the value of --only.
func ParseVerifyScope(s string) (VerifyScope, error) {
	switch v := VerifyScope(s); v {
	case VerifyAll, VerifyUncertain, VerifyUnknown:
		return v, nil
	}
	return "", fmt.Errorf("--only must be all, uncertain or unknown, not %q", s)
}

// defaultVerifyMaxFailures applies when VerifyListingsOptions.MaxConsecutiveFailures is 0.
const defaultVerifyMaxFailures = 5

// VerifyListingsOptions configure VerifyListings.
type VerifyListingsOptions struct {
	DryRun bool        // count the candidates; no request, nothing written
	Limit  int64       // check at most this many candidates; 0 = all
	Only   VerifyScope // candidates; "" = VerifyAll
	// Uncertain and Unknown are the query filters of the uncertain jobs and of the jobs
	// without lastSeen (services.ListingFilter at the start of the run).
	Uncertain bson.D
	Unknown   bson.D
	// Checkers maps the keys of the configured scrapers to the checker of their
	// portal. Only jobs whose source is one of them are candidates.
	Checkers map[string]scraper.ListingChecker
	// Delay is the minimum gap between two requests to one portal (--delay); the
	// scraper's request_delay applies if it is larger. Used by app.RunVerifyListings
	// to build the checkers.
	Delay time.Duration
	// MaxConsecutiveFailures ends the run after this many failed checks in a row;
	// 0 = 5.
	MaxConsecutiveFailures int
	// Now returns the current time; nil = time.Now.
	Now func() time.Time
}

// VerifyListingsResult sums up a verify-listings run.
type VerifyListingsResult struct {
	Candidates int64 // jobs that match the selection (before --limit)
	Uncertain  int64 // of them uncertain
	Unknown    int64 // of them without lastSeen
	Selected   int64 // candidates read for checking (at most --limit)
	// Checked counts the checks the portal answered with 200, 404 or 410.
	Checked int64
	Listed  int64 // 200: lastSeen written
	Gone    int64 // 404: delistedAt written
	Expired int64 // 410: delistedAt written
	// Concurrent counts answered checks not written because the job changed
	// meanwhile (delistedAt set or lastSeen moved, e.g. by a scrape run) or vanished.
	Concurrent int64
	// Failed counts checks without a usable answer (other status, network error,
	// 429) and failed writes; nothing is written for them.
	Failed int64
	// Skipped counts candidates whose URL is not a detail URL of their scraper's
	// base_url; no request is sent for them.
	Skipped int64
}

// Delisted is the number of jobs recorded as delisted.
func (r VerifyListingsResult) Delisted() int64 { return r.Gone + r.Expired }

// ErrVerifyAborted is returned by VerifyListings when it stopped early to spare the
// portal: on HTTP 429 or after too many failed checks in a row.
var ErrVerifyAborted = errors.New("verify-listings stopped early")

// verifyReadFields are the fields VerifyListings reads.
var verifyReadFields = []string{fieldSource, fieldLastSeen, fieldLastSeenPage, fieldDelistedAt}

const fieldDelistedAt = "delistedAt"

// verifySources returns the scraper keys of opts.Checkers, sorted.
func verifySources(opts VerifyListingsOptions) []string {
	keys := make([]string, 0, len(opts.Checkers))
	for k := range opts.Checkers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// notVerifiedDelisted is the filter condition that a job is not verified as delisted:
// no delistedAt, or seen again after it (lastSeen > delistedAt), as in the listing
// statistics.
func notVerifiedDelisted() bson.D {
	return bson.D{{Key: "$or", Value: bson.A{
		bson.D{isUnset(fieldDelistedAt)},
		bson.D{{Key: "$expr", Value: bson.D{{Key: "$gt", Value: bson.A{"$" + fieldLastSeen, "$" + fieldDelistedAt}}}}},
	}}}
}

// verifyBase is the filter condition every candidate meets besides its group: a job
// of a configured scraper, with a url, not verified as delisted.
func verifyBase(opts VerifyListingsOptions) bson.D {
	return bson.D{
		{Key: fieldSource, Value: bson.D{{Key: "$in", Value: verifySources(opts)}}},
		{Key: "url", Value: bson.D{{Key: "$type", Value: "string"}, {Key: "$ne", Value: ""}}},
	}
}

// verifyFilter is verifyBase and notVerifiedDelisted and any of groups.
func verifyFilter(opts VerifyListingsOptions, groups bson.A) bson.D {
	return append(verifyBase(opts), bson.E{Key: "$and", Value: bson.A{
		notVerifiedDelisted(),
		bson.D{{Key: "$or", Value: groups}},
	}})
}

// verifyCandidateFilter is the query filter of the candidates of opts.Only.
func verifyCandidateFilter(opts VerifyListingsOptions) bson.D {
	var groups bson.A
	if opts.Only != VerifyUnknown {
		groups = append(groups, opts.Uncertain)
	}
	if opts.Only != VerifyUncertain {
		groups = append(groups, opts.Unknown)
	}
	return verifyFilter(opts, groups)
}

// verifyWrite returns the fields VerifyListings writes for check of job at now:
//   - listed: lastSeen = now, lastSeenPage removed (the job was not found on a search
//     page, so the page of this sighting is unknown); an outdated delistedAt (one the
//     job was seen after) is removed;
//   - gone (404): delistedAt = now (the portal tells not since when);
//   - expired (410): delistedAt = the end of the publication (scraper.ListingCheck);
//     now if it is missing or after now; lastSeen if it is before lastSeen (the job
//     was found after it, so it was still listed then).
func verifyWrite(job models.Job, check scraper.ListingCheck, now time.Time) bson.D {
	now = now.UTC()
	switch check.State {
	case scraper.ListingListed:
		set := bson.D{{Key: fieldLastSeen, Value: now}, {Key: fieldLastSeenPage, Value: nil}}
		if job.DelistedAt != nil {
			set = append(set, bson.E{Key: fieldDelistedAt, Value: nil})
		}
		return set
	case scraper.ListingExpired:
		end := check.EndDate.UTC()
		if check.EndDate.IsZero() || end.After(now) {
			end = now
		}
		if job.LastSeen != nil && end.Before(*job.LastSeen) {
			end = job.LastSeen.UTC()
		}
		return bson.D{{Key: fieldDelistedAt, Value: end}}
	default:
		return bson.D{{Key: fieldDelistedAt, Value: now}}
	}
}

// VerifyListings asks the portal once for the detail URL of each candidate and records
// the answer, so that the listing states rest on what the portal says rather than on
// the search pages alone (see verifyWrite). Candidates are by default the uncertain
// jobs and the jobs without lastSeen (opts.Only) of a configured scraper that have a
// url and no delistedAt, newest stored first (_id descending), at most opts.Limit.
// The checks run one after another through the scraper's checker, whose HTTP client
// paces the requests. Every write is conditional on delistedAt and lastSeen being
// unchanged since the read; otherwise the job counts as "changed concurrently".
//
// It needs no maintenance lock and runs alongside scrape runs (a full run can take
// hours, which would block every scheduled scrape): a run only ever moves lastSeen
// forward ($max) and removes delistedAt when its sighting is not older than it
// (storage.SeenStore). So a sighting written between read and write makes the
// conditional write miss (lastSeen changed); a sighting written after it (even one
// observed before the check, flushed late) either is older than the delistedAt
// written, which then stays, rightly, since the portal answered after it, or is newer
// and lists the job again. A 200 only moves lastSeen to the time of the check. Other
// commands do not write these fields except dedupe, which deletes copies only if
// their lifecycle fields are unchanged; a copy it deletes loses at most a
// delistedAt, so the job is checked again by a later run. The run stops on HTTP 429 or after MaxConsecutiveFailures failed
// checks in a row (ErrVerifyAborted). A dry run only counts the candidates: no request,
// nothing written. A summary is printed to out. It stops when ctx ends; results
// written by then stay.
func VerifyListings(ctx context.Context, store VerifyStore, opts VerifyListingsOptions, out io.Writer) (VerifyListingsResult, error) {
	var res VerifyListingsResult
	if opts.Only == "" {
		opts.Only = VerifyAll
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	maxFailures := opts.MaxConsecutiveFailures
	if maxFailures <= 0 {
		maxFailures = defaultVerifyMaxFailures
	}
	if err := countVerifyCandidates(ctx, store, opts, &res); err != nil {
		return res, err
	}
	if opts.DryRun {
		res.Selected = res.Candidates
		if opts.Limit > 0 {
			res.Selected = min(res.Candidates, opts.Limit)
		}
		printVerifyDryRun(out, res, opts)
		return res, nil
	}
	jobs, err := store.FindJobs(ctx, verifyCandidateFilter(opts), opts.Limit, verifyReadFields)
	if err != nil {
		return res, fmt.Errorf("read candidates: %w", err)
	}
	res.Selected = int64(len(jobs))

	var abortErr error
	failures := 0
	for i, job := range jobs {
		if ctx.Err() != nil {
			break
		}
		checker := opts.Checkers[job.Source]
		if checker == nil { // cannot happen: the filter selects configured sources
			res.Skipped++
			continue
		}
		check, err := checker.CheckListing(ctx, job.URL)
		switch {
		case ctx.Err() != nil:
			// interrupted: not counted
		case errors.Is(err, scraper.ErrNotPortalURL):
			res.Skipped++
			log.Warn().Str("job_url", job.URL).Str("scraper", job.Source).
				Msg("Job URL is not a detail URL of its scraper's base_url; not checked")
			continue
		case errors.Is(err, scraper.ErrRateLimited):
			res.Failed++
			abortErr = fmt.Errorf("%w: the portal of %s answered 429 (too many requests)", ErrVerifyAborted, job.Source)
		case err != nil:
			res.Failed++
			failures++
			log.Warn().Err(err).Str("job_url", job.URL).Msg("Listing check failed; nothing written")
			if failures < maxFailures {
				continue
			}
			abortErr = fmt.Errorf("%w: %d failed checks in a row, last: %w", ErrVerifyAborted, failures, err)
		}
		if ctx.Err() != nil || abortErr != nil {
			break
		}
		res.Checked++
		if err := recordCheck(ctx, store, job, check, opts.Now(), &res); err != nil {
			if ctx.Err() != nil {
				break
			}
			// A failed write counts like a failed check: MongoDB may be down.
			if failures++; failures >= maxFailures {
				abortErr = fmt.Errorf("%w: %d failed checks or writes in a row, last: %w", ErrVerifyAborted, failures, err)
				break
			}
			continue
		}
		failures = 0
		if (i+1)%100 == 0 {
			log.Info().Int("checked", i+1).Int64("of", res.Selected).Msg("verify-listings progress")
		}
	}

	printVerifySummary(out, res)
	log.Info().
		Int64("candidates", res.Candidates).
		Int64("selected", res.Selected).
		Int64("checked", res.Checked).
		Int64("listed", res.Listed).
		Int64("gone", res.Gone).
		Int64("expired", res.Expired).
		Int64("changed_concurrently", res.Concurrent).
		Int64("failed", res.Failed).
		Int64("skipped", res.Skipped).
		Msg("Verify listings finished")

	switch {
	case ctx.Err() != nil:
		return res, ctx.Err()
	case abortErr != nil:
		return res, abortErr
	case res.Failed > 0:
		return res, fmt.Errorf("%w: %d of %d checks", ErrJobsFailed, res.Failed, res.Selected)
	}
	return res, nil
}

// countVerifyCandidates fills Candidates, Uncertain and Unknown of res.
func countVerifyCandidates(ctx context.Context, store VerifyStore, opts VerifyListingsOptions, res *VerifyListingsResult) error {
	count := func(group bson.D) (int64, error) {
		return store.CountJobs(ctx, verifyFilter(opts, bson.A{group}))
	}
	var err error
	if opts.Only != VerifyUnknown {
		if res.Uncertain, err = count(opts.Uncertain); err != nil {
			return fmt.Errorf("count uncertain jobs: %w", err)
		}
	}
	if opts.Only != VerifyUncertain {
		if res.Unknown, err = count(opts.Unknown); err != nil {
			return fmt.Errorf("count jobs without lastSeen: %w", err)
		}
	}
	res.Candidates = res.Uncertain + res.Unknown // the listing states are disjoint
	return nil
}

// recordCheck writes the result of check for job (see verifyWrite), on condition that
// delistedAt and lastSeen are still as read, and counts it in res. It returns the
// error of a failed write (counted as failed); a job changed meanwhile is counted as
// concurrent, not as an error.
func recordCheck(ctx context.Context, store VerifyStore, job models.Job, check scraper.ListingCheck, now time.Time, res *VerifyListingsResult) error {
	set := verifyWrite(job, check, now)
	match := bson.D{sameTime(fieldDelistedAt, job.DelistedAt), sameTime(fieldLastSeen, job.LastSeen)}
	matched, err := store.UpdateJobFields(ctx, job.ID, match, set)
	switch {
	case err != nil && ctx.Err() != nil:
		return err // interrupted: not counted
	case err != nil:
		res.Failed++
		log.Error().Err(err).Str("job_url", job.URL).Msg("Failed to record listing check")
		return err
	case !matched:
		res.Concurrent++
		log.Warn().Str("job_url", job.URL).Msg("Job changed concurrently, check not recorded")
		return nil
	}
	switch check.State {
	case scraper.ListingListed:
		res.Listed++
	case scraper.ListingExpired:
		res.Expired++
	default:
		res.Gone++
	}
	log.Debug().Str("job_url", job.URL).Int("state", int(check.State)).Msg("Recorded listing check")
	return nil
}

func printVerifyDryRun(out io.Writer, res VerifyListingsResult, opts VerifyListingsOptions) {
	_, _ = fmt.Fprintf(out, "verify-listings (dry run, no requests, nothing written): %d candidates (uncertain %d, unknown %d), %d would be checked\n",
		res.Candidates, res.Uncertain, res.Unknown, res.Selected)
	_, _ = fmt.Fprintf(out, "  scrapers: %s\n", strings.Join(verifySources(opts), ", "))
}

func printVerifySummary(out io.Writer, res VerifyListingsResult) {
	_, _ = fmt.Fprintf(out, "verify-listings: %d candidates, %d checked, %d still listed, %d delisted (404: %d, 410: %d), %d failed, %d changed concurrently\n",
		res.Candidates, res.Checked, res.Listed, res.Delisted(), res.Gone, res.Expired, res.Failed, res.Concurrent)
	if res.Skipped > 0 {
		_, _ = fmt.Fprintf(out, "  %d jobs skipped: url is not a detail URL of their scraper's base_url\n", res.Skipped)
	}
	if res.Selected < res.Candidates {
		_, _ = fmt.Fprintf(out, "  %d candidates left for a later run (--limit)\n", res.Candidates-res.Selected)
	}
}
