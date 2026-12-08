package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (s *Store) CacheGet(ctx context.Context, key string) ([]byte, string, bool, error) {
	var payload []byte
	var contentType string
	var expires int64
	err := s.readDB.QueryRowContext(ctx, `SELECT payload, content_type, expires_at FROM cache WHERE key=?`, key).
		Scan(&payload, &contentType, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	if time.Now().Unix() >= expires {
		return nil, "", false, nil
	}
	return payload, contentType, true, nil
}

func (s *Store) CacheSet(ctx context.Context, key string, payload []byte, contentType string, ttl time.Duration) error {
	now := time.Now().UTC()
	_, err := s.writeDB.ExecContext(ctx, `
INSERT INTO cache(key, payload, content_type, fetched_at, expires_at) VALUES(?,?,?,?,?)
ON CONFLICT(key) DO UPDATE SET
  payload=excluded.payload,
  content_type=excluded.content_type,
  fetched_at=excluded.fetched_at,
  expires_at=excluded.expires_at`,
		key, payload, contentType, now.Unix(), now.Add(ttl).Unix())
	return err
}

func (s *Store) CacheDeletePrefix(ctx context.Context, prefix string) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx, `DELETE FROM cache WHERE key LIKE ?`, prefix+"%")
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
