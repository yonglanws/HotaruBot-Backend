package service

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"hotarubot/ournotes-cloud/internal/model"
	"hotarubot/ournotes-cloud/internal/store"
	"hotarubot/ournotes-cloud/internal/upstream"
)

var ErrProofRequired = errors.New("save owner proof is required")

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
	} else if strings.HasPrefix(strings.ToLower(strings.TrimSpace(platform)), "bot:") {
		// Headerless compatibility is limited to legacy public metadata.
		return scope, false, ErrProofRequired
	}
	return scope, scoped, nil
}

func (s *Service) CreateBinding(ctx context.Context, platform, platformUserID, region, profileID string) (model.Binding, error) {
	scope, scoped, err := bindingActor(ctx, platform, platformUserID)
	if err != nil {
		return model.Binding{}, err
	}
	if scoped {
		r, ok := model.NormalizeRegion(region)
		if !ok || r != scope.Region {
			return model.Binding{}, ErrProofRequired
		}
	}
	platform = strings.TrimSpace(platform)
	platformUserID = strings.TrimSpace(platformUserID)
	if platform == "" || len(platform) > 32 {
		return model.Binding{}, &ValidationError{Field: "platform", Message: "is required (max 32 chars)"}
	}
	if platformUserID == "" || len(platformUserID) > 128 {
		return model.Binding{}, &ValidationError{Field: "platformUserId", Message: "is required (max 128 chars)"}
	}
	r, id, err := normalizeProfile(region, profileID)
	if err != nil {
		return model.Binding{}, err
	}

	binding := model.Binding{
		Platform:       platform,
		PlatformUserID: platformUserID,
		Region:         r,
		ProfileID:      id,
	}
	// The lookup only fills public metadata. It says nothing about save ownership.
	profile, profileErr := s.Profile(ctx, r, id)
	switch {
	case profileErr == nil:
		binding.PlayerID = profile.PlayerID
		binding.DisplayName = profile.Name
	case upstream.IsNotFound(profileErr):
		return model.Binding{}, profileErr
	default:
		slog.Warn("binding created without public profile metadata", "region", r)
	}
	return s.store.UpsertBinding(ctx, binding)
}

func (s *Service) ListBindings(ctx context.Context, platform, platformUserID string) ([]model.Binding, error) {
	scope, scoped, err := bindingActor(ctx, platform, platformUserID)
	if err != nil {
		return nil, err
	}
	if scoped && scope.Region != "" {
		b, err := s.store.GetBindingByUser(ctx, scope.Platform, scope.Sender, scope.Region)
		if errors.Is(err, store.ErrNotFound) {
			return []model.Binding{}, nil
		}
		if err != nil {
			return nil, err
		}
		return []model.Binding{b}, nil
	}
	platform = strings.TrimSpace(platform)
	platformUserID = strings.TrimSpace(platformUserID)
	if platform == "" || platformUserID == "" {
		return nil, &ValidationError{Field: "platform", Message: "platform and platformUserId are required"}
	}
	return s.store.ListBindings(ctx, platform, platformUserID)
}

func (s *Service) GetBinding(ctx context.Context, id int64) (model.Binding, error) {
	if id <= 0 {
		return model.Binding{}, &ValidationError{Field: "bindingId", Message: "must be positive"}
	}
	return s.store.GetBinding(ctx, id)
}

func (s *Service) DeleteBinding(ctx context.Context, id int64) error {
	scope, scoped := requestScope(ctx)
	if scoped {
		if !scope.Valid() || scope.Region == "" || id <= 0 {
			return ErrProofRequired
		}
		if err := s.store.DeleteBinding(ctx, id, &scope); errors.Is(err, store.ErrNotFound) {
			return ErrProofRequired
		} else {
			return err
		}
	}
	if id <= 0 {
		return &ValidationError{Field: "bindingId", Message: "must be positive"}
	}
	return s.store.DeleteBinding(ctx, id, nil)
}

// authorizedSave is a point-in-time view; it is never cached. Version is the
// eligible snapshot version, whereas currentVersion also counts older imports
// that don't match this proof. Only the former may go over the wire.
type authorizedSave struct {
	snapshot       model.SaveSnapshot
	currentVersion int64
}

func (s *Service) authorizeSave(ctx context.Context, bindingID int64) (authorizedSave, error) {
	scope, _ := requestScope(ctx)
	appID := strings.TrimSpace(s.cfg.OpenPlatformClientID)
	if !scope.Private() || bindingID <= 0 || s.ownerVerifier == nil || appID == "" {
		return authorizedSave{}, ErrProofRequired
	}
	binding, err := s.store.GetBinding(ctx, bindingID)
	if err != nil {
		return authorizedSave{}, hideStalePrivate(err)
	}
	if binding.Platform != scope.Platform || binding.PlatformUserID != scope.Sender || binding.Region != scope.Region {
		return authorizedSave{}, ErrProofRequired
	}
	subject := model.SaveOwnerSubject{AppID: appID, Platform: scope.Platform, Sender: scope.Sender,
		Region: scope.Region, ProfileID: binding.ProfileID}
	grant, err := s.ownerVerifier.VerifySaveOwner(ctx, subject)
	if errors.Is(err, ErrProofRequired) {
		return authorizedSave{}, ErrProofRequired
	}
	if err != nil {
		return authorizedSave{}, privateDependencyError(err, "proof", http.StatusServiceUnavailable)
	}
	if grant.Subject != subject || !validDownloadAccount(grant.DownloadAccountID) ||
		grant.ProofVersion == "" || len(grant.ProofVersion) > 128 || strings.TrimSpace(grant.ProofVersion) != grant.ProofVersion {
		return authorizedSave{}, ErrProofRequired
	}
	snapshot := model.SaveSnapshot{BindingID: binding.ID, Generation: binding.Generation, Grant: grant}
	current, eligible, err := s.store.SaveVersions(ctx, snapshot)
	if err != nil {
		return authorizedSave{}, hideStalePrivate(err)
	}
	snapshot.Version = eligible
	return authorizedSave{snapshot: snapshot, currentVersion: current}, nil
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
	current, err := s.authorizeSave(ctx, expected.BindingID)
	if err != nil {
		return err
	}
	if current.snapshot != expected {
		return ErrProofRequired
	}
	return nil
}

func (s *Service) SaveAccess(ctx context.Context, bindingID int64) (model.SaveAccess, error) {
	state, err := s.authorizeSave(ctx, bindingID)
	if err != nil {
		return model.SaveAccess{}, err
	}
	snapshot := state.snapshot
	return model.SaveAccess{BindingID: bindingID, Region: snapshot.Grant.Subject.Region,
		ProfileID: snapshot.Grant.Subject.ProfileID, SaveRevision: snapshot.Revision()}, nil
}
