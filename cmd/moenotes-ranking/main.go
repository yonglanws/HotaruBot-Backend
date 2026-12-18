// Command moenotes-ranking runs the standalone ranking history service.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/ranking"
)

func main() {
	cfg, err := ranking.LoadConfig()
	if err != nil {
		slog.Error("ranking: load config", "error", err)
		os.Exit(1)
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevelValue()}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, logger); err != nil {
		logger.Error("ranking: start or serve", "error", err)
		os.Exit(1)
	}
}

type endpoint struct {
	name     string
	server   *http.Server
	listener net.Listener
}

func run(ctx context.Context, cfg ranking.Config, logger *slog.Logger) error {
	// Bind both sockets before starting any goroutines. An explicitly enabled
	// but unavailable metrics address is a startup error, not a silent disable.
	apiListener, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return errors.New("cannot bind RANKING_LISTEN_ADDR")
	}
	defer func() { _ = apiListener.Close() }()

	var metricsListener net.Listener
	if cfg.MetricsAddr != "" {
		metricsListener, err = net.Listen("tcp", cfg.MetricsAddr)
		if err != nil {
			return errors.New("cannot bind RANKING_METRICS_ADDR")
		}
		defer func() { _ = metricsListener.Close() }()
	}

	store, err := ranking.Open(cfg.DBPath)
	if err != nil {
		return errors.New("cannot open ranking database; check RANKING_DB_PATH and permissions")
	}
	defer func() { _ = store.Close() }()

	var sampler *ranking.Sampler
	if provider, detail, enabled := ranking.NewSamplerProvider(cfg); enabled {
		sampler = ranking.NewSampler(store, provider, cfg.SamplerConfig(), logger)
		logger.Info("ranking: sampler enabled", "upstream_mode", detail)
	} else {
		logger.Warn("ranking: sampler disabled", "reason", detail)
	}

	endpoints := []endpoint{{"api", &http.Server{
		Handler:           ranking.NewServer(store, cfg, logger).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}, apiListener}}
	if metricsListener != nil {
		endpoints = append(endpoints, endpoint{"metrics", &http.Server{
			Handler:           ranking.NewMetricsHandler(store, sampler),
			ReadHeaderTimeout: 5 * time.Second,
			WriteTimeout:      5 * time.Second,
			IdleTimeout:       30 * time.Second,
		}, metricsListener})
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var workers sync.WaitGroup
	workers.Go(func() { ranking.PruneLoop(ctx, store, cfg.RetentionRaw, cfg.RetentionPollLog, logger) })
	if sampler != nil {
		workers.Go(func() { sampler.Run(ctx) })
	}

	serveErrors := make(chan error, len(endpoints))
	for _, ep := range endpoints {
		logger.Info("ranking: listening", "listener", ep.name)
		workers.Go(func() {
			if err := ep.server.Serve(ep.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				serveErrors <- errors.New(ep.name + " listener failed")
			}
		})
	}
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-serveErrors:
	}
	cancel()

	shutdownCtx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	for _, ep := range endpoints {
		workers.Go(func() {
			if err := ep.server.Shutdown(shutdownCtx); err != nil {
				logger.Warn("ranking: forced listener shutdown", "listener", ep.name)
				_ = ep.server.Close()
			}
		})
	}
	workers.Wait()
	return serveErr
}
