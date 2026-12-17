package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

type legacyBindingRow struct {
	id            int64
	platform      string
	sender        string
	region        string
	profileID     string
	slotOrder     int
	isPrimary     bool
	createdAt     int64
	generation    int64
	proofPlatform string
	snapshot      int64
	importedAt    int64
}

func isNumericQQID(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func legacyQQPlatform(platform string) bool {
	return platform == model.CanonicalQQPlatform || strings.HasPrefix(strings.ToLower(platform), "bot:")
}

// migrateLegacyQQIdentity collapses bindings/preferences that were split
// across adapter-hashed "bot:<hash>" namespaces for the same numeric QQ sender
// into the canonical "qq" platform. Duplicate profile rows are merged (keeping
// the row with the best save snapshot), slots are renumbered, and the proof
// platform of migrated rows is preserved so existing StarMoe save proofs keep
// working without re-pairing. Non-numeric senders (e.g. QQ official openids)
// stay in their original adapter namespace.
func migrateLegacyQQIdentity(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `
SELECT b.id, b.platform, b.platform_user_id, b.region, b.profile_id, b.slot_order,
       b.is_primary, b.created_at, b.generation, b.proof_platform,
       COALESCE(s.snapshot_version, 0), COALESCE(s.imported_at, 0)
FROM bindings b
LEFT JOIN save_imports s ON s.binding_id = b.id
WHERE b.platform = ? OR lower(b.platform) LIKE 'bot:%'
ORDER BY b.platform_user_id, b.region, b.id`, model.CanonicalQQPlatform)
	if err != nil {
		return err
	}
	var all []legacyBindingRow
	for rows.Next() {
		var row legacyBindingRow
		var primary int
		if err := rows.Scan(&row.id, &row.platform, &row.sender, &row.region, &row.profileID,
			&row.slotOrder, &primary, &row.createdAt, &row.generation, &row.proofPlatform,
			&row.snapshot, &row.importedAt); err != nil {
			_ = rows.Close()
			return err
		}
		row.isPrimary = primary != 0
		if isNumericQQID(row.sender) && legacyQQPlatform(row.platform) {
			all = append(all, row)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	type regionKey struct{ sender, region string }
	groups := make(map[regionKey][]legacyBindingRow)
	var order []regionKey
	for _, row := range all {
		key := regionKey{row.sender, row.region}
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], row)
	}

	for _, key := range order {
		group := groups[key]
		// The oldest primary account wins; if no row is marked primary, the
		// oldest binding becomes primary. This keeps the user's original main.
		primaryProfile := ""
		oldestPrimary := legacyBindingRow{}
		foundPrimary := false
		oldest := group[0]
		for _, row := range group {
			if row.createdAt < oldest.createdAt || row.createdAt == oldest.createdAt && row.id < oldest.id {
				oldest = row
			}
			if row.isPrimary {
				if !foundPrimary || row.createdAt < oldestPrimary.createdAt ||
					row.createdAt == oldestPrimary.createdAt && row.id < oldestPrimary.id {
					oldestPrimary = row
					foundPrimary = true
				}
			}
		}
		if foundPrimary {
			primaryProfile = oldestPrimary.profileID
		} else {
			primaryProfile = oldest.profileID
		}

		byProfile := make(map[string][]legacyBindingRow)
		var profiles []string
		for _, row := range group {
			if _, ok := byProfile[row.profileID]; !ok {
				profiles = append(profiles, row.profileID)
			}
			byProfile[row.profileID] = append(byProfile[row.profileID], row)
		}

		type canonicalRow struct {
			row           legacyBindingRow
			proofPlatform string
		}
		var canonical []canonicalRow
		for _, profileID := range profiles {
			candidates := byProfile[profileID]
			best := candidates[0]
			for _, row := range candidates[1:] {
				// Prefer a row that has an imported snapshot (highest version,
				// then newest import), then the lowest id.
				better := false
				if row.snapshot != best.snapshot {
					better = row.snapshot > best.snapshot
				} else if row.importedAt != best.importedAt {
					better = row.importedAt > best.importedAt
				} else if row.id < best.id {
					better = true
				}
				if better {
					best = row
				}
			}
			proofPlatform := best.proofPlatform
			if proofPlatform == "" && best.platform != model.CanonicalQQPlatform {
				proofPlatform = best.platform
			}
			canonical = append(canonical, canonicalRow{row: best, proofPlatform: proofPlatform})
			for _, row := range candidates {
				if row.id == best.id {
					continue
				}
				// foreign_keys may be disabled for a pre-v3 upgrade transaction,
				// so remove dependent rows explicitly instead of relying on the
				// ON DELETE CASCADE.
				if _, err := tx.ExecContext(ctx, `DELETE FROM deck_jobs WHERE binding_id=?`, row.id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM save_imports WHERE binding_id=?`, row.id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM bindings WHERE id=?`, row.id); err != nil {
					return err
				}
			}
		}

		sort.SliceStable(canonical, func(i, j int) bool {
			a, b := canonical[i].row, canonical[j].row
			if a.createdAt != b.createdAt {
				return a.createdAt < b.createdAt
			}
			return a.id < b.id
		})
		// Clear the partial unique primary index for every row in the group
		// before promoting one, otherwise a legacy bot: row promoted ahead of
		// an existing canonical qq primary row collides with the unique index.
		for _, item := range canonical {
			if _, err := tx.ExecContext(ctx, `UPDATE bindings SET is_primary=0 WHERE id=?`, item.row.id); err != nil {
				return err
			}
		}
		for index, item := range canonical {
			primary := 0
			if item.row.profileID == primaryProfile {
				primary = 1
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE bindings SET platform=?, proof_platform=?, slot_order=?, is_primary=? WHERE id=?`,
				model.CanonicalQQPlatform, item.proofPlatform, index+1, primary, item.row.id); err != nil {
				return err
			}
		}
	}

	senders := make(map[string]struct{})
	for _, row := range all {
		senders[row.sender] = struct{}{}
	}
	// A sender can have preferences or pairing receipts before any binding
	// exists; migrate those namespaces too.
	rows, err = tx.QueryContext(ctx, `
SELECT platform_user_id FROM user_preferences
WHERE (platform=? OR lower(platform) LIKE 'bot:%')
UNION
SELECT platform_user_id FROM binding_links
WHERE (platform=? OR lower(platform) LIKE 'bot:%')`,
		model.CanonicalQQPlatform, model.CanonicalQQPlatform)
	if err != nil {
		return err
	}
	for rows.Next() {
		var sender string
		if err := rows.Scan(&sender); err != nil {
			_ = rows.Close()
			return err
		}
		if isNumericQQID(sender) {
			senders[sender] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for sender := range senders {
		if err := migrateLegacyQQPreferences(ctx, tx, sender); err != nil {
			return err
		}
		if err := migrateLegacyQQLinks(ctx, tx, sender); err != nil {
			return err
		}
	}
	return nil
}

func migrateLegacyQQPreferences(ctx context.Context, tx *sql.Tx, sender string) error {
	rows, err := tx.QueryContext(ctx, `
SELECT platform, default_region, updated_at
FROM user_preferences
WHERE platform_user_id=? AND (platform=? OR lower(platform) LIKE 'bot:%')
ORDER BY updated_at DESC, CASE WHEN platform=? THEN 0 ELSE 1 END, platform ASC`,
		sender, model.CanonicalQQPlatform, model.CanonicalQQPlatform)
	if err != nil {
		return err
	}
	var chosenRegion string
	var chosenUpdated int64
	found := false
	for rows.Next() {
		var platform, region string
		var updated int64
		if err := rows.Scan(&platform, &region, &updated); err != nil {
			_ = rows.Close()
			return err
		}
		if !found {
			chosenRegion, chosenUpdated, found = region, updated, true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !found {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM user_preferences WHERE platform_user_id=? AND (platform=? OR lower(platform) LIKE 'bot:%')`,
		sender, model.CanonicalQQPlatform); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO user_preferences(platform, platform_user_id, default_region, updated_at) VALUES(?,?,?,?)`,
		model.CanonicalQQPlatform, sender, chosenRegion, chosenUpdated)
	return err
}

func migrateLegacyQQLinks(ctx context.Context, tx *sql.Tx, sender string) error {
	// Pending tickets are bound to the old subject and cannot be polled under
	// the canonical platform; completed receipts are safe to keep.
	if _, err := tx.ExecContext(ctx, `
DELETE FROM binding_links WHERE platform_user_id=? AND lower(platform) LIKE 'bot:%' AND state<>'completed'`,
		sender); err != nil {
		return err
	}
	var existing int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM binding_links WHERE platform=? AND platform_user_id=?`,
		model.CanonicalQQPlatform, sender).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		_, err := tx.ExecContext(ctx, `DELETE FROM binding_links WHERE platform_user_id=? AND lower(platform) LIKE 'bot:%'`, sender)
		return err
	}
	// Several legacy adapter namespaces may each have a completed receipt; keep
	// only the newest one so moving it to the canonical platform cannot violate
	// the (platform, platform_user_id) unique constraint.
	var keep string
	err := tx.QueryRowContext(ctx, `
SELECT ticket_hash FROM binding_links
WHERE platform_user_id=? AND lower(platform) LIKE 'bot:%' AND state='completed'
ORDER BY started_at DESC, expires_at DESC, ticket_hash ASC
LIMIT 1`, sender).Scan(&keep)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM binding_links WHERE platform_user_id=? AND lower(platform) LIKE 'bot:%' AND ticket_hash<>?`,
		sender, keep); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
UPDATE binding_links SET platform=? WHERE ticket_hash=? AND platform_user_id=?`,
		model.CanonicalQQPlatform, keep, sender)
	return err
}
