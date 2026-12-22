package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/middleware"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type catalogGPItem struct {
	ID         int    `json:"id"`
	SeasonYear int16  `json:"season_year"`
	RoundOrder int16  `json:"round_order"`
	GPSlug     string `json:"gp_slug"`
	GPName     string `json:"gp_name"`
}

type catalogSeasonBlock struct {
	Year int16           `json:"year"`
	GPs  []catalogGPItem `json:"gps"`
}

var (
	catalogCacheMu      sync.RWMutex
	cachedSeasons       []*catalogSeasonBlock
	cachedSeasonsETag   string
)

// InvalidateLiveryCatalogCache clears the in-memory GP catalog cache after admin edits.
func InvalidateLiveryCatalogCache() {
	catalogCacheMu.Lock()
	cachedSeasons = nil
	cachedSeasonsETag = ""
	catalogCacheMu.Unlock()
}

func getCachedCatalogSeasons(ctx context.Context, pool *pgxpool.Pool) ([]*catalogSeasonBlock, string, error) {
	catalogCacheMu.RLock()
	if cachedSeasonsETag != "" && cachedSeasons != nil {
		s, e := cachedSeasons, cachedSeasonsETag
		catalogCacheMu.RUnlock()
		return s, e, nil
	}
	catalogCacheMu.RUnlock()

	rows, err := pool.Query(ctx, `
		SELECT id, season_year, round_order, gp_slug, gp_name
		FROM livery_gp_catalog
		ORDER BY season_year DESC, round_order ASC, id ASC
	`)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var seasons []*catalogSeasonBlock
	byYear := make(map[int16]*catalogSeasonBlock)
	for rows.Next() {
		var g catalogGPItem
		if err := rows.Scan(&g.ID, &g.SeasonYear, &g.RoundOrder, &g.GPSlug, &g.GPName); err != nil {
			return nil, "", err
		}
		blk := byYear[g.SeasonYear]
		if blk == nil {
			blk = &catalogSeasonBlock{Year: g.SeasonYear, GPs: make([]catalogGPItem, 0, 26)}
			byYear[g.SeasonYear] = blk
			seasons = append(seasons, blk)
		}
		blk.GPs = append(blk.GPs, g)
	}
	raw, _ := json.Marshal(seasons)
	sum := sha256.Sum256(raw)
	etag := hex.EncodeToString(sum[:12])

	catalogCacheMu.Lock()
	cachedSeasons = seasons
	cachedSeasonsETag = etag
	catalogCacheMu.Unlock()

	return seasons, etag, nil
}

func computeShortETag(raw []byte) string {
	sum := sha256.Sum256(raw)
	return `"` + hex.EncodeToString(sum[:12]) + `"`
}

func headerMatchesETag(c *gin.Context, etag string) bool {
	inm := strings.TrimSpace(c.GetHeader("If-None-Match"))
	if inm == "" {
		return false
	}
	cleanTarget := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for _, part := range strings.Split(inm, ",") {
		cand := strings.TrimPrefix(strings.TrimSpace(part), "W/")
		if cand == cleanTarget || cand == "*" {
			return true
		}
	}
	return false
}

func isPgUniqueViolation(err error, constraintName string) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return false
	}
	return constraintName == "" || pgErr.ConstraintName == constraintName
}

func buildSubmissionPreviewURL(subID uuid.UUID, slotKey string, blobSHA256 string, previewKey string) string {
	base := fmt.Sprintf("/v1/liveries/submissions/%s/preview/%s", subID.String(), slotKey)
	ver := ""
	if len(blobSHA256) >= 12 {
		ver = blobSHA256[:12]
	} else if previewKey != "" {
		sum := sha256.Sum256([]byte(previewKey))
		ver = hex.EncodeToString(sum[:6])
	}
	if ver != "" {
		return base + "?v=" + ver
	}
	return base
}

type draftBackupSnapshot struct {
	Meta   json.RawMessage `json:"meta"`
	Items  json.RawMessage `json:"items"`
	Proofs json.RawMessage `json:"proofs"`
}

func collectDraftObjectKeys(itemsRaw, proofsRaw []byte) map[string]struct{} {
	keys := make(map[string]struct{}, 16)
	staged, _ := model.ParseStagedItemsJSON(itemsRaw)
	for _, s := range staged {
		if s.PreviewKey != "" {
			keys[s.PreviewKey] = struct{}{}
		}
		if s.BlobKey != "" {
			keys[s.BlobKey] = struct{}{}
		}
	}
	proofs, _ := model.ParseProofImagesJSON(proofsRaw)
	for _, pr := range proofs {
		if pr.FullKey != "" {
			keys[pr.FullKey] = struct{}{}
		}
		if pr.ThumbKey != "" {
			keys[pr.ThumbKey] = struct{}{}
		}
	}
	return keys
}

func collectBackupObjectKeys(backupRaw []byte) map[string]struct{} {
	if len(backupRaw) == 0 {
		return map[string]struct{}{}
	}
	var snap draftBackupSnapshot
	if err := json.Unmarshal(backupRaw, &snap); err != nil {
		return map[string]struct{}{}
	}
	return collectDraftObjectKeys(snap.Items, snap.Proofs)
}

func deleteStagingKeysNotInSet(pool *pgxpool.Pool, garage *service.GarageConfig, candidates map[string]struct{}, keep map[string]struct{}) {
	for k := range candidates {
		if k == "" {
			continue
		}
		if _, ok := keep[k]; ok {
			continue
		}
		service.DeleteLiveryObject(context.Background(), pool, garage, k)
	}
}

// insertLiveryReviewEventTx records an immutable moderation review event snapshot (e.g. rejected_editable
// or re-editable mod_removed) so moderator history survives subsequent submitter withdrawal, edit+resubmit,
// or draft expiration. Only preview/proof keys are retained; large encrypted .aliv blobs are stripped so they
// can still be reclaimed when the submitter withdraws or replaces slots.
func insertLiveryReviewEventTx(
	ctx context.Context,
	tx pgx.Tx,
	subID uuid.UUID,
	submitterID uuid.UUID,
	actionType string,
	targetPackID *uuid.UUID,
	status string,
	metaRaw []byte,
	staged []model.StagedSubmissionItem,
	proofs []model.ProofImageItem,
	reviewedBy *uuid.UUID,
	reviewReason string,
	penaltyKind string,
	penaltyDays int,
	submittedAt time.Time,
	reviewedAt time.Time,
) error {
	eventID, _ := uuid.NewV7()
	snapItems := make([]model.StagedSubmissionItem, 0, len(staged))
	retainedSet := make(map[string]struct{}, len(staged)+len(proofs)*2)
	for _, s := range staged {
		cp := s
		cp.BlobKey = ""
		snapItems = append(snapItems, cp)
		if k := strings.TrimSpace(cp.PreviewKey); k != "" {
			retainedSet[k] = struct{}{}
		}
	}
	for _, pr := range proofs {
		if k := strings.TrimSpace(pr.FullKey); k != "" {
			retainedSet[k] = struct{}{}
		}
		if k := strings.TrimSpace(pr.ThumbKey); k != "" {
			retainedSet[k] = struct{}{}
		}
	}
	retainedKeys := make([]string, 0, len(retainedSet))
	for k := range retainedSet {
		retainedKeys = append(retainedKeys, k)
	}
	itemsRaw, _ := json.Marshal(snapItems)
	proofsRaw, _ := json.Marshal(proofs)
	if len(metaRaw) == 0 {
		metaRaw = []byte("{}")
	}
	if penaltyKind == "" {
		penaltyKind = "none"
	}
	if submittedAt.IsZero() {
		submittedAt = reviewedAt
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO livery_submission_review_events (
			id, submission_id, submitter_id, action_type, target_pack_id, status,
			meta_json, items_json, proof_images_json, retained_keys,
			reviewed_by, review_reason, penalty_kind, penalty_days,
			submitted_at, reviewed_at
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10,
			$11, $12, $13, $14,
			$15, $16
		)
	`, eventID, subID, submitterID, actionType, targetPackID, status,
		metaRaw, itemsRaw, proofsRaw, retainedKeys,
		reviewedBy, reviewReason, penaltyKind, penaltyDays,
		submittedAt, reviewedAt)
	return err
}

func checkSubmissionExpired(
	ctx context.Context,
	q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	},
	status string,
	targetPackID *uuid.UUID,
	baseBundleVer *int64,
	meta model.SubmissionMeta,
) bool {
	if status != "draft" {
		return false
	}
	if targetPackID != nil {
		var curBundleVer int64
		err := q.QueryRow(ctx, `SELECT bundle_version FROM livery_packs WHERE id = $1`, *targetPackID).Scan(&curBundleVer)
		if errors.Is(err, pgx.ErrNoRows) {
			return true
		}
		if err != nil {
			return false
		}
		if baseBundleVer != nil && curBundleVer != *baseBundleVer {
			return true
		}
		return false
	}
	if (meta.Category == "real_regular" || meta.Category == "real_special") && meta.SeasonYear != nil && meta.Era != nil {
		_, _, _, found, err := model.FindCanonicalRealPack(ctx, q, meta.Category, *meta.SeasonYear, *meta.Era, meta.GPID)
		if err == nil && found {
			return true
		}
	}
	return false
}

// checkAndExpireSingleDraft checks whether a user draft has gone stale due to market changes,
// transitions it to draft_expired in-place if so, and deletes its staging objects.
func checkAndExpireSingleDraft(ctx context.Context, pool *pgxpool.Pool, garage *service.GarageConfig, subID uuid.UUID, uid uuid.UUID) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var status string
	var targetPackID *uuid.UUID
	var baseVer *int64
	var metaRaw, itemsRaw, proofsRaw, backupRaw []byte
	err = tx.QueryRow(ctx, `
		SELECT status, target_pack_id, base_bundle_version, meta_json, items_json, proof_images_json, draft_backup_json
		FROM livery_submissions
		WHERE id = $1 AND submitter_id = $2
		FOR UPDATE
	`, subID, uid).Scan(&status, &targetPackID, &baseVer, &metaRaw, &itemsRaw, &proofsRaw, &backupRaw)
	if err != nil {
		return false, err
	}
	if status == "draft_expired" {
		return true, nil
	}
	var meta model.SubmissionMeta
	_ = json.Unmarshal(metaRaw, &meta)
	if !checkSubmissionExpired(ctx, tx, status, targetPackID, baseVer, meta) {
		return false, nil
	}

	if _, err := tx.Exec(ctx, `
		UPDATE livery_submissions
		SET status = 'draft_expired',
		    lock_key = NULL,
		    items_json = '[]'::jsonb,
		    proof_images_json = '[]'::jsonb,
		    draft_backup_json = NULL,
		    updated_at = now()
		WHERE id = $1
	`, subID); err != nil {
		return false, err
	}
	_, _ = tx.Exec(ctx, `DELETE FROM livery_edit_locks WHERE submission_id = $1`, subID)
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}

	keysToDelete := collectDraftObjectKeys(itemsRaw, proofsRaw)
	for k := range collectBackupObjectKeys(backupRaw) {
		keysToDelete[k] = struct{}{}
	}
	deleteStagingKeysNotInSet(pool, garage, keysToDelete, nil)
	return true, nil
}

// expireAffectedDraftsTx expires all drafts targeting the changed/deleted pack or newly occupied canonical real slot.
func expireAffectedDraftsTx(
	ctx context.Context,
	tx pgx.Tx,
	packID *uuid.UUID,
	category string,
	seasonYear *int16,
	era *int16,
	gpID *int,
	deletedPack bool,
) []string {
	var keysToDelete []string
	collectFromRows := func(rows pgx.Rows) {
		if rows == nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var itemsRaw, proofsRaw, backupRaw []byte
			if err := rows.Scan(&itemsRaw, &proofsRaw, &backupRaw); err != nil {
				continue
			}
			for k := range collectDraftObjectKeys(itemsRaw, proofsRaw) {
				keysToDelete = append(keysToDelete, k)
			}
			for k := range collectBackupObjectKeys(backupRaw) {
				keysToDelete = append(keysToDelete, k)
			}
		}
	}

	if packID != nil {
		rows, err := tx.Query(ctx, `
			UPDATE livery_submissions
			SET status = 'draft_expired',
			    items_json = '[]'::jsonb,
			    proof_images_json = '[]'::jsonb,
			    draft_backup_json = NULL,
			    updated_at = now()
			WHERE target_pack_id = $1
			  AND (status = 'draft' OR ($2 AND status = 'rejected_editable'))
			RETURNING items_json, proof_images_json, draft_backup_json
		`, *packID, deletedPack)
		if err == nil {
			collectFromRows(rows)
		}
	}

	if !deletedPack && (category == "real_regular" || category == "real_special") && seasonYear != nil && era != nil {
		var rows pgx.Rows
		var err error
		if category == "real_regular" {
			rows, err = tx.Query(ctx, `
				UPDATE livery_submissions
				SET status = 'draft_expired',
				    items_json = '[]'::jsonb,
				    proof_images_json = '[]'::jsonb,
				    draft_backup_json = NULL,
				    updated_at = now()
				WHERE target_pack_id IS NULL
				  AND status = 'draft'
				  AND meta_json->>'category' = 'real_regular'
				  AND meta_json->>'season_year' = $1
				  AND meta_json->>'era' = $2
				RETURNING items_json, proof_images_json, draft_backup_json
			`, fmt.Sprintf("%d", *seasonYear), fmt.Sprintf("%d", *era))
		} else if gpID != nil {
			rows, err = tx.Query(ctx, `
				UPDATE livery_submissions
				SET status = 'draft_expired',
				    items_json = '[]'::jsonb,
				    proof_images_json = '[]'::jsonb,
				    draft_backup_json = NULL,
				    updated_at = now()
				WHERE target_pack_id IS NULL
				  AND status = 'draft'
				  AND meta_json->>'category' = 'real_special'
				  AND meta_json->>'season_year' = $1
				  AND meta_json->>'era' = $2
				  AND meta_json->>'gp_id' = $3
				RETURNING items_json, proof_images_json, draft_backup_json
			`, fmt.Sprintf("%d", *seasonYear), fmt.Sprintf("%d", *era), fmt.Sprintf("%d", *gpID))
		}
		if err == nil {
			collectFromRows(rows)
		}
	}
	return keysToDelete
}

// MobileLiveryBeginDraftEdit handles POST /v1/liveries/submissions/:id/begin-edit.
func MobileLiveryBeginDraftEdit(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		var req struct {
			SessionID string `json:"session_id"`
		}
		if c.Request.Body != nil {
			_ = common.DecodeJSON(c.Request.Body, &req)
		}
		var sessID uuid.UUID
		if s := strings.TrimSpace(req.SessionID); s != "" {
			parsed, pErr := uuid.Parse(s)
			if pErr != nil {
				common.MobileError(c, http.StatusBadRequest, "无效的会话锁 ID")
				return
			}
			sessID = parsed
		}

		if expired, exErr := checkAndExpireSingleDraft(ctx, pool, garage, subID, uid); exErr != nil {
			if errors.Is(exErr, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "草稿不存在")
				return
			}
		} else if expired {
			common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "开启事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var status, penaltyKind string
		var targetPackID *uuid.UUID
		var metaRaw, itemsRaw []byte
		if err := tx.QueryRow(ctx, `
			SELECT status, penalty_kind, target_pack_id, meta_json, items_json
			FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&status, &penaltyKind, &targetPackID, &metaRaw, &itemsRaw); err != nil {
			common.MobileError(c, http.StatusNotFound, "草稿不存在")
			return
		}
		if !isSubmissionEditableState(status, penaltyKind, metaRaw, itemsRaw) {
			common.MobileError(c, http.StatusConflict, "当前状态不可进入编辑")
			return
		}

		var meta model.SubmissionMeta
		_ = json.Unmarshal(metaRaw, &meta)
		spec := lockTargetSpec{
			Category:     meta.Category,
			TargetPackID: targetPackID,
			SeasonYear:   meta.SeasonYear,
			Era:          meta.Era,
			GPID:         meta.GPID,
			Title:        meta.Title,
		}
		var sessPtr *uuid.UUID
		if sessID != uuid.Nil {
			sessPtr = &sessID
		}
		if _, conflict, aErr := acquireOrRefreshEditLockTx(ctx, tx, uid, sessID, spec, &subID, meta.Title, targetPackID == nil && (meta.Category == "real_regular" || meta.Category == "real_special")); aErr != nil {
			common.MobileError(c, http.StatusInternalServerError, "检查编辑锁失败")
			return
		} else if conflict != nil {
			common.MobileError(c, http.StatusConflict, conflict.Message)
			return
		}
		_ = sessPtr

		if _, err := tx.Exec(ctx, `
			UPDATE livery_submissions
			SET draft_backup_json = jsonb_build_object(
				'meta', meta_json,
				'items', items_json,
				'proofs', proof_images_json
			)
			WHERE id = $1 AND submitter_id = $2
		`, subID, uid); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "备份编辑快照失败")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "进入编辑失败")
			return
		}
		c.Status(http.StatusNoContent)
	}
}

// MobileLiveryCommitDraftEdit handles POST /v1/liveries/submissions/:id/commit-edit.
func MobileLiveryCommitDraftEdit(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		var req struct {
			SessionID string `json:"session_id"`
		}
		if c.Request.Body != nil {
			_ = common.DecodeJSON(c.Request.Body, &req)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "开启事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var itemsRaw, proofsRaw, backupRaw []byte
		err = tx.QueryRow(ctx, `
			SELECT items_json, proof_images_json, draft_backup_json
			FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&itemsRaw, &proofsRaw, &backupRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusNotFound, "草稿不存在")
			return
		}
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询草稿失败")
			return
		}
		_, _ = tx.Exec(ctx, `UPDATE livery_submissions SET draft_backup_json = NULL WHERE id = $1`, subID)
		if s := strings.TrimSpace(req.SessionID); s != "" {
			if sessID, pErr := uuid.Parse(s); pErr == nil {
				_, _ = tx.Exec(ctx, `DELETE FROM livery_edit_locks WHERE session_id = $1 AND holder_user_id = $2`, sessID, uid)
			}
		} else {
			_, _ = tx.Exec(ctx, `DELETE FROM livery_edit_locks WHERE submission_id = $1 AND holder_user_id = $2`, subID, uid)
		}
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "确认保存草稿失败")
			return
		}

		keep := collectDraftObjectKeys(itemsRaw, proofsRaw)
		backupKeys := collectBackupObjectKeys(backupRaw)
		deleteStagingKeysNotInSet(pool, garage, backupKeys, keep)
		c.Status(http.StatusNoContent)
	}
}

// MobileLiveryRevertDraftEdit handles POST /v1/liveries/submissions/:id/revert-edit.
func MobileLiveryRevertDraftEdit(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		var req struct {
			SessionID string `json:"session_id"`
		}
		if c.Request.Body != nil {
			_ = common.DecodeJSON(c.Request.Body, &req)
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "开启事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var status, penaltyKind string
		var curMetaRaw, curItemsRaw, curProofsRaw, backupRaw []byte
		err = tx.QueryRow(ctx, `
			SELECT status, penalty_kind, meta_json, items_json, proof_images_json, draft_backup_json
			FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&status, &penaltyKind, &curMetaRaw, &curItemsRaw, &curProofsRaw, &backupRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusNotFound, "草稿不存在")
			return
		}
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询草稿失败")
			return
		}
		if s := strings.TrimSpace(req.SessionID); s != "" {
			if sessID, pErr := uuid.Parse(s); pErr == nil {
				_, _ = tx.Exec(ctx, `DELETE FROM livery_edit_locks WHERE session_id = $1 AND holder_user_id = $2`, sessID, uid)
			}
		} else {
			_, _ = tx.Exec(ctx, `DELETE FROM livery_edit_locks WHERE submission_id = $1 AND holder_user_id = $2`, subID, uid)
		}
		if len(backupRaw) == 0 || !isSubmissionEditableState(status, penaltyKind, curMetaRaw, curItemsRaw) {
			_ = tx.Commit(ctx)
			c.Status(http.StatusNoContent)
			return
		}
		var snap draftBackupSnapshot
		if err := json.Unmarshal(backupRaw, &snap); err != nil {
			_, _ = tx.Exec(ctx, `UPDATE livery_submissions SET draft_backup_json = NULL WHERE id = $1`, subID)
			_ = tx.Commit(ctx)
			c.Status(http.StatusNoContent)
			return
		}
		if len(snap.Meta) == 0 {
			snap.Meta = []byte("{}")
		}
		if len(snap.Items) == 0 {
			snap.Items = []byte("[]")
		}
		if len(snap.Proofs) == 0 {
			snap.Proofs = []byte("[]")
		}

		if _, err := tx.Exec(ctx, `
			UPDATE livery_submissions
			SET meta_json = $2,
			    items_json = $3,
			    proof_images_json = $4,
			    draft_backup_json = NULL,
			    updated_at = now()
			WHERE id = $1
		`, subID, []byte(snap.Meta), []byte(snap.Items), []byte(snap.Proofs)); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "还原草稿快照失败")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交草稿还原失败")
			return
		}

		curKeys := collectDraftObjectKeys(curItemsRaw, curProofsRaw)
		restoredKeys := collectDraftObjectKeys(snap.Items, snap.Proofs)
		deleteStagingKeysNotInSet(pool, garage, curKeys, restoredKeys)
		c.Status(http.StatusNoContent)
	}
}
