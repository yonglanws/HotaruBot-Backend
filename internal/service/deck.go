package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"hotarubot/ournotes-cloud/internal/cache"
	"hotarubot/ournotes-cloud/internal/model"
	"hotarubot/ournotes-cloud/internal/store"
	"hotarubot/ournotes-cloud/internal/upstream"
)

const maxWorkerResponse = 8 << 20
const maxCatalogResponse = 4 << 20
const deckCatalogTTL = time.Hour

func (s *Service) CreateDeckJob(ctx context.Context, bindingID, eventID, songID int64, difficulty string, goal json.RawMessage) (model.DeckJob, error) {
	if bindingID <= 0 {
		return model.DeckJob{}, &ValidationError{Field: "bindingId", Message: "must be positive"}
	}
	if eventID < 0 {
		return model.DeckJob{}, &ValidationError{Field: "eventId", Message: "must not be negative"}
	}
	if songID < 0 {
		return model.DeckJob{}, &ValidationError{Field: "songId", Message: "must not be negative"}
	}
	difficulty = strings.ToLower(strings.TrimSpace(difficulty))
	if len(difficulty) > 32 {
		return model.DeckJob{}, &ValidationError{Field: "difficulty", Message: "is too long"}
	}
	if len(goal) == 0 {
		goal = json.RawMessage("{}")
	}
	var probe any
	if err := json.Unmarshal(goal, &probe); err != nil {
		return model.DeckJob{}, &ValidationError{Field: "goal", Message: "must be valid JSON"}
	}
	binding, err := s.GetBinding(ctx, bindingID)
	if err != nil {
		return model.DeckJob{}, err
	}
	if _, _, err := s.store.GetSaveImport(ctx, bindingID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return model.DeckJob{}, &ValidationError{Field: "bindingId", Message: "no imported save; bind the profile and import the save first"}
		}
		return model.DeckJob{}, err
	}

	job := model.DeckJob{
		ID:         randomID(),
		BindingID:  binding.ID,
		Region:     binding.Region,
		EventID:    eventID,
		SongID:     songID,
		Difficulty: difficulty,
		Goal:       goal,
		Status:     "queued",
	}
	if strings.TrimSpace(s.cfg.HaneokaWorkerURL) == "" {
		job.Status = "unavailable"
		job.Error = "Haneoka worker is not configured; set HANEOKA_WORKER_URL"
		if err := s.store.CreateDeckJob(ctx, job); err != nil {
			return model.DeckJob{}, err
		}
		return s.store.GetDeckJob(ctx, job.ID)
	}
	if err := s.store.CreateDeckJob(ctx, job); err != nil {
		return model.DeckJob{}, err
	}
	task := deckTask{
		jobID:      job.ID,
		binding:    binding,
		eventID:    eventID,
		songID:     songID,
		difficulty: difficulty,
		goal:       goal,
	}
	select {
	case s.deckQueue <- task:
		return s.store.GetDeckJob(ctx, job.ID)
	default:
		// The request context may already be canceled by the time the client
		// sees the 429; persist the terminal state with its own timeout.
		s.updateDeckJob(job.ID, "failed", nil, "deck queue is full; try again shortly")
		return model.DeckJob{}, &upstream.Error{
			Status:     http.StatusTooManyRequests,
			Code:       "deck_queue_full",
			Message:    "deck queue is full; try again shortly",
			RetryAfter: 5 * time.Second,
			Upstream:   "haneoka",
		}
	}
}

func (s *Service) DeckJob(ctx context.Context, id string) (model.DeckJob, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return model.DeckJob{}, &ValidationError{Field: "jobId", Message: "is required"}
	}
	return s.store.GetDeckJob(ctx, id)
}

// FailStaleDeckJobs closes jobs orphaned by a process restart.
func (s *Service) FailStaleDeckJobs(ctx context.Context) (int64, error) {
	failed, err := s.store.FailStaleDeckJobs(ctx, "cloud restarted before the deck job finished; resubmit")
	if err == nil {
		s.deckFailed.Add(uint64(failed))
	}
	return failed, err
}

// PurgeDeckJobs removes old results while keeping the newest jobs per binding.
func (s *Service) PurgeDeckJobs(ctx context.Context) (int64, error) {
	ttl := s.cfg.DeckJobTTL
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	return s.store.PurgeDeckJobs(ctx, time.Now().Add(-ttl), s.cfg.DeckJobKeep)
}

func (s *Service) updateDeckJob(jobID, status string, result json.RawMessage, jobErr string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.store.UpdateDeckJob(ctx, jobID, status, result, jobErr); err != nil {
		slog.Warn("update deck job failed", "job", jobID, "status", status, "error", err)
	} else if status == "failed" {
		s.deckFailed.Add(1)
	}
}

func (s *Service) deckWorker() {
	defer s.deckWG.Done()
	for {
		select {
		case <-s.deckCtx.Done():
			return
		case task := <-s.deckQueue:
			s.runDeckJob(task)
		}
	}
}

func (s *Service) runDeckJob(task deckTask) {
	jobID := task.jobID
	binding := task.binding
	eventID := task.eventID
	songID := task.songID
	difficulty := task.difficulty
	goal := task.goal
	started := time.Now()
	s.deckActive.Add(1)
	defer func() {
		s.deckRunTime.Add(uint64(time.Since(started)))
		s.deckRuns.Add(1)
		s.deckActive.Add(-1)
	}()
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("deck job panicked", "job", jobID, "panic_type", fmt.Sprintf("%T", recovered))
			s.updateDeckJob(jobID, "failed", nil, "deck worker panicked")
		}
	}()
	ctx, cancel := context.WithTimeout(s.deckCtx, 10*time.Minute)
	defer cancel()
	s.updateDeckJob(jobID, "running", nil, "")

	player, err := s.playerObject(ctx, binding.ID)
	if err != nil {
		s.updateDeckJob(jobID, "failed", nil, "cannot read inventory: "+err.Error())
		return
	}
	payload, err := json.Marshal(map[string]any{
		"region":     binding.Region,
		"profileId":  binding.ProfileID,
		"eventId":    eventID,
		"songId":     songID,
		"difficulty": difficulty,
		"goal":       goal,
		"player":     player,
	})
	if err != nil {
		s.updateDeckJob(jobID, "failed", nil, err.Error())
		return
	}
	base := strings.TrimRight(strings.TrimSpace(s.cfg.HaneokaWorkerURL), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/recommend", bytes.NewReader(payload))
	if err != nil {
		s.updateDeckJob(jobID, "failed", nil, err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if s.cfg.HaneokaWorkerToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.HaneokaWorkerToken)
	}
	resp, err := s.worker.Do(req)
	if err != nil {
		s.updateDeckJob(jobID, "failed", nil, "Haneoka worker: "+err.Error())
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWorkerResponse+1))
	if err != nil {
		s.updateDeckJob(jobID, "failed", nil, "read worker response: "+err.Error())
		return
	}
	if len(body) > maxWorkerResponse {
		s.updateDeckJob(jobID, "failed", nil, "worker response exceeds 8 MiB")
		return
	}
	if resp.StatusCode != http.StatusOK {
		s.updateDeckJob(jobID, "failed", nil, fmt.Sprintf("worker HTTP %d: %s", resp.StatusCode, truncate(string(body), 400)))
		return
	}
	var envelope struct {
		Status  string                           `json:"status"`
		Errors  []struct{ Code, Message string } `json:"errors"`
		Missing []struct{ Path, Code string }    `json:"missing"`
	}
	_ = json.Unmarshal(body, &envelope)
	switch envelope.Status {
	case "ok":
		s.updateDeckJob(jobID, "done", json.RawMessage(body), "")
	case "invalid":
		message := "Haneoka rejected the request"
		if len(envelope.Errors) > 0 && envelope.Errors[0].Message != "" {
			message = envelope.Errors[0].Message
		}
		s.updateDeckJob(jobID, "failed", json.RawMessage(body), message)
	case "incomplete":
		message := "the imported save is missing fields required by Haneoka"
		if len(envelope.Missing) > 0 && envelope.Missing[0].Path != "" {
			message = "the imported save is missing " + envelope.Missing[0].Path
		}
		s.updateDeckJob(jobID, "failed", json.RawMessage(body), message)
	default:
		s.updateDeckJob(jobID, "failed", json.RawMessage(body), "unexpected Haneoka worker status")
	}
}

// DeckCatalog returns the worker's dataset catalogue (events, songs, member
// cards) for a region. It is cached because the worker only refreshes it when
// its dataset is republished.
func (s *Service) DeckCatalog(ctx context.Context, region string) (json.RawMessage, error) {
	region, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	line := "intl"
	if region == "jp" {
		line = "jp"
	}
	base := strings.TrimRight(strings.TrimSpace(s.cfg.HaneokaWorkerURL), "/")
	if base == "" {
		return nil, &upstream.Error{
			Status:   http.StatusServiceUnavailable,
			Code:     "not_configured",
			Message:  "HANEOKA_WORKER_URL is not configured",
			Upstream: "haneoka",
		}
	}
	body, err := s.cache.FetchJSON(ctx, cache.Key("deck-catalog", line), deckCatalogTTL, func(ctx context.Context) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/catalog/"+line, nil)
		if err != nil {
			return nil, err
		}
		if s.cfg.HaneokaWorkerToken != "" {
			req.Header.Set("Authorization", "Bearer "+s.cfg.HaneokaWorkerToken)
		}
		resp, err := s.worker.Do(req)
		if err != nil {
			return nil, &upstream.Error{Code: "worker_unreachable", Message: "Haneoka worker: " + err.Error(), Upstream: "haneoka"}
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogResponse+1))
		if err != nil {
			return nil, &upstream.Error{Code: "worker_read", Message: "read Haneoka catalog: " + err.Error(), Upstream: "haneoka"}
		}
		if len(data) > maxCatalogResponse {
			return nil, &upstream.Error{Status: http.StatusBadGateway, Code: "invalid_response", Message: "Haneoka catalog exceeds 4 MiB", Upstream: "haneoka"}
		}
		if resp.StatusCode != http.StatusOK {
			return nil, workerHTTPError(resp.StatusCode, data)
		}
		return data, nil
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(body), nil
}

func workerHTTPError(status int, body []byte) error {
	var parsed struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	code := parsed.Error.Code
	if code == "" {
		code = "worker_error"
	}
	message := parsed.Error.Message
	if message == "" {
		message = truncate(strings.TrimSpace(string(body)), 400)
	}
	if message == "" {
		message = "Haneoka worker error"
	}
	return &upstream.Error{Status: status, Code: code, Message: message, Upstream: "haneoka"}
}

func randomID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("job-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "…"
}
