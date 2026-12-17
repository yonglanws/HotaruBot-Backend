package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

const bindingColumns = `id, platform, platform_user_id, region, profile_id, player_id, display_name, slot_order, is_primary, created_at, generation, proof_platform`

// UpsertBinding inserts or idempotently refreshes a binding using default options.
func (s *Store) UpsertBinding(ctx context.Context, b model.Binding) (model.Binding, error) {
	out, _, err := s.UpsertBindingWithOptions(ctx, b, false, 0)
	return out, err
}

// UpsertBindingWithOptions inserts a new (platform, platformUserId, region, profileId)
// binding or idempotently updates metadata on an existing one without incrementing
// generation. First binding in a region automatically becomes primary; setPrimary
// switches primary atomically within the same region.
func (s *Store) UpsertBindingWithOptions(ctx context.Context, b model.Binding, setPrimary bool, maxPerRegion int) (model.Binding, bool, error) {
	return s.upsertBindingWithOptions(ctx, b, setPrimary, maxPerRegion, "")
}

func (s *Store) UpsertLinkedBinding(ctx context.Context, b model.Binding, maxPerRegion int, ticketHash string) (model.Binding, error) {
	if ticketHash == "" {
		return model.Binding{}, ErrNotFound
	}
	out, _, err := s.upsertBindingWithOptions(ctx, b, false, maxPerRegion, ticketHash)
	return out, err
}

func (s *Store) upsertBindingWithOptions(ctx context.Context, b model.Binding, setPrimary bool, maxPerRegion int, ticketHash string) (model.Binding, bool, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return model.Binding{}, false, err
	}
	defer tx.Rollback()
	out, created, err := upsertBindingTx(ctx, tx, b, setPrimary, maxPerRegion, ticketHash)
	if err != nil {
		return model.Binding{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return model.Binding{}, false, err
	}
	return out, created, nil
}

func upsertBindingTx(ctx context.Context, tx *sql.Tx, b model.Binding, setPrimary bool, maxPerRegion int, ticketHash string) (model.Binding, bool, error) {
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now().UTC()
	}
	if ticketHash != "" {
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM binding_links
WHERE ticket_hash=? AND platform=? AND platform_user_id=? AND state='pending' AND expires_at>?`,
			ticketHash, b.Platform, b.PlatformUserID, time.Now().Unix()).Scan(&active); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return model.Binding{}, false, ErrNotFound
			}
			return model.Binding{}, false, err
		}
	}

	var existingID int64
	var existingPrimary int
	err := tx.QueryRowContext(ctx, `
SELECT id, is_primary FROM bindings
WHERE platform=? AND platform_user_id=? AND region=? AND profile_id=?`,
		b.Platform, b.PlatformUserID, b.Region, b.ProfileID).Scan(&existingID, &existingPrimary)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return model.Binding{}, false, err
	}

	if existingID > 0 {
		if setPrimary && existingPrimary == 0 {
			if _, err := tx.ExecContext(ctx, `
UPDATE bindings SET is_primary=0
WHERE platform=? AND platform_user_id=? AND region=? AND is_primary=1 AND id<>?`,
				b.Platform, b.PlatformUserID, b.Region, existingID); err != nil {
				return model.Binding{}, false, err
			}
		}
		targetPrimary := existingPrimary
		if setPrimary {
			targetPrimary = 1
		}
		row := tx.QueryRowContext(ctx, `
UPDATE bindings
SET player_id=CASE WHEN ?<>'' THEN ? ELSE player_id END,
    display_name=CASE WHEN ?<>'' THEN ? ELSE display_name END,
    is_primary=?
WHERE id=?
RETURNING `+bindingColumns,
			b.PlayerID, b.PlayerID, b.DisplayName, b.DisplayName, targetPrimary, existingID)
		updated, err := scanBinding(row)
		if err != nil {
			return model.Binding{}, false, err
		}
		return updated, false, nil
	}

	// Normalize legacy sparse slot_order values first so slotOrder always
	// equals the user-visible position uN within a region.
	if err := renumberRegionBindings(ctx, tx, b.Platform, b.PlatformUserID, b.Region); err != nil {
		return model.Binding{}, false, err
	}
	var count, maxSlot, hasPrimary int
	if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*), COALESCE(MAX(slot_order), 0), COALESCE(MAX(CASE WHEN is_primary=1 THEN 1 ELSE 0 END), 0)
FROM bindings
WHERE platform=? AND platform_user_id=? AND region=?`,
		b.Platform, b.PlatformUserID, b.Region).Scan(&count, &maxSlot, &hasPrimary); err != nil {
		return model.Binding{}, false, err
	}
	if maxPerRegion > 0 && count >= maxPerRegion {
		return model.Binding{}, false, ErrBindingLimitExceeded
	}

	isPrimary := 0
	if count == 0 || hasPrimary == 0 || setPrimary {
		isPrimary = 1
	}
	if isPrimary == 1 && hasPrimary == 1 {
		if _, err := tx.ExecContext(ctx, `
UPDATE bindings SET is_primary=0
WHERE platform=? AND platform_user_id=? AND region=? AND is_primary=1`,
			b.Platform, b.PlatformUserID, b.Region); err != nil {
			return model.Binding{}, false, err
		}
	}

	row := tx.QueryRowContext(ctx, `
INSERT INTO bindings(platform, platform_user_id, region, profile_id, player_id, display_name, slot_order, is_primary, created_at, generation)
VALUES(?,?,?,?,?,?,?,?,?,1)
RETURNING `+bindingColumns,
		b.Platform, b.PlatformUserID, b.Region, b.ProfileID, b.PlayerID, b.DisplayName, maxSlot+1, isPrimary, b.CreatedAt.Unix())
	inserted, err := scanBinding(row)
	if err != nil {
		return model.Binding{}, false, err
	}
	return inserted, true, nil
}

func (s *Store) GetBinding(ctx context.Context, id int64) (model.Binding, error) {
	row := s.readDB.QueryRowContext(ctx, `SELECT `+bindingColumns+` FROM bindings WHERE id=?`, id)
	return scanBinding(row)
}

// SetBindingProofPlatform records which platform namespace owns the live save
// proof for a binding. A successful new pairing under the canonical platform
// replaces a legacy proof namespace; existing snapshots are left untouched.
func (s *Store) SetBindingProofPlatform(ctx context.Context, id int64, platform string) error {
	if id <= 0 || platform == "" {
		return ErrNotFound
	}
	res, err := s.writeDB.ExecContext(ctx, `UPDATE bindings SET proof_platform=? WHERE id=?`, platform, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func setBindingProofPlatformTx(ctx context.Context, tx *sql.Tx, id int64, platform string) error {
	if id <= 0 || platform == "" {
		return ErrNotFound
	}
	res, err := tx.ExecContext(ctx, `UPDATE bindings SET proof_platform=? WHERE id=?`, platform, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetBindingByUser returns the primary binding for (platform, userID, region),
// falling back to the lowest slot_order when no slot is explicitly specified.
func (s *Store) GetBindingByUser(ctx context.Context, platform, userID, region string) (model.Binding, error) {
	row := s.readDB.QueryRowContext(ctx, `SELECT `+bindingColumns+`
FROM bindings WHERE platform=? AND platform_user_id=? AND region=?
ORDER BY is_primary DESC, slot_order ASC, id ASC
LIMIT 1`, platform, userID, region)
	return scanBinding(row)
}

func (s *Store) ListBindings(ctx context.Context, platform, userID string) ([]model.Binding, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+bindingColumns+`
FROM bindings WHERE platform=? AND platform_user_id=?
ORDER BY region ASC, slot_order ASC, id ASC`, platform, userID)
	if err != nil {
		return nil, err
	}
	return scanBindingRows(rows)
}

func (s *Store) ListBindingsByRegion(ctx context.Context, platform, userID, region string) ([]model.Binding, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+bindingColumns+`
FROM bindings WHERE platform=? AND platform_user_id=? AND region=?
ORDER BY slot_order ASC, id ASC`, platform, userID, region)
	if err != nil {
		return nil, err
	}
	return scanBindingRows(rows)
}

func scanBindingRows(rows *sql.Rows) ([]model.Binding, error) {
	defer rows.Close()
	out := make([]model.Binding, 0)
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) SetPrimaryBinding(ctx context.Context, id int64, scope *model.RequestScope) (model.Binding, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return model.Binding{}, err
	}
	defer tx.Rollback()

	query := `SELECT platform, platform_user_id, region FROM bindings WHERE id=? AND lower(substr(platform,1,4))<>'bot:'`
	args := []any{id}
	if scope != nil {
		query = `SELECT platform, platform_user_id, region FROM bindings WHERE id=? AND platform=? AND platform_user_id=? AND region=?`
		args = append(args, scope.Platform, scope.Sender, scope.Region)
	}
	var platform, userID, region string
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&platform, &userID, &region); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.Binding{}, ErrNotFound
		}
		return model.Binding{}, err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE bindings SET is_primary=0
WHERE platform=? AND platform_user_id=? AND region=? AND is_primary=1 AND id<>?`,
		platform, userID, region, id); err != nil {
		return model.Binding{}, err
	}
	row := tx.QueryRowContext(ctx, `
UPDATE bindings SET is_primary=1 WHERE id=? RETURNING `+bindingColumns, id)
	updated, err := scanBinding(row)
	if err != nil {
		return model.Binding{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.Binding{}, err
	}
	return updated, nil
}

func (s *Store) CountBindings(ctx context.Context) (int, error) {
	var n int
	err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM bindings`).Scan(&n)
	return n, err
}

func (s *Store) DeleteBinding(ctx context.Context, id int64, scope *model.RequestScope) error {
	_, err := s.DeleteBindingWithPromotion(ctx, id, scope)
	return err
}

// DeleteBindingWithPromotion removes a binding (cascading to save_imports) and,
// if it was the primary account in that region, promotes the remaining binding
// with the smallest slot_order to primary and returns its ID.
func (s *Store) DeleteBindingWithPromotion(ctx context.Context, id int64, scope *model.RequestScope) (int64, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// The legacy namespace must not be able to touch a scoped row by ID.
	query := `SELECT platform, platform_user_id, region, is_primary FROM bindings WHERE id=? AND lower(substr(platform,1,4))<>'bot:'`
	args := []any{id}
	if scope != nil {
		query = `SELECT platform, platform_user_id, region, is_primary FROM bindings WHERE id=? AND platform=? AND platform_user_id=? AND region=?`
		args = append(args, scope.Platform, scope.Sender, scope.Region)
	}
	var platform, userID, region string
	var wasPrimary int
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&platform, &userID, &region, &wasPrimary); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		}
		return 0, err
	}

	// Invalidate pending pairings in this transaction. A delayed status poll
	// cannot recreate the deleted bookmark, even after a restart.
	if _, err := tx.ExecContext(ctx, `DELETE FROM binding_links WHERE platform=? AND platform_user_id=?`, platform, userID); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM bindings WHERE id=?`, id); err != nil {
		return 0, err
	}
	// deck_jobs has no foreign key (older schema), so remove the binding's
	// task history in the same transaction. Otherwise unbinding would leave
	// private card/goal payloads behind until the retention sweep.
	if _, err := tx.ExecContext(ctx, `DELETE FROM deck_jobs WHERE binding_id=?`, id); err != nil {
		return 0, err
	}
	// Keep remaining slots dense so uN always matches slot_order.
	if err := renumberRegionBindings(ctx, tx, platform, userID, region); err != nil {
		return 0, err
	}

	var promotedID int64
	if wasPrimary == 1 {
		err := tx.QueryRowContext(ctx, `
SELECT id FROM bindings
WHERE platform=? AND platform_user_id=? AND region=?
ORDER BY slot_order ASC, id ASC
LIMIT 1`, platform, userID, region).Scan(&promotedID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		if promotedID > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE bindings SET is_primary=1 WHERE id=?`, promotedID); err != nil {
				return 0, err
			}
		}
	}

	// Drop the default-region preference once the sender has no bindings at
	// all; keeping it after a full unbind would retain a user identifier for
	// no functional reason.
	var remaining int
	if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM bindings WHERE platform=? AND platform_user_id=?`, platform, userID).Scan(&remaining); err != nil {
		return 0, err
	}
	if remaining == 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_preferences WHERE platform=? AND platform_user_id=?`, platform, userID); err != nil {
			return 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return promotedID, nil
}

// renumberRegionBindings rewrites slot_order to dense 1..N for one region,
// preserving the existing ordering (slot_order, id). Callers must hold a
// write transaction.
func renumberRegionBindings(ctx context.Context, tx *sql.Tx, platform, userID, region string) error {
	rows, err := tx.QueryContext(ctx, `
SELECT id FROM bindings
WHERE platform=? AND platform_user_id=? AND region=?
ORDER BY slot_order ASC, id ASC`, platform, userID, region)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for index, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE bindings SET slot_order=? WHERE id=?`, index+1, id); err != nil {
			return err
		}
	}
	return nil
}

func normalizeAllBindingSlots(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT platform, platform_user_id, region FROM bindings`)
	if err != nil {
		return err
	}
	type group struct{ platform, userID, region string }
	var groups []group
	for rows.Next() {
		var g group
		if err := rows.Scan(&g.platform, &g.userID, &g.region); err != nil {
			_ = rows.Close()
			return err
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, g := range groups {
		if err := renumberRegionBindings(ctx, tx, g.platform, g.userID, g.region); err != nil {
			return err
		}
	}
	return nil
}

func scanBinding(row scanner) (model.Binding, error) {
	var b model.Binding
	var isPrimary int
	var created int64
	if err := row.Scan(
		&b.ID, &b.Platform, &b.PlatformUserID, &b.Region, &b.ProfileID,
		&b.PlayerID, &b.DisplayName, &b.SlotOrder, &isPrimary, &created, &b.Generation, &b.ProofPlatform,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.Binding{}, ErrNotFound
		}
		return model.Binding{}, err
	}
	b.IsPrimary = isPrimary != 0
	b.CreatedAt = time.Unix(created, 0).UTC()
	return b, nil
}
