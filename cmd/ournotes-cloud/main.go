package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"hotarubot-backend/ournotes-cloud/internal/bootstrap"
	"hotarubot-backend/ournotes-cloud/internal/config"
)

const version = "0.1.0"

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("configuration error", "error", err)
		os.Exit(1)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevelValue()})))

	app, err := bootstrap.New(cfg, version)
	if err != nil {
		slog.Error("startup error", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := app.Run(ctx); err != nil {
		slog.Error("HTTP server failed", "error", err)
		os.Exit(1)
	}
}
