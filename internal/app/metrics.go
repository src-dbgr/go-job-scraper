package app

import (
	"context"
	"errors"
	"fmt"
	"job-scraper/internal/metrics"
	"job-scraper/internal/metrics/domains"
	"job-scraper/internal/storage"
	"job-scraper/internal/storage/mongodb"
	"net"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog/log"
)

func initMetrics(ctx context.Context, storage storage.Storage) {
	// Register existing collectors
	if err := registerJobCollector(prometheus.DefaultRegisterer, metrics.NewJobCollector(ctx, storage)); err != nil {
		log.Error().Err(err).Msg("Failed to register job metrics collector")
	}

	// Initialize connection tracking; it ends with ctx
	go trackConnections(ctx, storage)
}

// registerJobCollector registers c; a job collector registered by an earlier App in the
// same process is replaced, because it still reads from that App's storage.
func registerJobCollector(reg prometheus.Registerer, c *metrics.JobCollector) error {
	err := reg.Register(c)
	var already prometheus.AlreadyRegisteredError
	if !errors.As(err, &already) {
		return err
	}
	reg.Unregister(already.ExistingCollector)
	return reg.Register(c)
}

// trackConnections updates the active DB connections gauge every 15 s until ctx ends.
func trackConnections(ctx context.Context, storage storage.Storage) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		// Versuche, den konkreten MongoDB-Client zu erhalten
		if mongoClient, ok := storage.(*mongodb.Client); ok {
			if client := mongoClient.GetMongoClient(); client != nil {
				// Verwende den Mongo-Client für die Statistiken
				stats := float64(client.NumberSessionsInProgress())
				domains.DBConnectionsActive.Set(stats)
			}
		} else if decorator, ok := storage.(*mongodb.MetricsDecorator); ok {
			// Versuche den ursprünglichen Client aus dem Decorator zu bekommen
			if originalStorage := decorator.GetOriginalStorage(); originalStorage != nil {
				if mongoClient, ok := originalStorage.(*mongodb.Client); ok {
					if client := mongoClient.GetMongoClient(); client != nil {
						stats := float64(client.NumberSessionsInProgress())
						domains.DBConnectionsActive.Set(stats)
					}
				}
			}
		}
	}
}

// startPrometheusServer initiates the metrics server. Port 0 picks a free port.
func startPrometheusServer(ctx context.Context, port int) error {
	server, port, err := setupServer(ctx, port)
	if err != nil {
		return err
	}

	// Start server and verify it's running
	if err := runServerWithVerification(ctx, server, port); err != nil {
		return err
	}

	return nil
}

// setupServer starts serving metrics and returns the port actually bound.
func setupServer(ctx context.Context, port int) (*http.Server, int, error) {
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		log.Error().Err(err).Msg("Failed to create listener for Prometheus metrics server")
		return nil, 0, err
	}
	port = listener.Addr().(*net.TCPAddr).Port

	server := &http.Server{
		Handler:           promhttp.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
	}

	log.Info().Msgf("Starting Prometheus metrics server on port %d", port)

	// Start server in go routine
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Error().Err(err).Msg("Prometheus metrics server failed")
		}
	}()

	return server, port, nil
}

func runServerWithVerification(ctx context.Context, server *http.Server, port int) error {
	// Give the server a moment to start
	time.Sleep(150 * time.Millisecond)

	// Verify server is responding
	if err := selfCheck(ctx, fmt.Sprintf("http://localhost:%d/metrics", port)); err != nil {
		log.Error().Err(err).Msg("Failed to verify Prometheus metrics server")
		return err
	}

	log.Info().Msgf("Started Prometheus metrics server on port %d", port)
	return nil
}
