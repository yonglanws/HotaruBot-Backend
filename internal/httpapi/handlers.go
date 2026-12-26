package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/service"
)

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.Ready(r.Context()); err != nil {
		slog.Warn("readiness check failed", "request_id", requestIDFrom(r), "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "not_ready", "database is not ready")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready"})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.svc.Status(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleOpenPlatformInvite(w http.ResponseWriter, r *http.Request) {
	clientID, invite, err := s.svc.OpenPlatformInvite()
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"clientId": clientID, "invite": invite})
}

func (s *Server) handleProfile(w http.ResponseWriter, r *http.Request) {
	profile, err := s.svc.Profile(r.Context(), r.PathValue("region"), r.PathValue("profileID"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, profile)
}

func (s *Server) handleProfileCard(w http.ResponseWriter, r *http.Request) {
	page, err := parsePositiveInt64(r.PathValue("page"), "page")
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.ProfileCard(r.Context(), r.PathValue("region"), r.PathValue("profileID"), int(page))
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func parseAccountIDs(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > 4096 {
		return nil, &service.ValidationError{Field: "accountIds", Message: "must be at most 4096 bytes"}
	}
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	ids := make([]string, 0, min(len(parts), 100))
	for _, part := range parts {
		if p := strings.TrimSpace(part); p != "" {
			ids = append(ids, p)
		}
	}
	return ids, nil
}

func (s *Server) handleProfiles(w http.ResponseWriter, r *http.Request) {
	ids, err := parseAccountIDs(r.URL.Query().Get("accountIds"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.Profiles(r.Context(), r.PathValue("region"), ids)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleFavorites(w http.ResponseWriter, r *http.Request) {
	payload, err := s.svc.Favorites(r.Context(), r.PathValue("region"), r.PathValue("playerID"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleEventRanking(w http.ResponseWriter, r *http.Request) {
	eventID, err := parsePositiveInt64(r.PathValue("eventID"), "eventId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	ranks, err := parseRanks(r.URL.Query().Get("ranks"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.EventRanking(r.Context(), r.PathValue("region"), eventID, ranks)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleChallengeRanking(w http.ResponseWriter, r *http.Request) {
	challengeMusicID, err := parsePositiveInt64(r.PathValue("challengeMusicID"), "challengeMusicId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.ChallengeRanking(r.Context(), r.PathValue("region"), challengeMusicID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleChallengeTotalRanking(w http.ResponseWriter, r *http.Request) {
	eventID, err := parsePositiveInt64(r.PathValue("eventID"), "eventId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.ChallengeTotalRanking(r.Context(), r.PathValue("region"), eventID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleMusicRanking(w http.ResponseWriter, r *http.Request) {
	musicID, err := parsePositiveInt64(r.PathValue("musicID"), "musicId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.MusicRanking(r.Context(), r.PathValue("region"), musicID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleArenaRanking(w http.ResponseWriter, r *http.Request) {
	seasonID, err := parsePositiveInt64(r.PathValue("seasonID"), "seasonId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	rankingStart, err := parsePositiveInt64(r.PathValue("rankingStart"), "rankingStart")
	if err != nil {
		writeError(w, r, err)
		return
	}
	rankingEnd, err := parsePositiveInt64(r.PathValue("rankingEnd"), "rankingEnd")
	if err != nil {
		writeError(w, r, err)
		return
	}
	var bandID *int64
	if values, present := r.URL.Query()["bandId"]; present {
		if len(values) != 1 {
			writeError(w, r, &service.ValidationError{Field: "bandId", Message: "must be specified at most once"})
			return
		}
		value, err := parseNonNegativeInt64(values[0], "bandId")
		if err != nil {
			writeError(w, r, err)
			return
		}
		bandID = &value
	}
	payload, err := s.svc.ArenaRanking(r.Context(), r.PathValue("region"), seasonID, rankingStart, rankingEnd, bandID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleArenaPlayer(w http.ResponseWriter, r *http.Request) {
	seasonID, err := parsePositiveInt64(r.PathValue("seasonID"), "seasonId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	values, present := r.URL.Query()["bandId"]
	if !present || len(values) != 1 {
		writeError(w, r, &service.ValidationError{Field: "bandId", Message: "is required exactly once"})
		return
	}
	bandID, err := parsePositiveInt64(values[0], "bandId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	window := int64(5)
	if raw, present := r.URL.Query()["window"]; present {
		if len(raw) != 1 {
			writeError(w, r, &service.ValidationError{Field: "window", Message: "must be specified at most once"})
			return
		}
		value, err := parsePositiveInt64(raw[0], "window")
		if err != nil {
			writeError(w, r, err)
			return
		}
		if value > 49 {
			writeError(w, r, &service.ValidationError{Field: "window", Message: "must be between 1 and 49"})
			return
		}
		window = value
	}
	payload, err := s.svc.ArenaPlayer(r.Context(), r.PathValue("region"), seasonID, bandID, r.PathValue("profileID"), int(window))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleArenaDeckTrend(w http.ResponseWriter, r *http.Request) {
	seasonID, err := parsePositiveInt64(r.PathValue("seasonID"), "seasonId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	musicID, err := parsePositiveInt64(r.PathValue("musicID"), "musicId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.ArenaDeckTrend(r.Context(), r.PathValue("region"), seasonID, musicID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleEventDeck(w http.ResponseWriter, r *http.Request) {
	eventID, err := parsePositiveInt64(r.PathValue("eventID"), "eventId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.EventDeck(r.Context(), r.PathValue("region"), eventID, r.PathValue("playerID"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleCircle(w http.ResponseWriter, r *http.Request) {
	payload, err := s.svc.Circle(r.Context(), r.PathValue("region"), r.PathValue("circleID"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleCircleSearch(w http.ResponseWriter, r *http.Request) {
	payload, err := s.svc.CircleSearch(r.Context(), r.PathValue("region"), r.URL.Query().Get("name"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleGachaRates(w http.ResponseWriter, r *http.Request) {
	gachaID, err := parsePositiveInt64(r.PathValue("gachaID"), "gachaId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.GachaRates(r.Context(), r.PathValue("region"), gachaID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleAnnouncements(w http.ResponseWriter, r *http.Request) {
	payload, err := s.svc.Announcements(r.Context(), r.PathValue("region"), r.URL.Query().Get("tab"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleRankingEvents(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 {
			writeError(w, r, &service.ValidationError{Field: "limit", Message: "must be a positive integer"})
			return
		}
		limit = value
	}
	payload, err := s.svc.RankingEvents(r.Context(), r.PathValue("region"), r.URL.Query().Get("status"), limit)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleRankingLine(w http.ResponseWriter, r *http.Request) {
	eventID, err := parsePositiveInt64(r.PathValue("eventID"), "eventId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	ranks, err := parseRanks(r.URL.Query().Get("ranks"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.RankingLine(r.Context(), r.PathValue("region"), eventID, ranks)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleRankingHistory(w http.ResponseWriter, r *http.Request) {
	eventID, err := parsePositiveInt64(r.PathValue("eventID"), "eventId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	ranks, err := parseRanks(r.URL.Query().Get("ranks"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	from, err := parseUnixParam(r.URL.Query().Get("from"), "from")
	if err != nil {
		writeError(w, r, err)
		return
	}
	to, err := parseUnixParam(r.URL.Query().Get("to"), "to")
	if err != nil {
		writeError(w, r, err)
		return
	}
	payload, err := s.svc.RankingHistory(r.Context(), r.PathValue("region"), eventID,
		ranks, from, to, r.URL.Query().Get("step"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

func (s *Server) handleRankingSync(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", "request body is too large or unreadable")
		return
	}
	payload, err := s.svc.SyncRankingEvents(r.Context(), body)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, payload)
}

// parseUnixParam accepts Unix seconds or RFC3339; an empty value means "use
// the ranking service default".
func parseUnixParam(raw, field string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	if value, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if value < 0 {
			return 0, &service.ValidationError{Field: field, Message: "must not be negative"}
		}
		return value, nil
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.Unix(), nil
	}
	return 0, &service.ValidationError{Field: field, Message: "must be Unix seconds or RFC3339"}
}

type createBindingRequest struct {
	Platform       string `json:"platform"`
	PlatformUserID string `json:"platformUserId"`
	Region         string `json:"region"`
	ProfileID      string `json:"profileId"`
	SetPrimary     bool   `json:"setPrimary"`
}

func (s *Server) handleCreateBinding(w http.ResponseWriter, r *http.Request) {
	var req createBindingRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}
	binding, created, err := s.svc.UpsertBinding(r.Context(), req.Platform, req.PlatformUserID, req.Region, req.ProfileID, req.SetPrimary)
	if err != nil {
		writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, binding)
}

func (s *Server) handleListBindings(w http.ResponseWriter, r *http.Request) {
	platform := r.PathValue("platform")
	userID := r.PathValue("userID")
	bindings, err := s.svc.ListBindingsForRegion(r.Context(), platform, userID, r.URL.Query().Get("region"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	pref, err := s.svc.GetUserPreference(r.Context(), platform, userID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bindings":      bindings,
		"defaultRegion": pref.DefaultRegion,
	})
}

func (s *Server) handleSetPrimaryBinding(w http.ResponseWriter, r *http.Request) {
	id, err := parsePositiveInt64(r.PathValue("bindingID"), "bindingId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	if r.Body != nil && r.ContentLength != 0 {
		var body struct{}
		if err := decodeJSON(w, r, &body); err != nil && !(errors.Is(err, errEmptyJSONBody) && r.ContentLength < 0) {
			writeJSONError(w, http.StatusBadRequest, "invalid_body", err.Error())
			return
		}
	}
	binding, err := s.svc.SetPrimaryBinding(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, binding)
}

func (s *Server) handleDeleteBinding(w http.ResponseWriter, r *http.Request) {
	id, err := parsePositiveInt64(r.PathValue("bindingID"), "bindingId")
	if err != nil {
		writeError(w, r, err)
		return
	}
	res, err := s.svc.DeleteBindingWithPromotion(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetUserPreference(w http.ResponseWriter, r *http.Request) {
	pref, err := s.svc.GetUserPreference(r.Context(), r.PathValue("platform"), r.PathValue("userID"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"defaultRegion": pref.DefaultRegion})
}

type setUserPreferenceRequest struct {
	DefaultRegion string `json:"defaultRegion"`
}

func (s *Server) handleSetUserPreference(w http.ResponseWriter, r *http.Request) {
	var req setUserPreferenceRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}
	pref, err := s.svc.SetUserPreference(r.Context(), r.PathValue("platform"), r.PathValue("userID"), req.DefaultRegion)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"defaultRegion": pref.DefaultRegion})
}

// Treat invalid IDs exactly like missing or inaccessible private records.
func privateBindingID(r *http.Request) int64 {
	id, err := strconv.ParseInt(r.PathValue("bindingID"), 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func (s *Server) handleSaveAccess(w http.ResponseWriter, r *http.Request) {
	access, err := s.svc.SaveAccess(r.Context(), privateBindingID(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, access)
}

type importSaveRequest struct {
	BindingID int64 `json:"bindingId"`
}

func (s *Server) handleImportSave(w http.ResponseWriter, r *http.Request) {
	var req importSaveRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}
	summary, err := s.svc.ImportSave(r.Context(), req.BindingID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleInventory(w http.ResponseWriter, r *http.Request) {
	summary, err := s.svc.Inventory(r.Context(), privateBindingID(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func parseBoolParam(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func (s *Server) handleSaveProgression(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	progression, err := s.svc.SaveProgression(
		r.Context(),
		privateBindingID(r),
		parseBoolParam(q.Get("refresh")),
		parseBoolParam(q.Get("autoImport")),
	)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, progression)
}

type createDeckJobRequest struct {
	BindingID  int64           `json:"bindingId"`
	EventID    int64           `json:"eventId"`
	SongID     int64           `json:"songId"`
	Difficulty string          `json:"difficulty"`
	Goal       json.RawMessage `json:"goal"`
}

func (s *Server) handleCreateDeckJob(w http.ResponseWriter, r *http.Request) {
	var req createDeckJobRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}
	job, err := s.svc.CreateDeckJob(r.Context(), req.BindingID, req.EventID, req.SongID, req.Difficulty, req.Goal)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleDeckJob(w http.ResponseWriter, r *http.Request) {
	job, err := s.svc.DeckJob(r.Context(), r.PathValue("jobID"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

// simScopeFromHeaders validates optional X-BDON-* scope headers on simulation
// routes. Fully headerless calls remain allowed (documented anonymous shared
// bucket); if any scope header is present, Platform and Sender must both be
// present and valid, and every supplied scope header must be a single non-empty
// comma-free value. Invalid headers fail closed with ErrProofRequired (403),
// matching bdonScope instead of silently downgrading to anonymous sharing.
func simScopeFromHeaders(r *http.Request) (model.RequestScope, error) {
	headers := map[string]*string{
		"X-BDON-Platform": nil, "X-BDON-Sender": nil, "X-BDON-Region": nil, "X-BDON-Audience": nil,
	}
	vals := map[string]string{}
	present := false
	for name := range headers {
		values := r.Header.Values(name)
		if len(values) == 0 {
			continue
		}
		present = true
		if len(values) != 1 || values[0] == "" || strings.TrimSpace(values[0]) != values[0] || strings.Contains(values[0], ",") {
			return model.RequestScope{}, service.ErrProofRequired
		}
		vals[name] = values[0]
	}
	if !present {
		return model.RequestScope{}, nil
	}
	scope := model.RequestScope{
		Platform: vals["X-BDON-Platform"],
		Sender:   vals["X-BDON-Sender"],
	}
	if rawRegion, ok := vals["X-BDON-Region"]; ok {
		region, valid := model.NormalizeRegion(rawRegion)
		if !valid {
			return model.RequestScope{}, service.ErrProofRequired
		}
		scope.Region = region
	}
	if audience, ok := vals["X-BDON-Audience"]; ok {
		switch audience {
		case "private", "group", "public":
			scope.Audience = audience
		default:
			return model.RequestScope{}, service.ErrProofRequired
		}
	}
	if !scope.Valid() {
		return model.RequestScope{}, service.ErrProofRequired
	}
	return scope, nil
}

type createSimDeckJobRequest struct {
	Region     string          `json:"region"`
	EventID    int64           `json:"eventId"`
	SongID     int64           `json:"songId"`
	Difficulty string          `json:"difficulty"`
	Goal       json.RawMessage `json:"goal"`
}

func (s *Server) handleCreateSimDeckJob(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req createSimDeckJobRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}
	scope, err := simScopeFromHeaders(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	ctx := r.Context()
	if scope.Sender != "" {
		ctx = service.WithRequestScope(ctx, scope)
	}
	job, err := s.svc.CreateSimDeckJob(ctx, req.Region, req.EventID, req.SongID, req.Difficulty, req.Goal)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleSimDeckJob(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scope, err := simScopeFromHeaders(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	ctx := r.Context()
	if scope.Sender != "" {
		ctx = service.WithRequestScope(ctx, scope)
	}
	job, err := s.svc.SimDeckJob(ctx, r.PathValue("jobID"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleDeckCatalog(w http.ResponseWriter, r *http.Request) {
	catalog, err := s.svc.DeckCatalog(r.Context(), r.PathValue("region"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeRawJSON(w, http.StatusOK, catalog)
}

func (s *Server) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.svc.Status(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

type purgeRequest struct {
	Prefix string `json:"prefix"`
}

func (s *Server) handleAdminPurge(w http.ResponseWriter, r *http.Request) {
	var req purgeRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}
	var deleted int64
	var err error
	prefix := strings.TrimSpace(req.Prefix)
	if prefix == "" {
		deleted, err = s.svc.PurgeExpired(r.Context())
	} else {
		deleted, err = s.svc.PurgePrefix(r.Context(), prefix)
	}
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

var errEmptyJSONBody = errors.New("empty JSON body")

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return fmt.Errorf("invalid JSON body: %w", errEmptyJSONBody)
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	if len(raw) == 0 {
		return fmt.Errorf("invalid JSON body: %w", errEmptyJSONBody)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return fmt.Errorf("invalid JSON body: %w", io.EOF)
	}
	// A JSON object is required. In particular top-level null would decode
	// into a zero struct and silently clear preferences or trigger actions.
	if trimmed[0] != '{' {
		return errors.New("invalid JSON body: expected a JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	// Reject explicit null values for top-level fields: {"field":null}
	// otherwise decodes identically to an omitted field and could clear a
	// preference or bypass required-field validation.
	for name, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("invalid JSON body: field %q must not be null", name)
		}
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func parseRanks(raw string) ([]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []int{1, 10, 100}, nil
	}
	if len(raw) > 4096 {
		return nil, &service.ValidationError{Field: "ranks", Message: "must be at most 4096 bytes"}
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 100 {
		return nil, &service.ValidationError{Field: "ranks", Message: "at most 100 values"}
	}
	ranks := make([]int, 0, len(parts))
	for _, part := range parts {
		value, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || value <= 0 {
			return nil, &service.ValidationError{Field: "ranks", Message: "ranks must be positive integers"}
		}
		ranks = append(ranks, value)
	}
	return ranks, nil
}
