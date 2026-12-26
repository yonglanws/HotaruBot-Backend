package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"sync"

	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/service"
)

type Server struct {
	cfg config.Config
	svc *service.Service
	mux *http.ServeMux

	metricsMu    sync.Mutex
	statusCounts map[int]uint64
}

func New(cfg config.Config, svc *service.Service) *Server {
	s := &Server{
		cfg:          cfg,
		svc:          svc,
		mux:          http.NewServeMux(),
		statusCounts: make(map[int]uint64),
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.middleware(s.dispatch())
}

// dispatch resolves the one ambiguous binding path: a sender whose userId is
// literally "save-access" must still be able to list bindings at
// /v1/bindings/{platform}/save-access. Bindings IDs are always positive
// integers, so a non-numeric first segment is the list route.
func (s *Server) dispatch() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if platform, ok := bindingListConflictPath(r.URL.Path); ok {
				r.SetPathValue("platform", platform)
				r.SetPathValue("userID", "save-access")
				s.bdonScope(s.handleListBindings, metadataScope).ServeHTTP(w, r)
				return
			}
		}
		s.mux.ServeHTTP(w, r)
	})
}

func bindingListConflictPath(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "/v1/bindings/")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] != "save-access" {
		return "", false
	}
	if id, err := strconv.ParseInt(parts[0], 10, 64); err == nil && id > 0 {
		return "", false
	}
	return parts[0], true
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)

	// Prometheus text exposition. Admin-key gated: the cloud binds an internal
	// address, but the metrics still describe traffic and capacity.
	s.mux.Handle("GET /metrics", s.adminAuth(http.HandlerFunc(s.handleMetrics)))

	s.mux.Handle("GET /v1/status", s.auth(http.HandlerFunc(s.handleStatus)))
	s.mux.Handle("GET /v1/openplatform/invite", s.auth(http.HandlerFunc(s.handleOpenPlatformInvite)))
	s.mux.Handle("GET /v1/profile/{region}/{profileID}", s.auth(http.HandlerFunc(s.handleProfile)))
	s.mux.Handle("GET /v1/profile/{region}/{profileID}/card/{page}", s.auth(http.HandlerFunc(s.handleProfileCard)))
	s.mux.Handle("GET /v1/profiles/{region}", s.auth(http.HandlerFunc(s.handleProfiles)))
	s.mux.Handle("GET /v1/player/{region}/{playerID}/favorites", s.auth(http.HandlerFunc(s.handleFavorites)))
	s.mux.Handle("GET /v1/event/{region}/{eventID}/ranking", s.auth(http.HandlerFunc(s.handleEventRanking)))
	s.mux.Handle("GET /v1/challenge/{region}/{challengeMusicID}/ranking", s.auth(http.HandlerFunc(s.handleChallengeRanking)))
	s.mux.Handle("GET /v1/event/{region}/{eventID}/challenge-total-ranking", s.auth(http.HandlerFunc(s.handleChallengeTotalRanking)))
	s.mux.Handle("GET /v1/music/{region}/{musicID}/ranking", s.auth(http.HandlerFunc(s.handleMusicRanking)))
	s.mux.Handle("GET /v1/arena/{region}/{seasonID}/ranking/{rankingStart}/{rankingEnd}", s.auth(http.HandlerFunc(s.handleArenaRanking)))
	s.mux.Handle("GET /v1/arena/{region}/{seasonID}/player/{profileID}", s.auth(http.HandlerFunc(s.handleArenaPlayer)))
	s.mux.Handle("GET /v1/arena/{region}/{seasonID}/music/{musicID}/deck-trend", s.auth(http.HandlerFunc(s.handleArenaDeckTrend)))
	s.mux.Handle("GET /v1/event/{region}/{eventID}/deck/{playerID}", s.auth(http.HandlerFunc(s.handleEventDeck)))
	s.mux.Handle("GET /v1/circle/{region}/{circleID}", s.auth(http.HandlerFunc(s.handleCircle)))
	s.mux.Handle("GET /v1/circles/{region}/search", s.auth(http.HandlerFunc(s.handleCircleSearch)))
	s.mux.Handle("GET /v1/gacha/{region}/{gachaID}/rates", s.auth(http.HandlerFunc(s.handleGachaRates)))
	s.mux.Handle("GET /v1/announcements/{region}", s.auth(http.HandlerFunc(s.handleAnnouncements)))

	// Ranking history proxy. The old /v1/event/{region}/{eventID}/ranking
	// endpoint above stays untouched as the realtime fallback.
	s.mux.Handle("GET /v1/ranking/events/{region}", s.auth(http.HandlerFunc(s.handleRankingEvents)))
	s.mux.Handle("GET /v1/ranking/events/{region}/{eventID}/line", s.auth(http.HandlerFunc(s.handleRankingLine)))
	s.mux.Handle("GET /v1/ranking/events/{region}/{eventID}/history", s.auth(http.HandlerFunc(s.handleRankingHistory)))
	s.mux.Handle("POST /v1/ranking/events/sync", s.auth(http.HandlerFunc(s.handleRankingSync)))

	s.mux.Handle("POST /v1/binding-links", s.bdonScope(s.handleStartBindingLink, bindingLinkScope))
	s.mux.Handle("POST /v1/binding-links/status", s.bdonScope(s.handleBindingLinkStatus, bindingLinkScope))
	s.mux.Handle("POST /v1/bindings", s.bdonScope(s.handleCreateBinding, metadataScope))
	s.mux.Handle("GET /v1/bindings/{platform}/{userID}", s.bdonScope(s.handleListBindings, metadataScope))
	s.mux.Handle("PATCH /v1/bindings/{bindingID}/primary", s.bdonScope(s.handleSetPrimaryBinding, metadataScope))
	s.mux.Handle("DELETE /v1/bindings/{bindingID}", s.bdonScope(s.handleDeleteBinding, metadataScope))
	s.mux.Handle("GET /v1/bindings/{bindingID}/save-access", s.bdonScope(s.handleSaveAccess, deckScope))
	s.mux.Handle("GET /v1/preferences/{platform}/{userID}", s.bdonScope(s.handleGetUserPreference, metadataScope))
	s.mux.Handle("PUT /v1/preferences/{platform}/{userID}", s.bdonScope(s.handleSetUserPreference, metadataScope))

	s.mux.Handle("POST /v1/saves/import", s.bdonScope(s.handleImportSave, privateScope))
	s.mux.Handle("GET /v1/saves/progression/{bindingID}", s.bdonScope(s.handleSaveProgression, deckScope))
	s.mux.Handle("GET /v1/inventory/{bindingID}", s.bdonScope(s.handleInventory, privateScope))

	s.mux.Handle("POST /v1/deck/jobs", s.bdonScope(s.handleCreateDeckJob, deckScope))
	s.mux.Handle("GET /v1/deck/jobs/{jobID}", s.bdonScope(s.handleDeckJob, deckJobLookup))
	s.mux.Handle("POST /v1/deck/simulate", s.auth(http.HandlerFunc(s.handleCreateSimDeckJob)))
	s.mux.Handle("GET /v1/deck/simulate/{jobID}", s.auth(http.HandlerFunc(s.handleSimDeckJob)))
	s.mux.Handle("GET /v1/deck/catalog/{region}", s.auth(http.HandlerFunc(s.handleDeckCatalog)))

	s.mux.Handle("GET /v1/admin/status", s.adminAuth(http.HandlerFunc(s.handleAdminStatus)))
	s.mux.Handle("POST /v1/admin/cache/purge", s.adminAuth(http.HandlerFunc(s.handleAdminPurge)))
}
