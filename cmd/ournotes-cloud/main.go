package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"hotarubot/ournotes-cloud/internal/cache"
	"hotarubot/ournotes-cloud/internal/config"
	"hotarubot/ournotes-cloud/internal/httpapi"
	"hotarubot/ournotes-cloud/internal/secret"
	"hotarubot/ournotes-cloud/internal/service"
	"hotarubot/ournotes-cloud/internal/store"
	"hotarubot/ournotes-cloud/internal/upstream"
)

const version = "0.1.0"

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("configuration error", "error", err)
		os.Exit(1)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevelValue()})))

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		slog.Error("open database", "error", err)
		os.Exit(1)
	}
	defer st.Close()

	box, err := secret.New(cfg.SaveEncryptionKey, filepath.Join(cfg.DataDir, "save.key"))
	if err != nil {
		slog.Error("save encryption", "error", err)
		os.Exit(1)
	}

	gateway := upstream.NewGateway(cfg.MoenotesAPIBase, cfg.MoenotesAPIKey, int(cfg.UpstreamTimeout.Seconds()), cfg.UpstreamMaxConcurrency)
	open := upstream.NewOpenPlatform(cfg.OpenPlatformBase, cfg.OpenPlatformAppKey, int(cfg.UpstreamTimeout.Seconds()), cfg.UpstreamMaxConcurrency)
	router := upstream.NewRouter(cfg.UpstreamMode, gateway, open)

	svc := service.New(cfg, st, cache.New(st), box, router)
	if stale, err := svc.FailStaleDeckJobs(context.Background()); err != nil {
		slog.Warn("failed to close stale deck jobs", "error", err)
	} else if stale > 0 {
		slog.Info("closed stale deck jobs from the previous process", "count", stale)
	}
	handler := httpapi.New(cfg, svc)

	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		ticks := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				ticks++
				if deleted, err := svc.PurgeExpired(context.Background()); err != nil {
					slog.Warn("cache purge failed", "error", err)
				} else if deleted > 0 {
					slog.Info("cache purged", "deleted", deleted)
				}
				if ticks%6 == 0 {
					if deleted, err := svc.PurgeDeckJobs(context.Background()); err != nil {
						slog.Warn("deck job purge failed", "error", err)
					} else if deleted > 0 {
						slog.Info("deck jobs purged", "deleted", deleted)
					}
				}
			}
		}
	}()

	go func() {
		slog.Info("ournotes-cloud started",
			"version", version,
			"listen", cfg.ListenAddr,
			"upstream_mode", cfg.UpstreamMode,
			"gateway_configured", router.GatewayConfigured(),
			"open_platform_configured", router.OpenConfigured(),
			"haneoka_configured", cfg.HaneokaWorkerURL != "",
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("HTTP server failed", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		slog.Warn("graceful shutdown failed", "error", err)
	}
	slog.Info("ournotes-cloud stopped")
}
