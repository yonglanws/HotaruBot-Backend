package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	// L2 is persistent SQLite storage; it still needs explicit ceilings so
	// many distinct keys or large responses cannot grow ournotes.db forever.
	cacheMaxPayloadBytes = 8 << 20
	cacheMaxRows         = 4096
	cacheMaxTotalBytes   = int64(256 << 20)
)

func (s *Store) CacheGet(ctx context.Context, key string) ([]byte, string, time.Time, bool, error) {
	var payload []byte
	var contentType string
	var expires int64
	err := s.readDB.QueryRowContext(ctx, `SELECT payload, content_type, expires_at FROM cache WHERE key=?`, key).
		Scan(&payload, &contentType, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", time.Time{}, false, nil
	}
	if err != nil {
		return nil, "", time.Time{}, false, err
	}
	expiresAt := time.Unix(expires, 0)
	if !time.Now().Before(expiresAt) {
		return nil, "", time.Time{}, false, nil
	}
	return payload, contentType, expiresAt, true, nil
}

func (s *Store) CacheSet(ctx context.Context, key string, payload []byte, contentType string, ttl time.Duration) error {
	if len(payload) > cacheMaxPayloadBytes {
		return nil
	}
	now := time.Now().UTC()
	expires := now.Add(ttl)
	expiresAt := expires.Unix()
	if expires.Nanosecond() > 0 {
		// expires_at is whole Unix seconds; round up so a sub-second TTL is
		// not stored as already expired.
		expiresAt++
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM cache WHERE expires_at <= ?`, now.Unix()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO cache(key, payload, content_type, fetched_at, expires_at) VALUES(?,?,?,?,?)
ON CONFLICT(key) DO UPDATE SET
  payload=excluded.payload,
  content_type=excluded.content_type,
  fetched_at=excluded.fetched_at,
  expires_at=excluded.expires_at`,
		key, payload, contentType, now.Unix(), expiresAt); err != nil {
		return err
	}
	type cacheRow struct {
		key  string
		size int64
	}
	rows, err := tx.QueryContext(ctx, `
SELECT key, length(payload) FROM cache
ORDER BY CASE WHEN key=? THEN 1 ELSE 0 END, fetched_at ASC, expires_at ASC, key ASC`, key)
	if err != nil {
		return err
	}
	var ordered []cacheRow
	var total int64
	for rows.Next() {
		var row cacheRow
		if err := rows.Scan(&row.key, &row.size); err != nil {
			rows.Close()
			return err
		}
		ordered = append(ordered, row)
		total += row.size
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	remaining := len(ordered)
	var deleteKeys []string
	for index := 0; index < len(ordered) &&
		(remaining > cacheMaxRows || total > cacheMaxTotalBytes); index++ {
		row := ordered[index]
		if row.key == key {
			continue
		}
		total -= row.size
		remaining--
		deleteKeys = append(deleteKeys, row.key)
	}
	for _, evicted := range deleteKeys {
		if _, err := tx.ExecContext(ctx, `DELETE FROM cache WHERE key=?`, evicted); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) CacheDeletePrefix(ctx context.Context, prefix string) (int64, error) {
	// Exact prefix match: LIKE would treat % and _ in the prefix as wildcards
	// and compare ASCII case-insensitively, unlike the L1 purge.
	res, err := s.writeDB.ExecContext(ctx,
		`DELETE FROM cache WHERE substr(key, 1, length(?)) = ?`, prefix, prefix)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) CachePurgeExpired(ctx context.Context) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx, `DELETE FROM cache WHERE expires_at <= ?`, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) CacheCount(ctx context.Context) (int, error) {
	var n int
	err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM cache WHERE expires_at > ?`, time.Now().Unix()).Scan(&n)
	return n, err
}
