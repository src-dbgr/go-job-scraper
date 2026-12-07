package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"job-scraper/internal/config"
	"job-scraper/internal/logging"
	"job-scraper/internal/maintenance"
	"job-scraper/internal/storage/mongodb"

	"github.com/rs/zerolog/log"
)

// The command-line commands below use the same configuration as the server
// (configs/config.yaml plus environment) but start neither the API, the scheduler nor
// the metrics server. They log to stderr and print their report to out.

// commandEnv is what every command needs: the configuration and the MongoDB client.
type commandEnv struct {
	cfg   *config.Config
	store *mongodb.Client
}

func openCommandEnv(ctx context.Context) (*commandEnv, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, fmt.Errorf("load configuration: %w", err)
	}
	logging.InitLoggerTo(cfg.Logging.Level, os.Stderr)
	store, err := mongodb.NewClient(ctx, cfg.MongoDB.URI, cfg.MongoDB.Database)
	if err != nil {
		return nil, fmt.Errorf("connect to MongoDB: %w", err)
	}
	return &commandEnv{cfg: cfg, store: store}, nil
}

// close disconnects from MongoDB, also after ctx was cancelled (SIGINT).
func (e *commandEnv) close(ctx context.Context) {
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storageShutdownTimeout)
	defer cancel()
	if err := e.store.Close(closeCtx); err != nil {
		log.Warn().Err(err).Msg("Failed to close storage")
	}
}

// RunNormalize applies the current normalization rules to the stored jobs (see
// maintenance.Normalize).
func RunNormalize(ctx context.Context, opts maintenance.NormalizeOptions, out io.Writer) error {
	env, err := openCommandEnv(ctx)
	if err != nil {
		return err
	}
	defer env.close(ctx)
	_, err = maintenance.Normalize(ctx, env.store, opts, out)
	return err
}

// RunReprocess runs the stored source data of the selected jobs through the configured
// LLM processor again (see maintenance.Reprocess). Unless it is a dry run (which does
// not set up the processor), it holds the maintenance lock, so that the server starts
// no scrape run meanwhile; it fails at once if another process holds the lock.
func RunReprocess(ctx context.Context, opts maintenance.ReprocessOptions, out io.Writer) error {
	env, err := openCommandEnv(ctx)
	if err != nil {
		return err
	}
	defer env.close(ctx)

	if opts.DryRun {
		_, err = maintenance.Reprocess(ctx, env.store, nil, opts, out)
		return err
	}
	proc, err := initProcessor(env.cfg)
	if err != nil {
		return fmt.Errorf("initialize processor: %w", err)
	}
	lockCtx, release, err := maintenance.HoldLock(ctx, env.store, maintenance.LockOwner("job-scraper reprocess"),
		maintenance.LockTTL, maintenance.LockHeartbeat)
	if err != nil {
		return err
	}
	defer release()
	_, err = maintenance.Reprocess(lockCtx, env.store, proc, opts, out)
	if cause := context.Cause(lockCtx); ctx.Err() == nil && errors.Is(cause, maintenance.ErrLockLost) {
		return fmt.Errorf("reprocess stopped: %w", cause)
	}
	return err
}
