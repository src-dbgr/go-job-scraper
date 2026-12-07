package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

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

const usageText = `Usage:
  job-scraper                 start the server (API, scheduler, metrics)
  job-scraper normalize [--dry-run] [--limit N]
                              apply the current normalization rules to stored jobs
  job-scraper help            show this help

All commands read the same configuration as the server (configs/config.yaml and
environment). Back up the database (mongodump) before normalize without --dry-run.
Run "job-scraper <command> -h" for the flags of a command.
`

// runners are the actions behind the commands; tests replace them.
type runners struct {
	server    func(ctx context.Context) int
	normalize func(ctx context.Context, opts maintenance.NormalizeOptions, out io.Writer) error
}

func defaultRunners(stop context.CancelFunc) runners {
	return runners{
		server:    func(ctx context.Context) int { return runServer(ctx, stop) },
		normalize: app.RunNormalize,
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

// commandExit maps the result of a command to the exit code.
func commandExit(ctx context.Context, err error, stderr io.Writer) int {
	switch {
	case ctx.Err() != nil:
		_, _ = fmt.Fprintln(stderr, "interrupted; the work done so far is kept")
		return exitInterrupted
	case err != nil:
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return exitFailed
	}
	return exitOK
}
