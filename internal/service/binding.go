package service

import (
	"context"
	"log/slog"
	"strings"

	"hotarubot/ournotes-cloud/internal/model"
	"hotarubot/ournotes-cloud/internal/upstream"
)

func (s *Service) CreateBinding(ctx context.Context, platform, platformUserID, region, profileID string) (model.Binding, error) {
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
	// Verify the profile when the upstream is reachable. A temporary outage
	// should not prevent the binding; the next query can fill playerId/name.
	profile, profileErr := s.Profile(ctx, r, id)
	switch {
	case profileErr == nil:
		binding.PlayerID = profile.PlayerID
		binding.DisplayName = profile.Name
	case upstream.IsNotFound(profileErr):
		return model.Binding{}, profileErr
	default:
		slog.Warn("binding created without profile verification", "region", r, "profileId", id, "error", profileErr)
	}
	return s.store.UpsertBinding(ctx, binding)
}

func (s *Service) ListBindings(ctx context.Context, platform, platformUserID string) ([]model.Binding, error) {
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
	if id <= 0 {
		return &ValidationError{Field: "bindingId", Message: "must be positive"}
	}
	return s.store.DeleteBinding(ctx, id)
}
