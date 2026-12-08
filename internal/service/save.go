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
	"sort"
	"strconv"
	"strings"
	"time"

	"hotarubot/ournotes-cloud/internal/model"
	"hotarubot/ournotes-cloud/internal/store"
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
	binding, err := s.GetBinding(ctx, bindingID)
	if err != nil {
		return model.InventorySummary{}, err
	}
	saveServer := model.SaveServer(binding.Region)
	raw, err := s.upstream.Save(ctx, saveServer, binding.ProfileID)
	if err != nil {
		return model.InventorySummary{}, err
	}
	player, err := extractPlayer(raw)
	if err != nil {
		return model.InventorySummary{}, err
	}
	sum := sha256.Sum256(raw)
	now := time.Now().UTC()
	summary := summarizePlayer(player, binding.Region, binding.ProfileID, saveServer, hex.EncodeToString(sum[:]), now)

	plain, err := json.Marshal(player)
	if err != nil {
		return model.InventorySummary{}, err
	}
	encrypted, err := s.box.Encrypt(plain)
	if err != nil {
		return model.InventorySummary{}, err
	}
	if err := s.store.UpsertSaveImport(ctx, binding.ID, saveServer, summary.AccountID, summary.SHA256, encrypted, summary, now); err != nil {
		return model.InventorySummary{}, err
	}

	// Refresh the binding's cached display fields from the save.
	if summary.Name != "" || summary.ProfileID != "" {
		if summary.Name != "" {
			binding.DisplayName = summary.Name
		}
		if summary.ProfileID != "" {
			binding.PlayerID = summary.ProfileID
		}
		if _, err := s.store.UpsertBinding(ctx, binding); err != nil {
			return summary, err
		}
	}
	return summary, nil
}

func (s *Service) Inventory(ctx context.Context, bindingID int64) (model.InventorySummary, error) {
	if bindingID <= 0 {
		return model.InventorySummary{}, &ValidationError{Field: "bindingId", Message: "must be positive"}
	}
	_, summary, err := s.store.GetSaveImport(ctx, bindingID)
	return summary, err
}

func (s *Service) SaveProgression(ctx context.Context, bindingID int64, refresh, autoImport bool) (model.SaveProgression, error) {
	if bindingID <= 0 {
		return model.SaveProgression{}, &ValidationError{Field: "bindingId", Message: "must be positive"}
	}
	if refresh {
		if _, err := s.importSaveSingleflight(ctx, bindingID); err != nil {
			return model.SaveProgression{}, err
		}
	}
	blob, summary, err := s.store.GetSaveImport(ctx, bindingID)
	if errors.Is(err, store.ErrNotFound) && autoImport && !refresh {
		if _, importErr := s.importSaveSingleflight(ctx, bindingID); importErr != nil {
			return model.SaveProgression{}, importErr
		}
		blob, summary, err = s.store.GetSaveImport(ctx, bindingID)
	}
	if err != nil {
		return model.SaveProgression{}, err
	}
	plain, err := s.box.Decrypt(blob)
	if err != nil {
		return model.SaveProgression{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.UseNumber()
	var player map[string]any
	if err := decoder.Decode(&player); err != nil {
		return model.SaveProgression{}, err
	}
	return buildSaveProgression(player, summary), nil
}

func (s *Service) importSaveSingleflight(ctx context.Context, bindingID int64) (model.InventorySummary, error) {
	key := fmt.Sprintf("import:%d", bindingID)
	v, err, _ := s.importGroup.Do(key, func() (any, error) {
		return s.ImportSave(ctx, bindingID)
	})
	if err != nil {
		return model.InventorySummary{}, err
	}
	return v.(model.InventorySummary), nil
}

// playerObject returns the decrypted _player JSON for the deck worker.
func (s *Service) playerObject(ctx context.Context, bindingID int64) (map[string]any, error) {
	blob, _, err := s.store.GetSaveImport(ctx, bindingID)
	if err != nil {
		return nil, err
	}
	plain, err := s.box.Decrypt(blob)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.UseNumber()
	var player map[string]any
	if err := decoder.Decode(&player); err != nil {
		return nil, err
	}
	return player, nil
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
	if accountID == "" {
		accountID = profileID
	}
	name := scalarString(player["_name"])

	memberList := firstList(player, "_memberCards", "memberCards", "_cards", "cards")
	supportList := firstList(player, "_supportCards", "supportCards", "_supportCardList")
	memberIDs := extractIDs(memberList, maxSummaryIDs)
	supportIDs := extractIDs(supportList, maxSummaryIDs)

	return model.InventorySummary{
		Region:           region,
		ProfileID:        accountID,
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
