package httpapi

import (
	"net/http"

	"hotarubot/ournotes-cloud/internal/config"
	"hotarubot/ournotes-cloud/internal/service"
)

type Server struct {
	cfg config.Config
	svc *service.Service
	mux *http.ServeMux
}

func New(cfg config.Config, svc *service.Service) *Server {
	s := &Server{cfg: cfg, svc: svc, mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.middleware(s.mux)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)

	s.mux.Handle("GET /v1/status", s.auth(http.HandlerFunc(s.handleStatus)))
	s.mux.Handle("GET /v1/openplatform/invite", s.auth(http.HandlerFunc(s.handleOpenPlatformInvite)))
	s.mux.Handle("GET /v1/profile/{region}/{profileID}", s.auth(http.HandlerFunc(s.handleProfile)))
	s.mux.Handle("GET /v1/profile/{region}/{profileID}/card/{page}", s.auth(http.HandlerFunc(s.handleProfileCard)))
	s.mux.Handle("GET /v1/profiles/{region}", s.auth(http.HandlerFunc(s.handleProfiles)))
	s.mux.Handle("GET /v1/player/{region}/{playerID}/favorites", s.auth(http.HandlerFunc(s.handleFavorites)))
	s.mux.Handle("GET /v1/event/{region}/{eventID}/ranking", s.auth(http.HandlerFunc(s.handleEventRanking)))
	s.mux.Handle("GET /v1/event/{region}/{eventID}/deck/{playerID}", s.auth(http.HandlerFunc(s.handleEventDeck)))
	s.mux.Handle("GET /v1/gacha/{region}/{gachaID}/rates", s.auth(http.HandlerFunc(s.handleGachaRates)))
	s.mux.Handle("GET /v1/announcements/{region}", s.auth(http.HandlerFunc(s.handleAnnouncements)))

	// Ranking history proxy. The old /v1/event/{region}/{eventID}/ranking
	// endpoint above stays untouched as the realtime fallback.
	s.mux.Handle("GET /v1/ranking/events/{region}", s.auth(http.HandlerFunc(s.handleRankingEvents)))
	s.mux.Handle("GET /v1/ranking/events/{region}/{eventID}/line", s.auth(http.HandlerFunc(s.handleRankingLine)))
	s.mux.Handle("GET /v1/ranking/events/{region}/{eventID}/history", s.auth(http.HandlerFunc(s.handleRankingHistory)))
	s.mux.Handle("POST /v1/ranking/events/sync", s.auth(http.HandlerFunc(s.handleRankingSync)))

	s.mux.Handle("POST /v1/bindings", s.auth(http.HandlerFunc(s.handleCreateBinding)))
	s.mux.Handle("GET /v1/bindings/{platform}/{userID}", s.auth(http.HandlerFunc(s.handleListBindings)))
	s.mux.Handle("DELETE /v1/bindings/{bindingID}", s.auth(http.HandlerFunc(s.handleDeleteBinding)))

	s.mux.Handle("POST /v1/saves/import", s.auth(http.HandlerFunc(s.handleImportSave)))
	s.mux.Handle("GET /v1/saves/progression/{bindingID}", s.auth(http.HandlerFunc(s.handleSaveProgression)))
	s.mux.Handle("GET /v1/inventory/{bindingID}", s.auth(http.HandlerFunc(s.handleInventory)))

	s.mux.Handle("POST /v1/deck/jobs", s.auth(http.HandlerFunc(s.handleCreateDeckJob)))
	s.mux.Handle("GET /v1/deck/jobs/{jobID}", s.auth(http.HandlerFunc(s.handleDeckJob)))
	s.mux.Handle("GET /v1/deck/catalog/{region}", s.auth(http.HandlerFunc(s.handleDeckCatalog)))

	s.mux.Handle("GET /v1/admin/status", s.adminAuth(http.HandlerFunc(s.handleAdminStatus)))
	s.mux.Handle("POST /v1/admin/cache/purge", s.adminAuth(http.HandlerFunc(s.handleAdminPurge)))
}
