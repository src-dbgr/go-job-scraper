package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"job-scraper/internal/alerts"
	"job-scraper/internal/app"
	"job-scraper/internal/maintenance"
)

// Exit codes of the binary.
const (
	exitOK          = 0
	exitFailed      = 1
	exitUsage       = 2   // unknown command or bad flags
	exitInterrupted = 130 // SIGINT/SIGTERM ended a command; its progress is kept
)

// normalizeExamples is the number of changed jobs normalize prints.
const normalizeExamples = 5

// dedupeExamples is the number of duplicated URLs a dedupe dry run prints.
const dedupeExamples = 5

const usageText = `Usage:
  job-scraper                 start the server (API, scheduler, metrics)
  job-scraper normalize [--dry-run] [--limit N]
                              apply the current normalization rules to stored jobs
  job-scraper reprocess [--dry-run | --preview] [--allow-empty] [--limit N]
                        [--since DATE] [--scraper NAME]
                              run the stored source data through the LLM again
  job-scraper backfill-seen [--dry-run] [--limit N]
                              fill firstSeen, lastSeen and source of jobs stored
                              before they existed (no LLM, no portal request)
  job-scraper dedupe [--dry-run]
                              keep one job per URL (the newest), merge firstSeen,
                              lastSeen and source into it, delete the other copies
                              and create the unique url index
  job-scraper verify-listings [--dry-run] [--limit N] [--only all|uncertain|unknown]
                            [--delay D]
                              ask the portal once for the detail URL of uncertain
                              jobs and jobs without lastSeen; record 404/410 as
                              delistedAt and 200 as lastSeen (no LLM)
  job-scraper alerts test --profile NAME [--dry-run] [--days N]
                              show the stored jobs of the last N days (default 7)
                              that match an alert profile; without --dry-run send
                              them as a test message to the configured channels
  job-scraper help            show this help

All commands read the same configuration as the server (configs/config.yaml and
environment). Back up the database (mongodump) before normalize, reprocess,
backfill-seen, dedupe or verify-listings without --dry-run. reprocess keeps the LLM busy for about jobs x 30 s with a local Ollama.
Run "job-scraper <command> -h" for the flags of a command.
`

// runners are the actions behind the commands; tests replace them.
type runners struct {
	server    func(ctx context.Context) int
	normalize func(ctx context.Context, opts maintenance.NormalizeOptions, out io.Writer) error
	reprocess func(ctx context.Context, opts maintenance.ReprocessOptions, out io.Writer) error
	backfill  func(ctx context.Context, opts maintenance.BackfillSeenOptions, out io.Writer) error
	dedupe    func(ctx context.Context, opts maintenance.DedupeOptions, out io.Writer) error
	verify    func(ctx context.Context, opts maintenance.VerifyListingsOptions, out io.Writer) error
	alertTest func(ctx context.Context, opts alerts.TestOptions, out io.Writer) error
}

func defaultRunners(stop context.CancelFunc) runners {
	return runners{
		server:    func(ctx context.Context) int { return runServer(ctx, stop) },
		normalize: app.RunNormalize,
		reprocess: app.RunReprocess,
		backfill:  app.RunBackfillSeen,
		dedupe:    app.RunDedupe,
		verify:    app.RunVerifyListings,
		alertTest: app.RunAlertTest,
	}
}

// dispatch runs the command named by args[0]; without arguments it starts the server.
// An unknown command prints the help to stderr and returns exitUsage.
func dispatch(ctx context.Context, args []string, r runners, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return r.server(ctx)
	}
	switch args[0] {
	case "normalize":
		opts, err := parseNormalizeFlags(args[1:], stderr)
		if err != nil {
			return flagExit(err)
		}
		return commandExit(ctx, r.normalize(ctx, opts, stdout), stderr)
	case "reprocess":
		opts, err := parseReprocessFlags(args[1:], stderr)
		if err != nil {
			return flagExit(err)
		}
		return commandExit(ctx, r.reprocess(ctx, opts, stdout), stderr)
	case "backfill-seen":
		opts, err := parseBackfillFlags(args[1:], stderr)
		if err != nil {
			return flagExit(err)
		}
		return commandExit(ctx, r.backfill(ctx, opts, stdout), stderr)
	case "dedupe":
		opts, err := parseDedupeFlags(args[1:], stderr)
		if err != nil {
			return flagExit(err)
		}
		return commandExit(ctx, r.dedupe(ctx, opts, stdout), stderr)
	case "verify-listings":
		opts, err := parseVerifyFlags(args[1:], stderr)
		if err != nil {
			return flagExit(err)
		}
		return commandExit(ctx, r.verify(ctx, opts, stdout), stderr)
	case "alerts":
		opts, err := parseAlertsFlags(args[1:], stderr)
		if err != nil {
			return flagExit(err)
		}
		return commandExit(ctx, r.alertTest(ctx, opts, stdout), stderr)
	case "help", "-h", "-help", "--help":
		_, _ = fmt.Fprint(stdout, usageText)
		return exitOK
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usageText)
		return exitUsage
	}
}

func parseNormalizeFlags(args []string, stderr io.Writer) (maintenance.NormalizeOptions, error) {
	fs := flag.NewFlagSet("normalize", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "count and show the changes, write nothing")
	limit := fs.Int64("limit", 0, "look at no more than N jobs (0 = all)")
	if err := parseFlags(fs, args); err != nil {
		return maintenance.NormalizeOptions{}, err
	}
	if *limit < 0 {
		return maintenance.NormalizeOptions{}, usageError(fs, "--limit must not be negative")
	}
	return maintenance.NormalizeOptions{DryRun: *dryRun, Limit: *limit, Examples: normalizeExamples}, nil
}

// defaultAlertTestDays is how far back "alerts test" looks without --days.
const defaultAlertTestDays = 7

// parseAlertsFlags parses "alerts test ..."; test is the only subcommand.
func parseAlertsFlags(args []string, stderr io.Writer) (alerts.TestOptions, error) {
	fs := flag.NewFlagSet("alerts test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	profile := fs.String("profile", "", "name of the profile in alerts.profiles (required)")
	dryRun := fs.Bool("dry-run", false, "only show the matching jobs, send nothing")
	days := fs.Int("days", defaultAlertTestDays, "check the jobs first seen in the last N days (1..365)")
	if len(args) == 0 || args[0] != "test" {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "-help") {
			fs.Usage()
			return alerts.TestOptions{}, flag.ErrHelp
		}
		return alerts.TestOptions{}, usageError(fs, "usage: job-scraper alerts test --profile NAME [--dry-run] [--days N]")
	}
	if err := parseFlags(fs, args[1:]); err != nil {
		return alerts.TestOptions{}, err
	}
	if *profile == "" {
		return alerts.TestOptions{}, usageError(fs, "--profile is required")
	}
	if *days < 1 || *days > 365 {
		return alerts.TestOptions{}, usageError(fs, "--days must be between 1 and 365")
	}
	return alerts.TestOptions{Profile: *profile, DryRun: *dryRun, Days: *days}, nil
}

func parseBackfillFlags(args []string, stderr io.Writer) (maintenance.BackfillSeenOptions, error) {
	fs := flag.NewFlagSet("backfill-seen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "count the jobs to fill, write nothing")
	limit := fs.Int64("limit", 0, "look at no more than N jobs (0 = all)")
	if err := parseFlags(fs, args); err != nil {
		return maintenance.BackfillSeenOptions{}, err
	}
	if *limit < 0 {
		return maintenance.BackfillSeenOptions{}, usageError(fs, "--limit must not be negative")
	}
	return maintenance.BackfillSeenOptions{DryRun: *dryRun, Limit: *limit}, nil
}

func parseDedupeFlags(args []string, stderr io.Writer) (maintenance.DedupeOptions, error) {
	fs := flag.NewFlagSet("dedupe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "count the duplicated URLs and show examples, write nothing, take no lock")
	if err := parseFlags(fs, args); err != nil {
		return maintenance.DedupeOptions{}, err
	}
	return maintenance.DedupeOptions{DryRun: *dryRun, Examples: dedupeExamples}, nil
}

// defaultVerifyDelay is the gap between two requests of verify-listings to one portal
// without --delay: at most one request per second.
const defaultVerifyDelay = time.Second

func parseVerifyFlags(args []string, stderr io.Writer) (maintenance.VerifyListingsOptions, error) {
	fs := flag.NewFlagSet("verify-listings", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "count the candidates; no request to the portal, nothing written, take no lock")
	limit := fs.Int64("limit", 0, "check at most N candidates, newest stored first (0 = all)")
	only := fs.String("only", string(maintenance.VerifyAll), "candidates: all, uncertain or unknown (without lastSeen)")
	delay := fs.Duration("delay", defaultVerifyDelay,
		"minimum gap between two requests to one portal; the scraper's request_delay applies if larger")
	if err := parseFlags(fs, args); err != nil {
		return maintenance.VerifyListingsOptions{}, err
	}
	if *limit < 0 {
		return maintenance.VerifyListingsOptions{}, usageError(fs, "--limit must not be negative")
	}
	if *delay < 0 {
		return maintenance.VerifyListingsOptions{}, usageError(fs, "--delay must not be negative")
	}
	scope, err := maintenance.ParseVerifyScope(*only)
	if err != nil {
		return maintenance.VerifyListingsOptions{}, usageError(fs, err.Error())
	}
	return maintenance.VerifyListingsOptions{DryRun: *dryRun, Limit: *limit, Only: scope, Delay: *delay}, nil
}

func parseReprocessFlags(args []string, stderr io.Writer) (maintenance.ReprocessOptions, error) {
	fs := flag.NewFlagSet("reprocess", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "only count the selected jobs; no LLM call, nothing written")
	preview := fs.Bool("preview", false, "call the LLM, write nothing, print the field changes per job (5 jobs unless --limit)")
	allowEmpty := fs.Bool("allow-empty", false,
		"let an empty result value replace a non-empty stored one, and write isActive and remote even if the source does not state them")
	limit := fs.Int64("limit", 0, "process at most N jobs, newest source data first (0 = all)")
	since := fs.String("since", "", "only source data fetched on or after DATE (YYYY-MM-DD in UTC, or RFC 3339)")
	scraper := fs.String("scraper", "", "only jobs of this scraper key from the config (e.g. jobsch)")
	if err := parseFlags(fs, args); err != nil {
		return maintenance.ReprocessOptions{}, err
	}
	if *limit < 0 {
		return maintenance.ReprocessOptions{}, usageError(fs, "--limit must not be negative")
	}
	if *dryRun && *preview {
		return maintenance.ReprocessOptions{}, usageError(fs, "--dry-run and --preview exclude each other")
	}
	opts := maintenance.ReprocessOptions{
		DryRun: *dryRun, Preview: *preview, AllowEmpty: *allowEmpty, Limit: *limit, Scraper: *scraper,
	}
	if *since != "" {
		t, err := parseSince(*since)
		if err != nil {
			return maintenance.ReprocessOptions{}, usageError(fs, err.Error())
		}
		opts.Since = t
	}
	return opts, nil
}

// parseSince reads a date (YYYY-MM-DD, midnight UTC) or an RFC 3339 time.
func parseSince(s string) (time.Time, error) {
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("--since %q is neither YYYY-MM-DD nor RFC 3339", s)
}

// parseFlags parses args into fs and rejects positional arguments.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageError(fs, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	return nil
}

func usageError(fs *flag.FlagSet, msg string) error {
	_, _ = fmt.Fprintf(fs.Output(), "%s: %s\n", fs.Name(), msg)
	fs.Usage()
	return errBadUsage
}

var errBadUsage = errors.New("bad usage")

// flagExit maps a flag parsing error to the exit code: -h is no error.
func flagExit(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return exitOK
	}
	return exitUsage
}

// commandExit maps the result of a command to the exit code. A command that finished
// without error exits with 0, even if a signal arrived after it was done.
func commandExit(ctx context.Context, err error, stderr io.Writer) int {
	switch {
	case err == nil:
		return exitOK
	case ctx.Err() != nil:
		_, _ = fmt.Fprintln(stderr, "interrupted; the work done so far is kept")
		return exitInterrupted
	}
	_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
	return exitFailed
}
