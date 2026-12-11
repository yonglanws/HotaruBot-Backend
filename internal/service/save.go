package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

const (
	maxSaveGzipBytes = 8 << 20
	maxSaveJSONBytes = 32 << 20
	maxSummaryIDs    = 2000
)

var ErrSaveFormat = errors.New("save format is not valid")

// extractPlayer decompresses one gzip save and returns its _player object.
// Numbers are decoded as json.Number so 19-digit ids survive the round trip.
func extractPlayer(raw []byte) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: empty body", ErrSaveFormat)
	}
	if len(raw) > maxSaveGzipBytes {
		return nil, fmt.Errorf("%w: gzip body exceeds 8 MiB", ErrSaveFormat)
	}
	reader, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: not gzip", ErrSaveFormat)
	}
	defer reader.Close()
	decoded, err := io.ReadAll(io.LimitReader(reader, maxSaveJSONBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: cannot decompress", ErrSaveFormat)
	}
	if len(decoded) > maxSaveJSONBytes {
		return nil, fmt.Errorf("%w: JSON exceeds 32 MiB", ErrSaveFormat)
	}

	decoder := json.NewDecoder(bytes.NewReader(decoded))
	decoder.UseNumber()
	var root map[string]any
	if err := decoder.Decode(&root); err != nil {
		return nil, fmt.Errorf("%w: not a JSON object", ErrSaveFormat)
	}
	if player, ok := root["_player"].(map[string]any); ok {
		return player, nil
	}
	// The Open Platform stores the _player object itself; some exports wrap it.
	if _, ok := root["_characters"]; ok {
		return root, nil
	}
	if _, ok := root["_memberCards"]; ok {
		return root, nil
	}
	return nil, fmt.Errorf("%w: missing _player", ErrSaveFormat)
}

func (s *Service) ImportSave(ctx context.Context, bindingID int64) (model.InventorySummary, error) {
	state, err := s.authorizeSave(ctx, bindingID)
	if err != nil {
		return model.InventorySummary{}, err
	}
	snapshot, err := s.importSaveSingleflight(ctx, state)
	if err != nil {
		return model.InventorySummary{}, err
	}
	return s.readInventory(ctx, snapshot)
}

func (s *Service) downloadSave(ctx context.Context, snapshot model.SaveSnapshot) ([]byte, model.InventorySummary, error) {
	grant := snapshot.Grant
	region, profileID := grant.Subject.Region, grant.Subject.ProfileID
	saveServer := model.SaveServer(region)
	raw, err := s.upstream.Save(ctx, saveServer, grant.DownloadAccountID)
	if err != nil {
		return nil, model.InventorySummary{}, privateDependencyError(err, "save", http.StatusBadGateway)
	}
	player, err := extractPlayer(raw)
	if err != nil {
		return nil, model.InventorySummary{}, err
	}
	if saveAccountID(player["_profileId"]) != grant.DownloadAccountID {
		return nil, model.InventorySummary{}, fmt.Errorf("%w: downloaded account does not match verified target", ErrSaveFormat)
	}
	sum := sha256.Sum256(raw)
	summary := summarizePlayer(player, region, profileID, saveServer, hex.EncodeToString(sum[:]), time.Now().UTC())
	plain, err := json.Marshal(player)
	if err != nil {
		return nil, model.InventorySummary{}, err
	}
	encrypted, err := s.box.Encrypt(plain)
	return encrypted, summary, err
}

func (s *Service) Inventory(ctx context.Context, bindingID int64) (model.InventorySummary, error) {
	state, err := s.authorizeSave(ctx, bindingID)
	if err != nil {
		return model.InventorySummary{}, err
	}
	if state.snapshot.Version == 0 {
		return model.InventorySummary{}, store.ErrNotFound
	}
	return s.readInventory(ctx, state.snapshot)
}

func (s *Service) readInventory(ctx context.Context, snapshot model.SaveSnapshot) (model.InventorySummary, error) {
	summary, err := s.store.GetSaveSummary(ctx, snapshot)
	if err != nil {
		return model.InventorySummary{}, hideStalePrivate(err)
	}
	if err := s.checkCurrentSnapshot(ctx, snapshot); err != nil {
		return model.InventorySummary{}, err
	}
	summary.BindingID = snapshot.BindingID
	summary.SaveRevision = snapshot.Revision()
	return summary, nil
}

func (s *Service) SaveProgression(ctx context.Context, bindingID int64, refresh, autoImport bool) (model.SaveProgression, error) {
	state, err := s.authorizeSave(ctx, bindingID)
	if err != nil {
		return model.SaveProgression{}, err
	}
	snapshot := state.snapshot
	if refresh || autoImport && snapshot.Version == 0 {
		snapshot, err = s.importSaveSingleflight(ctx, state)
		if err != nil {
			return model.SaveProgression{}, err
		}
		// An import waiter must also authorize the actual version before any BLOB read.
		if err := s.checkCurrentSnapshot(ctx, snapshot); err != nil {
			return model.SaveProgression{}, err
		}
	}
	if snapshot.Version == 0 {
		return model.SaveProgression{}, store.ErrNotFound
	}
	player, summary, err := s.readPlayer(ctx, snapshot)
	if err != nil {
		return model.SaveProgression{}, err
	}
	progression := buildSaveProgression(player, summary)
	if err := s.checkCurrentSnapshot(ctx, snapshot); err != nil {
		return model.SaveProgression{}, err
	}
	progression.BindingID = snapshot.BindingID
	progression.SaveRevision = snapshot.Revision()
	return progression, nil
}

func (s *Service) importSaveSingleflight(ctx context.Context, state authorizedSave) (model.SaveSnapshot, error) {
	snapshot := state.snapshot
	// Binding ID fixes the actor and region. Separate flights even if a new
	// proof or another successful import arrived while a download was in flight.
	key := fmt.Sprintf("import:%d:%d:%d:%q:%q:%q", snapshot.BindingID, snapshot.Generation, state.currentVersion,
		snapshot.Grant.Subject.AppID, snapshot.Grant.DownloadAccountID, snapshot.Grant.ProofVersion)
	check := func() error {
		current, err := s.authorizeSave(ctx, snapshot.BindingID)
		if err != nil {
			return err
		}
		if current != state {
			return ErrProofRequired
		}
		return nil
	}
	v, err, _ := s.importGroup.Do(key, func() (any, error) {
		if err := check(); err != nil {
			return nil, err
		}
		blob, summary, downloadErr := s.downloadSave(ctx, snapshot)
		// Recheck even on a failed download before returning information about it.
		if err := check(); err != nil {
			return nil, err
		}
		if downloadErr != nil {
			return nil, downloadErr
		}
		version, err := s.store.UpsertSaveImport(ctx, snapshot, state.currentVersion, blob, summary)
		return version, hideStalePrivate(err)
	})
	if err != nil {
		return model.SaveSnapshot{}, err
	}
	snapshot.Version = v.(int64)
	return snapshot, nil
}

// readPlayer must only be called after authorizing the exact snapshot. SQLite
// checks the binding and the expected metadata in the same BLOB lookup.
func (s *Service) readPlayer(ctx context.Context, snapshot model.SaveSnapshot) (map[string]any, model.InventorySummary, error) {
	blob, summary, err := s.store.GetSaveImport(ctx, snapshot)
	if err != nil {
		return nil, model.InventorySummary{}, hideStalePrivate(err)
	}
	plain, err := s.box.Decrypt(blob)
	if err != nil {
		return nil, model.InventorySummary{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.UseNumber()
	var player map[string]any
	if err := decoder.Decode(&player); err != nil {
		return nil, model.InventorySummary{}, err
	}
	if saveAccountID(player["_profileId"]) != snapshot.Grant.DownloadAccountID {
		return nil, model.InventorySummary{}, ErrSaveFormat
	}
	return player, summary, nil
}

func saveAccountID(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	default:
		return ""
	}
}

// Never expose provider error strings on private paths: they can contain
// account identifiers, URLs, or diagnostic fragments of the downloaded save.
func privateDependencyError(err error, kind string, defaultStatus int) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	failure := &upstream.Error{Status: defaultStatus, Upstream: kind,
		Code: kind + "_unavailable", Message: kind + " is currently unavailable"}
	var up *upstream.Error
	if errors.As(err, &up) {
		switch up.Status {
		case http.StatusTooManyRequests:
			failure.Status, failure.Code, failure.Message = http.StatusTooManyRequests, kind+"_rate_limited", kind+" request was rate limited"
			failure.RetryAfter = up.RetryAfter
			return failure
		case http.StatusServiceUnavailable:
			failure.Status = http.StatusServiceUnavailable
		case http.StatusNotFound:
			if kind == "save" {
				// A platform 404 is not definitive evidence of missing or revoked consent.
				failure.Status = http.StatusNotFound
			}
		}
	}
	if isPrivateTimeout(err) {
		failure.Status, failure.Code, failure.Message = http.StatusGatewayTimeout, kind+"_timeout", kind+" request timed out"
	}
	return failure
}

func isPrivateTimeout(err error) bool {
	var netErr net.Error
	var up *upstream.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() ||
		errors.As(err, &up) && (up.Status == http.StatusGatewayTimeout || up.Status == 0 && up.Code == "timeout")
}

func summarizePlayer(player map[string]any, region, profileID, saveServer, sha string, now time.Time) model.InventorySummary {
	counts := make(map[string]int)
	keys := make([]string, 0, len(player))
	for key, value := range player {
		keys = append(keys, key)
		if list, ok := value.([]any); ok {
			counts[key] = len(list)
		}
	}
	sort.Strings(keys)

	accountID := scalarString(player["_profileId"])
	name := scalarString(player["_name"])

	memberList := firstList(player, "_memberCards", "memberCards", "_cards", "cards")
	supportList := firstList(player, "_supportCards", "supportCards", "_supportCardList")
	memberIDs := extractIDs(memberList, maxSummaryIDs)
	supportIDs := extractIDs(supportList, maxSummaryIDs)

	return model.InventorySummary{
		Region:           region,
		ProfileID:        profileID,
		Name:             name,
		SaveServer:       saveServer,
		AccountID:        accountID,
		SHA256:           sha,
		ImportedAt:       now,
		Counts:           counts,
		MemberCardCount:  len(memberList),
		SupportCardCount: len(supportList),
		MemberCardIDs:    memberIDs,
		SupportCardIDs:   supportIDs,
		TopLevelKeys:     keys,
	}
}

func firstList(player map[string]any, keys ...string) []any {
	for _, key := range keys {
		if list, ok := player[key].([]any); ok {
			return list
		}
	}
	return nil
}

func extractIDs(rows []any, limit int) []int64 {
	seen := make(map[int64]struct{})
	ids := make([]int64, 0, min(len(rows), limit))
	for _, row := range rows {
		entry, ok := row.(map[string]any)
		if !ok {
			continue
		}
		id := firstInt64(entry, "_masterId", "_cardId", "masterId", "cardId", "_id", "id")
		if id <= 0 {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
		if len(ids) >= limit {
			break
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func firstInt64(row map[string]any, keys ...string) int64 {
	for _, key := range keys {
		if value, ok := row[key]; ok {
			if n := scalarInt64(value); n != 0 {
				return n
			}
		}
	}
	return 0
}

func scalarString(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return v.String()
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.Itoa(v)
	default:
		return ""
	}
}

func scalarInt64(value any) int64 {
	switch v := value.(type) {
	case json.Number:
		n, _ := v.Int64()
		return n
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	default:
		return 0
	}
}
