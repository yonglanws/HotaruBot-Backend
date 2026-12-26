package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/store"
)

var ErrProofRequired = errors.New("save owner proof is required")

// OwnerVerifierRateLimitError means the verifier rejected the check because
// the upstream quota or rate limit was exhausted. It is distinct from the
// verifier being disabled or unreachable so callers can retry later.
type OwnerVerifierRateLimitError struct {
	RetryAfter time.Duration
}

func (e *OwnerVerifierRateLimitError) Error() string {
	return "save owner verifier is rate limited"
}

type requestScopeKey struct{}

// WithRequestScope attaches the already authenticated application's assertion.
// It does not confer owner proof, which is always verified independently.
func WithRequestScope(ctx context.Context, scope model.RequestScope) context.Context {
	return context.WithValue(ctx, requestScopeKey{}, scope)
}

func requestScope(ctx context.Context) (model.RequestScope, bool) {
	scope, ok := ctx.Value(requestScopeKey{}).(model.RequestScope)
	return scope, ok
}

func bindingActor(ctx context.Context, platform, sender string) (model.RequestScope, bool, error) {
	scope, scoped := requestScope(ctx)
	if scoped {
		if !scope.Valid() || scope.Platform != platform || scope.Sender != sender {
			return scope, true, ErrProofRequired
		}
	} else if strings.HasPrefix(strings.ToLower(strings.TrimSpace(platform)), "bot:") ||
		strings.EqualFold(strings.TrimSpace(platform), model.CanonicalQQPlatform) {
		// Headerless compatibility is limited to legacy public metadata.
		return scope, false, ErrProofRequired
	}
	return scope, scoped, nil
}

func (s *Service) CreateBinding(ctx context.Context, platform, platformUserID, region, profileID string) (model.Binding, error) {
	b, _, err := s.UpsertBinding(ctx, platform, platformUserID, region, profileID, false)
	return b, err
}

func (s *Service) UpsertBinding(ctx context.Context, platform, platformUserID, region, profileID string, setPrimary bool) (model.Binding, bool, error) {
	scope, scoped, err := bindingActor(ctx, platform, platformUserID)
	if err != nil {
		return model.Binding{}, false, err
	}
	if scoped {
		r, ok := model.NormalizeRegion(region)
		if !ok || r != scope.Region {
			return model.Binding{}, false, ErrProofRequired
		}
	}
	platform = strings.TrimSpace(platform)
	platformUserID = strings.TrimSpace(platformUserID)
	if platform == "" || len(platform) > 32 {
		return model.Binding{}, false, &ValidationError{Field: "platform", Message: "is required (max 32 chars)"}
	}
	if platformUserID == "" || len(platformUserID) > 128 {
		return model.Binding{}, false, &ValidationError{Field: "platformUserId", Message: "is required (max 128 chars)"}
	}
	if !model.ValidSenderID(platformUserID) {
		return model.Binding{}, false, &ValidationError{Field: "platformUserId", Message: "is invalid"}
	}
	r, id, err := normalizeProfile(region, profileID)
	if err != nil {
		return model.Binding{}, false, err
	}

	binding := model.Binding{
		Platform:       platform,
		PlatformUserID: platformUserID,
		Region:         r,
		ProfileID:      id,
	}
	// Confirm the public profile exists before creating a binding. StarMoe Open
	// Platform maps unknown/non-existent IDs to 502 instead of 404, so failing
	// open here would persist arbitrary numbers (e.g. other games' IDs).
	// Verified save-link pairing uses upsertBindingTx in store/binding_links.go.
	profile, profileErr := s.Profile(ctx, r, id)
	if profileErr != nil {
		return model.Binding{}, false, profileErr
	}
	binding.PlayerID = profile.PlayerID
	binding.DisplayName = profile.Name
	maxPerRegion := s.maxBindingsPerRegion()
	return s.store.UpsertBindingWithOptions(ctx, binding, setPrimary, maxPerRegion)
}

func (s *Service) maxBindingsPerRegion() int {
	if s.cfg.MaxBindingsPerRegion > 0 {
		return s.cfg.MaxBindingsPerRegion
	}
	return 5
}

func (s *Service) ListBindings(ctx context.Context, platform, platformUserID string) ([]model.Binding, error) {
	return s.ListBindingsForRegion(ctx, platform, platformUserID, "")
}

func (s *Service) ListBindingsForRegion(ctx context.Context, platform, platformUserID, region string) ([]model.Binding, error) {
	scope, scoped, err := bindingActor(ctx, platform, platformUserID)
	if err != nil {
		return nil, err
	}
	region = strings.TrimSpace(region)
	if region != "" {
		normalized, ok := model.NormalizeRegion(region)
		if !ok {
			return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
		}
		region = normalized
	}
	if scoped && scope.Region != "" {
		if region != "" && region != scope.Region {
			return nil, ErrProofRequired
		}
		return s.store.ListBindingsByRegion(ctx, scope.Platform, scope.Sender, scope.Region)
	}
	platform = strings.TrimSpace(platform)
	platformUserID = strings.TrimSpace(platformUserID)
	if platform == "" || platformUserID == "" {
		return nil, &ValidationError{Field: "platform", Message: "platform and platformUserId are required"}
	}
	if region != "" {
		return s.store.ListBindingsByRegion(ctx, platform, platformUserID, region)
	}
	return s.store.ListBindings(ctx, platform, platformUserID)
}

func (s *Service) SetPrimaryBinding(ctx context.Context, id int64) (model.Binding, error) {
	scope, scoped := requestScope(ctx)
	if scoped {
		if !scope.Valid() || scope.Region == "" || id <= 0 {
			return model.Binding{}, ErrProofRequired
		}
		b, err := s.store.SetPrimaryBinding(ctx, id, &scope)
		if errors.Is(err, store.ErrNotFound) {
			return model.Binding{}, ErrProofRequired
		}
		return b, err
	}
	if id <= 0 {
		return model.Binding{}, &ValidationError{Field: "bindingId", Message: "must be positive"}
	}
	return s.store.SetPrimaryBinding(ctx, id, nil)
}

func (s *Service) GetBinding(ctx context.Context, id int64) (model.Binding, error) {
	if id <= 0 {
		return model.Binding{}, &ValidationError{Field: "bindingId", Message: "must be positive"}
	}
	return s.store.GetBinding(ctx, id)
}

func (s *Service) DeleteBinding(ctx context.Context, id int64) error {
	_, err := s.DeleteBindingWithPromotion(ctx, id)
	return err
}

func (s *Service) DeleteBindingWithPromotion(ctx context.Context, id int64) (model.DeleteBindingResult, error) {
	scope, scoped := requestScope(ctx)
	if scoped {
		if !scope.Valid() || scope.Region == "" || id <= 0 {
			return model.DeleteBindingResult{}, ErrProofRequired
		}
		// Serialize with StartBindingLink for the same sender: a pairing start
		// waiting on upstream must not insert a pending ticket after the unbind
		// transaction has already cleared binding_links. Waiting is cancellable
		// so a canceled request or shutdown does not hang behind that upstream
		// call.
		unlock, err := s.bindingLinkLocks.lockContext(ctx, scope.Platform+"\x00"+scope.Sender)
		if err != nil {
			return model.DeleteBindingResult{}, err
		}
		defer unlock()
		promotedID, err := s.store.DeleteBindingWithPromotion(ctx, id, &scope)
		if errors.Is(err, store.ErrNotFound) {
			return model.DeleteBindingResult{}, ErrProofRequired
		}
		if err != nil {
			return model.DeleteBindingResult{}, err
		}
		return model.DeleteBindingResult{Deleted: true, PromotedBindingID: promotedID}, nil
	}
	if id <= 0 {
		return model.DeleteBindingResult{}, &ValidationError{Field: "bindingId", Message: "must be positive"}
	}
	binding, err := s.store.GetBinding(ctx, id)
	if err != nil {
		return model.DeleteBindingResult{}, err
	}
	unlock, err := s.bindingLinkLocks.lockContext(ctx, binding.Platform+"\x00"+binding.PlatformUserID)
	if err != nil {
		return model.DeleteBindingResult{}, err
	}
	defer unlock()
	promotedID, err := s.store.DeleteBindingWithPromotion(ctx, id, nil)
	if err != nil {
		return model.DeleteBindingResult{}, err
	}
	return model.DeleteBindingResult{Deleted: true, PromotedBindingID: promotedID}, nil
}

func (s *Service) GetUserPreference(ctx context.Context, platform, platformUserID string) (model.UserPreference, error) {
	scope, scoped, err := bindingActor(ctx, platform, platformUserID)
	if err != nil {
		return model.UserPreference{}, err
	}
	if scoped {
		platform = scope.Platform
		platformUserID = scope.Sender
	}
	platform = strings.TrimSpace(platform)
	platformUserID = strings.TrimSpace(platformUserID)
	if platform == "" || len(platform) > 32 {
		return model.UserPreference{}, &ValidationError{Field: "platform", Message: "is required (max 32 chars)"}
	}
	if platformUserID == "" || len(platformUserID) > 128 {
		return model.UserPreference{}, &ValidationError{Field: "platformUserId", Message: "is required (max 128 chars)"}
	}
	pref, err := s.store.GetUserPreference(ctx, platform, platformUserID)
	if errors.Is(err, store.ErrNotFound) {
		return model.UserPreference{Platform: platform, PlatformUserID: platformUserID}, nil
	}
	return pref, err
}

func (s *Service) SetUserPreference(ctx context.Context, platform, platformUserID, defaultRegion string) (model.UserPreference, error) {
	scope, scoped, err := bindingActor(ctx, platform, platformUserID)
	if err != nil {
		return model.UserPreference{}, err
	}
	if scoped {
		platform = scope.Platform
		platformUserID = scope.Sender
	}
	platform = strings.TrimSpace(platform)
	platformUserID = strings.TrimSpace(platformUserID)
	if platform == "" || len(platform) > 32 {
		return model.UserPreference{}, &ValidationError{Field: "platform", Message: "is required (max 32 chars)"}
	}
	if platformUserID == "" || len(platformUserID) > 128 {
		return model.UserPreference{}, &ValidationError{Field: "platformUserId", Message: "is required (max 128 chars)"}
	}
	region := strings.TrimSpace(defaultRegion)
	if region != "" {
		normalized, ok := model.NormalizeRegion(region)
		if !ok {
			return model.UserPreference{}, &ValidationError{Field: "defaultRegion", Message: "must be tw, jp, en, kr or empty"}
		}
		region = normalized
	}
	return s.store.UpsertUserPreference(ctx, model.UserPreference{
		Platform:       platform,
		PlatformUserID: platformUserID,
		DefaultRegion:  region,
	})
}

// authorizedSave is a point-in-time view; it is never cached. Version is the
// eligible snapshot version, whereas currentVersion also counts older imports
// that don't match this proof. Only the former may go over the wire. Stale
// means the verifier reports a different save content version than the
// eligible snapshot, so that snapshot must be refreshed before it is read.
type authorizedSave struct {
	snapshot       model.SaveSnapshot
	currentVersion int64
	stale          bool
}

func (a authorizedSave) same(other authorizedSave) bool {
	return a.currentVersion == other.currentVersion && a.stale == other.stale && a.snapshot.Same(other.snapshot)
}

func (s *Service) authorizeSave(ctx context.Context, bindingID int64) (authorizedSave, error) {
	return s.authorizeSaveWithScope(ctx, bindingID, false)
}

// authorizeDeckSave allows the sender's own verified save to be used by deck
// requests from a group chat as well as private chat. Import and save summary
// paths must keep calling authorizeSave instead.
func (s *Service) authorizeDeckSave(ctx context.Context, bindingID int64) (authorizedSave, error) {
	return s.authorizeSaveWithScope(ctx, bindingID, true)
}

const mockSaveOwnerAppID = "mock-local"

// saveOwnerAppID returns the Open Platform Client ID, or a stable local AppID
// for mock verification so local tests can exercise private save paths without
// configuring a real Open Platform application. Real modes still fail closed
// when the Client ID is empty.
func (s *Service) saveOwnerAppID() string {
	if id := strings.TrimSpace(s.cfg.OpenPlatformClientID); id != "" {
		return id
	}
	if strings.EqualFold(strings.TrimSpace(s.cfg.OwnerVerifierMode), "mock") {
		return mockSaveOwnerAppID
	}
	if m, ok := s.ownerVerifier.(interface{ mockMode() bool }); ok && m.mockMode() {
		return mockSaveOwnerAppID
	}
	return ""
}

func (s *Service) authorizeSaveWithScope(ctx context.Context, bindingID int64, allowGroup bool) (authorizedSave, error) {
	scope, _ := requestScope(ctx)
	allowed := scope.Private() || (allowGroup && scope.Deck())
	if !allowed || bindingID <= 0 {
		return authorizedSave{}, ErrProofRequired
	}
	if s.ownerVerifier == nil {
		return authorizedSave{}, ErrProofRequired
	}
	if dv, ok := s.ownerVerifier.(interface{ Disabled() bool }); ok && dv.Disabled() {
		return authorizedSave{}, ErrOwnerVerifierUnavailable
	}
	appID := s.saveOwnerAppID()
	if appID == "" {
		return authorizedSave{}, ErrOwnerVerifierUnavailable
	}
	binding, err := s.store.GetBinding(ctx, bindingID)
	if err != nil {
		return authorizedSave{}, hideStalePrivate(err)
	}
	if binding.Platform != scope.Platform || binding.PlatformUserID != scope.Sender || binding.Region != scope.Region {
		return authorizedSave{}, ErrProofRequired
	}
	// Legacy rows migrated to the canonical "qq" platform keep the platform
	// namespace their StarMoe proof was minted under; new pairings update
	// ProofPlatform to the current platform.
	proofPlatform := binding.ProofPlatform
	if proofPlatform == "" {
		proofPlatform = binding.Platform
	}
	subject := model.SaveOwnerSubject{AppID: appID, Platform: proofPlatform, Sender: binding.PlatformUserID,
		Region: binding.Region, ProfileID: binding.ProfileID}
	grant, err := s.ownerVerifier.VerifySaveOwner(ctx, subject)
	if errors.Is(err, ErrProofRequired) {
		return authorizedSave{}, ErrProofRequired
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return authorizedSave{}, err
	}
	if err != nil {
		var rateLimit *OwnerVerifierRateLimitError
		if errors.As(err, &rateLimit) {
			return authorizedSave{}, rateLimit
		}
		return authorizedSave{}, ErrOwnerVerifierUnavailable
	}
	if grant.Subject != subject || !validDownloadAccount(grant.DownloadAccountID) ||
		grant.ProofVersion == "" || len(grant.ProofVersion) > 128 || strings.TrimSpace(grant.ProofVersion) != grant.ProofVersion ||
		!validSaveVersion(grant.SaveVersion) || grant.UploadedAt < 0 {
		return authorizedSave{}, ErrProofRequired
	}
	snapshot := model.SaveSnapshot{BindingID: binding.ID, Generation: binding.Generation, Grant: grant}
	current, eligible, sourceVersion, err := s.store.SaveVersions(ctx, snapshot)
	if err != nil {
		return authorizedSave{}, hideStalePrivate(err)
	}
	snapshot.Version = eligible
	snapshot.SourceVersion = sourceVersion
	stale := eligible > 0 && grant.SaveVersion != "" && sourceVersion != grant.SaveVersion
	return authorizedSave{snapshot: snapshot, currentVersion: current, stale: stale}, nil
}

func validDownloadAccount(id string) bool {
	// One opaque, nonempty path segment from the verifier (not a profile ID).
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func hideStalePrivate(err error) error {
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrBindingChanged) {
		return ErrProofRequired
	}
	return err
}

func (s *Service) checkCurrentSnapshot(ctx context.Context, expected model.SaveSnapshot) error {
	return s.checkCurrentSnapshotWithScope(ctx, expected, false)
}

func (s *Service) checkCurrentSnapshotForDeck(ctx context.Context, expected model.SaveSnapshot) error {
	return s.checkCurrentSnapshotWithScope(ctx, expected, true)
}

func (s *Service) checkCurrentSnapshotWithScope(ctx context.Context, expected model.SaveSnapshot, allowGroup bool) error {
	current, err := s.authorizeSaveWithScope(ctx, expected.BindingID, allowGroup)
	if err != nil {
		return err
	}
	if current.stale || !current.snapshot.Same(expected) {
		return ErrProofRequired
	}
	return nil
}

func (s *Service) SaveAccess(ctx context.Context, bindingID int64) (model.SaveAccess, error) {
	state, err := s.authorizeDeckSave(ctx, bindingID)
	if err != nil {
		return model.SaveAccess{}, err
	}
	snapshot := state.snapshot
	return model.SaveAccess{BindingID: bindingID, Region: snapshot.Grant.Subject.Region,
		ProfileID: snapshot.Grant.Subject.ProfileID, SaveRevision: snapshot.Revision(),
		Stale: state.stale, SaveVersion: snapshot.Grant.SaveVersion}, nil
}
