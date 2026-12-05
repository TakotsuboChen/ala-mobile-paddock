package service

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// DefaultMaxHotGarageMirrorBytes caps R2-verified local Garage hot mirror copies on VPS disk (3 GiB).
	DefaultMaxHotGarageMirrorBytes = int64(3) * 1024 * 1024 * 1024
	hotMirrorPruneInterval         = 30 * time.Minute
)

// PruneGarageHotMirrorIfNeeded keeps local Garage R2-verified hot mirror blobs bounded under maxBytes,
// deleting oldest R2-verified replicas only (staging/non-R2 items are never touched).
func PruneGarageHotMirrorIfNeeded(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, maxBytes int64) error {
	if pool == nil || garage == nil || maxBytes <= 0 {
		return nil
	}
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || cfg.R2 == nil {
		return nil
	}
	var totalR2BlobBytes int64
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(blob_size), 0)::bigint FROM livery_items WHERE storage_backend = 'r2'
	`).Scan(&totalR2BlobBytes); err != nil {
		return err
	}
	if totalR2BlobBytes <= maxBytes {
		return nil
	}

	rows, err := pool.Query(ctx, `
		SELECT preview_key, blob_key, blob_size
		FROM livery_items
		WHERE storage_backend = 'r2'
		ORDER BY updated_at ASC, created_at ASC
	`)
	if err != nil {
		return err
	}
	type mirrorRow struct {
		prevKey  string
		blobKey  string
		blobSize int64
	}
	var candidates []mirrorRow
	for rows.Next() {
		var r mirrorRow
		if rows.Scan(&r.prevKey, &r.blobKey, &r.blobSize) == nil {
			candidates = append(candidates, r)
		}
	}
	rows.Close()

	excess := totalR2BlobBytes - maxBytes
	for _, cand := range candidates {
		if excess <= 0 {
			break
		}
		if cand.blobKey == "" || isLiveryStagingKey(cand.blobKey) {
			continue
		}
		inGarage, _ := garage.HeadObject(ctx, cand.blobKey)
		if !inGarage {
			continue
		}
		if inR2, rErr := cfg.R2.HeadObject(ctx, cand.blobKey); rErr == nil && inR2 {
			_ = garage.DeleteObject(ctx, cand.blobKey)
			if cand.prevKey != "" && !isLiveryStagingKey(cand.prevKey) {
				if prevR2, pErr := cfg.R2.HeadObject(ctx, cand.prevKey); pErr == nil && prevR2 {
					_ = garage.DeleteObject(ctx, cand.prevKey)
				}
			}
			excess -= cand.blobSize
		}
	}
	return nil
}

// StartGarageHotMirrorPruneLoop periodically caps emergency Garage hot mirror copies under DefaultMaxHotGarageMirrorBytes.
func StartGarageHotMirrorPruneLoop(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig) {
	if pool == nil || garage == nil {
		return
	}
	ticker := time.NewTicker(hotMirrorPruneInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			_ = PruneGarageHotMirrorIfNeeded(pCtx, pool, garage, DefaultMaxHotGarageMirrorBytes)
			cancel()
		}
	}
}
