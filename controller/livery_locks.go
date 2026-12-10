package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/middleware"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const liveryLockTTL = 90 * time.Second

type liveryDBQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type lockTargetSpec struct {
	Category     string
	TargetPackID *uuid.UUID
	SeasonYear   *int16
	Era          *int16
	GPID         *int
	Title        string
}

type liveryLockConflictErr struct {
	Code           string
	Message        string
	ExistingPackID *uuid.UUID
}

func (e *liveryLockConflictErr) Error() string {
	return e.Message
}

func computeLiveryLockKey(spec lockTargetSpec) string {
	if spec.TargetPackID != nil && *spec.TargetPackID != uuid.Nil {
		return "pack:" + spec.TargetPackID.String()
	}
	switch spec.Category {
	case "real_regular":
		if spec.SeasonYear != nil && spec.Era != nil && (*spec.Era == 0 || *spec.Era == 1) {
			return fmt.Sprintf("real_regular:%d:%d", *spec.SeasonYear, *spec.Era)
		}
	case "real_special":
		if spec.SeasonYear != nil && spec.GPID != nil && *spec.GPID > 0 && spec.Era != nil && (*spec.Era == 0 || *spec.Era == 1) {
			return fmt.Sprintf("real_special:%d:%d:%d", *spec.SeasonYear, *spec.GPID, *spec.Era)
		}
	case "fictional":
		nk := model.NormalizeFictionalTitleKey(spec.Title)
		if utf8.RuneCountInString(nk) >= 2 {
			return "fictional:" + nk
		}
	}
	return ""
}

func isSubmissionEditableState(status, penaltyKind string, metaRaw, itemsRaw []byte) bool {
	if status == "draft" || status == "rejected_editable" {
		return true
	}
	if status == "mod_removed" && penaltyKind == "none" {
		var meta model.SubmissionMeta
		_ = json.Unmarshal(metaRaw, &meta)
		if meta.SkipProofRequirement {
			return true
		}
		if items, _ := model.ParseStagedItemsJSON(itemsRaw); len(items) > 0 {
			return true
		}
	}
	return false
}

// checkLiveryConflict checks canonical real pack collisions, active submissions (pending/claimed/publishing),
// active editor session locks, and fictional normalized title uniqueness.
func checkLiveryConflict(
	ctx context.Context,
	q liveryDBQuerier,
	spec lockTargetSpec,
	sessionID *uuid.UUID,
	excludeSubID *uuid.UUID,
	rejectExistingCanonical bool,
) (*liveryLockConflictErr, error) {
	if rejectExistingCanonical && spec.TargetPackID == nil &&
		(spec.Category == "real_regular" || spec.Category == "real_special") &&
		spec.SeasonYear != nil && spec.Era != nil && (spec.Category != "real_special" || (spec.GPID != nil && *spec.GPID > 0)) {
		if exID, _, _, found, fErr := model.FindCanonicalRealPack(ctx, q, spec.Category, *spec.SeasonYear, *spec.Era, spec.GPID); fErr == nil && found {
			return &liveryLockConflictErr{
				Code:           "existing_pack",
				Message:        "该分类在市场已有在架涂装，请载入已有套装编辑",
				ExistingPackID: &exID,
			}, nil
		}
	}

	lockKey := computeLiveryLockKey(spec)
	if lockKey != "" {
		var subExists bool
		if spec.TargetPackID != nil && *spec.TargetPackID != uuid.Nil {
			err := q.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM livery_submissions
					WHERE status IN ('pending', 'claimed', 'publishing')
					  AND ($2::uuid IS NULL OR id <> $2)
					  AND (lock_key = $1 OR target_pack_id = $3)
				)
			`, lockKey, excludeSubID, *spec.TargetPackID).Scan(&subExists)
			if err != nil {
				return nil, err
			}
		} else {
			err := q.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM livery_submissions
					WHERE status IN ('pending', 'claimed', 'publishing')
					  AND ($2::uuid IS NULL OR id <> $2)
					  AND lock_key = $1
				)
			`, lockKey, excludeSubID).Scan(&subExists)
			if err != nil {
				return nil, err
			}
		}
		if subExists {
			return &liveryLockConflictErr{
				Code:    "pending_submission",
				Message: "该涂装当前已有提交正在审核或上架中，请等待审核结果",
			}, nil
		}

		var holderSess uuid.UUID
		var holderName string
		err := q.QueryRow(ctx, `
			SELECT l.session_id, COALESCE(u.username, '')
			FROM livery_edit_locks l
			LEFT JOIN users u ON u.id = l.holder_user_id
			WHERE l.lock_key = $1 AND l.expires_at > now()
		`, lockKey).Scan(&holderSess, &holderName)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if err == nil && (sessionID == nil || *sessionID == uuid.Nil || holderSess != *sessionID) {
			who := strings.TrimSpace(holderName)
			if who == "" {
				who = "其他车手"
			}
			return &liveryLockConflictErr{
				Code:    "active_edit_lock",
				Message: fmt.Sprintf("当前正由「%s」编辑中，请等待其提交或退出后再试", who),
			}, nil
		}
	}

	if spec.Category == "fictional" {
		nk := model.NormalizeFictionalTitleKey(spec.Title)
		if utf8.RuneCountInString(nk) >= 2 {
			var dupPack bool
			err := q.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM livery_packs
					WHERE category = 'fictional'
					  AND lower(regexp_replace(btrim(title), '\s+', ' ', 'g')) = $1
					  AND ($2::uuid IS NULL OR id <> $2)
				)
			`, nk, spec.TargetPackID).Scan(&dupPack)
			if err != nil {
				return nil, err
			}
			if dupPack {
				return &liveryLockConflictErr{
					Code:    "duplicate_fictional_title",
					Message: "市场上已存在同名虚构涂装，请更换标题",
				}, nil
			}

			// If updating an existing fictional pack and renaming it, also check the new title lock.
			if spec.TargetPackID != nil && *spec.TargetPackID != uuid.Nil {
				titleLockKey := "fictional:" + nk
				var subDup bool
				_ = q.QueryRow(ctx, `
					SELECT EXISTS (
						SELECT 1 FROM livery_submissions
						WHERE status IN ('pending', 'claimed', 'publishing')
						  AND lock_key = $1
						  AND ($2::uuid IS NULL OR id <> $2)
					)
				`, titleLockKey, excludeSubID).Scan(&subDup)
				if subDup {
					return &liveryLockConflictErr{
						Code:    "duplicate_fictional_title",
						Message: "同名虚构涂装正在审核或上架中，请更换标题",
					}, nil
				}

				var tHolderSess uuid.UUID
				var tHolderName string
				if tErr := q.QueryRow(ctx, `
					SELECT l.session_id, COALESCE(u.username, '')
					FROM livery_edit_locks l
					LEFT JOIN users u ON u.id = l.holder_user_id
					WHERE l.lock_key = $1 AND l.expires_at > now()
				`, titleLockKey).Scan(&tHolderSess, &tHolderName); tErr == nil {
					if sessionID == nil || *sessionID == uuid.Nil || tHolderSess != *sessionID {
						who := strings.TrimSpace(tHolderName)
						if who == "" {
							who = "其他车手"
						}
						return &liveryLockConflictErr{
							Code:    "duplicate_fictional_title",
							Message: fmt.Sprintf("同名虚构涂装正由「%s」编辑中，请更换标题", who),
						}, nil
					}
				}
			}
		}
	}

	return nil, nil
}

func acquireOrRefreshEditLockTx(
	ctx context.Context,
	tx pgx.Tx,
	uid uuid.UUID,
	sessionID uuid.UUID,
	spec lockTargetSpec,
	subID *uuid.UUID,
	titlePreview string,
	rejectExistingCanonical bool,
) (string, *liveryLockConflictErr, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM livery_edit_locks WHERE expires_at <= now()`); err != nil {
		return "", nil, err
	}

	lockKey := computeLiveryLockKey(spec)
	if sessionID != uuid.Nil {
		if _, err := tx.Exec(ctx, `
			DELETE FROM livery_edit_locks
			WHERE session_id = $1 AND holder_user_id = $2 AND ($3 = '' OR lock_key <> $3)
		`, sessionID, uid, lockKey); err != nil {
			return "", nil, err
		}
	}

	conflict, err := checkLiveryConflict(ctx, tx, spec, &sessionID, subID, rejectExistingCanonical)
	if err != nil {
		return "", nil, err
	}
	if conflict != nil {
		return "", conflict, nil
	}
	if lockKey == "" || sessionID == uuid.Nil {
		return "", nil, nil
	}

	exp := time.Now().Add(liveryLockTTL)
	tag, err := tx.Exec(ctx, `
		INSERT INTO livery_edit_locks (lock_key, holder_user_id, session_id, submission_id, target_pack_id, title_preview, acquired_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, now(), $7)
		ON CONFLICT (lock_key) DO UPDATE
		SET holder_user_id = EXCLUDED.holder_user_id,
		    session_id     = EXCLUDED.session_id,
		    submission_id  = COALESCE(EXCLUDED.submission_id, livery_edit_locks.submission_id),
		    target_pack_id = COALESCE(EXCLUDED.target_pack_id, livery_edit_locks.target_pack_id),
		    title_preview  = CASE WHEN EXCLUDED.title_preview <> '' THEN EXCLUDED.title_preview ELSE livery_edit_locks.title_preview END,
		    expires_at     = EXCLUDED.expires_at
		WHERE livery_edit_locks.session_id = EXCLUDED.session_id OR livery_edit_locks.expires_at <= now()
	`, lockKey, uid, sessionID, subID, spec.TargetPackID, strings.TrimSpace(titlePreview), exp)
	if err != nil {
		return "", nil, err
	}
	if tag.RowsAffected() == 0 {
		return "", &liveryLockConflictErr{
			Code:    "active_edit_lock",
			Message: "该涂装正由其他车手编辑中，请稍后再试",
		}, nil
	}
	return lockKey, nil, nil
}

// queryPackOrSlotLockMessage inspects both active submissions and active edit locks (excluding optional sessionID).
func queryLockStatusSummary(
	ctx context.Context,
	q liveryDBQuerier,
	spec lockTargetSpec,
) (locked bool, message string) {
	conflict, err := checkLiveryConflict(ctx, q, spec, nil, nil, false)
	if err != nil || conflict == nil {
		return false, ""
	}
	return true, conflict.Message
}

// MobileLiveryLockAcquire handles POST /v1/liveries/locks/acquire.
func MobileLiveryLockAcquire(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		if !ensureCanUploadOrModerate(c, st, false) {
			return
		}

		var req struct {
			SessionID     string `json:"session_id"`
			SubmissionID  string `json:"submission_id"`
			TargetPackID  string `json:"target_pack_id"`
			Category      string `json:"category"`
			Era           *int16 `json:"era"`
			SeasonYear    *int16 `json:"season_year"`
			GPID          *int   `json:"gp_id"`
			Title         string `json:"title"`
			ForNewUpload  bool   `json:"for_new_upload"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		sessID, err := uuid.Parse(strings.TrimSpace(req.SessionID))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的会话锁 ID")
			return
		}
		var subUUID *uuid.UUID
		if s := strings.TrimSpace(req.SubmissionID); s != "" {
			parsed, pErr := uuid.Parse(s)
			if pErr != nil {
				common.MobileError(c, http.StatusBadRequest, "无效的草稿 ID")
				return
			}
			subUUID = &parsed
		}
		var targetUUID *uuid.UUID
		if s := strings.TrimSpace(req.TargetPackID); s != "" {
			parsed, pErr := uuid.Parse(s)
			if pErr != nil {
				common.MobileError(c, http.StatusBadRequest, "无效的涂装包 ID")
				return
			}
			targetUUID = &parsed
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "开启锁定事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		spec := lockTargetSpec{
			Category:     strings.TrimSpace(req.Category),
			TargetPackID: targetUUID,
			SeasonYear:   req.SeasonYear,
			Era:          req.Era,
			GPID:         req.GPID,
			Title:        model.SanitizeLiveryTitle(req.Title),
		}
		rejectExisting := req.ForNewUpload || targetUUID == nil
		lockKey, conflict, err := acquireOrRefreshEditLockTx(ctx, tx, uid, sessID, spec, subUUID, spec.Title, rejectExisting)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "获取编辑锁失败")
			return
		}
		if conflict != nil {
			body := gin.H{
				"error": conflict.Message,
				"code":  conflict.Code,
			}
			if conflict.ExistingPackID != nil {
				body["existing_pack_id"] = conflict.ExistingPackID.String()
			}
			c.JSON(http.StatusConflict, body)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交编辑锁失败")
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"locked":        lockKey != "",
			"lock_key":      lockKey,
			"expires_at_ms": time.Now().Add(liveryLockTTL).UnixMilli(),
		})
	}
}

// MobileLiveryLockRelease handles POST /v1/liveries/locks/release.
func MobileLiveryLockRelease(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		var req struct {
			SessionID string `json:"session_id"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		sessID, err := uuid.Parse(strings.TrimSpace(req.SessionID))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的会话锁 ID")
			return
		}
		_, _ = pool.Exec(ctx, `DELETE FROM livery_edit_locks WHERE session_id = $1 AND holder_user_id = $2`, sessID, uid)
		c.JSON(http.StatusOK, gin.H{"released": true})
	}
}
