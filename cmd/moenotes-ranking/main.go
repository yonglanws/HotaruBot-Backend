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

type inflightTracker struct {
	mu      sync.Mutex
	count   int
	idle    chan struct{}
	closing bool
}

func (t *inflightTracker) enter() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closing {
		return false
	}
	if t.count == 0 {
		t.idle = make(chan struct{})
	}
	t.count++
	return true
}

func (t *inflightTracker) close() {
	t.mu.Lock()
	t.closing = true
	t.mu.Unlock()
}

func (t *inflightTracker) leave() {
	t.mu.Lock()
	t.count--
	if t.count == 0 && t.idle != nil {
		close(t.idle)
		t.idle = nil
	}
	t.mu.Unlock()
}

func (t *inflightTracker) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !t.enter() {
			http.Error(w, "service shutting down", http.StatusServiceUnavailable)
			return
		}
		defer t.leave()
		next.ServeHTTP(w, r)
	})
}

func (t *inflightTracker) wait(ctx context.Context) bool {
	for {
		t.mu.Lock()
		if t.count == 0 {
			t.mu.Unlock()
			return true
		}
		idle := t.idle
		t.mu.Unlock()
		select {
		case <-idle:
			// A new handler may have entered after the snapshot; loop and
			// wait for the replacement idle channel instead of reporting idle
			// while that handler is active.
		case <-ctx.Done():
			return false
		}
	}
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

	requestCtx, requestCancel := context.WithCancel(context.Background())
	defer requestCancel()
	inflight := &inflightTracker{}
	endpoints := []endpoint{{"api", &http.Server{
		Handler:           inflight.wrap(ranking.NewServer(store, cfg, logger).Handler()),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return requestCtx },
	}, apiListener}}
	if metricsListener != nil {
		endpoints = append(endpoints, endpoint{"metrics", &http.Server{
			Handler:           inflight.wrap(ranking.NewMetricsHandler(store, sampler)),
			ReadHeaderTimeout: 5 * time.Second,
			WriteTimeout:      5 * time.Second,
			IdleTimeout:       30 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return requestCtx },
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
	inflight.close()
	requestCancel()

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
	drainCtx, drainDone := context.WithTimeout(context.Background(), 15*time.Second)
	defer drainDone()
	if !inflight.wait(drainCtx) {
		logger.Warn("ranking: in-flight handlers did not finish before shutdown")
	}
	return serveErr
}
