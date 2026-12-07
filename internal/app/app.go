package app

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	if cfg.LocalConfigFile != "" {
		log.Info().Str("file", cfg.LocalConfigFile).Msg("Merged local config override")
	}

	store, err := initStorage(ctx, cfg)
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "Failed to initialize storage", err)
	}

	// From here on, a failure must close the storage opened above. The metrics
	// goroutine and the scraper service context stay behind; the process exits anyway.
	fail := func(err error) (*App, error) {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storageShutdownTimeout)
		defer cancel()
		if closeErr := store.Close(closeCtx); closeErr != nil {
			log.Error().Err(closeErr).Msg("Failed to close storage after failed initialization")
		}
		return nil, err
	}

	scrapers := initScrapers(cfg)
	initMetrics(ctx, store)

	// Initialise the processor from the configuration
	processor, err := initProcessor(cfg)
	if err != nil {
		return fail(apperrors.NewBaseError(apperrors.ErrCodeProcessing, "Failed to initialize processor", err))
	}

	serviceOpts := []services.Option{
		services.WithFailureThreshold(cfg.ScrapeFailureThreshold, cfg.ScrapeFailureMinJobs),
	}
	if sources, ok := store.(storage.SourceStore); ok {
		serviceOpts = append(serviceOpts, services.WithSourceStore(sources))
	}
	if seen, ok := store.(storage.SeenStore); ok {
		serviceOpts = append(serviceOpts, services.WithSeenStore(seen))
	}
	if locks, ok := store.(storage.Locker); ok {
		serviceOpts = append(serviceOpts, services.WithLocks(locks))
	}
	if opt := alertsOption(cfg, store); opt != nil {
		serviceOpts = append(serviceOpts, opt)
	}
	scraperService := services.NewScraperService(ctx, store, processor, cfg.ScrapeRunTimeout, serviceOpts...)

	sched, err := initScheduler(ctx, scraperService, scrapers, cfg)
	if err != nil {
		return fail(apperrors.NewBaseError(apperrors.ErrCodeInitialization, "Failed to initialize scheduler", err))
	}

	apiHandler := api.NewAPI(scrapers, store, processor, scraperService, services.NewStatsServices(store, listingOptions(cfg)), api.Options{
		Token:          cfg.API.Token,
		ScraperConfigs: cfg.Scrapers,
	})

	return &App{
		cfg:            cfg,
		storage:        store,
		scheduler:      sched,
		processor:      processor,
		scraperService: scraperService,
		api:            apiHandler,
		server:         newAPIServer(cfg.API.Port, apiHandler),
	}, nil
}

// listingOptions takes the listing settings and each scraper's default_pages (the
// window a scheduled run scrapes) from cfg.
func listingOptions(cfg *config.Config) services.ListingOptions {
	pages := make(map[string]int, len(cfg.Scrapers))
	for key, sc := range cfg.Scrapers {
		pages[key] = sc.DefaultPages
	}
	return services.ListingOptions{
		StaleAfter:     cfg.ListingStaleAfter,
		SafePageMargin: cfg.ListingSafePageMargin,
		Pages:          pages,
	}
}

// API server timeouts. readHeaderTimeout must stay well below serverShutdownTimeout:
// http.Server.Shutdown waits for connections that never sent a request (StateNew) until
// they are about 5 s old, and the header timeout is what closes them earlier.
const (
	readHeaderTimeout = 3 * time.Second
	readTimeout       = 15 * time.Second
	writeTimeout      = 60 * time.Second
	idleTimeout       = 60 * time.Second
)

func newAPIServer(port int, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}
}

// shutdownServer stops srv gracefully; if ctx expires first, it closes the remaining
// connections, so that no handler keeps running into the storage shutdown.
func shutdownServer(ctx context.Context, srv *http.Server) error {
	err := srv.Shutdown(ctx)
	if err != nil {
		if closeErr := srv.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}
	return err
}

func (a *App) Run(ctx context.Context) error {
	log.Info().Msg("Starting application...")

	// Start Prometheus server
	go func() {
		if err := startPrometheusServer(ctx, a.cfg.Prometheus.Port); err != nil {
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
	if exposedWithoutToken(addr, a.cfg.API.Token) {
		log.Warn().Str("addr", addr).
			Msg("API listens beyond localhost without api.token (API_TOKEN): anyone who reaches the port can trigger scrapes")
	}

	// First check if port is available
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", addr)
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

// exposedWithoutToken reports whether a server on addr is reachable from other hosts
// (not bound to a loopback address) while no API token is set.
func exposedWithoutToken(addr, token string) bool {
	if token != "" {
		return false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return true
	}
	if host == "localhost" {
		return false
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}

// verifyAPIServer checks that the API server answers on its health endpoint.
func (a *App) verifyAPIServer(ctx context.Context) error {
	// Give the server a moment to start
	time.Sleep(100 * time.Millisecond)
	return selfCheck(ctx, fmt.Sprintf("http://localhost:%d/health", a.cfg.API.Port))
}

// selfCheck sends one GET to a server of this process and expects 200. It uses its own
// transport without keep-alive: a connection pooled in http.DefaultTransport would stay
// open (possibly never used, if another request in the process raced for the pool) and
// delay the graceful shutdown of that server.
func selfCheck(ctx context.Context, url string) error {
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: time.Second, Transport: transport}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "job-scraper-selfcheck")

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // a Close error on a client response body is not actionable
	_, _ = io.Copy(io.Discard, resp.Body)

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
		stopServer:    func(ctx context.Context) error { return shutdownServer(ctx, a.server) },
		closeStorage:  a.storage.Close,
	}, defaultShutdownTimeouts)
}

// shutdown runs every step even if an earlier one fails and returns all errors joined.
// It ends with one log line: "Shutdown complete" or, on errors, "Shutdown incomplete".
func shutdown(ctx context.Context, steps shutdownSteps, timeouts shutdownTimeouts) error {
	start := time.Now()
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

	err := errors.Join(errs...)
	if err != nil {
		log.Error().Err(err).Dur("shutdown_duration", time.Since(start)).Msg("Shutdown incomplete")
	} else {
		log.Info().Dur("shutdown_duration", time.Since(start)).Msg("Shutdown complete")
	}
	return err
}
