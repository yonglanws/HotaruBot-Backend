package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/httpapi"
	"hotarubot-backend/ournotes-cloud/internal/secret"
	"hotarubot-backend/ournotes-cloud/internal/service"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

// inflightTracker counts active HTTP handlers so forced shutdown can wait for
// them to unwind before the deferred store close runs.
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
			// A new handler may have entered after the idle snapshot; loop
			// and wait for the new zero-count idle channel.
		case <-ctx.Done():
			return false
		}
	}
}

// App owns the initialized dependencies and HTTP server lifecycle.
type App struct {
	cfg           config.Config
	version       string
	store         *store.Store
	service       *service.Service
	router        *upstream.Router
	httpServer    *http.Server
	listener      net.Listener
	inflight      *inflightTracker
	maintenanceWG sync.WaitGroup
}

func New(cfg config.Config, version string) (*App, error) {
	// Bind the HTTP listener before touching SQLite, the encryption key or
	// FailStaleDeckJobs. Otherwise two instances started with the same DB and a
	// conflicting port would both mutate the database (and fail the running
	// instance's deck jobs) before discovering the port is already in use.
	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", cfg.ListenAddr, err)
	}
	bound := false
	defer func() {
		if !bound {
			_ = ln.Close()
		}
	}()

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	box, err := secret.New(cfg.SaveEncryptionKey, filepath.Join(cfg.DataDir, "save.key"))
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("save encryption: %w", err)
	}
	st.SetSummaryCipher(box)
	if migrated, err := st.EncryptPlaintextSummaries(context.Background()); err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("encrypt legacy save summaries: %w", err)
	} else if migrated > 0 {
		slog.Info("encrypted legacy save summaries", "count", migrated)
	}

	timeoutSeconds := upstream.CeilTimeoutSeconds(cfg.UpstreamTimeout)
	gateway := upstream.NewGateway(cfg.MoenotesAPIBase, cfg.MoenotesAPIKey, timeoutSeconds, cfg.UpstreamMaxConcurrency, cfg.GatewayRPS)
	open := upstream.NewOpenPlatform(cfg.OpenPlatformBase, cfg.OpenPlatformAppKey, timeoutSeconds, cfg.UpstreamMaxConcurrency, cfg.OpenPlatformRPS)
	router := upstream.NewRouter(cfg.UpstreamMode, gateway, open)

	verifier, err := service.NewSaveOwnerVerifier(cfg, router)
	if err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("save owner verifier: %w", err)
	}

	svc := service.NewWithSaveOwnerVerifier(cfg, st, cache.New(st), box, router, verifier)
	if cfg.ArenaLookupBase != "" {
		svc.SetArenaLookup(upstream.NewHaneoka(cfg.ArenaLookupBase, cfg.ArenaLookupTimeout, cfg.UpstreamMaxConcurrency, cfg.UpstreamRPS))
	}
	if stale, err := svc.FailStaleDeckJobs(context.Background()); err != nil {
		svc.Close()
		_ = st.Close()
		return nil, fmt.Errorf("close stale deck jobs: %w", err)
	} else if stale > 0 {
		slog.Info("closed stale deck jobs from the previous process", "count", stale)
	}

	handler := httpapi.New(cfg, svc)
	inflight := &inflightTracker{}
	baseHandler := handler.Handler()
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !inflight.enter() {
			http.Error(w, "service shutting down", http.StatusServiceUnavailable)
			return
		}
		defer inflight.leave()
		baseHandler.ServeHTTP(w, r)
	})
	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           wrapped,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	bound = true
	return &App{
		cfg:        cfg,
		version:    version,
		store:      st,
		service:    svc,
		router:     router,
		httpServer: httpServer,
		listener:   ln,
		inflight:   inflight,
	}, nil
}

func (a *App) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		a.maintenanceWG.Wait()
		a.service.Close()
		_ = a.store.Close()
	}()

	a.maintenanceWG.Add(1)
	go func() {
		defer a.maintenanceWG.Done()
		a.maintenanceLoop(runCtx)
	}()

	errCh := make(chan error, 1)
	go func() {
		listenLabel := a.cfg.ListenAddr
		if a.listener != nil {
			listenLabel = a.listener.Addr().String()
		}
		slog.Info("ournotes-cloud started",
			"version", a.version,
			"listen", listenLabel,
			"upstream_mode", a.cfg.UpstreamMode,
			"gateway_configured", a.router.GatewayConfigured(),
			"open_platform_configured", a.router.OpenConfigured(),
			"haneoka_configured", a.cfg.HaneokaWorkerURL != "",
			"arena_lookup_configured", a.cfg.ArenaLookupBase != "",
			"owner_verifier_mode", a.cfg.OwnerVerifierMode,
		)
		var serveErr error
		if a.listener != nil {
			serveErr = a.httpServer.Serve(a.listener)
		} else {
			serveErr = a.httpServer.ListenAndServe()
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			cancel()
		}
		close(errCh)
	}()

	<-runCtx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()
	var shutdownErr error
	if err := a.httpServer.Shutdown(shutdownCtx); err != nil {
		shutdownErr = err
		slog.Warn("graceful shutdown failed; forcing connections closed", "error", err)
		// Stop admitting new handlers before closing active connections so the
		// inflight count cannot rise again once wait observes zero.
		if a.inflight != nil {
			a.inflight.close()
		}
		if closeErr := a.httpServer.Close(); closeErr != nil && !errors.Is(closeErr, http.ErrServerClosed) {
			slog.Warn("forced HTTP server close failed", "error", closeErr)
		}
		// Server.Close cancels active request contexts; give handlers a short
		// drain window so the deferred store/service close cannot race them.
		drainCtx, drainCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if a.inflight != nil && !a.inflight.wait(drainCtx) {
			shutdownErr = fmt.Errorf("%w: in-flight handlers did not finish", shutdownErr)
			slog.Warn("in-flight handlers still active after forced shutdown")
		}
		drainCancel()
	}
	serveErr := <-errCh
	slog.Info("ournotes-cloud stopped")
	if shutdownErr != nil {
		return fmt.Errorf("graceful shutdown: %w", shutdownErr)
	}
	return serveErr
}

func (a *App) maintenanceLoop(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ticks++
			// Give each maintenance job its own independent timeout budget so
			// a slow binding-link purge cannot starve cache expiry purge of time.
			linkCtx, linkCancel := context.WithTimeout(ctx, 30*time.Second)
			if err := a.store.PurgeBindingLinks(linkCtx); err != nil {
				slog.Warn("expired binding link purge failed", "error", err)
			}
			linkCancel()
			purgeCtx, purgeCancel := context.WithTimeout(ctx, 30*time.Second)
			deleted, err := a.service.PurgeExpired(purgeCtx)
			purgeCancel()
			if err != nil {
				slog.Warn("cache purge failed", "error", err)
			} else if deleted > 0 {
				slog.Info("cache purged", "deleted", deleted)
			}
			if ticks%6 == 0 {
				purgeCtx, purgeCancel = context.WithTimeout(ctx, 30*time.Second)
				deleted, err = a.service.PurgeDeckJobs(purgeCtx)
				purgeCancel()
				if err != nil {
					slog.Warn("deck job purge failed", "error", err)
				} else if deleted > 0 {
					slog.Info("deck jobs purged", "deleted", deleted)
				}
			}
		}
	}
}
