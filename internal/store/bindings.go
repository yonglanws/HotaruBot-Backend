package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hotarubot/ournotes-cloud/internal/model"
)

const bindingColumns = `id, platform, platform_user_id, region, profile_id, player_id, display_name, created_at, generation`

func (s *Store) UpsertBinding(ctx context.Context, b model.Binding) (model.Binding, error) {
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now().UTC()
	}
	row := s.writeDB.QueryRowContext(ctx, `
INSERT INTO bindings(platform, platform_user_id, region, profile_id, player_id, display_name, created_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(platform, platform_user_id, region) DO UPDATE SET
  generation=bindings.generation + (bindings.profile_id <> excluded.profile_id),
  profile_id=excluded.profile_id,
  player_id=excluded.player_id,
  display_name=excluded.display_name
RETURNING `+bindingColumns,
		b.Platform, b.PlatformUserID, b.Region, b.ProfileID, b.PlayerID, b.DisplayName, b.CreatedAt.Unix())
	return scanBinding(row)
}

func (s *Store) GetBinding(ctx context.Context, id int64) (model.Binding, error) {
	row := s.readDB.QueryRowContext(ctx, `SELECT `+bindingColumns+` FROM bindings WHERE id=?`, id)
	return scanBinding(row)
}

func (s *Store) GetBindingByUser(ctx context.Context, platform, userID, region string) (model.Binding, error) {
	row := s.readDB.QueryRowContext(ctx, `SELECT `+bindingColumns+`
FROM bindings WHERE platform=? AND platform_user_id=? AND region=?`, platform, userID, region)
	return scanBinding(row)
}

func (s *Store) ListBindings(ctx context.Context, platform, userID string) ([]model.Binding, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+bindingColumns+`
FROM bindings WHERE platform=? AND platform_user_id=? ORDER BY region`, platform, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Binding
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) CountBindings(ctx context.Context) (int, error) {
	var n int
	err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM bindings`).Scan(&n)
	return n, err
}

func (s *Store) DeleteBinding(ctx context.Context, id int64) error {
	res, err := s.writeDB.ExecContext(ctx, `DELETE FROM bindings WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanBinding(row scanner) (model.Binding, error) {
	var b model.Binding
	var created int64
	if err := row.Scan(&b.ID, &b.Platform, &b.PlatformUserID, &b.Region, &b.ProfileID, &b.PlayerID, &b.DisplayName, &created, &b.Generation); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.Binding{}, ErrNotFound
		}
		return model.Binding{}, err
	}
	b.CreatedAt = time.Unix(created, 0).UTC()
	return b, nil
}
