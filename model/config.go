package model

import (
	"context"
	"errors"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// GetConfig returns a config value, empty string if absent.
func GetConfig(ctx context.Context, pool *pgxpool.Pool, key string) (string, error) {
	var val string
	err := pool.QueryRow(ctx, `SELECT value FROM configs WHERE key = $1`, key).Scan(&val)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return val, err
}

// GetConfigOpt returns value and presence flag so empty string is distinguishable from missing key.
func GetConfigOpt(ctx context.Context, pool *pgxpool.Pool, key string) (string, bool, error) {
	var val string
	err := pool.QueryRow(ctx, `SELECT value FROM configs WHERE key = $1`, key).Scan(&val)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// GetConfigs fetches a map of all keys present among the requested keys.
func GetConfigs(ctx context.Context, pool *pgxpool.Pool, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	rows, err := pool.Query(ctx, `SELECT key, value FROM configs WHERE key = ANY($1)`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SetConfig upserts a single key in configs.
func SetConfig(ctx context.Context, pool *pgxpool.Pool, key, value string) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO configs (key, value, updated_at)
		VALUES ($1, $2, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()
	`, key, value)
	return err
}

// SetConfigsTx upserts multiple keys atomically within one transaction.
func SetConfigsTx(ctx context.Context, pool *pgxpool.Pool, pairs map[string]string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for k, v := range pairs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO configs (key, value, updated_at)
			VALUES ($1, $2, now())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()
		`, k, v); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// DeleteConfig deletes a key from configs.
func DeleteConfig(ctx context.Context, pool *pgxpool.Pool, key string) error {
	_, err := pool.Exec(ctx, `DELETE FROM configs WHERE key = $1`, key)
	return err
}

// GetOrCreateJWTSecret returns a persistent HMAC secret from configs without requiring extra env vars.
func GetOrCreateJWTSecret(ctx context.Context, pool *pgxpool.Pool, envFallback string) (string, error) {
	if envFallback != "" {
		return envFallback, nil
	}
	val, exists, err := GetConfigOpt(ctx, pool, "admin_jwt_secret")
	if err != nil {
		return "", err
	}
	if exists && val != "" {
		return val, nil
	}
	gen, err := common.GenerateHexKey(32)
	if err != nil {
		return "", err
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO configs (key, value, updated_at)
		VALUES ('admin_jwt_secret', $1, now())
		ON CONFLICT (key) DO NOTHING
	`, gen)
	if err != nil {
		return "", err
	}
	return GetConfig(ctx, pool, "admin_jwt_secret")
}
