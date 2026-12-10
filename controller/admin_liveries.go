package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ApiAdminUserSetLiveryModerator handles PUT /api/paddock/users/:id/livery-role.
func ApiAdminUserSetLiveryModerator(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的用户 ID")
			return
		}
		var req struct {
			IsLiveryModerator bool `json:"is_livery_moderator"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}

		ctx := c.Request.Context()
		var uname string
		if err := pool.QueryRow(ctx, `
			UPDATE users SET is_livery_moderator = $2 WHERE id = $1 RETURNING username
		`, uid, req.IsLiveryModerator).Scan(&uname); err != nil {
			common.ApiError(c, http.StatusNotFound, "用户不存在")
			return
		}
		model.WriteAppLog(pool, "info", "admin", "user_livery_moderator", currentAdminUsername(c),
			fmt.Sprintf("设置车手 %s 涂装审核员权限为 %v", uname, req.IsLiveryModerator),
			map[string]any{"user_id": uid.String(), "is_livery_moderator": req.IsLiveryModerator})
		common.ApiSuccess(c, gin.H{"is_livery_moderator": req.IsLiveryModerator})
	}
}

// ApiAdminUserModeration handles PUT /api/paddock/users/:id/moderation.
func ApiAdminUserModeration(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的用户 ID")
			return
		}
		var req struct {
			Action string `json:"action"` // clear_livery_ban | clear_all_bans | cooldown | livery_ban | paddock_ban
			Days   int    `json:"days"`
			Reason string `json:"reason"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}
		action := strings.TrimSpace(req.Action)
		reason := strings.TrimSpace(req.Reason)

		ctx := c.Request.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var uname string
		switch action {
		case "clear_livery_ban":
			err = tx.QueryRow(ctx, `
				UPDATE users
				SET livery_ban_until = NULL, livery_banned = FALSE,
				    livery_ban_reason = CASE WHEN paddock_banned THEN livery_ban_reason ELSE '' END
				WHERE id = $1 RETURNING username
			`, uid).Scan(&uname)
		case "clear_feedback_ban":
			err = tx.QueryRow(ctx, `
				UPDATE users
				SET feedback_ban_until = NULL, feedback_banned = FALSE,
				    feedback_ban_reason = CASE WHEN paddock_banned THEN feedback_ban_reason ELSE '' END
				WHERE id = $1 RETURNING username
			`, uid).Scan(&uname)
		case "clear_all_bans":
			err = tx.QueryRow(ctx, `
				UPDATE users
				SET livery_ban_until = NULL, livery_banned = FALSE, paddock_banned = FALSE, livery_ban_reason = '',
				    feedback_ban_until = NULL, feedback_banned = FALSE, feedback_ban_reason = ''
				WHERE id = $1 RETURNING username
			`, uid).Scan(&uname)
		case "cooldown":
			days := req.Days
			if days <= 0 || days > 365 {
				days = 3
			}
			until := time.Now().Add(time.Duration(days) * 24 * time.Hour)
			err = tx.QueryRow(ctx, `
				UPDATE users
				SET livery_ban_until = $2, livery_ban_reason = $3
				WHERE id = $1 RETURNING username
			`, uid, until, reason).Scan(&uname)
			if err == nil {
				recordLiveryViolationTx(ctx, tx, uid, "admin", nil, reason, "cooldown", days, currentAdminUsername(c))
			}
		case "livery_ban":
			err = tx.QueryRow(ctx, `
				UPDATE users
				SET livery_banned = TRUE, livery_ban_reason = $2
				WHERE id = $1 RETURNING username
			`, uid, reason).Scan(&uname)
			if err == nil {
				recordLiveryViolationTx(ctx, tx, uid, "admin", nil, reason, "livery_ban", 0, currentAdminUsername(c))
			}
		case "feedback_cooldown":
			days := req.Days
			if days <= 0 || days > 365 {
				days = 3
			}
			until := time.Now().Add(time.Duration(days) * 24 * time.Hour)
			err = tx.QueryRow(ctx, `
				UPDATE users
				SET feedback_ban_until = $2, feedback_ban_reason = $3
				WHERE id = $1 RETURNING username
			`, uid, until, reason).Scan(&uname)
			if err == nil {
				recordLiveryViolationTx(ctx, tx, uid, "admin", nil, reason, "feedback_cooldown", days, currentAdminUsername(c))
			}
		case "feedback_ban":
			err = tx.QueryRow(ctx, `
				UPDATE users
				SET feedback_banned = TRUE, feedback_ban_reason = $2
				WHERE id = $1 RETURNING username
			`, uid, reason).Scan(&uname)
			if err == nil {
				recordLiveryViolationTx(ctx, tx, uid, "admin", nil, reason, "feedback_ban", 0, currentAdminUsername(c))
			}
		case "paddock_ban":
			err = tx.QueryRow(ctx, `
				UPDATE users
				SET paddock_banned = TRUE, livery_banned = TRUE, livery_ban_reason = $2
				WHERE id = $1 RETURNING username
			`, uid, reason).Scan(&uname)
			if err == nil {
				_, _ = tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, uid)
				recordLiveryViolationTx(ctx, tx, uid, "admin", nil, reason, "paddock_ban", 0, currentAdminUsername(c))
			}
		default:
			common.ApiError(c, http.StatusBadRequest, "无效的处罚操作")
			return
		}

		if err != nil {
			common.ApiError(c, http.StatusNotFound, "用户不存在")
			return
		}

		_ = model.WriteAppLogTx(ctx, tx, "info", "admin", "user_moderation", currentAdminUsername(c),
			fmt.Sprintf("调整车手 %s 处罚状态：%s（%s）", uname, action, reason),
			map[string]any{"user_id": uid.String(), "action": action, "days": req.Days, "reason": reason})

		if err := tx.Commit(ctx); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存处罚状态失败")
			return
		}
		common.ApiSuccessMessage(c, "账号状态已更新", nil)
	}
}

// ApiAdminLiveriesPacksList handles GET /api/paddock/liveries/packs.
func ApiAdminLiveriesPacksList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		q := strings.TrimSpace(c.Query("q"))
		category := strings.TrimSpace(c.Query("category"))
		limit, offset := parsePagination(c, 20, 100)

		var where []string
		var args []any
		addArg := func(v any) string {
			args = append(args, v)
			return fmt.Sprintf("$%d", len(args))
		}
		if category != "" && category != "all" {
			where = append(where, "p.category = "+addArg(category))
		}
		if q != "" {
			qa := addArg("%" + q + "%")
			where = append(where, fmt.Sprintf("(p.title ILIKE %s OR p.search_text ILIKE %s)", qa, qa))
		}
		whereSQL := ""
		if len(where) > 0 {
			whereSQL = "WHERE " + strings.Join(where, " AND ")
		}

		var total int64
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM livery_packs p "+whereSQL, args...).Scan(&total); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询涂装包数量失败")
			return
		}

		limArg := addArg(limit)
		offArg := addArg(offset)
		rows, err := pool.Query(ctx, fmt.Sprintf(`
			WITH paged AS (
				SELECT p.id, p.category, p.pack_kind, p.era, p.season_year, p.gp_id,
				       COALESCE(g.gp_name, '') AS gp_name, p.title, p.cover_key, p.cover_backend,
				       p.bundle_version, p.download_count, COALESCE(u.username, '') AS owner_username,
				       p.updated_at
				FROM livery_packs p
				LEFT JOIN livery_gp_catalog g ON g.id = p.gp_id
				LEFT JOIN users u ON u.id = p.owner_user_id
				%s
				ORDER BY p.updated_at DESC
				LIMIT %s OFFSET %s
			),
			item_counts AS (
				SELECT i.pack_id, COUNT(*)::int AS item_count
				FROM livery_items i
				INNER JOIN paged pg ON pg.id = i.pack_id
				GROUP BY i.pack_id
			)
			SELECT pg.id, pg.category, pg.pack_kind, pg.era, pg.season_year, pg.gp_id,
			       pg.gp_name, pg.title, pg.cover_key, pg.cover_backend,
			       pg.bundle_version, pg.download_count, pg.owner_username,
			       COALESCE(ic.item_count, 0),
			       pg.updated_at
			FROM paged pg
			LEFT JOIN item_counts ic ON ic.pack_id = pg.id
			ORDER BY pg.updated_at DESC
		`, whereSQL, limArg, offArg), args...)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询在架涂装失败")
			return
		}
		defer rows.Close()

		urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
		items := make([]gin.H, 0, limit)
		for rows.Next() {
			var id uuid.UUID
			var cat, kind, gpName, title, coverKey, coverBackend, ownerName string
			var era, year *int16
			var gpID *int
			var bundleVer, dlCount int64
			var itemCount int
			var upd time.Time
			if err := rows.Scan(&id, &cat, &kind, &era, &year, &gpID, &gpName, &title, &coverKey, &coverBackend, &bundleVer, &dlCount, &ownerName, &itemCount, &upd); err != nil {
				continue
			}
			items = append(items, gin.H{
				"id":             id.String(),
				"category":       cat,
				"pack_kind":      kind,
				"era":            era,
				"season_year":    year,
				"gp_id":          gpID,
				"gp_name":        gpName,
				"title":          title,
				"cover_url":      urlResolver.PreviewURL(coverKey, coverBackend),
				"bundle_version": bundleVer,
				"download_count": dlCount,
				"owner_username": ownerName,
				"item_count":     itemCount,
				"updated_at":     common.FormatBeijing(upd),
			})
		}

		common.ApiSuccess(c, gin.H{"total": total, "items": items})
	}
}

// ApiAdminLiveryPackDetail handles GET /api/paddock/liveries/packs/:id.
func ApiAdminLiveryPackDetail(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		packID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的涂装包 ID")
			return
		}
		var title, category, packKind string
		var bundleVer int64
		if err := pool.QueryRow(ctx, `
			SELECT title, category, pack_kind, bundle_version FROM livery_packs WHERE id = $1
		`, packID).Scan(&title, &category, &packKind, &bundleVer); err != nil {
			common.ApiError(c, http.StatusNotFound, "涂装包不存在")
			return
		}

		rows, err := pool.Query(ctx, `
			SELECT i.id, i.era, i.team_id, i.slot_type, i.paint_metallic, i.finish_matte,
			       i.canonical_name, i.preview_key, i.storage_backend, i.item_version,
			       COALESCE(u.username, ''), i.updated_at
			FROM livery_items i
			LEFT JOIN users u ON u.id = i.author_user_id
			WHERE i.pack_id = $1
			ORDER BY i.sort_order ASC, i.era ASC, i.team_id ASC, i.slot_type ASC
		`, packID)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询子项失败")
			return
		}
		defer rows.Close()

		urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
		items := make([]gin.H, 0, 16)
		for rows.Next() {
			var iid uuid.UUID
			var era, tid, pM, fM int16
			var sType, canon, prevKey, backend, author string
			var itemVer int64
			var upd time.Time
			if err := rows.Scan(&iid, &era, &tid, &sType, &pM, &fM, &canon, &prevKey, &backend, &itemVer, &author, &upd); err != nil {
				continue
			}
			teamName := ""
			if t, ok := constant.LookupLiveryTeam(tid); ok {
				teamName = t.TeamName
			}
			items = append(items, gin.H{
				"id":              iid.String(),
				"era":             era,
				"era_name":        constant.EraShortName(era),
				"team_id":         tid,
				"team_name":       teamName,
				"slot_type":       sType,
				"slot_label":      constant.SlotLabel(sType),
				"paint_metallic":  pM,
				"finish_matte":    fM,
				"canonical_name":  canon,
				"preview_url":     urlResolver.PreviewURL(prevKey, backend),
				"item_version":    itemVer,
				"author_username": author,
				"updated_at":      common.FormatBeijing(upd),
			})
		}

		common.ApiSuccess(c, gin.H{
			"pack": gin.H{
				"id":             packID.String(),
				"title":          title,
				"category":       category,
				"pack_kind":      packKind,
				"bundle_version": bundleVer,
			},
			"items": items,
		})
	}
}

// ApiAdminLiveryPackDelete handles DELETE /api/paddock/liveries/packs/:id.
func ApiAdminLiveryPackDelete(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		packID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的涂装包 ID")
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "开启事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		type keyBackendPair struct {
			key     string
			backend string
		}
		var title, coverKey, coverBackend, delCat string
		var delYear *int16
		var delGPID *int
		if err := tx.QueryRow(ctx, `SELECT title, cover_key, cover_backend, category, season_year, gp_id FROM livery_packs WHERE id = $1 FOR UPDATE`, packID).Scan(&title, &coverKey, &coverBackend, &delCat, &delYear, &delGPID); err != nil {
			common.ApiError(c, http.StatusNotFound, "涂装包不存在")
			return
		}

		rows, _ := tx.Query(ctx, `SELECT preview_key, blob_key, storage_backend FROM livery_items WHERE pack_id = $1`, packID)
		var keysToDelete []keyBackendPair
		if coverKey != "" {
			keysToDelete = append(keysToDelete, keyBackendPair{key: coverKey, backend: coverBackend})
		}
		if rows != nil {
			for rows.Next() {
				var pk, bk, sb string
				if err := rows.Scan(&pk, &bk, &sb); err == nil {
					keysToDelete = append(keysToDelete, keyBackendPair{key: pk, backend: sb}, keyBackendPair{key: bk, backend: sb})
				}
			}
			rows.Close()
		}
		for _, k := range expireAffectedDraftsTx(ctx, tx, &packID, "", nil, nil, nil, true) {
			keysToDelete = append(keysToDelete, keyBackendPair{key: k, backend: ""})
		}

		if _, err := tx.Exec(ctx, `DELETE FROM livery_packs WHERE id = $1`, packID); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "下架涂装失败")
			return
		}
		_ = model.SyncCanonicalRealEraTitlesTx(ctx, tx, delCat, delYear, "", delGPID)
		_ = model.WriteAppLogTx(ctx, tx, "warn", "admin", "delete_livery_pack", currentAdminUsername(c),
			fmt.Sprintf("管理员下架整套涂装：%s", title), map[string]any{"pack_id": packID.String()})
		if err := tx.Commit(ctx); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "下架提交失败")
			return
		}

		for _, k := range keysToDelete {
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, k.key, k.backend)
		}
		common.ApiSuccessMessage(c, "涂装已下架并清理存储对象", nil)
	}
}

// ApiAdminLiveryPackItemDelete handles DELETE /api/paddock/liveries/packs/:id/items/:item_id.
func ApiAdminLiveryPackItemDelete(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		packID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的涂装包 ID")
			return
		}
		itemID, err := uuid.Parse(c.Param("item_id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的子项 ID")
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "创建事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var prevKey, blobKey, itemBackend, canon string
		err = tx.QueryRow(ctx, `
			DELETE FROM livery_items WHERE id = $1 AND pack_id = $2
			RETURNING preview_key, blob_key, storage_backend, canonical_name
		`, itemID, packID).Scan(&prevKey, &blobKey, &itemBackend, &canon)
		if errors.Is(err, pgx.ErrNoRows) {
			common.ApiError(c, http.StatusNotFound, "涂装子项不存在")
			return
		}
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "删除子项失败")
			return
		}

		var remaining int
		_ = tx.QueryRow(ctx, `SELECT COUNT(*) FROM livery_items WHERE pack_id = $1`, packID).Scan(&remaining)
		var expiredDraftKeys []string
		if remaining == 0 {
			var delCat string
			var delYear *int16
			var delGPID *int
			_ = tx.QueryRow(ctx, `SELECT category, season_year, gp_id FROM livery_packs WHERE id = $1`, packID).Scan(&delCat, &delYear, &delGPID)
			expiredDraftKeys = expireAffectedDraftsTx(ctx, tx, &packID, "", nil, nil, nil, true)
			_, _ = tx.Exec(ctx, `DELETE FROM livery_packs WHERE id = $1`, packID)
			_ = model.SyncCanonicalRealEraTitlesTx(ctx, tx, delCat, delYear, "", delGPID)
		} else {
			newEra, _ := model.ComputePackEraFromItemsTx(ctx, tx, packID)
			var firstPrev, firstBackend string
			_ = tx.QueryRow(ctx, `
				SELECT preview_key, storage_backend FROM livery_items WHERE pack_id = $1
				ORDER BY sort_order ASC, era ASC, team_id ASC, slot_type ASC LIMIT 1
			`, packID).Scan(&firstPrev, &firstBackend)
			_, _ = tx.Exec(ctx, `
				UPDATE livery_packs
				SET era = CASE WHEN category = 'fictional' THEN $2 ELSE era END,
				    cover_key = COALESCE(NULLIF($3, ''), cover_key),
				    cover_backend = COALESCE(NULLIF($4, ''), cover_backend),
				    bundle_version = bundle_version + 1,
				    updated_at = now()
				WHERE id = $1
			`, packID, newEra, firstPrev, firstBackend)
			_ = model.RebuildPackSearchTextTx(ctx, tx, packID)
			expiredDraftKeys = expireAffectedDraftsTx(ctx, tx, &packID, "", nil, nil, nil, false)
		}

		_ = model.WriteAppLogTx(ctx, tx, "warn", "admin", "delete_livery_item", currentAdminUsername(c),
			fmt.Sprintf("移除涂装子项：%s", canon), map[string]any{"pack_id": packID.String(), "item_id": itemID.String()})

		if err := tx.Commit(ctx); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "提交失败")
			return
		}

		service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, prevKey, itemBackend)
		service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, blobKey, itemBackend)
		for _, k := range expiredDraftKeys {
			service.DeleteLiveryObject(context.Background(), pool, garage, k)
		}
		common.ApiSuccessMessage(c, "涂装子项已移除", nil)
	}
}

// ApiAdminLiveriesSubmissionsList handles GET /api/paddock/liveries/submissions.
func ApiAdminLiveriesSubmissionsList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		releaseExpiredClaims(ctx, pool)
		statusFilter := strings.TrimSpace(c.DefaultQuery("status", "all"))
		limit, offset := parsePagination(c, 30, 100)

		var where string
		var args []any
		if statusFilter != "" && statusFilter != "all" {
			where = "WHERE s.status = $1"
			args = append(args, statusFilter)
		} else {
			where = "WHERE s.status <> 'draft'"
		}

		var total int64
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM livery_submissions s "+where, args...).Scan(&total); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询提交单总数失败")
			return
		}

		limArg := fmt.Sprintf("$%d", len(args)+1)
		offArg := fmt.Sprintf("$%d", len(args)+2)
		args = append(args, limit, offset)

		rows, err := pool.Query(ctx, fmt.Sprintf(`
			SELECT s.id, s.submitter_id, COALESCE(su.username, ''), s.action_type, s.target_pack_id,
			       s.status, s.meta_json, s.items_json, s.proof_images_json, p.is_original,
			       COALESCE(cu.username, ''), COALESCE(ru.username, ''),
			       s.review_reason, s.penalty_kind, s.penalty_days,
			       s.created_at, s.updated_at, s.reviewed_at
			FROM livery_submissions s
			LEFT JOIN livery_packs p ON p.id = s.target_pack_id
			LEFT JOIN users su ON su.id = s.submitter_id
			LEFT JOIN users cu ON cu.id = s.claimed_by
			LEFT JOIN users ru ON ru.id = s.reviewed_by
			%s
			ORDER BY s.updated_at DESC
			LIMIT %s OFFSET %s
		`, where, limArg, offArg), args...)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询审核队列失败")
			return
		}
		defer rows.Close()

		items := make([]gin.H, 0, limit)
		for rows.Next() {
			var id, subUID uuid.UUID
			var subName, actionType, status, claimName, revName, revReason, pKind string
			var targetPackID *uuid.UUID
			var metaRaw, itemsRaw, proofsRaw []byte
			var packIsOrig *bool
			var pDays int
			var createdAt, updatedAt time.Time
			var reviewedAt *time.Time
			if err := rows.Scan(
				&id, &subUID, &subName, &actionType, &targetPackID,
				&status, &metaRaw, &itemsRaw, &proofsRaw, &packIsOrig,
				&claimName, &revName, &revReason, &pKind, &pDays,
				&createdAt, &updatedAt, &reviewedAt,
			); err != nil {
				continue
			}
			var meta model.SubmissionMeta
			_ = json.Unmarshal(metaRaw, &meta)
			staged, _ := model.ParseStagedItemsJSON(itemsRaw)
			proofs, _ := model.ParseProofImagesJSON(proofsRaw)
			effectiveIsOrig := meta.IsOriginal
			if packIsOrig != nil {
				effectiveIsOrig = *packIsOrig
			}
			slots := make([]gin.H, 0, len(staged))
			for _, s := range staged {
				teamName := ""
				if t, ok := constant.LookupLiveryTeam(s.TeamID); ok {
					teamName = t.TeamName
				}
				slots = append(slots, gin.H{
					"slot_key":    s.SlotKey,
					"era":         s.Era,
					"team_id":     s.TeamID,
					"team_name":   teamName,
					"slot_type":   s.SlotType,
					"slot_label":  constant.SlotLabel(s.SlotType),
					"preview_url": fmt.Sprintf("/api/paddock/liveries/submissions/%s/preview/%s", id.String(), s.SlotKey),
				})
			}
			var revAtStr *string
			if reviewedAt != nil {
				v := common.FormatBeijing(*reviewedAt)
				revAtStr = &v
			}
			items = append(items, gin.H{
				"id":                 id.String(),
				"submitter_id":       subUID.String(),
				"submitter_username": subName,
				"action_type":        actionType,
				"target_pack_id":     targetPackID,
				"status":             status,
				"meta":               meta,
				"is_original":        effectiveIsOrig,
				"item_count":         len(staged),
				"slots":              slots,
				"proofs":             buildProofEntries(id, proofs, true),
				"claimed_username":   claimName,
				"reviewed_username":  revName,
				"review_reason":      revReason,
				"penalty_kind":       pKind,
				"penalty_days":       pDays,
				"created_at":         common.FormatBeijing(createdAt),
				"updated_at":         common.FormatBeijing(updatedAt),
				"reviewed_at":        revAtStr,
			})
		}

		common.ApiSuccess(c, gin.H{"total": total, "items": items})
	}
}

// ApiAdminLiverySubmissionPreview handles GET /api/paddock/liveries/submissions/:id/preview/:slot_key.
func ApiAdminLiverySubmissionPreview(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		slotKey := strings.TrimSpace(c.Param("slot_key"))
		var targetPackID *uuid.UUID
		var status string
		var itemsRaw []byte
		if err := pool.QueryRow(ctx, `
			SELECT target_pack_id, status, items_json FROM livery_submissions WHERE id = $1
		`, subID).Scan(&targetPackID, &status, &itemsRaw); err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		items, _ := model.ParseStagedItemsJSON(itemsRaw)
		if status == "approved" && targetPackID != nil {
			for _, s := range items {
				if s.SlotKey == slotKey {
					var pubPrevKey, pubBackend string
					if qErr := pool.QueryRow(ctx, `
						SELECT preview_key, storage_backend FROM livery_items
						WHERE pack_id = $1 AND era = $2 AND team_id = $3 AND slot_type = $4
					`, *targetPackID, s.Era, s.TeamID, s.SlotType).Scan(&pubPrevKey, &pubBackend); qErr == nil && pubPrevKey != "" {
						service.StreamLiveryObject(c, ctx, pool, garage, pubPrevKey, pubBackend, "image/jpeg", "public, max-age=300", false)
						return
					}
					break
				}
			}
		}
		for _, s := range items {
			if s.SlotKey == slotKey && s.PreviewKey != "" {
				service.StreamLiveryObject(c, ctx, pool, garage, s.PreviewKey, s.StorageBackend, "image/jpeg", "private, max-age=300", false)
				return
			}
		}
		c.Status(http.StatusNotFound)
	}
}

// ApiAdminLiverySubmissionProof handles GET /api/paddock/liveries/submissions/:id/proofs/:proof_id.
func ApiAdminLiverySubmissionProof(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		proofID := strings.TrimSpace(c.Param("proof_id"))
		variant := strings.TrimSpace(c.DefaultQuery("variant", "full"))

		var proofsRaw []byte
		if err := pool.QueryRow(ctx, `
			SELECT proof_images_json FROM livery_submissions WHERE id = $1
		`, subID).Scan(&proofsRaw); err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		proofs, _ := model.ParseProofImagesJSON(proofsRaw)
		for _, pr := range proofs {
			if pr.ID == proofID {
				key := pr.FullKey
				if variant == "thumb" && pr.ThumbKey != "" {
					key = pr.ThumbKey
				}
				if key != "" {
					service.StreamLiveryObject(c, ctx, pool, garage, key, pr.StorageBackend, "image/jpeg", "private, max-age=300", false)
					return
				}
				break
			}
		}
		c.Status(http.StatusNotFound)
	}
}

// ApiAdminLiverySubmissionDecide handles POST /api/paddock/liveries/submissions/:id/decide.
func ApiAdminLiverySubmissionDecide(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		var req decideSubmissionReq
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}
		code, msg, body := executeSubmissionDecision(c.Request.Context(), pool, garage, subID, nil, currentAdminUsername(c), true, req)
		if msg != "" {
			common.ApiError(c, code, msg)
			return
		}
		common.ApiSuccess(c, body)
	}
}

// ApiAdminLiveryCatalogList handles GET /api/paddock/liveries/catalog.
func ApiAdminLiveryCatalogList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		rows, err := pool.Query(ctx, `
			SELECT id, season_year, round_order, gp_slug, gp_name
			FROM livery_gp_catalog
			ORDER BY season_year DESC, round_order ASC, id ASC
		`)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询赛历字典失败")
			return
		}
		defer rows.Close()
		var items []gin.H
		for rows.Next() {
			var id int
			var year, round int16
			var slug, name string
			if err := rows.Scan(&id, &year, &round, &slug, &name); err == nil {
				items = append(items, gin.H{
					"id":          id,
					"season_year": year,
					"round_order": round,
					"gp_slug":     slug,
					"gp_name":     name,
				})
			}
		}
		common.ApiSuccess(c, gin.H{"items": items})
	}
}

// ApiAdminLiveryCatalogCreate handles POST /api/paddock/liveries/catalog.
func ApiAdminLiveryCatalogCreate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			SeasonYear int16  `json:"season_year"`
			RoundOrder int16  `json:"round_order"`
			GPSlug     string `json:"gp_slug"`
			GPName     string `json:"gp_name"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}
		if req.SeasonYear < 1950 || req.SeasonYear > 2099 {
			common.ApiError(c, http.StatusBadRequest, "年份须在 1950–2099 之间")
			return
		}
		slug := strings.ToLower(strings.TrimSpace(req.GPSlug))
		name := strings.TrimSpace(req.GPName)
		if slug == "" || name == "" {
			common.ApiError(c, http.StatusBadRequest, "代号与官方大奖赛名称不能为空")
			return
		}
		if strings.ContainsAny(name, "（）()") {
			common.ApiError(c, http.StatusBadRequest, "只允许填写官方大奖赛唯一名称，不得包含括号注解")
			return
		}

		ctx := c.Request.Context()
		var id int
		if err := pool.QueryRow(ctx, `
			INSERT INTO livery_gp_catalog (season_year, round_order, gp_slug, gp_name)
			VALUES ($1, $2, $3, $4)
			RETURNING id
		`, req.SeasonYear, req.RoundOrder, slug, name).Scan(&id); err != nil {
			common.ApiError(c, http.StatusConflict, "该年份下已存在相同 gp_slug")
			return
		}
		InvalidateLiveryCatalogCache()
		common.ApiSuccess(c, gin.H{
			"id":          id,
			"season_year": req.SeasonYear,
			"round_order": req.RoundOrder,
			"gp_slug":     slug,
			"gp_name":     name,
		})
	}
}

// ApiAdminLiveryCatalogDelete handles DELETE /api/paddock/liveries/catalog/:id.
func ApiAdminLiveryCatalogDelete(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := strconv.Atoi(c.Param("id"))
		if err != nil || id <= 0 {
			common.ApiError(c, http.StatusBadRequest, "无效的赛历条目 ID")
			return
		}
		ctx := c.Request.Context()
		var cnt int
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM livery_packs WHERE gp_id = $1`, id).Scan(&cnt)
		if cnt > 0 {
			common.ApiError(c, http.StatusConflict, "已有在架涂装绑定该大奖赛，无法删除")
			return
		}
		tag, err := pool.Exec(ctx, `DELETE FROM livery_gp_catalog WHERE id = $1`, id)
		if err != nil || tag.RowsAffected() == 0 {
			common.ApiError(c, http.StatusNotFound, "赛历条目不存在")
			return
		}
		InvalidateLiveryCatalogCache()
		common.ApiSuccessMessage(c, "已删除赛历条目", nil)
	}
}
