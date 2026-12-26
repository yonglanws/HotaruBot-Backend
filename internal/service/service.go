package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/rankingclient"
	"hotarubot-backend/ournotes-cloud/internal/secret"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

// Store defines the persistence contract needed by Service.
type Store interface {
	cache.Backend
	Ping(ctx context.Context) error
	UpsertBinding(ctx context.Context, b model.Binding) (model.Binding, error)
	UpsertBindingWithOptions(ctx context.Context, b model.Binding, setPrimary bool, maxPerRegion int) (model.Binding, bool, error)
	BeginBindingLink(ctx context.Context, scope model.RequestScope, digest string, expires time.Time) error
	BindingLinkStartedAt(ctx context.Context, scope model.RequestScope) (time.Time, error)
	BindingLinkLast(ctx context.Context, scope model.RequestScope) (string, time.Time, error)
	BindingLink(ctx context.Context, scope model.RequestScope, digest string) (model.BindingLink, error)
	UpsertLinkedBinding(ctx context.Context, b model.Binding, maxPerRegion int, digest string) (model.Binding, error)
	CompleteBindingLink(ctx context.Context, scope model.RequestScope, digest string, maxPerRegion int, commits []model.BindingLinkCommit) ([]model.BindingLinkResult, error)
	FinishBindingLink(ctx context.Context, scope model.RequestScope, digest string, results []model.BindingLinkResult) error
	ExpireBindingLink(ctx context.Context, scope model.RequestScope, digest string) error
	GetBinding(ctx context.Context, id int64) (model.Binding, error)
	SetBindingProofPlatform(ctx context.Context, id int64, platform string) error
	GetBindingByUser(ctx context.Context, platform, userID, region string) (model.Binding, error)
	ListBindings(ctx context.Context, platform, userID string) ([]model.Binding, error)
	ListBindingsByRegion(ctx context.Context, platform, userID, region string) ([]model.Binding, error)
	SetPrimaryBinding(ctx context.Context, id int64, scope *model.RequestScope) (model.Binding, error)
	CountBindings(ctx context.Context) (int, error)
	DeleteBinding(ctx context.Context, id int64, scope *model.RequestScope) error
	DeleteBindingWithPromotion(ctx context.Context, id int64, scope *model.RequestScope) (int64, error)
	GetUserPreference(ctx context.Context, platform, userID string) (model.UserPreference, error)
	UpsertUserPreference(ctx context.Context, pref model.UserPreference) (model.UserPreference, error)
	SaveVersions(ctx context.Context, snapshot model.SaveSnapshot) (current, eligible int64, sourceVersion string, err error)
	UpsertSaveImport(ctx context.Context, snapshot model.SaveSnapshot, expectedVersion int64, playerBlob []byte, summary model.InventorySummary) (int64, error)
	GetSaveSummary(ctx context.Context, snapshot model.SaveSnapshot) (model.InventorySummary, error)
	GetSaveImport(ctx context.Context, snapshot model.SaveSnapshot) (playerBlob []byte, summary model.InventorySummary, err error)
	CountSaveImports(ctx context.Context) (int, error)
	CreateDeckJob(ctx context.Context, job model.DeckJob, snapshot model.SaveSnapshot) error
	StartDeckJob(ctx context.Context, id string, snapshot model.SaveSnapshot) error
	FailDeckJob(ctx context.Context, id, jobErr string) error
	SaveDeckResult(ctx context.Context, id string, snapshot model.SaveSnapshot, result json.RawMessage) error
	FailStaleDeckJobs(ctx context.Context, message string) (int64, error)
	PurgeDeckJobs(ctx context.Context, before time.Time, keep int) (int64, error)
	CountActiveDeckJobsForUser(ctx context.Context, platform, userID string) (int, error)
	LookupDeckJob(ctx context.Context, id string, scope model.RequestScope) (model.DeckJobRef, error)
	GetDeckJob(ctx context.Context, id string, snapshot model.SaveSnapshot) (model.DeckJob, error)
}

type deckTask struct {
	job      model.DeckJob
	scope    model.RequestScope
	snapshot model.SaveSnapshot
	simulate bool
}

type simDeckEntry struct {
	job       model.DeckJob
	callerKey string
	expiresAt time.Time
}

type Service struct {
	cfg               config.Config
	store             Store
	cache             *cache.Cache
	box               *secret.Box
	upstream          upstream.Provider
	arenaLookup       ArenaLookup
	arenaStaleMu      sync.Mutex
	arenaStale        map[string]arenaStaleEntry
	arenaStaleOrder   []string
	ranking           *rankingclient.Client
	worker            *http.Client
	deckQueue         chan deckTask
	simJobsMu         sync.Mutex
	simJobs           map[string]simDeckEntry
	simJobsOrder      []string
	saveOps           chan struct{}
	deckActive        atomic.Int64
	deckFailed        atomic.Uint64
	deckRuns          atomic.Uint64
	deckRunTime       atomic.Uint64
	deckCtx           context.Context
	deckCancel        context.CancelFunc
	deckWG            sync.WaitGroup
	flightCtx         context.Context
	flightCancel      context.CancelFunc
	flightMu          sync.Mutex
	flightClosed      bool
	flightWG          sync.WaitGroup
	importFlights     sharedFlightGroup
	linkFlights       sharedFlightGroup
	bindingLinkLocks  keyedLocker
	deckAdmissionLock keyedLocker
	ownerVerifier     SaveOwnerVerifier
}

// SaveOwnerVerifier checks current, independently established ownership. It
// must return ErrProofRequired if there is no usable grant, and must not reuse
// a proof revision after revocation/regrant or a change of download target.
// Implementations must be safe for concurrent use and must not trust caller
// context or a successful download as evidence of ownership.
type SaveOwnerVerifier interface {
	VerifySaveOwner(context.Context, model.SaveOwnerSubject) (model.SaveOwnerGrant, error)
}

func New(cfg config.Config, st Store, c *cache.Cache, box *secret.Box, provider upstream.Provider) *Service {
	return NewWithSaveOwnerVerifier(cfg, st, c, box, provider, nil)
}

// NewWithSaveOwnerVerifier accepts a trusted server-side dependency; there is
// no production verifier wired while an independent proof source is unavailable.
func NewWithSaveOwnerVerifier(cfg config.Config, st Store, c *cache.Cache, box *secret.Box, provider upstream.Provider, verifier SaveOwnerVerifier) *Service {
	concurrency := cfg.DeckMaxConcurrent
	if concurrency < 1 {
		concurrency = 1
	}
	queueSize := cfg.DeckQueueSize
	if queueSize < 1 {
		queueSize = max(16, concurrency*8)
	}
	deckCtx, deckCancel := context.WithCancel(context.Background())
	flightCtx, flightCancel := context.WithCancel(context.Background())
	var ranking *rankingclient.Client
	if cfg.RankingBase != "" {
		ranking = rankingclient.New(cfg.RankingBase, cfg.RankingAPIKey, cfg.RankingAdminKey, cfg.RankingClientTimeout)
	}
	s := &Service{
		cfg:      cfg,
		store:    st,
		cache:    c,
		box:      box,
		upstream: provider,
		ranking:  ranking,
		// Never redirect a private worker request (which contains the raw save).
		worker: &http.Client{Timeout: 180 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		deckQueue:     make(chan deckTask, queueSize),
		saveOps:       make(chan struct{}, maxConcurrentSaveOps),
		deckCtx:       deckCtx,
		deckCancel:    deckCancel,
		flightCtx:     flightCtx,
		flightCancel:  flightCancel,
		ownerVerifier: verifier,
	}
	for i := 0; i < concurrency; i++ {
		s.deckWG.Add(1)
		go s.deckWorker()
	}
	return s
}

func (s *Service) beginFlight() bool {
	s.flightMu.Lock()
	defer s.flightMu.Unlock()
	if s.flightClosed {
		return false
	}
	s.flightWG.Add(1)
	return true
}

// Close stops the deck worker pool and waits for active jobs and shared
// singleflight calls to exit before the caller closes the store.
func (s *Service) Close() {
	s.flightMu.Lock()
	s.flightClosed = true
	s.flightMu.Unlock()
	if s.flightCancel != nil {
		s.flightCancel()
	}
	if s.deckCancel != nil {
		s.deckCancel()
	}
	s.deckWG.Wait()
	s.flightWG.Wait()
	if s.cache != nil {
		s.cache.Close()
	}
}

type Status struct {
	UpstreamMode           string               `json:"upstreamMode"`
	GatewayConfigured      bool                 `json:"gatewayConfigured"`
	OpenPlatformConfigured bool                 `json:"openPlatformConfigured"`
	HaneokaConfigured      bool                 `json:"haneokaConfigured"`
	ArenaLookupConfigured  bool                 `json:"arenaLookupConfigured"`
	RankingConfigured      bool                 `json:"rankingConfigured"`
	OwnerVerifierMode      string               `json:"ownerVerifierMode,omitempty"`
	CacheEntries           int                  `json:"cacheEntries"`
	Bindings               int                  `json:"bindings"`
	SaveImports            int                  `json:"saveImports"`
	DeckQueueDepth         int                  `json:"deckQueueDepth"`
	DeckQueueCap           int                  `json:"deckQueueCap"`
	DeckActive             int64                `json:"deckActive"`
	DeckFailed             uint64               `json:"deckFailed"`
	DeckRuns               uint64               `json:"deckRuns"`
	DeckRunSeconds         float64              `json:"deckRunSeconds"`
	Cache                  cache.Stats          `json:"cache"`
	Upstream               *upstream.Stats      `json:"upstream,omitempty"`
	Ranking                *rankingclient.Stats `json:"ranking,omitempty"`
}

// Ready verifies that the backing database is reachable.
func (s *Service) Ready(ctx context.Context) error {
	return s.store.Ping(ctx)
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
	if base == "" || base == "https://bdon.moe/open-platform" {
		base = "https://bdon.moe/account"
	}
	return clientID, base + "?invite=" + url.QueryEscape(clientID), nil
}

func (s *Service) PurgeExpired(ctx context.Context) (int64, error) {
	return s.cache.PurgeExpired(ctx)
}

func (s *Service) PurgePrefix(ctx context.Context, prefix string) (int64, error) {
	deleted, err := s.cache.PurgePrefix(ctx, prefix)
	// Keep the in-process arena stale fallback table consistent with admin
	// cache purges so cleared snapshots cannot resurface during an upstream
	// outage. The returned deleted count keeps its L2-row semantics.
	s.arenaStaleMu.Lock()
	if len(s.arenaStale) > 0 {
		kept := s.arenaStaleOrder[:0]
		for _, k := range s.arenaStaleOrder {
			if strings.HasPrefix(k, prefix) {
				delete(s.arenaStale, k)
				continue
			}
			kept = append(kept, k)
		}
		clear(s.arenaStaleOrder[len(kept):])
		s.arenaStaleOrder = kept
	}
	s.arenaStaleMu.Unlock()
	return deleted, err
}

// RuntimeStatus reports in-process counters without depending on SQLite.
func (s *Service) RuntimeStatus() Status {
	status := Status{
		UpstreamMode:          s.cfg.UpstreamMode,
		HaneokaConfigured:     s.cfg.HaneokaWorkerURL != "",
		ArenaLookupConfigured: s.arenaLookup != nil,
		RankingConfigured:     s.ranking != nil,
		OwnerVerifierMode:     s.cfg.OwnerVerifierMode,
		DeckQueueDepth:        len(s.deckQueue),
		DeckQueueCap:          cap(s.deckQueue),
		DeckActive:            s.deckActive.Load(),
		DeckFailed:            s.deckFailed.Load(),
		DeckRuns:              s.deckRuns.Load(),
		DeckRunSeconds:        float64(s.deckRunTime.Load()) / float64(time.Second),
		Cache:                 s.cache.Stats(),
	}
	if s.ranking != nil {
		stats := s.ranking.Stats()
		status.Ranking = &stats
	}
	if router, ok := s.upstream.(*upstream.Router); ok {
		status.GatewayConfigured = router.GatewayConfigured()
		status.OpenPlatformConfigured = router.OpenConfigured()
		stats := router.Stats()
		status.Upstream = &stats
	}
	return status
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	status := s.RuntimeStatus()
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
