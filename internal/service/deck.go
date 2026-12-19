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
	"unicode/utf8"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

const maxWorkerResponse = 8 << 20
const maxCatalogResponse = 4 << 20
const deckCatalogTTL = time.Hour

const (
	maxDeckGoalDepth        = 32
	maxDeckGoalNodes        = 20_000
	maxDeckGoalArrayItems   = 5_000
	maxDeckGoalObjectFields = 1_000
	maxDeckGoalStringBytes  = 64 << 10
	maxDeckGoalNumberBytes  = 128
)

var errDeckGoalNotObject = errors.New("deck goal is not a JSON object")

// validateDeckGoalJSON walks the goal token stream with fixed depth/node/field
// limits so a 1 MiB body cannot materialize an unbounded generic JSON tree
// before the object-shape check. It accepts any valid JSON object (including
// empty) and rejects trailing data.
func validateDeckGoalJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	nodes := 0
	first := true
	var walk func(depth int) error
	walk = func(depth int) error {
		nodes++
		if nodes > maxDeckGoalNodes {
			return errors.New("too many JSON nodes")
		}
		if depth > maxDeckGoalDepth {
			return errors.New("JSON nesting is too deep")
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		if first {
			first = false
			delim, ok := token.(json.Delim)
			if !ok || delim != '{' {
				return errDeckGoalNotObject
			}
		}
		delim, ok := token.(json.Delim)
		if !ok {
			switch value := token.(type) {
			case string:
				if len(value) > maxDeckGoalStringBytes {
					return errors.New("JSON string is too long")
				}
			case json.Number:
				if len(value.String()) > maxDeckGoalNumberBytes {
					return errors.New("JSON number is too long")
				}
			case nil, bool:
			default:
				return errors.New("invalid JSON token")
			}
			return nil
		}
		switch delim {
		case '{':
			fields := 0
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return err
				}
				key, ok := keyToken.(string)
				if !ok {
					return errors.New("invalid JSON object key")
				}
				fields++
				if fields > maxDeckGoalObjectFields {
					return errors.New("JSON object has too many fields")
				}
				if len(key) > maxDeckGoalStringBytes {
					return errors.New("JSON object key is too long")
				}
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim('}') {
				return errors.New("invalid JSON object")
			}
		case '[':
			items := 0
			for decoder.More() {
				items++
				if items > maxDeckGoalArrayItems {
					return errors.New("JSON array has too many items")
				}
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim(']') {
				return errors.New("invalid JSON array")
			}
		default:
			return errors.New("invalid JSON delimiter")
		}
		return nil
	}
	if err := walk(0); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON data")
	}
	return nil
}

func (s *Service) CreateDeckJob(ctx context.Context, bindingID, eventID, songID int64, difficulty string, goal json.RawMessage) (model.DeckJob, error) {
	if bindingID <= 0 {
		return model.DeckJob{}, ErrProofRequired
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
	if err := validateDeckGoalJSON(goal); err != nil {
		message := "must be valid JSON"
		if errors.Is(err, errDeckGoalNotObject) {
			message = "must be a JSON object"
		}
		return model.DeckJob{}, &ValidationError{Field: "goal", Message: message}
	}
	state, err := s.authorizeDeckSave(ctx, bindingID)
	if err != nil {
		return model.DeckJob{}, err
	}
	snapshot := state.snapshot
	if state.stale {
		snapshot, err = s.importSaveSingleflight(ctx, state, true)
		if err != nil {
			return model.DeckJob{}, err
		}
	}
	if snapshot.Version == 0 {
		return model.DeckJob{}, &ValidationError{Field: "bindingId", Message: "no imported save; import the save first"}
	}

	scope, _ := requestScope(ctx)
	maxPending := s.cfg.DeckMaxPendingPerUser
	if maxPending < 1 {
		maxPending = 4
	}
	unlock := s.deckAdmissionLock.lock(scope.Platform + "\x00" + scope.Sender)
	defer unlock()
	activeJobs, err := s.store.CountActiveDeckJobsForUser(ctx, scope.Platform, scope.Sender)
	if err != nil {
		return model.DeckJob{}, err
	}
	if activeJobs >= maxPending {
		return model.DeckJob{}, &upstream.Error{
			Status:     http.StatusTooManyRequests,
			Code:       "deck_user_limit",
			Message:    "too many active deck jobs; try again shortly",
			RetryAfter: 5 * time.Second,
			Upstream:   "deck",
		}
	}

	now := time.Now().UTC().Truncate(time.Second)
	job := model.DeckJob{
		SaveRevision: snapshot.Revision(),
		ID:           randomID(),
		BindingID:    bindingID,
		Region:       snapshot.Grant.Subject.Region,
		EventID:      eventID,
		SongID:       songID,
		Difficulty:   difficulty,
		Goal:         goal,
		Status:       "queued",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if strings.TrimSpace(s.cfg.HaneokaWorkerURL) == "" {
		job.Status = "unavailable"
		job.Error = "deck worker is not configured; set HANEOKA_WORKER_URL"
	}
	if err := s.store.CreateDeckJob(ctx, job, snapshot); err != nil {
		return model.DeckJob{}, hideStalePrivate(err)
	}
	unlock()

	if err := s.checkCurrentSnapshotForDeck(ctx, snapshot); err != nil {
		if job.Status == "queued" {
			s.failDeckJob(job.ID, "deck authorization is no longer current")
		}
		return model.DeckJob{}, err
	}
	if job.Status == "unavailable" {
		return job, nil
	}
	select {
	case s.deckQueue <- deckTask{job: job, scope: scope, snapshot: snapshot}:
		return job, nil
	default:
		// The request context may already be canceled by the time the client
		// sees the 429; persist the terminal state with its own timeout.
		s.failDeckJob(job.ID, "deck queue is full; try again shortly")
		return model.DeckJob{}, &upstream.Error{
			Status:     http.StatusTooManyRequests,
			Code:       "deck_queue_full",
			Message:    "deck queue is full; try again shortly",
			RetryAfter: 5 * time.Second,
			Upstream:   "deck",
		}
	}
}

func (s *Service) DeckJob(ctx context.Context, id string) (model.DeckJob, error) {
	scope, _ := requestScope(ctx)
	id = strings.TrimSpace(id)
	if !scope.DeckLookup() || id == "" || s.ownerVerifier == nil {
		return model.DeckJob{}, ErrProofRequired
	}
	if dv, ok := s.ownerVerifier.(interface{ Disabled() bool }); ok && dv.Disabled() {
		return model.DeckJob{}, ErrOwnerVerifierUnavailable
	}
	if s.saveOwnerAppID() == "" {
		return model.DeckJob{}, ErrOwnerVerifierUnavailable
	}
	ref, err := s.store.LookupDeckJob(ctx, id, scope)
	if err != nil {
		return model.DeckJob{}, hideStalePrivate(err)
	}
	// Only this operation can derive the region. An explicit region is
	// constrained by the scoped metadata query above; no cross-region fallback.
	scope.Region = ref.Region
	ctx = WithRequestScope(ctx, scope)
	state, err := s.authorizeDeckSave(ctx, ref.BindingID)
	if err != nil {
		return model.DeckJob{}, err
	}
	if state.stale {
		return model.DeckJob{}, ErrProofRequired
	}
	snapshot := state.snapshot
	if snapshot.Version == 0 || snapshot.Revision() != ref.SaveRevision {
		return model.DeckJob{}, ErrProofRequired
	}
	job, err := s.store.GetDeckJob(ctx, id, snapshot)
	if err != nil {
		return model.DeckJob{}, hideStalePrivate(err)
	}
	// authorizeDeckSave above already performed the live owner check and pinned
	// the exact snapshot; GetDeckJob re-checks binding generation, snapshot
	// version and proof version in the same SELECT, so a second verify-owner
	// call here only doubled upstream load on every job poll.
	return job, nil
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

func (s *Service) failDeckJob(jobID, message string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.store.FailDeckJob(ctx, jobID, message); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			slog.Warn("close failed deck job", "error_type", fmt.Sprintf("%T", err))
		}
		return
	}
	s.deckFailed.Add(1)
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
	job, snapshot := task.job, task.snapshot
	fail := func(message string) { s.failDeckJob(job.ID, message) }
	started := time.Now()
	s.deckActive.Add(1)
	defer func() {
		s.deckRunTime.Add(uint64(time.Since(started)))
		s.deckRuns.Add(1)
		s.deckActive.Add(-1)
	}()
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("deck job panicked", "panic_type", fmt.Sprintf("%T", recovered))
			fail("deck worker panicked")
		}
	}()
	ctx, cancel := context.WithTimeout(WithRequestScope(s.deckCtx, task.scope), 10*time.Minute)
	defer cancel()
	if err := s.store.StartDeckJob(ctx, job.ID, snapshot); err != nil {
		fail("deck authorization is no longer current")
		return
	}
	if err := s.checkCurrentSnapshotForDeck(ctx, snapshot); err != nil {
		fail("deck authorization is no longer current")
		return
	}
	player, _, release, err := s.readPlayer(ctx, snapshot)
	if err != nil {
		fail("cannot read current inventory")
		return
	}
	payload, marshalErr := func() ([]byte, error) {
		defer release()
		return marshalSaveJSON(map[string]any{
			"region":     snapshot.Grant.Subject.Region,
			"profileId":  snapshot.Grant.Subject.ProfileID,
			"eventId":    job.EventID,
			"songId":     job.SongID,
			"difficulty": job.Difficulty,
			"goal":       job.Goal,
			"player":     player,
		}, maxDeckRequestBytes)
	}()
	player = nil
	if marshalErr != nil {
		fail("cannot build deck request")
		return
	}
	base := strings.TrimRight(strings.TrimSpace(s.cfg.HaneokaWorkerURL), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/recommend", bytes.NewReader(payload))
	if err != nil {
		fail("cannot build deck request")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if s.cfg.HaneokaWorkerToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.HaneokaWorkerToken)
	}
	if err := s.checkCurrentSnapshotForDeck(ctx, snapshot); err != nil {
		fail("deck authorization is no longer current")
		return
	}
	resp, err := s.worker.Do(req)
	if err != nil {
		if isPrivateTimeout(err) {
			fail("deck worker timed out")
		} else {
			fail("deck worker is unavailable")
		}
		return
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests:
		fail("deck worker is busy; try again shortly")
		return
	case http.StatusGatewayTimeout, http.StatusRequestTimeout:
		fail("deck worker timed out")
		return
	case http.StatusBadRequest:
		fail("deck engine rejected the request")
		return
	default:
		fail("deck worker is unavailable")
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWorkerResponse+1))
	if err != nil {
		if isPrivateTimeout(err) {
			fail("deck worker timed out")
		} else {
			fail("cannot read deck worker response")
		}
		return
	}
	if len(body) > maxWorkerResponse {
		fail("worker response exceeds 8 MiB")
		return
	}
	// The trusted worker's adapter returns a compact result, not the player.
	// Do not persist echoed request fields or raw error/diagnostic text.
	var envelope struct {
		Status      string          `json:"status"`
		Engine      json.RawMessage `json:"engine,omitempty"`
		Dataset     json.RawMessage `json:"dataset,omitempty"`
		Attribution string          `json:"attribution,omitempty"`
		Result      json.RawMessage `json:"result,omitempty"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		fail("invalid deck worker response")
		return
	}
	switch envelope.Status {
	case "ok":
	case "invalid":
		fail("deck engine rejected the request")
		return
	case "incomplete":
		fail("the imported save is missing fields required by the deck engine")
		return
	case "failed":
		fail("the deck engine could not complete this request")
		return
	default:
		fail("unexpected deck worker status")
		return
	}
	result, err := json.Marshal(envelope)
	if err != nil {
		fail("invalid deck worker response")
		return
	}
	if err := s.checkCurrentSnapshotForDeck(ctx, snapshot); err != nil {
		fail("deck authorization is no longer current")
		return
	}
	if err := s.store.SaveDeckResult(ctx, job.ID, snapshot, result); err != nil {
		fail("could not store a current deck result")
	}
}

// deckCatalogCacheTTL skips caching a worker catalog whose music metadata has
// not loaded yet (metadataReady=false), so the next request after the worker's
// retry cooldown can observe the enriched catalog instead of holding a degraded
// response for an hour. Older workers omit the flag; keep caching those as
// before.
func deckCatalogCacheTTL(payload []byte) time.Duration {
	var status struct {
		MetadataReady *bool `json:"metadataReady"`
	}
	if err := json.Unmarshal(payload, &status); err != nil {
		return deckCatalogTTL
	}
	if status.MetadataReady != nil && !*status.MetadataReady {
		return 0
	}
	return deckCatalogTTL
}

// DeckCatalog returns the worker's dataset catalogue (events, songs, member
// cards) for a region. Ready catalogs are cached because the worker only
// refreshes them when its dataset is republished; degraded catalogs are served
// but not cached so metadata retries become visible.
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
			Upstream: "deck",
		}
	}
	body, err := s.cache.FetchJSONWithTTL(ctx, cache.Key("deck-catalog", line), deckCatalogTTL, deckCatalogCacheTTL, func(ctx context.Context) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/catalog/"+line, nil)
		if err != nil {
			return nil, &upstream.Error{Status: http.StatusBadGateway, Code: "invalid_worker_url", Message: "deck worker URL is invalid", Upstream: "deck"}
		}
		if s.cfg.HaneokaWorkerToken != "" {
			req.Header.Set("Authorization", "Bearer "+s.cfg.HaneokaWorkerToken)
		}
		resp, err := s.worker.Do(req)
		if err != nil {
			if isTimeoutError(err, ctx) {
				return nil, &upstream.Error{Status: http.StatusGatewayTimeout, Code: "worker_timeout", Message: "deck worker timed out", Upstream: "deck"}
			}
			return nil, &upstream.Error{Status: http.StatusBadGateway, Code: "worker_unreachable", Message: "deck worker is unreachable", Upstream: "deck"}
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogResponse+1))
		if err != nil {
			if isTimeoutError(err, ctx) {
				return nil, &upstream.Error{Status: http.StatusGatewayTimeout, Code: "worker_timeout", Message: "deck worker timed out", Upstream: "deck"}
			}
			return nil, &upstream.Error{Status: http.StatusBadGateway, Code: "worker_read", Message: "cannot read deck catalogue", Upstream: "deck"}
		}
		if len(data) > maxCatalogResponse {
			return nil, &upstream.Error{Status: http.StatusBadGateway, Code: "invalid_response", Message: "deck catalog exceeds 4 MiB", Upstream: "deck"}
		}
		if resp.StatusCode != http.StatusOK {
			return nil, workerHTTPError(resp.StatusCode, data)
		}
		if !json.Valid(data) {
			return nil, &upstream.Error{Status: http.StatusBadGateway, Code: "invalid_response", Message: "deck catalog is not valid JSON", Upstream: "deck"}
		}
		return data, nil
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(body), nil
}

func isTimeoutError(err error, ctx context.Context) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	var timeout interface{ Timeout() bool }
	return errors.As(err, &timeout) && timeout.Timeout()
}

func workerHTTPError(status int, body []byte) error {
	var parsed struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	code := truncateUTF8(strings.TrimSpace(parsed.Error.Code), 64)
	if code == "" {
		code = "worker_error"
	}
	message := truncateUTF8(strings.TrimSpace(parsed.Error.Message), 512)
	if message == "" {
		message = truncate(strings.TrimSpace(string(body)), 400)
	}
	if message == "" {
		message = "deck worker error"
	}
	return &upstream.Error{Status: status, Code: code, Message: message, Upstream: "deck"}
}

func randomID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("job-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func truncate(value string, limit int) string {
	value = strings.TrimSpace(value)
	if len(value) <= limit {
		return value
	}
	const ellipsis = "…"
	if limit <= len(ellipsis) {
		return truncateUTF8(value, limit)
	}
	return truncateUTF8(value, limit-len(ellipsis)) + ellipsis
}

func truncateUTF8(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}
