package service

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ResizeExistingPreviewsTo256 converts all non-256x256 published covers, slot previews, and active
// staged submission previews to 256x256 JPEG in-place under their existing object keys.
func ResizeExistingPreviewsTo256(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig) error {
	keyBackend := make(map[string]string)
	addKey := func(k, backend string) {
		clean := strings.TrimSpace(k)
		if clean == "" {
			return
		}
		if _, exists := keyBackend[clean]; !exists {
			keyBackend[clean] = backend
		}
	}

	if rows, err := pool.Query(ctx, `SELECT cover_key, cover_backend FROM livery_packs`); err == nil {
		for rows.Next() {
			var k, b string
			if rows.Scan(&k, &b) == nil {
				addKey(k, b)
			}
		}
		rows.Close()
	} else {
		return err
	}

	if rows, err := pool.Query(ctx, `SELECT preview_key, storage_backend FROM livery_items`); err == nil {
		for rows.Next() {
			var k, b string
			if rows.Scan(&k, &b) == nil {
				addKey(k, b)
			}
		}
		rows.Close()
	} else {
		return err
	}

	if rows, err := pool.Query(ctx, `
		SELECT items_json, proof_images_json FROM livery_submissions
		WHERE status IN ('draft', 'pending', 'claimed', 'rejected_editable')
	`); err == nil {
		for rows.Next() {
			var itemsRaw, proofsRaw []byte
			if rows.Scan(&itemsRaw, &proofsRaw) == nil {
				var items []model.StagedSubmissionItem
				if json.Unmarshal(itemsRaw, &items) == nil {
					for _, it := range items {
						addKey(it.PreviewKey, it.StorageBackend)
					}
				}
				if proofs, pErr := model.ParseProofImagesJSON(proofsRaw); pErr == nil {
					for _, pr := range proofs {
						addKey(pr.ThumbKey, pr.StorageBackend)
					}
				}
			}
		}
		rows.Close()
	} else {
		return err
	}

	var total, resized, skipped256, failed int
	for key, preferBackend := range keyBackend {
		total++
		raw, _, gErr := GetLiveryObjectBytes(ctx, pool, garage, key, preferBackend)
		if gErr != nil {
			common.SysWarn("livery-resize", "read %s failed: %v", key, gErr)
			failed++
			continue
		}
		cfg, _, cErr := image.DecodeConfig(bytes.NewReader(raw))
		if cErr == nil && cfg.Width == LiveryPreviewEdge && cfg.Height == LiveryPreviewEdge {
			skipped256++
			continue
		}
		img, _, dErr := image.Decode(bytes.NewReader(raw))
		if dErr != nil {
			common.SysWarn("livery-resize", "decode %s failed: %v", key, dErr)
			failed++
			continue
		}
		outBytes, rErr := RenderPreview256(img)
		if rErr != nil {
			common.SysWarn("livery-resize", "render %s failed: %v", key, rErr)
			failed++
			continue
		}
		if _, pErr := PutLiveryObject(ctx, pool, garage, key, outBytes, "image/jpeg"); pErr != nil {
			common.SysWarn("livery-resize", "write %s failed: %v", key, pErr)
			failed++
			continue
		}
		resized++
	}

	common.SysInfo("livery-resize", "complete: total=%d resized=%d already_256=%d failed=%d", total, resized, skipped256, failed)
	return nil
}
