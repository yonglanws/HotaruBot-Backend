package service

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hotarubot/ournotes-cloud/internal/cache"
	"hotarubot/ournotes-cloud/internal/config"
	"hotarubot/ournotes-cloud/internal/secret"
	"hotarubot/ournotes-cloud/internal/store"
	"hotarubot/ournotes-cloud/internal/upstream"
)

type Service struct {
	cfg      config.Config
	store    *store.Store
	cache    *cache.Cache
	box      *secret.Box
	upstream upstream.Provider
	worker   *http.Client
	deckSem  chan struct{}
}

func New(cfg config.Config, st *store.Store, c *cache.Cache, box *secret.Box, provider upstream.Provider) *Service {
	concurrency := cfg.DeckMaxConcurrent
	if concurrency < 1 {
		concurrency = 1
	}
	return &Service{
		cfg:      cfg,
		store:    st,
		cache:    c,
		box:      box,
		upstream: provider,
		worker:   &http.Client{Timeout: 180 * time.Second},
		deckSem:  make(chan struct{}, concurrency),
	}
}

type Status struct {
	UpstreamMode           string `json:"upstreamMode"`
	GatewayConfigured      bool   `json:"gatewayConfigured"`
	OpenPlatformConfigured bool   `json:"openPlatformConfigured"`
	HaneokaConfigured      bool   `json:"haneokaConfigured"`
	CacheEntries           int    `json:"cacheEntries"`
	Bindings               int    `json:"bindings"`
	SaveImports            int    `json:"saveImports"`
}

// OpenPlatformInvite returns the Client ID and the user-facing authorization
// link. The Client ID is public; the app Secret is never returned here.
func (s *Service) OpenPlatformInvite() (clientID, invite string, err error) {
	clientID = strings.TrimSpace(s.cfg.OpenPlatformClientID)
	if clientID == "" {
		return "", "", &upstream.Error{
			Status:   http.StatusServiceUnavailable,
			Code:     "client_id_not_configured",
			Message:  "OPEN_PLATFORM_CLIENT_ID is not configured",
			Upstream: "config",
		}
	}
	base := strings.TrimRight(strings.TrimSpace(s.cfg.OpenPlatformInvite), "/")
	if base == "" {
		base = "https://bdon.moe/open-platform"
	}
	return clientID, base + "?invite=" + url.QueryEscape(clientID), nil
}

func (s *Service) PurgeExpired(ctx context.Context) (int64, error) {
	return s.cache.PurgeExpired(ctx)
}

func (s *Service) PurgePrefix(ctx context.Context, prefix string) (int64, error) {
	return s.cache.PurgePrefix(ctx, prefix)
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	status := Status{
		UpstreamMode:      s.cfg.UpstreamMode,
		HaneokaConfigured: s.cfg.HaneokaWorkerURL != "",
	}
	if router, ok := s.upstream.(*upstream.Router); ok {
		status.GatewayConfigured = router.GatewayConfigured()
		status.OpenPlatformConfigured = router.OpenConfigured()
	}
	var err error
	if status.CacheEntries, err = s.cache.Count(ctx); err != nil {
		return status, err
	}
	if status.Bindings, err = s.store.CountBindings(ctx); err != nil {
		return status, err
	}
	if status.SaveImports, err = s.store.CountSaveImports(ctx); err != nil {
		return status, err
	}
	return status, nil
}
