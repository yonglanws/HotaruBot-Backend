// Command moenotes-ranking runs the standalone ranking history service.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"hotarubot/ournotes-cloud/internal/ranking"
	"hotarubot/ournotes-cloud/internal/upstream"
)

func main() {
	cfg, err := ranking.LoadConfig()
	if err != nil {
		slog.Error("ranking: load config", "error", err)
		os.Exit(1)
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevelValue()}))
	slog.SetDefault(logger)

	store, err := ranking.Open(cfg.DBPath)
	if err != nil {
		logger.Error("ranking: open store", "error", err)
		os.Exit(1)
	}
	defer func() { _ = store.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go ranking.PruneLoop(ctx, store, cfg.RetentionRaw, cfg.RetentionPollLog, logger)

	if cfg.GatewayKey != "" {
		gateway := upstream.NewGateway(cfg.GatewayBase, cfg.GatewayKey,
			int(cfg.Timeout.Seconds()), cfg.SampleWorkers, 0)
		sampler := ranking.NewSampler(store, gateway, cfg.SamplerConfig(), logger)
		go sampler.Run(ctx)
		logger.Info("ranking: sampler enabled", "gateway", cfg.GatewayBase,
			"max_rps", cfg.MaxRPS, "workers", cfg.SampleWorkers)
	} else {
		logger.Warn("ranking: RANKING_GATEWAY_KEY is empty; sampler disabled")
	}

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           ranking.NewServer(store, cfg, logger).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	logger.Info("ranking: listening", "addr", cfg.ListenAddr, "db", cfg.DBPath)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("ranking: serve", "error", err)
		os.Exit(1)
	}
}
