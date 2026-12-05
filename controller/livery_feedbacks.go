package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/middleware"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type handleFeedbackReq struct {
	Status      string `json:"status"`       // resolved | rejected | invalid_punished | forwarded_to_author | author_punished
	HandleNote  string `json:"handle_note"`  // 处理答复 / 审核员留言 / 原因
	PenaltyKind string `json:"penalty_kind"` // none | feedback_cooldown | feedback_ban | cooldown | livery_ban | paddock_ban
	PenaltyDays int    `json:"penalty_days"` // 3 | 7 | 15 | 30
	DeletePack  *bool  `json:"delete_pack"`  // author_punished 时是否同时下架涂装（默认 true）
}

func normalizeFeedbackPenalty(kind string, days int) (string, int, bool) {
	k := strings.TrimSpace(kind)
	if k == "" {
		k = "feedback_cooldown"
	}
	if k != "feedback_cooldown" && k != "feedback_ban" {
		return "", 0, false
	}
	if k == "feedback_ban" {
		return k, 0, true
	}
	switch days {
	case 3, 7, 15, 30:
		return k, days, true
	default:
		return k, 3, true
	}
}

func applyFeedbackUserPenaltyTx(ctx context.Context, tx pgx.Tx, targetUserID uuid.UUID, penaltyKind string, penaltyDays int, reason string) {
	switch penaltyKind {
	case "feedback_cooldown":
		until := time.Now().Add(time.Duration(penaltyDays) * 24 * time.Hour)
		_, _ = tx.Exec(ctx, `
			UPDATE users
			SET feedback_ban_until = CASE
				WHEN feedback_ban_until IS NOT NULL AND feedback_ban_until > $2 THEN feedback_ban_until
				ELSE $2
			END,
			feedback_ban_reason = $3
			WHERE id = $1
		`, targetUserID, until, reason)
	case "feedback_ban":
		_, _ = tx.Exec(ctx, `
			UPDATE users SET feedback_banned = true, feedback_ban_reason = $2 WHERE id = $1
		`, targetUserID, reason)
	}
}

func normalizeLiveryPenalty(kind string, days int, defaultKind string) (string, int, bool) {
	k := strings.TrimSpace(kind)
	if k == "" {
		k = defaultKind
	}
	if k != "none" && k != "cooldown" && k != "livery_ban" && k != "paddock_ban" {
		return "", 0, false
	}
	if k != "cooldown" {
		return k, 0, true
	}
	switch days {
	case 3, 7, 15, 30:
		return k, days, true
	default:
		return k, 3, true
	}
}

func applyLiveryUserPenaltyTx(ctx context.Context, tx pgx.Tx, targetUserID uuid.UUID, penaltyKind string, penaltyDays int, reason string) {
	switch penaltyKind {
	case "cooldown":
		until := time.Now().Add(time.Duration(penaltyDays) * 24 * time.Hour)
		_, _ = tx.Exec(ctx, `
			UPDATE users
			SET livery_ban_until = CASE
				WHEN livery_ban_until IS NOT NULL AND livery_ban_until > $2 THEN livery_ban_until
				ELSE $2
			END,
			livery_ban_reason = $3
			WHERE id = $1
		`, targetUserID, until, reason)
	case "livery_ban":
		_, _ = tx.Exec(ctx, `
			UPDATE users SET livery_banned = true, livery_ban_reason = $2 WHERE id = $1
		`, targetUserID, reason)
	case "paddock_ban":
		_, _ = tx.Exec(ctx, `
			UPDATE users SET paddock_banned = true, livery_banned = true, livery_ban_reason = $2 WHERE id = $1
		`, targetUserID, reason)
		_, _ = tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, targetUserID)
	}
}

// MobileLiveryPackFeedbackPost handles POST /v1/liveries/packs/:id/feedback.
func MobileLiveryPackFeedbackPost(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		fbStatus, _, fbMsg := model.FormatFeedbackBanSummary(st.PaddockBanned, st.FeedbackBanned, st.FeedbackBanUntil, st.FeedbackBanReason, time.Now())
		if fbStatus != "active" {
			common.MobileError(c, http.StatusForbidden, fbMsg)
			return
		}
		packID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的涂装包 ID")
			return
		}

		var req struct {
			Content string `json:"content"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		content := strings.TrimSpace(req.Content)
		nRunes := utf8.RuneCountInString(content)
		if nRunes < 2 || nRunes > 500 {
			common.MobileError(c, http.StatusBadRequest, "问题描述长度需为 2–500 个字")
			return
		}

		var packTitle, packCategory string
		var packIsOrigFlag bool
		var ownerID uuid.UUID
		if err := pool.QueryRow(ctx, `
			SELECT title, category, is_original, owner_user_id
			FROM livery_packs WHERE id = $1
		`, packID).Scan(&packTitle, &packCategory, &packIsOrigFlag, &ownerID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "涂装不存在或已下架")
				return
			}
			common.MobileError(c, http.StatusInternalServerError, "查询涂装信息失败")
			return
		}
		isOriginalFictional := packCategory == "fictional" && packIsOrigFlag

		var dup bool
		_ = pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM livery_feedbacks
				WHERE reporter_id = $1 AND pack_id = $2 AND source = 'user' AND status = 'pending' AND content = $3
			)
		`, uid, packID, content).Scan(&dup)
		if dup {
			common.MobileError(c, http.StatusConflict, "您已提交过相同的待处理反馈")
			return
		}

		fbID, _ := uuid.NewV7()
		if _, err := pool.Exec(ctx, `
			INSERT INTO livery_feedbacks (
				id, pack_id, pack_title, reporter_id, content, status, source, pack_is_original, author_id
			) VALUES ($1, $2, $3, $4, $5, 'pending', 'user', $6, $7)
		`, fbID, packID, packTitle, uid, content, isOriginalFictional, ownerID); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交问题反馈失败")
			return
		}

		model.WriteAppLog(pool, "info", "livery", "livery_feedback", st.Username,
			fmt.Sprintf("提交涂装问题反馈：%s（%s）", packTitle, content),
			map[string]any{"feedback_id": fbID.String(), "pack_id": packID.String()})

		c.JSON(http.StatusOK, gin.H{
			"id":     fbID.String(),
			"status": "pending",
		})
	}
}

// MobileLiveryModPackFeedbackAuthor handles POST /v1/liveries/mod/packs/:id/feedback-author.
// 审核员对他人原创虚构涂装直接向作者发送反馈，作者可在反馈中心「收到的反馈」处理。
func MobileLiveryModPackFeedbackAuthor(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		if !ensureCanUploadOrModerate(c, st, true) {
			return
		}
		packID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的涂装包 ID")
			return
		}

		var req struct {
			Content string `json:"content"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		content := strings.TrimSpace(req.Content)
		nRunes := utf8.RuneCountInString(content)
		if nRunes < 2 || nRunes > 500 {
			common.MobileError(c, http.StatusBadRequest, "反馈内容长度需为 2–500 个字")
			return
		}

		var packTitle, packCat string
		var isOrig bool
		var ownerID uuid.UUID
		if err := pool.QueryRow(ctx, `
			SELECT title, category, is_original, owner_user_id
			FROM livery_packs WHERE id = $1
		`, packID).Scan(&packTitle, &packCat, &isOrig, &ownerID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "涂装不存在或已下架")
				return
			}
			common.MobileError(c, http.StatusInternalServerError, "查询涂装信息失败")
			return
		}
		if packCat != "fictional" || !isOrig {
			common.MobileError(c, http.StatusBadRequest, "仅原创虚构涂装支持向作者发送反馈")
			return
		}

		fbID, _ := uuid.NewV7()
		if _, err := pool.Exec(ctx, `
			INSERT INTO livery_feedbacks (
				id, pack_id, pack_title, reporter_id, content, status,
				source, pack_is_original, author_id, handled_by, handle_note, handled_at
			) VALUES ($1, $2, $3, $4, $5, 'forwarded_to_author', 'moderator', TRUE, $6, $4, $5, now())
		`, fbID, packID, packTitle, uid, content, ownerID); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "发送给作者失败")
			return
		}

		model.WriteAppLog(pool, "info", "livery", "mod_feedback_author", st.Username,
			fmt.Sprintf("审核员向原创作者反馈涂装[%s]：%s", packTitle, content),
			map[string]any{"feedback_id": fbID.String(), "pack_id": packID.String(), "author_id": ownerID.String()})

		c.JSON(http.StatusOK, gin.H{
			"id":     fbID.String(),
			"status": "forwarded_to_author",
		})
	}
}

// MobileLiveryModPackRuling handles POST /v1/liveries/mod/packs/:id/ruling.
// 审核员在他人原创虚构涂装详情页直接下架违规涂装并可对作者施加处罚。
func MobileLiveryModPackRuling(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		if !ensureCanUploadOrModerate(c, st, true) {
			return
		}
		packID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的涂装包 ID")
			return
		}

		var req struct {
			Reason      string `json:"reason"`
			PenaltyKind string `json:"penalty_kind"` // none | cooldown | livery_ban | paddock_ban
			PenaltyDays int    `json:"penalty_days"` // 3 | 7 | 15 | 30
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			common.MobileError(c, http.StatusBadRequest, "审核裁决必须填写具体原因")
			return
		}
		pKind, pDays, ok := normalizeLiveryPenalty(req.PenaltyKind, req.PenaltyDays, "cooldown")
		if !ok {
			common.MobileError(c, http.StatusBadRequest, "无效的处罚方式")
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "创建事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var title, coverKey string
		var ownerID uuid.UUID
		if err := tx.QueryRow(ctx, `
			SELECT title, cover_key, owner_user_id FROM livery_packs WHERE id = $1 FOR UPDATE
		`, packID).Scan(&title, &coverKey, &ownerID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "涂装不存在或已下架")
				return
			}
			common.MobileError(c, http.StatusInternalServerError, "查询涂装失败")
			return
		}

		var keysToDelete []string
		if coverKey != "" {
			keysToDelete = append(keysToDelete, coverKey)
		}
		iRows, _ := tx.Query(ctx, `SELECT preview_key, blob_key FROM livery_items WHERE pack_id = $1`, packID)
		if iRows != nil {
			for iRows.Next() {
				var pk, bk string
				if err := iRows.Scan(&pk, &bk); err == nil {
					if pk != "" {
						keysToDelete = append(keysToDelete, pk)
					}
					if bk != "" {
						keysToDelete = append(keysToDelete, bk)
					}
				}
			}
			iRows.Close()
		}

		expiredDraftKeys := expireAffectedDraftsTx(ctx, tx, &packID, "", nil, nil, nil, true)
		keysToDelete = append(keysToDelete, expiredDraftKeys...)

		if _, err := tx.Exec(ctx, `DELETE FROM livery_packs WHERE id = $1`, packID); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "下架涂装失败")
			return
		}

		if pKind != "none" {
			applyLiveryUserPenaltyTx(ctx, tx, ownerID, pKind, pDays, reason)
			recordLiveryViolationTx(ctx, tx, ownerID, "pack_ruling", &packID, reason, pKind, pDays, st.Username)
		}

		_ = model.WriteAppLogTx(ctx, tx, "warn", "livery", "mod_pack_ruling", st.Username,
			fmt.Sprintf("审核员直接下架涂装[%s]：处罚=%s(%d天) 原因=%s", title, pKind, pDays, reason),
			map[string]any{"pack_id": packID.String(), "owner_id": ownerID.String(), "penalty": pKind, "days": pDays})

		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交审核裁决失败")
			return
		}

		for _, k := range keysToDelete {
			service.DeleteLiveryObject(context.Background(), pool, garage, k)
		}
		c.JSON(http.StatusOK, gin.H{
			"deleted":      true,
			"penalty_kind": pKind,
			"penalty_days": pDays,
		})
	}
}

// MobileLiveryMyFeedbacks handles GET /v1/liveries/my/feedbacks (反馈中心：我提交的 + 原创作者收到的).
func MobileLiveryMyFeedbacks(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, _ := loadLiveryAccountState(ctx, pool, uid)
		fbStatus, fbMsg := "active", ""
		if st != nil {
			fbStatus, _, fbMsg = model.FormatFeedbackBanSummary(st.PaddockBanned, st.FeedbackBanned, st.FeedbackBanUntil, st.FeedbackBanReason, time.Now())
		}

		rows, err := pool.Query(ctx, `
			SELECT f.id, f.pack_id, COALESCE(NULLIF(p.title, ''), f.pack_title),
			       f.source, f.pack_is_original, f.content, f.status,
			       f.handle_note, COALESCE(hu.username, ''),
			       f.author_reply, f.author_handled_at,
			       f.penalty_kind, f.penalty_days, f.created_at, f.updated_at, f.handled_at
			FROM livery_feedbacks f
			LEFT JOIN livery_packs p ON p.id = f.pack_id
			LEFT JOIN users hu ON hu.id = f.handled_by
			WHERE f.reporter_id = $1 AND f.source = 'user'
			ORDER BY f.updated_at DESC, f.created_at DESC
			LIMIT 100
		`, uid)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询我的反馈失败")
			return
		}
		defer rows.Close()

		sentItems := make([]gin.H, 0, 16)
		for rows.Next() {
			var id uuid.UUID
			var packID *uuid.UUID
			var packTitle, source, content, status, handleNote, handledUser, authorReply, pKind string
			var packIsOrig bool
			var pDays int
			var createdAt, updatedAt time.Time
			var handledAt, authorHandledAt *time.Time
			if err := rows.Scan(
				&id, &packID, &packTitle, &source, &packIsOrig, &content, &status,
				&handleNote, &handledUser, &authorReply, &authorHandledAt,
				&pKind, &pDays, &createdAt, &updatedAt, &handledAt,
			); err != nil {
				continue
			}
			var handledAtStr, authorHandledAtStr *string
			if handledAt != nil {
				v := common.FormatBeijing(*handledAt)
				handledAtStr = &v
			}
			if authorHandledAt != nil {
				v := common.FormatBeijing(*authorHandledAt)
				authorHandledAtStr = &v
			}
			sentItems = append(sentItems, gin.H{
				"id":                id.String(),
				"pack_id":           packID,
				"pack_title":        packTitle,
				"source":            source,
				"pack_is_original":  packIsOrig,
				"content":           content,
				"status":            status,
				"handle_note":       handleNote,
				"handled_username":  handledUser,
				"author_reply":      authorReply,
				"author_handled_at": authorHandledAtStr,
				"penalty_kind":      pKind,
				"penalty_days":      pDays,
				"created_at":        common.FormatBeijing(createdAt),
				"updated_at":        common.FormatBeijing(updatedAt),
				"handled_at":        handledAtStr,
			})
		}
		rows.Close()

		rRows, err := pool.Query(ctx, `
			SELECT f.id, f.pack_id, COALESCE(NULLIF(p.title, ''), f.pack_title),
			       f.source, f.pack_is_original, f.content, f.status,
			       f.handle_note, COALESCE(hu.username, ''),
			       f.author_reply, f.author_handled_at,
			       f.penalty_kind, f.penalty_days, f.created_at, f.updated_at, f.handled_at
			FROM livery_feedbacks f
			LEFT JOIN livery_packs p ON p.id = f.pack_id
			LEFT JOIN users hu ON hu.id = f.handled_by
			WHERE f.author_id = $1
			  AND f.status IN ('forwarded_to_author', 'author_resolved', 'author_rejected')
			ORDER BY (f.status = 'forwarded_to_author') DESC, f.updated_at DESC, f.created_at DESC
			LIMIT 100
		`, uid)
		receivedItems := make([]gin.H, 0, 16)
		if err == nil {
			defer rRows.Close()
			for rRows.Next() {
				var id uuid.UUID
				var packID *uuid.UUID
				var packTitle, source, content, status, handleNote, handledUser, authorReply, pKind string
				var packIsOrig bool
				var pDays int
				var createdAt, updatedAt time.Time
				var handledAt, authorHandledAt *time.Time
				if err := rRows.Scan(
					&id, &packID, &packTitle, &source, &packIsOrig, &content, &status,
					&handleNote, &handledUser, &authorReply, &authorHandledAt,
					&pKind, &pDays, &createdAt, &updatedAt, &handledAt,
				); err != nil {
					continue
				}
				var handledAtStr, authorHandledAtStr *string
				if handledAt != nil {
					v := common.FormatBeijing(*handledAt)
					handledAtStr = &v
				}
				if authorHandledAt != nil {
					v := common.FormatBeijing(*authorHandledAt)
					authorHandledAtStr = &v
				}
				receivedItems = append(receivedItems, gin.H{
					"id":                id.String(),
					"pack_id":           packID,
					"pack_title":        packTitle,
					"source":            source,
					"pack_is_original":  packIsOrig,
					"content":           content,
					"status":            status,
					"handle_note":       handleNote,
					"handled_username":  handledUser,
					"author_reply":      authorReply,
					"author_handled_at": authorHandledAtStr,
					"penalty_kind":      pKind,
					"penalty_days":      pDays,
					"created_at":        common.FormatBeijing(createdAt),
					"updated_at":        common.FormatBeijing(updatedAt),
					"handled_at":        handledAtStr,
				})
			}
		}

		c.JSON(http.StatusOK, gin.H{
			"feedback_ban_status":  fbStatus,
			"feedback_ban_message": fbMsg,
			"items":                sentItems,
			"sent_items":           sentItems,
			"received_items":       receivedItems,
		})
	}
}

// MobileLiveryAuthorFeedbackHandle handles POST /v1/liveries/author/feedbacks/:id/handle.
func MobileLiveryAuthorFeedbackHandle(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		fbID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的反馈 ID")
			return
		}

		var req struct {
			Status      string `json:"status"` // author_resolved | author_rejected
			AuthorReply string `json:"author_reply"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		status := strings.TrimSpace(req.Status)
		reply := strings.TrimSpace(req.AuthorReply)
		if status != "author_resolved" && status != "author_rejected" {
			common.MobileError(c, http.StatusBadRequest, "无效的处理状态")
			return
		}
		if status == "author_rejected" && reply == "" {
			common.MobileError(c, http.StatusBadRequest, "不予受理必须填写具体原因")
			return
		}
		if status == "author_resolved" && reply == "" {
			reply = "作者已核实并处理"
		}

		var packTitle string
		err = pool.QueryRow(ctx, `
			UPDATE livery_feedbacks
			SET status = $3,
			    author_reply = $4,
			    author_handled_at = now(),
			    updated_at = now()
			WHERE id = $1 AND author_id = $2 AND status = 'forwarded_to_author'
			RETURNING pack_title
		`, fbID, uid, status, reply).Scan(&packTitle)
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusConflict, "该反馈不存在、无权操作或已处理")
			return
		}
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "保存作者处理结果失败")
			return
		}

		model.WriteAppLog(pool, "info", "livery", "author_handle_feedback", st.Username,
			fmt.Sprintf("原创作者处理反馈[%s]：%s -> %s", packTitle, status, reply),
			map[string]any{"feedback_id": fbID.String(), "status": status})

		c.JSON(http.StatusOK, gin.H{"status": status})
	}
}

// MobileLiveryModFeedbacks handles GET /v1/liveries/mod/feedbacks.
func MobileLiveryModFeedbacks(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		if !ensureCanUploadOrModerate(c, st, true) {
			return
		}

		statusFilter := strings.TrimSpace(c.DefaultQuery("status", "pending"))
		whereSQL := "WHERE f.source = 'user' AND f.status = 'pending'"
		orderSQL := "ORDER BY f.created_at ASC"
		var args []any
		if statusFilter == "all" {
			whereSQL = "WHERE f.source = 'user'"
			orderSQL = "ORDER BY (f.status = 'pending') DESC, f.updated_at DESC"
		} else if statusFilter != "" && statusFilter != "pending" {
			whereSQL = "WHERE f.source = 'user' AND f.status = $1"
			args = append(args, statusFilter)
			orderSQL = "ORDER BY f.updated_at DESC"
		}

		rows, err := pool.Query(ctx, fmt.Sprintf(`
			SELECT f.id, f.pack_id, COALESCE(NULLIF(p.title, ''), f.pack_title),
			       COALESCE((p.category = 'fictional' AND p.is_original), f.pack_is_original),
			       f.reporter_id, COALESCE(ru.username, ''), f.content, f.status,
			       f.handle_note, COALESCE(hu.username, ''), f.penalty_kind, f.penalty_days,
			       f.created_at, f.updated_at, f.handled_at
			FROM livery_feedbacks f
			LEFT JOIN livery_packs p ON p.id = f.pack_id
			LEFT JOIN users ru ON ru.id = f.reporter_id
			LEFT JOIN users hu ON hu.id = f.handled_by
			%s
			%s
			LIMIT 100
		`, whereSQL, orderSQL), args...)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询问题反馈列表失败")
			return
		}
		defer rows.Close()

		type fbRow struct {
			id          uuid.UUID
			packID      *uuid.UUID
			packTitle   string
			packIsOrig  bool
			repID       uuid.UUID
			repName     string
			content     string
			status      string
			handleNote  string
			handledName string
			pKind       string
			pDays       int
			createdAt   time.Time
			updatedAt   time.Time
			handledAt   *time.Time
		}
		var fbRows []fbRow
		var repIDs []uuid.UUID
		for rows.Next() {
			var r fbRow
			if err := rows.Scan(
				&r.id, &r.packID, &r.packTitle, &r.packIsOrig, &r.repID, &r.repName, &r.content, &r.status,
				&r.handleNote, &r.handledName, &r.pKind, &r.pDays, &r.createdAt, &r.updatedAt, &r.handledAt,
			); err != nil {
				continue
			}
			fbRows = append(fbRows, r)
			repIDs = append(repIDs, r.repID)
		}
		rows.Close()

		violationsByUser := loadUsersViolationSummaries(ctx, pool, repIDs)
		items := make([]gin.H, 0, len(fbRows))
		for _, r := range fbRows {
			var handledAtStr *string
			if r.handledAt != nil {
				v := common.FormatBeijing(*r.handledAt)
				handledAtStr = &v
			}
			violations := violationsByUser[r.repID]
			if violations == nil {
				violations = []string{}
			}
			items = append(items, gin.H{
				"id":                  r.id.String(),
				"pack_id":             r.packID,
				"pack_title":          r.packTitle,
				"pack_is_original":    r.packIsOrig,
				"reporter_id":         r.repID.String(),
				"reporter_username":   r.repName,
				"reporter_violations": violations,
				"content":             r.content,
				"status":              r.status,
				"handle_note":         r.handleNote,
				"handled_username":    r.handledName,
				"penalty_kind":        r.pKind,
				"penalty_days":        r.pDays,
				"created_at":          common.FormatBeijing(r.createdAt),
				"updated_at":          common.FormatBeijing(r.updatedAt),
				"handled_at":          handledAtStr,
			})
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	}
}

// MobileLiveryModFeedbackHandle handles POST /v1/liveries/mod/feedbacks/:id/handle.
func MobileLiveryModFeedbackHandle(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		if !ensureCanUploadOrModerate(c, st, true) {
			return
		}
		fbID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的反馈 ID")
			return
		}
		var req handleFeedbackReq
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		code, msg, body := executeFeedbackHandle(ctx, pool, garage, fbID, &uid, st.Username, req)
		if msg != "" {
			common.MobileError(c, code, msg)
			return
		}
		c.JSON(code, body)
	}
}

// ApiAdminLiveryFeedbacksList handles GET /api/paddock/liveries/feedbacks.
func ApiAdminLiveryFeedbacksList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		statusFilter := strings.TrimSpace(c.DefaultQuery("status", "all"))
		limit, offset := parsePagination(c, 30, 100)

		var whereSQL string
		var args []any
		if statusFilter != "" && statusFilter != "all" {
			whereSQL = "WHERE f.status = $1"
			args = append(args, statusFilter)
		}

		var total int64
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM livery_feedbacks f "+whereSQL, args...).Scan(&total); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询反馈总数失败")
			return
		}

		limArg := fmt.Sprintf("$%d", len(args)+1)
		offArg := fmt.Sprintf("$%d", len(args)+2)
		args = append(args, limit, offset)
		rows, err := pool.Query(ctx, fmt.Sprintf(`
			SELECT f.id, f.pack_id, COALESCE(NULLIF(p.title, ''), f.pack_title),
			       COALESCE((p.category = 'fictional' AND p.is_original), f.pack_is_original),
			       f.source, f.reporter_id, COALESCE(ru.username, ''), f.content, f.status,
			       f.handle_note, COALESCE(hu.username, ''), f.author_reply, f.penalty_kind, f.penalty_days,
			       f.created_at, f.updated_at, f.handled_at
			FROM livery_feedbacks f
			LEFT JOIN livery_packs p ON p.id = f.pack_id
			LEFT JOIN users ru ON ru.id = f.reporter_id
			LEFT JOIN users hu ON hu.id = f.handled_by
			%s
			ORDER BY (f.status = 'pending') DESC, f.updated_at DESC
			LIMIT %s OFFSET %s
		`, whereSQL, limArg, offArg), args...)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询问题反馈列表失败")
			return
		}
		defer rows.Close()

		items := make([]gin.H, 0, limit)
		for rows.Next() {
			var id, repID uuid.UUID
			var packID *uuid.UUID
			var packTitle, source, repName, content, status, handleNote, handledName, authorReply, pKind string
			var packIsOrig bool
			var pDays int
			var createdAt, updatedAt time.Time
			var handledAt *time.Time
			if err := rows.Scan(
				&id, &packID, &packTitle, &packIsOrig, &source, &repID, &repName, &content, &status,
				&handleNote, &handledName, &authorReply, &pKind, &pDays, &createdAt, &updatedAt, &handledAt,
			); err != nil {
				continue
			}
			var handledAtStr *string
			if handledAt != nil {
				v := common.FormatBeijing(*handledAt)
				handledAtStr = &v
			}
			items = append(items, gin.H{
				"id":                id.String(),
				"pack_id":           packID,
				"pack_title":        packTitle,
				"pack_is_original":  packIsOrig,
				"source":            source,
				"reporter_id":       repID.String(),
				"reporter_username": repName,
				"content":           content,
				"status":            status,
				"handle_note":       handleNote,
				"handled_username":  handledName,
				"author_reply":      authorReply,
				"penalty_kind":      pKind,
				"penalty_days":      pDays,
				"created_at":        common.FormatBeijing(createdAt),
				"updated_at":        common.FormatBeijing(updatedAt),
				"handled_at":        handledAtStr,
			})
		}
		common.ApiSuccess(c, gin.H{"total": total, "items": items})
	}
}

// ApiAdminLiveryFeedbackHandle handles POST /api/paddock/liveries/feedbacks/:id/handle.
func ApiAdminLiveryFeedbackHandle(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		fbID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的反馈 ID")
			return
		}
		var req handleFeedbackReq
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}
		code, msg, body := executeFeedbackHandle(c.Request.Context(), pool, garage, fbID, nil, currentAdminUsername(c), req)
		if msg != "" {
			common.ApiError(c, code, msg)
			return
		}
		common.ApiSuccess(c, body)
	}
}

func executeFeedbackHandle(
	ctx context.Context,
	pool *pgxpool.Pool,
	garage *service.GarageConfig,
	fbID uuid.UUID,
	handlerUserID *uuid.UUID,
	actorName string,
	req handleFeedbackReq,
) (int, string, gin.H) {
	status := strings.TrimSpace(req.Status)
	note := strings.TrimSpace(req.HandleNote)
	switch status {
	case "resolved", "rejected", "invalid_punished", "forwarded_to_author", "author_punished":
	default:
		return http.StatusBadRequest, "无效的处理状态", nil
	}
	if status != "resolved" && note == "" {
		switch status {
		case "rejected":
			return http.StatusBadRequest, "不予受理必须填写具体原因", nil
		case "forwarded_to_author":
			return http.StatusBadRequest, "转交作者必须填写审核员留言", nil
		case "author_punished":
			return http.StatusBadRequest, "处罚作者必须填写具体原因", nil
		default:
			return http.StatusBadRequest, "处罚反馈人必须填写具体原因", nil
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return http.StatusInternalServerError, "创建事务失败", nil
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var reporterID uuid.UUID
	var packID, storedAuthorID, liveAuthorID *uuid.UUID
	var curStatus, packTitle, content string
	var storedOrig, effOrig bool
	if err := tx.QueryRow(ctx, `
		SELECT f.reporter_id, f.pack_id, f.pack_is_original, f.author_id,
		       f.status, f.pack_title, f.content,
		       COALESCE(p.category = 'fictional' AND p.is_original, f.pack_is_original),
		       p.owner_user_id
		FROM livery_feedbacks f
		LEFT JOIN livery_packs p ON p.id = f.pack_id
		WHERE f.id = $1 FOR UPDATE OF f
	`, fbID).Scan(
		&reporterID, &packID, &storedOrig, &storedAuthorID,
		&curStatus, &packTitle, &content, &effOrig, &liveAuthorID,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return http.StatusNotFound, "问题反馈不存在", nil
		}
		return http.StatusInternalServerError, "查询问题反馈失败", nil
	}
	if curStatus != "pending" {
		return http.StatusConflict, "该问题反馈已处理完成，请刷新列表", nil
	}
	effAuthorID := liveAuthorID
	if effAuthorID == nil {
		effAuthorID = storedAuthorID
	}

	pKind, pDays := "none", 0
	var keysToDelete []string

	switch status {
	case "resolved":
		if effOrig {
			return http.StatusBadRequest, "原创涂装反馈请选择反馈给作者、不予受理、处罚作者或处罚反馈人", nil
		}
		if note == "" {
			note = "已核实并处理"
		}
	case "forwarded_to_author":
		if !effOrig || effAuthorID == nil {
			return http.StatusBadRequest, "仅在架原创虚构涂装支持反馈给作者", nil
		}
	case "invalid_punished":
		var ok bool
		pKind, pDays, ok = normalizeFeedbackPenalty(req.PenaltyKind, req.PenaltyDays)
		if !ok {
			return http.StatusBadRequest, "无效的反馈处罚方式（仅支持反馈冷却期或永久封禁反馈功能）", nil
		}
	case "author_punished":
		if !effOrig || effAuthorID == nil {
			return http.StatusBadRequest, "仅原创虚构涂装支持直接处罚作者", nil
		}
		var ok bool
		pKind, pDays, ok = normalizeLiveryPenalty(req.PenaltyKind, req.PenaltyDays, "cooldown")
		if !ok {
			return http.StatusBadRequest, "无效的作者处罚方式", nil
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE livery_feedbacks
		SET status = $2,
		    handled_by = $3,
		    handle_note = $4,
		    penalty_kind = $5,
		    penalty_days = $6,
		    pack_is_original = $7,
		    author_id = COALESCE($8, author_id),
		    handled_at = now(),
		    updated_at = now()
		WHERE id = $1
	`, fbID, status, handlerUserID, note, pKind, pDays, effOrig, effAuthorID); err != nil {
		return http.StatusInternalServerError, "保存反馈处理结果失败", nil
	}

	if status == "invalid_punished" && pKind != "none" {
		reasonText := "无效涂装反馈：" + note
		applyFeedbackUserPenaltyTx(ctx, tx, reporterID, pKind, pDays, reasonText)
		recordLiveryViolationTx(ctx, tx, reporterID, "feedback_reporter", &fbID, note, pKind, pDays, actorName)
	} else if status == "author_punished" && effAuthorID != nil {
		if pKind != "none" {
			applyLiveryUserPenaltyTx(ctx, tx, *effAuthorID, pKind, pDays, note)
			recordLiveryViolationTx(ctx, tx, *effAuthorID, "feedback_author", &fbID, note, pKind, pDays, actorName)
		}
		shouldDeletePack := true
		if req.DeletePack != nil {
			shouldDeletePack = *req.DeletePack
		}
		if shouldDeletePack && packID != nil {
			var covKey string
			if qErr := tx.QueryRow(ctx, `SELECT cover_key FROM livery_packs WHERE id = $1`, *packID).Scan(&covKey); qErr == nil {
				if covKey != "" {
					keysToDelete = append(keysToDelete, covKey)
				}
				iRows, _ := tx.Query(ctx, `SELECT preview_key, blob_key FROM livery_items WHERE pack_id = $1`, *packID)
				if iRows != nil {
					for iRows.Next() {
						var pk, bk string
						if err := iRows.Scan(&pk, &bk); err == nil {
							if pk != "" {
								keysToDelete = append(keysToDelete, pk)
							}
							if bk != "" {
								keysToDelete = append(keysToDelete, bk)
							}
						}
					}
					iRows.Close()
				}
				expiredKeys := expireAffectedDraftsTx(ctx, tx, packID, "", nil, nil, nil, true)
				keysToDelete = append(keysToDelete, expiredKeys...)
				_, _ = tx.Exec(ctx, `DELETE FROM livery_packs WHERE id = $1`, *packID)
			}
		}
	}

	_ = model.WriteAppLogTx(ctx, tx, "info", "livery", "handle_livery_feedback", actorName,
		fmt.Sprintf("处理涂装反馈[%s]：%s -> %s", packTitle, status, note),
		map[string]any{"feedback_id": fbID.String(), "status": status, "penalty": pKind, "days": pDays})

	if err := tx.Commit(ctx); err != nil {
		return http.StatusInternalServerError, "提交反馈处理失败", nil
	}

	for _, k := range keysToDelete {
		service.DeleteLiveryObject(context.Background(), pool, garage, k)
	}

	return http.StatusOK, "", gin.H{
		"status":       status,
		"penalty_kind": pKind,
		"penalty_days": pDays,
	}
}
