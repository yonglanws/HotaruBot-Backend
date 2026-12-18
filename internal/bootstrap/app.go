package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// App owns the initialized dependencies and HTTP server lifecycle.
type App struct {
	cfg           config.Config
	version       string
	store         *store.Store
	service       *service.Service
	router        *upstream.Router
	httpServer    *http.Server
	maintenanceWG sync.WaitGroup
}

func New(cfg config.Config, version string) (*App, error) {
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
		MaxHeaderBytes:    64 << 10,
	}

	return &App{
		cfg:        cfg,
		version:    version,
		store:      st,
		service:    svc,
		router:     router,
		httpServer: httpServer,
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
		slog.Info("ournotes-cloud started",
			"version", a.version,
			"listen", a.cfg.ListenAddr,
			"upstream_mode", a.cfg.UpstreamMode,
			"gateway_configured", a.router.GatewayConfigured(),
			"open_platform_configured", a.router.OpenConfigured(),
			"haneoka_configured", a.cfg.HaneokaWorkerURL != "",
			"arena_lookup_configured", a.cfg.ArenaLookupBase != "",
			"owner_verifier_mode", a.cfg.OwnerVerifierMode,
		)
		if err := a.httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			cancel()
		}
		close(errCh)
	}()

	<-runCtx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()
	if err := a.httpServer.Shutdown(shutdownCtx); err != nil {
		slog.Warn("graceful shutdown failed", "error", err)
	}
	slog.Info("ournotes-cloud stopped")
	return <-errCh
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
			purgeCtx, purgeCancel := context.WithTimeout(ctx, 30*time.Second)
			if err := a.store.PurgeBindingLinks(purgeCtx); err != nil {
				slog.Warn("expired binding link purge failed")
			}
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
