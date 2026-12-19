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
	maxSaveGzipBytes       = 8 << 20
	maxSaveJSONBytes       = 32 << 20
	maxSummaryIDs          = 2000
	maxSummaryKeys         = 256
	maxSummaryNameBytes    = 256
	maxSaveJSONDepth       = 48
	maxSaveJSONNodes       = 1_000_000
	maxSaveJSONArrayItems  = 100_000
	maxSaveJSONObjectField = 4096
	maxSaveJSONStringBytes = 1 << 20
	maxSaveJSONNumberBytes = 128
	maxDeckRequestBytes    = maxSaveJSONBytes + 1<<20

	// Save import, decryption and JSON decoding hold up to 32 MiB of plaintext
	// in memory. Bound how many of these operations run at once across all
	// bindings so a burst of concurrent chats cannot multiply that budget.
	maxConcurrentSaveOps = 8
)

var ErrSaveFormat = errors.New("save format is not valid")

// validateSaveJSON walks the JSON token stream without building a Go object
// tree. Save files are capped by bytes (32 MiB) but a small gzip can expand
// into millions of tiny values; bounding depth, node count, collection sizes
// and string/number lengths prevents unbounded map/slice allocation.
func validateRawJSONStringLengths(data []byte) error {
	inString := false
	escaped := false
	start := 0
	for i, b := range data {
		if !inString {
			if b == '"' {
				inString = true
				escaped = false
				start = i + 1
			}
			continue
		}
		if escaped {
			escaped = false
			continue
		}
		if b == 92 {
			escaped = true
			continue
		}
		if b == '"' {
			if i-start > maxSaveJSONStringBytes {
				return fmt.Errorf("%w: JSON string is too long", ErrSaveFormat)
			}
			inString = false
		}
	}
	if inString {
		return fmt.Errorf("%w: unterminated JSON string", ErrSaveFormat)
	}
	return nil
}

func validateSaveJSON(data []byte) error {
	if err := validateRawJSONStringLengths(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	nodes := 0
	var walk func(depth int) error
	walk = func(depth int) error {
		nodes++
		if nodes > maxSaveJSONNodes {
			return fmt.Errorf("%w: too many JSON nodes", ErrSaveFormat)
		}
		if depth > maxSaveJSONDepth {
			return fmt.Errorf("%w: JSON nesting is too deep", ErrSaveFormat)
		}
		token, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("%w: invalid JSON", ErrSaveFormat)
		}
		delim, ok := token.(json.Delim)
		if !ok {
			switch value := token.(type) {
			case string:
				if len(value) > maxSaveJSONStringBytes {
					return fmt.Errorf("%w: JSON string is too long", ErrSaveFormat)
				}
			case json.Number:
				if len(value.String()) > maxSaveJSONNumberBytes {
					return fmt.Errorf("%w: JSON number is too long", ErrSaveFormat)
				}
			}
			return nil
		}
		switch delim {
		case '{':
			fields := 0
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return fmt.Errorf("%w: invalid JSON object key", ErrSaveFormat)
				}
				key, ok := keyToken.(string)
				if !ok {
					return fmt.Errorf("%w: invalid JSON object key", ErrSaveFormat)
				}
				fields++
				if fields > maxSaveJSONObjectField {
					return fmt.Errorf("%w: JSON object has too many fields", ErrSaveFormat)
				}
				if len(key) > maxSaveJSONStringBytes {
					return fmt.Errorf("%w: JSON object key is too long", ErrSaveFormat)
				}
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim('}') {
				return fmt.Errorf("%w: invalid JSON object", ErrSaveFormat)
			}
		case '[':
			items := 0
			for decoder.More() {
				items++
				if items > maxSaveJSONArrayItems {
					return fmt.Errorf("%w: JSON array has too many items", ErrSaveFormat)
				}
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim(']') {
				return fmt.Errorf("%w: invalid JSON array", ErrSaveFormat)
			}
		default:
			return fmt.Errorf("%w: invalid JSON delimiter", ErrSaveFormat)
		}
		return nil
	}
	if err := walk(0); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: trailing data after JSON object", ErrSaveFormat)
	}
	return nil
}

func decodeJSONObject(data []byte) (map[string]any, error) {
	if len(data) == 0 || len(data) > maxSaveJSONBytes {
		return nil, fmt.Errorf("%w: JSON size is out of range", ErrSaveFormat)
	}
	if err := validateSaveJSON(data); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var root map[string]any
	if err := decoder.Decode(&root); err != nil || root == nil {
		return nil, fmt.Errorf("%w: not a JSON object", ErrSaveFormat)
	}
	return root, nil
}

// marshalSaveJSON keeps literal <, >, & characters intact. json.Marshal's
// default HTML escaping can expand a <=32 MiB save by up to 6x, which would
// store a ciphertext that readPlayer later refuses to decode. The serialized
// size is checked so the on-disk format always stays within the decode cap.
func marshalSaveJSON(value any, limit int) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	plain := bytes.TrimSuffix(buf.Bytes(), []byte{10})
	if len(plain) > limit {
		return nil, fmt.Errorf("%w: serialized JSON exceeds %d bytes", ErrSaveFormat, limit)
	}
	// Go's encoder still expands U+2028/U+2029 and invalid UTF-8 bytes, so the
	// stored plaintext must satisfy the same reader limits it was decoded with.
	if err := validateSaveJSON(plain); err != nil {
		return nil, err
	}
	return plain, nil
}

// extractPlayer decompresses one gzip save and returns its _player object.
func extractPlayer(raw []byte) (map[string]any, error) {
	player, _, err := parsePlayer(raw)
	return player, err
}

// parsePlayer decompresses one gzip save and returns its _player object together
// with the SHA-256 of the exact decompressed JSON. StarMoe names a save by the
// hash of that JSON, so the digest lets us verify the downloaded content
// against verify-owner's saveVersion. Numbers are decoded as json.Number so
// 19-digit ids survive the round trip.
func parsePlayer(raw []byte) (map[string]any, string, error) {
	if len(raw) == 0 {
		return nil, "", fmt.Errorf("%w: empty body", ErrSaveFormat)
	}
	if len(raw) > maxSaveGzipBytes {
		return nil, "", fmt.Errorf("%w: gzip body exceeds 8 MiB", ErrSaveFormat)
	}
	reader, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, "", fmt.Errorf("%w: not gzip", ErrSaveFormat)
	}
	defer reader.Close()
	decoded, err := io.ReadAll(io.LimitReader(reader, maxSaveJSONBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("%w: cannot decompress", ErrSaveFormat)
	}
	if len(decoded) > maxSaveJSONBytes {
		return nil, "", fmt.Errorf("%w: JSON exceeds 32 MiB", ErrSaveFormat)
	}
	sum := sha256.Sum256(decoded)
	digest := hex.EncodeToString(sum[:])

	root, err := decodeJSONObject(decoded)
	if err != nil {
		return nil, "", err
	}
	if player, ok := root["_player"].(map[string]any); ok {
		return player, digest, nil
	}
	// The Open Platform stores the _player object itself; some exports wrap it.
	if _, ok := root["_characters"]; ok {
		return root, digest, nil
	}
	if _, ok := root["_memberCards"]; ok {
		return root, digest, nil
	}
	return nil, "", fmt.Errorf("%w: missing _player", ErrSaveFormat)
}

func (s *Service) ImportSave(ctx context.Context, bindingID int64) (model.InventorySummary, error) {
	state, err := s.authorizeSave(ctx, bindingID)
	if err != nil {
		return model.InventorySummary{}, err
	}
	snapshot, err := s.importSaveSingleflight(ctx, state, false)
	if err != nil {
		return model.InventorySummary{}, err
	}
	return s.readInventory(ctx, snapshot)
}

func (s *Service) acquireSaveOp(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.saveOps == nil {
		return func() {}, nil
	}
	select {
	case s.saveOps <- struct{}{}:
		return func() { <-s.saveOps }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Service) downloadSave(ctx context.Context, snapshot model.SaveSnapshot) ([]byte, model.InventorySummary, error) {
	release, err := s.acquireSaveOp(ctx)
	if err != nil {
		return nil, model.InventorySummary{}, err
	}
	defer release()
	grant := snapshot.Grant
	raw, err := s.upstream.Save(ctx, model.SaveServer(grant.Subject.Region), grant.DownloadAccountID)
	if err != nil {
		return nil, model.InventorySummary{}, privateDependencyError(err, "save", http.StatusBadGateway)
	}
	player, digest, err := parsePlayer(raw)
	if err != nil {
		return nil, model.InventorySummary{}, err
	}
	return s.encryptSave(snapshot, player, digest)
}

func (s *Service) encryptSave(snapshot model.SaveSnapshot, player map[string]any, digest string) ([]byte, model.InventorySummary, error) {
	grant := snapshot.Grant
	if saveAccountID(player["_profileId"]) != grant.DownloadAccountID {
		return nil, model.InventorySummary{}, fmt.Errorf("%w: downloaded account does not match verified target", ErrSaveFormat)
	}
	if grant.SaveVersion != "" && digest != grant.SaveVersion {
		return nil, model.InventorySummary{}, fmt.Errorf("%w: downloaded save does not match verified version", ErrProofRequired)
	}
	summary := summarizePlayer(player, grant.Subject.Region, grant.Subject.ProfileID, model.SaveServer(grant.Subject.Region), digest, time.Now().UTC())
	plain, err := marshalSaveJSON(player, maxSaveJSONBytes)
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
	if state.stale {
		state.snapshot, err = s.importSaveSingleflight(ctx, state, false)
		if err != nil {
			return model.InventorySummary{}, err
		}
		// readInventory re-verifies the exact refreshed snapshot after reading
		// its summary; checking here too only added a redundant verify-owner
		// call to every stale inventory request.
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
	// Group scope is allowed here only for the sender's own profile card, card
	// box, reward-mining and character pages reading an existing snapshot;
	// import and inventory remain private-only.
	scope, _ := requestScope(ctx)
	if !scope.Private() && (refresh || autoImport) {
		return model.SaveProgression{}, ErrProofRequired
	}
	state, err := s.authorizeDeckSave(ctx, bindingID)
	if err != nil {
		return model.SaveProgression{}, err
	}
	snapshot := state.snapshot
	if refresh || autoImport && (snapshot.Version == 0 || state.stale) {
		snapshot, err = s.importSaveSingleflight(ctx, state, true)
		if err != nil {
			return model.SaveProgression{}, err
		}
		// The singleflight verified the exact snapshot after downloading; the
		// pinned BLOB read below and the final live check still guard the
		// response boundary, so a second verify here only multiplied upstream
		// owner checks.
	} else if state.stale {
		// Never serve a snapshot already known to be outdated.
		return model.SaveProgression{}, ErrProofRequired
	}
	if snapshot.Version == 0 {
		return model.SaveProgression{}, store.ErrNotFound
	}
	player, summary, release, err := s.readPlayer(ctx, snapshot)
	if err != nil {
		return model.SaveProgression{}, err
	}
	var progression model.SaveProgression
	func() {
		defer release()
		progression = buildSaveProgression(player, summary)
	}()
	player = nil
	if err := s.checkCurrentSnapshotWithScope(ctx, snapshot, true); err != nil {
		return model.SaveProgression{}, err
	}
	progression.BindingID = snapshot.BindingID
	progression.SaveRevision = snapshot.Revision()
	return progression, nil
}

func (s *Service) importSaveSingleflight(ctx context.Context, state authorizedSave, allowGroup bool) (model.SaveSnapshot, error) {
	snapshot := state.snapshot
	// Binding ID fixes the actor and region. Separate flights even if a new
	// proof or another successful import arrived while a download was in flight.
	key := fmt.Sprintf("import:%d:%d:%d:%q:%q:%q:%q", snapshot.BindingID, snapshot.Generation, state.currentVersion,
		snapshot.Grant.Subject.AppID, snapshot.Grant.DownloadAccountID, snapshot.Grant.ProofVersion, snapshot.Grant.SaveVersion)
	scope, hasScope := requestScope(ctx)
	reqID := requestIDFromContext(ctx)
	check := func(checkCtx context.Context) error {
		current, err := s.authorizeSaveWithScope(checkCtx, snapshot.BindingID, allowGroup)
		if err != nil {
			return err
		}
		if !current.same(state) {
			return ErrProofRequired
		}
		return nil
	}
	if !s.beginFlight() {
		return model.SaveSnapshot{}, context.Canceled
	}
	defer s.flightWG.Done()
	resVal, resErr := s.importFlights.do(ctx, s.flightCtx, key, &s.flightWG,
		func(parent context.Context) (any, error) {
			flightCtx, cancel := context.WithTimeout(parent, 90*time.Second)
			defer cancel()
			if hasScope {
				flightCtx = WithRequestScope(flightCtx, scope)
			}
			if reqID != "" {
				flightCtx = WithRequestID(flightCtx, reqID)
			}
			if err := check(flightCtx); err != nil {
				return nil, err
			}
			blob, summary, downloadErr := s.downloadSave(flightCtx, snapshot)
			// Recheck even on a failed download before returning information about it.
			if err := check(flightCtx); err != nil {
				return nil, err
			}
			if downloadErr != nil {
				return nil, downloadErr
			}
			version, err := s.store.UpsertSaveImport(flightCtx, snapshot, state.currentVersion, blob, summary)
			return version, hideStalePrivate(err)
		})
	if resErr != nil {
		return model.SaveSnapshot{}, resErr
	}
	snapshot.Version = resVal.(int64)
	snapshot.SourceVersion = snapshot.Grant.SaveVersion
	return snapshot, nil
}

// readPlayer must only be called after authorizing the exact snapshot. SQLite
// checks the binding and the expected metadata in the same BLOB lookup.
func (s *Service) readPlayer(ctx context.Context, snapshot model.SaveSnapshot) (map[string]any, model.InventorySummary, func(), error) {
	release, err := s.acquireSaveOp(ctx)
	if err != nil {
		return nil, model.InventorySummary{}, nil, err
	}
	fail := func(err error) (map[string]any, model.InventorySummary, func(), error) {
		release()
		return nil, model.InventorySummary{}, nil, err
	}
	blob, summary, err := s.store.GetSaveImport(ctx, snapshot)
	if err != nil {
		return fail(hideStalePrivate(err))
	}
	plain, err := s.box.Decrypt(blob)
	if err != nil {
		return fail(err)
	}
	player, err := decodeJSONObject(plain)
	if err != nil {
		return fail(err)
	}
	if saveAccountID(player["_profileId"]) != snapshot.Grant.DownloadAccountID {
		return fail(ErrSaveFormat)
	}
	return player, summary, release, nil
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
	keys := make([]string, 0, min(len(player), maxSummaryKeys))
	for key := range player {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > maxSummaryKeys {
		keys = keys[:maxSummaryKeys]
	}
	counts := make(map[string]int, len(keys))
	for _, key := range keys {
		if list, ok := player[key].([]any); ok {
			counts[key] = len(list)
		}
	}

	accountID := scalarString(player["_profileId"])
	name := scalarString(player["_name"])
	if len(name) > maxSummaryNameBytes {
		name = truncateUTF8(name, maxSummaryNameBytes)
	}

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
