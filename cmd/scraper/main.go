package main

import (
	"context"
	"errors"
	"io/fs"
	"job-scraper/internal/app"
	"job-scraper/internal/apperrors"
	"os"
	"os/signal"
	"syscall"

	"github.com/joho/godotenv"
	"github.com/rs/zerolog/log"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	// Containers get their settings as real environment variables, not from a .env file.
	if os.Getenv("JOBSCRAPER_IN_CONTAINER") != "true" {
		if err := loadDotEnv(".env"); err != nil {
			log.Warn().Err(err).Msg("Error loading .env file")
		}
	}

	// App-wide base context: cancelled on SIGINT/SIGTERM and passed to every scrape run
	// and command.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// After the first signal the default handling is back: a second Ctrl-C terminates
	// at once, while the command or the server winds down after the first.
	context.AfterFunc(ctx, stop)

	return dispatch(ctx, args, defaultRunners(stop), os.Stdout, os.Stderr)
}

// runServer starts the API server, the scheduler and the metrics server and runs until
// ctx ends; stop restores the default signal handling once shutdown begins.
func runServer(ctx context.Context, stop context.CancelFunc) int {
	application, err := app.New(ctx)
	if err != nil {
		log.Error().Err(apperrors.NewBaseError(
			apperrors.ErrCodeInitialization,
			"Failed to initialize application",
			err,
		)).Msg("Application startup failed")
		return 1
	}

	log.Info().Msg("Application initialized, starting...")
	runErr := make(chan error, 1)
	go func() { runErr <- application.Run(ctx) }()

	exitCode := 0
	select {
	case err := <-runErr:
		if err != nil {
			log.Error().Err(err).Msg("Application failed")
			exitCode = 1
		}
	case <-ctx.Done():
	}
	// Restore default signal handling: a second SIGINT/SIGTERM terminates immediately.
	stop()

	log.Info().Msg("Shutting down gracefully...")
	// Shutdown logs its own closing line ("Shutdown complete" or "Shutdown incomplete").
	if err := application.Shutdown(ctx); err != nil {
		exitCode = 1
	}
	return exitCode
}

// loadDotEnv loads path into the environment (variables already set win). A missing
// file is normal (containers, CI, settings from the shell) and only logged at debug
// level; any other error, e.g. a syntax error in the file, is returned.
func loadDotEnv(path string) error {
	err := godotenv.Load(path)
	if errors.Is(err, fs.ErrNotExist) {
		log.Debug().Str("path", path).Msg("No .env file, using the environment only")
		return nil
	}
	return err
}
