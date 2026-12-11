package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

func (s *Store) GetUserPreference(ctx context.Context, platform, userID string) (model.UserPreference, error) {
	var pref model.UserPreference
	var updatedAt int64
	err := s.readDB.QueryRowContext(ctx, `
SELECT platform, platform_user_id, default_region, updated_at
FROM user_preferences
WHERE platform=? AND platform_user_id=?`, platform, userID).
		Scan(&pref.Platform, &pref.PlatformUserID, &pref.DefaultRegion, &updatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.UserPreference{}, ErrNotFound
		}
		return model.UserPreference{}, err
	}
	pref.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return pref, nil
}

func (s *Store) UpsertUserPreference(ctx context.Context, pref model.UserPreference) (model.UserPreference, error) {
	if pref.UpdatedAt.IsZero() {
		pref.UpdatedAt = time.Now().UTC()
	}
	var out model.UserPreference
	var updatedAt int64
	err := s.writeDB.QueryRowContext(ctx, `
INSERT INTO user_preferences(platform, platform_user_id, default_region, updated_at)
VALUES(?,?,?,?)
ON CONFLICT(platform, platform_user_id) DO UPDATE SET
  default_region=excluded.default_region,
  updated_at=excluded.updated_at
RETURNING platform, platform_user_id, default_region, updated_at`,
		pref.Platform, pref.PlatformUserID, pref.DefaultRegion, pref.UpdatedAt.Unix()).
		Scan(&out.Platform, &out.PlatformUserID, &out.DefaultRegion, &updatedAt)
	if err != nil {
		return model.UserPreference{}, err
	}
	out.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return out, nil
}
