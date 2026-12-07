package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"job-scraper/internal/api"
	"job-scraper/internal/apperrors"
	"job-scraper/internal/config"
	"job-scraper/internal/processor"
	"job-scraper/internal/scheduler"
	"job-scraper/internal/services"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
)

type App struct {
	cfg            *config.Config
	storage        storage.Storage
	scheduler      *scheduler.Scheduler
	processor      processor.JobProcessor
	scraperService *services.ScraperService
	api            *api.API
	server         *http.Server
}

func New(ctx context.Context) (*App, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeConfig, "Failed to load configuration", err)
	}

	initLogger(cfg)

	storage, err := initStorage(ctx, cfg)
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "Failed to initialize storage", err)
	}

	// From here on, a failure must close the storage opened above. The metrics
	// goroutine and the scraper service context stay behind; the process exits anyway.
	fail := func(err error) (*App, error) {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storageShutdownTimeout)
		defer cancel()
		if closeErr := storage.Close(closeCtx); closeErr != nil {
			log.Error().Err(closeErr).Msg("Failed to close storage after failed initialization")
		}
		return nil, err
	}

	scrapers := initScrapers(cfg)
	initMetrics(storage)

	// Initialisiere den Prozessor basierend auf der Konfiguration
	processor, err := initProcessor(cfg)
	if err != nil {
		return fail(apperrors.NewBaseError(apperrors.ErrCodeProcessing, "Failed to initialize processor", err))
	}

	scraperService := services.NewScraperService(ctx, storage, processor)

	sched, err := initScheduler(ctx, scraperService, scrapers, cfg)
	if err != nil {
		return fail(apperrors.NewBaseError(apperrors.ErrCodeInitialization, "Failed to initialize scheduler", err))
	}

	jobStatsService := services.NewJobStatisticsService(storage)

	apiHandler := api.NewAPI(scrapers, storage, processor, scraperService, jobStatsService)

	return &App{
		cfg:            cfg,
		storage:        storage,
		scheduler:      sched,
		processor:      processor,
		scraperService: scraperService,
		api:            apiHandler,
		server: &http.Server{
			Addr:    fmt.Sprintf(":%d", cfg.API.Port),
			Handler: apiHandler,
		},
	}, nil
}

func (a *App) Run(ctx context.Context) error {
	log.Info().Msg("Starting application...")

	// Start Prometheus server
	go func() {
		if err := startPrometheusServer(a.cfg.Prometheus.Port); err != nil {
			log.Error().Err(err).Msg("Failed to start Prometheus server")
		}
	}()

	// Start and verify API server
	if err := a.startAPIServer(ctx); err != nil {
		return fmt.Errorf("application startup failed: %w", err)
	}

	// Start scheduler (does not block; a no-op if Shutdown already stopped it)
	a.scheduler.Start(ctx)

	// Wait for context cancellation
	<-ctx.Done()
	return nil
}

func (a *App) startAPIServer(ctx context.Context) error {
	addr := fmt.Sprintf(":%d", a.cfg.API.Port)
	log.Info().Msgf("Starting API server on port %d", a.cfg.API.Port)

	// First check if port is available
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Error().Err(err).Msgf("Failed to start API server: port %d is not available", a.cfg.API.Port)
		return fmt.Errorf("port %d is not available: %w", a.cfg.API.Port, err)
	}

	// Start server with created listener
	serverErrChan := make(chan error, 1)
	go func() {
		if err := a.server.Serve(listener); err != nil && err != http.ErrServerClosed {
			serverErrChan <- err
			log.Error().Err(err).Msg("API server failed")
		}
	}()

	// Wait for either server error or successful startup
	select {
	case err := <-serverErrChan:
		return fmt.Errorf("API server failed to start: %w", err)
	case <-time.After(100 * time.Millisecond):
		// Verify server is running
		if err := a.verifyAPIServer(ctx); err != nil {
			return fmt.Errorf("API server verification failed: %w", err)
		}
	}

	log.Info().Msgf("Started API server on port %d", a.cfg.API.Port)
	return nil
}

// checks if the API server is responding
func (a *App) verifyAPIServer(ctx context.Context) error {
	// Give the server a moment to start
	time.Sleep(100 * time.Millisecond)

	// Create HTTP client with timeout
	client := &http.Client{
		Timeout: time.Second,
	}

	// Try to connect to health endpoint
	req, err := http.NewRequestWithContext(ctx, "GET",
		fmt.Sprintf("http://localhost:%d/health", a.cfg.API.Port), nil)
	if err != nil {
		return err
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check failed with status: %d", resp.StatusCode)
	}

	return nil
}

// Shutdown time budget: worst case runs + server + storage = 15 s + 5 s + 5 s = 25 s.
// The container stop grace period must be longer (docker-compose.yml stop_grace_period
// and Kubernetes terminationGracePeriodSeconds are both 30 s), or the process is killed
// mid-shutdown.
const (
	runsShutdownTimeout    = 15 * time.Second
	serverShutdownTimeout  = 5 * time.Second
	storageShutdownTimeout = 5 * time.Second
)

// shutdownSteps are the parts of the app that Shutdown stops, in this order.
type shutdownSteps struct {
	stopScheduler func()
	awaitRuns     func(context.Context) error
	stopServer    func(context.Context) error
	closeStorage  func(context.Context) error
}

type shutdownTimeouts struct {
	runs, server, storage time.Duration
}

var defaultShutdownTimeouts = shutdownTimeouts{
	runs:    runsShutdownTimeout,
	server:  serverShutdownTimeout,
	storage: storageShutdownTimeout,
}

// Shutdown stops the app in dependency order: no new scheduled runs, cancel and await
// running scrapes, stop the HTTP server, close storage last. ctx may already be
// cancelled (it usually is the signal context); each step gets its own timeout.
func (a *App) Shutdown(ctx context.Context) error {
	return shutdown(ctx, shutdownSteps{
		stopScheduler: a.scheduler.Stop,
		awaitRuns:     a.scraperService.Shutdown,
		stopServer:    a.server.Shutdown,
		closeStorage:  a.storage.Close,
	}, defaultShutdownTimeouts)
}

// shutdown runs every step even if an earlier one fails and returns all errors joined.
func shutdown(ctx context.Context, steps shutdownSteps, timeouts shutdownTimeouts) error {
	base := context.WithoutCancel(ctx)
	var errs []error

	steps.stopScheduler()

	runsCtx, cancelRuns := context.WithTimeout(base, timeouts.runs)
	defer cancelRuns()
	if err := steps.awaitRuns(runsCtx); err != nil {
		log.Error().Err(err).Msg("Running scrapes did not finish before the shutdown timeout")
		errs = append(errs, fmt.Errorf("wait for running scrapes: %w", err))
	}

	serverCtx, cancelServer := context.WithTimeout(base, timeouts.server)
	defer cancelServer()
	if err := steps.stopServer(serverCtx); err != nil {
		log.Error().Err(err).Msg("Failed to shutdown API server gracefully")
		errs = append(errs, fmt.Errorf("shutdown API server: %w", err))
	}

	// Storage is closed even if runs timed out above: their pending saves may then fail.
	// That is accepted, because the process exits right after Shutdown anyway.
	storageCtx, cancelStorage := context.WithTimeout(base, timeouts.storage)
	defer cancelStorage()
	if err := steps.closeStorage(storageCtx); err != nil {
		log.Error().Err(err).Msg("Failed to close storage")
		errs = append(errs, fmt.Errorf("close storage: %w", err))
	}

	return errors.Join(errs...)
}
