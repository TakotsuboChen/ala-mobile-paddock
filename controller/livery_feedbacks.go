package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	Status             string `json:"status"`               // resolved | rejected | invalid_punished | forwarded_to_author | author_punished | sponsor_approved | sponsor_unverified
	HandleNote         string `json:"handle_note"`          // 处理答复 / 审核员留言 / 原因
	PenaltyKind        string `json:"penalty_kind"`         // none | feedback_cooldown | feedback_ban | cooldown | livery_ban | paddock_ban
	PenaltyDays        int    `json:"penalty_days"`         // 3 | 7 | 15 | 30
	DeletePack         *bool  `json:"delete_pack"`          // author_punished 时是否同时下架涂装（默认 true）
	SponsorAmountCents int    `json:"sponsor_amount_cents"` // sponsor_approved 核实金额（单位：分，支持两位小数）
}

func buildFeedbackProofEntries(fbID uuid.UUID, proofs []model.ProofImageItem, adminPrefix bool) []gin.H {
	if len(proofs) == 0 {
		return []gin.H{}
	}
	base := "/v1/liveries/feedbacks/" + fbID.String() + "/proofs/"
	if adminPrefix {
		base = "/api/paddock/liveries/feedbacks/" + fbID.String() + "/proofs/"
	}
	out := make([]gin.H, 0, len(proofs))
	for _, pr := range proofs {
		out = append(out, gin.H{
			"id":        pr.ID,
			"thumb_url": base + pr.ID + "?variant=thumb",
			"full_url":  base + pr.ID,
			"width":     pr.Width,
			"height":    pr.Height,
		})
	}
	return out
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
		service.ScheduleLiveryAuditNotify(pool)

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

		targetAuthorID := ownerID
		if packCat != "fictional" || !isOrig {
			var distinctAuthors []uuid.UUID
			if aRows, aErr := pool.Query(ctx, `SELECT DISTINCT author_user_id FROM livery_items WHERE pack_id = $1`, packID); aErr == nil {
				for aRows.Next() {
					var aid uuid.UUID
					if aRows.Scan(&aid) == nil {
						distinctAuthors = append(distinctAuthors, aid)
					}
				}
				aRows.Close()
			}
			if len(distinctAuthors) != 1 {
				common.MobileError(c, http.StatusBadRequest, "仅原创涂装或单一贡献者涂装支持向作者发送反馈")
				return
			}
			targetAuthorID = distinctAuthors[0]
		}
		if targetAuthorID == uid {
			common.MobileError(c, http.StatusBadRequest, "不能向自己发送作者反馈")
			return
		}

		fbID, _ := uuid.NewV7()
		if _, err := pool.Exec(ctx, `
			INSERT INTO livery_feedbacks (
				id, pack_id, pack_title, reporter_id, content, status,
				source, pack_is_original, author_id, handled_by, handle_note, handled_at
			) VALUES ($1, $2, $3, $4, $5, 'forwarded_to_author', 'moderator', $6, $7, $4, '', now())
		`, fbID, packID, packTitle, uid, content, packCat == "fictional" && isOrig, targetAuthorID); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "发送给作者失败")
			return
		}

		model.WriteAppLog(pool, "info", "livery", "mod_feedback_author", st.Username,
			fmt.Sprintf("审核员向作者反馈涂装[%s]：%s", packTitle, content),
			map[string]any{"feedback_id": fbID.String(), "pack_id": packID.String(), "author_id": targetAuthorID.String()})

		c.JSON(http.StatusOK, gin.H{
			"id":     fbID.String(),
			"status": "forwarded_to_author",
		})
	}
}

// MobileLiveryModPackRuling handles POST /v1/liveries/mod/packs/:id/ruling.
// 审核员在市场涂装详情页执行「撤回下架」或「违规处罚并下架」：
// - 仅当涂装为原创虚构涂装，或全部槽位仅来自 1 位贡献者（且非审核员本人）时才允许施加处罚；否则仅允许撤回下架。
// - 处罚完全移除 'none'（仅支持 cooldown | livery_ban | paddock_ban）。
// - 常规/非原创涂装撤回下架可选择保存到审核员自己的草稿或彻底删除；他人原创涂装仅支持彻底撤回。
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
			Action      string `json:"action"` // withdraw | punish
			SaveToDraft bool   `json:"save_to_draft"`
			Reason      string `json:"reason"`
			PenaltyKind string `json:"penalty_kind"` // cooldown | livery_ban | paddock_ban
			PenaltyDays int    `json:"penalty_days"` // 3 | 7 | 15 | 30
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		action := strings.TrimSpace(req.Action)
		reason := strings.TrimSpace(req.Reason)
		if action == "" {
			// 兼容旧客户端按 penalty_kind 推理，但不允许仅删除不处罚的 punish
			if strings.TrimSpace(req.PenaltyKind) != "" && strings.TrimSpace(req.PenaltyKind) != "none" {
				action = "punish"
			} else {
				action = "withdraw"
			}
		}
		if action != "withdraw" && action != "punish" {
			common.MobileError(c, http.StatusBadRequest, "无效的处理方式")
			return
		}

		var pKind string
		var pDays int
		if action == "punish" {
			if reason == "" {
				common.MobileError(c, http.StatusBadRequest, "处罚下架必须填写具体原因")
				return
			}
			var ok bool
			pKind, pDays, ok = normalizeLiveryPenalty(req.PenaltyKind, req.PenaltyDays, "cooldown")
			if !ok || pKind == "none" {
				common.MobileError(c, http.StatusBadRequest, "请选择有效的处罚方式（冷却期或封禁）")
				return
			}
		} else {
			if reason == "" {
				common.MobileError(c, http.StatusBadRequest, "撤回下架必须填写具体原因")
				return
			}
			pKind = "none"
		}

		releaseExpiredClaims(ctx, pool)

		var pack packMetadataForWithdraw
		pack.ID = packID
		if err := pool.QueryRow(ctx, `
			SELECT p.category, p.pack_kind, p.is_original, p.era, p.season_year, p.gp_id,
			       COALESCE(g.gp_name, ''), COALESCE(g.gp_slug, ''), p.title, p.description, p.cover_key, p.owner_user_id
			FROM livery_packs p
			LEFT JOIN livery_gp_catalog g ON g.id = p.gp_id
			WHERE p.id = $1
		`, packID).Scan(
			&pack.Category, &pack.PackKind, &pack.IsOriginal, &pack.Era, &pack.SeasonYear, &pack.GPID,
			&pack.GPName, &pack.GPSlug, &pack.Title, &pack.Description, &pack.CoverKey, &pack.OwnerUserID,
		); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "涂装不存在或已下架")
				return
			}
			common.MobileError(c, http.StatusInternalServerError, "查询涂装信息失败")
			return
		}
		isOrig := pack.Category == "fictional" && pack.IsOriginal
		if action == "withdraw" && req.SaveToDraft && isOrig {
			common.MobileError(c, http.StatusBadRequest, "他人原创涂装不允许保存到审核员个人草稿")
			return
		}

		var busyUpdate bool
		_ = pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM livery_submissions
				WHERE target_pack_id = $1 AND status IN ('claimed', 'publishing')
			)
		`, packID).Scan(&busyUpdate)
		if busyUpdate {
			common.MobileError(c, http.StatusConflict, "该涂装有更新正在审核或上架同步中，请稍后重试")
			return
		}

		// 查询真实贡献者集合以确定单一责任人
		var distinctAuthors []uuid.UUID
		if aRows, aErr := pool.Query(ctx, `SELECT DISTINCT author_user_id FROM livery_items WHERE pack_id = $1`, packID); aErr == nil {
			for aRows.Next() {
				var aid uuid.UUID
				if aRows.Scan(&aid) == nil {
					distinctAuthors = append(distinctAuthors, aid)
				}
			}
			aRows.Close()
		}

		var targetUserID *uuid.UUID
		if isOrig {
			v := pack.OwnerUserID
			targetUserID = &v
		} else if len(distinctAuthors) == 1 {
			v := distinctAuthors[0]
			targetUserID = &v
		}

		if action == "punish" {
			if targetUserID == nil {
				common.MobileError(c, http.StatusBadRequest, "该涂装包含多位贡献者，仅支持撤回下架，无法直接处罚")
				return
			}
			if *targetUserID == uid {
				common.MobileError(c, http.StatusBadRequest, "不能对本人作品执行违规处罚，请使用撤回下架")
				return
			}
		}

		var draftID uuid.UUID
		var draftMeta model.SubmissionMeta
		var draftStaged []model.StagedSubmissionItem
		var draftStagingKeys []stagedKeyCleanupPair
		var origReturnSnapID uuid.UUID
		if action == "withdraw" && req.SaveToDraft {
			liveItems, lErr := loadLivePackItems(ctx, pool, packID)
			if lErr != nil {
				common.MobileError(c, http.StatusInternalServerError, "读取涂装槽位失败")
				return
			}
			if len(liveItems) > 0 {
				draftID, draftMeta, draftStaged, draftStagingKeys, err = snapshotPackToDraftStaging(ctx, pool, garage, pack, liveItems, false)
				if err != nil {
					common.MobileError(c, http.StatusBadGateway, "保存到草稿失败: "+err.Error())
					return
				}
			}
		} else if action == "withdraw" && isOrig {
			liveItems, lErr := loadLivePackItems(ctx, pool, packID)
			if lErr != nil {
				common.MobileError(c, http.StatusInternalServerError, "读取涂装槽位失败")
				return
			}
			if len(liveItems) > 0 {
				origReturnSnapID, draftMeta, draftStaged, draftStagingKeys, err = snapshotPackToDraftStaging(ctx, pool, garage, pack, liveItems, true)
				if err != nil {
					common.MobileError(c, http.StatusBadGateway, "保存作者重编辑副本失败: "+err.Error())
					return
				}
			}
		}
		cleanupDraftStaging := func() {
			for _, sk := range draftStagingKeys {
				service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, sk.key, sk.backend)
			}
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			cleanupDraftStaging()
			common.MobileError(c, http.StatusInternalServerError, "创建事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var title, coverKey, coverBackend string
		var ownerID uuid.UUID
		if err := tx.QueryRow(ctx, `
			SELECT title, cover_key, cover_backend, owner_user_id FROM livery_packs WHERE id = $1 FOR UPDATE
		`, packID).Scan(&title, &coverKey, &coverBackend, &ownerID); err != nil {
			cleanupDraftStaging()
			if errors.Is(err, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "涂装不存在或已下架")
				return
			}
			common.MobileError(c, http.StatusInternalServerError, "查询涂装失败")
			return
		}

		var prodKeys []stagedKeyCleanupPair
		if coverKey != "" {
			prodKeys = append(prodKeys, stagedKeyCleanupPair{key: coverKey, backend: coverBackend})
		}
		iRows, _ := tx.Query(ctx, `SELECT preview_key, blob_key, storage_backend FROM livery_items WHERE pack_id = $1`, packID)
		if iRows != nil {
			for iRows.Next() {
				var pk, bk, sb string
				if err := iRows.Scan(&pk, &bk, &sb); err == nil {
					if pk != "" {
						prodKeys = append(prodKeys, stagedKeyCleanupPair{key: pk, backend: sb})
					}
					if bk != "" {
						prodKeys = append(prodKeys, stagedKeyCleanupPair{key: bk, backend: sb})
					}
				}
			}
			iRows.Close()
		}

		for _, expK := range expireAffectedDraftsTx(ctx, tx, &packID, "", nil, nil, nil, true) {
			prodKeys = append(prodKeys, stagedKeyCleanupPair{key: expK, backend: "garage"})
		}

		if action == "punish" && targetUserID != nil {
			applyLiveryUserPenaltyTx(ctx, tx, *targetUserID, pKind, pDays, reason)
			recordLiveryViolationTx(ctx, tx, *targetUserID, "pack_ruling", &packID, reason, pKind, pDays, st.Username)

			tag, _ := tx.Exec(ctx, `
				UPDATE livery_submissions
				SET status = 'deleted_violation',
				    lock_key = NULL,
				    review_reason = $3,
				    penalty_kind = $4,
				    penalty_days = $5,
				    reviewed_by = $6,
				    reviewed_at = now(),
				    updated_at = now()
				WHERE id = (
					SELECT id FROM livery_submissions
					WHERE target_pack_id = $1 AND submitter_id = $2 AND status = 'approved'
					ORDER BY reviewed_at DESC NULLS LAST, updated_at DESC
					LIMIT 1
				)
			`, packID, *targetUserID, reason, pKind, pDays, uid)
			if tag.RowsAffected() == 0 {
				noticeID, _ := uuid.NewV7()
				metaRaw, _ := json.Marshal(model.SubmissionMeta{
					Category:   pack.Category,
					PackKind:   pack.PackKind,
					Era:        pack.Era,
					SeasonYear: pack.SeasonYear,
					GPID:       pack.GPID,
					GPName:     pack.GPName,
					GPSlug:     pack.GPSlug,
					Title:      title,
					IsOriginal: isOrig,
				})
				_, _ = tx.Exec(ctx, `
					INSERT INTO livery_submissions (
						id, submitter_id, action_type, target_pack_id, status,
						meta_json, items_json, proof_images_json,
						reviewed_by, review_reason, penalty_kind, penalty_days, reviewed_at
					) VALUES ($1, $2, 'create_pack', NULL, 'deleted_violation', $3, '[]'::jsonb, '[]'::jsonb, $4, $5, $6, $7, now())
				`, noticeID, *targetUserID, metaRaw, uid, reason, pKind, pDays)
			}
		} else {
			effReason := reason
			if isOrig && origReturnSnapID != uuid.Nil {
				metaRaw, _ := json.Marshal(draftMeta)
				itemsRaw, _ := json.Marshal(draftStaged)
				var evSubID uuid.UUID
				var evSubmittedAt, evReviewedAt time.Time
				updErr := tx.QueryRow(ctx, `
					UPDATE livery_submissions
					SET action_type = 'create_pack',
					    target_pack_id = NULL,
					    base_bundle_version = NULL,
					    status = 'mod_removed',
					    lock_key = NULL,
					    meta_json = $3,
					    items_json = $4,
					    proof_images_json = '[]'::jsonb,
					    draft_backup_json = NULL,
					    review_reason = $5,
					    penalty_kind = 'none',
					    penalty_days = 0,
					    reviewed_by = $6,
					    reviewed_at = now(),
					    updated_at = now()
					WHERE id = (
						SELECT id FROM livery_submissions
						WHERE target_pack_id = $1 AND submitter_id = $2 AND status = 'approved'
						ORDER BY reviewed_at DESC NULLS LAST, updated_at DESC
						LIMIT 1
					)
					RETURNING id, created_at, reviewed_at
				`, packID, pack.OwnerUserID, metaRaw, itemsRaw, effReason, uid).Scan(&evSubID, &evSubmittedAt, &evReviewedAt)
				if errors.Is(updErr, pgx.ErrNoRows) {
					evSubID = origReturnSnapID
					_ = tx.QueryRow(ctx, `
						INSERT INTO livery_submissions (
							id, submitter_id, action_type, target_pack_id, base_bundle_version, status,
							meta_json, items_json, proof_images_json,
							reviewed_by, review_reason, penalty_kind, penalty_days, reviewed_at
						) VALUES ($1, $2, 'create_pack', NULL, NULL, 'mod_removed', $3, $4, '[]'::jsonb, $5, $6, 'none', 0, now())
						RETURNING created_at, reviewed_at
					`, origReturnSnapID, pack.OwnerUserID, metaRaw, itemsRaw, uid, effReason).Scan(&evSubmittedAt, &evReviewedAt)
				}
				if evSubID != uuid.Nil {
					if evReviewedAt.IsZero() {
						evReviewedAt = time.Now()
					}
					_ = insertLiveryReviewEventTx(
						ctx, tx,
						evSubID, pack.OwnerUserID, "create_pack", nil, "mod_removed",
						metaRaw, draftStaged, nil,
						&uid, effReason, "none", 0,
						evSubmittedAt, evReviewedAt,
					)
				}
			} else {
				tag, _ := tx.Exec(ctx, `
					UPDATE livery_submissions
					SET status = 'mod_removed',
					    lock_key = NULL,
					    review_reason = $2,
					    reviewed_by = $3,
					    reviewed_at = now(),
					    updated_at = now()
					WHERE id = (
						SELECT id FROM livery_submissions
						WHERE target_pack_id = $1 AND status = 'approved'
						ORDER BY reviewed_at DESC NULLS LAST, updated_at DESC
						LIMIT 1
					)
				`, packID, effReason, uid)
				if tag.RowsAffected() == 0 && targetUserID != nil {
					noticeID, _ := uuid.NewV7()
					metaRaw, _ := json.Marshal(model.SubmissionMeta{
						Category:   pack.Category,
						PackKind:   pack.PackKind,
						Era:        pack.Era,
						SeasonYear: pack.SeasonYear,
						GPID:       pack.GPID,
						GPName:     pack.GPName,
						GPSlug:     pack.GPSlug,
						Title:      title,
						IsOriginal: isOrig,
					})
					_, _ = tx.Exec(ctx, `
						INSERT INTO livery_submissions (
							id, submitter_id, action_type, target_pack_id, status,
							meta_json, items_json, proof_images_json,
							reviewed_by, review_reason, penalty_kind, penalty_days, reviewed_at
						) VALUES ($1, $2, 'create_pack', NULL, 'mod_removed', $3, '[]'::jsonb, '[]'::jsonb, $4, $5, 'none', 0, now())
					`, noticeID, *targetUserID, metaRaw, uid, effReason)
				}
			}
		}

		if _, err := tx.Exec(ctx, `DELETE FROM livery_packs WHERE id = $1`, packID); err != nil {
			cleanupDraftStaging()
			common.MobileError(c, http.StatusInternalServerError, "下架涂装失败")
			return
		}
		_ = model.SyncCanonicalRealEraTitlesTx(ctx, tx, pack.Category, pack.SeasonYear, pack.GPName, pack.GPID)

		if draftID != uuid.Nil {
			metaRaw, _ := json.Marshal(draftMeta)
			itemsRaw, _ := json.Marshal(draftStaged)
			if _, err := tx.Exec(ctx, `
				INSERT INTO livery_submissions (
					id, submitter_id, action_type, target_pack_id, base_bundle_version,
					status, meta_json, items_json, proof_images_json
				) VALUES ($1, $2, 'create_pack', NULL, NULL, 'draft', $3, $4, '[]'::jsonb)
			`, draftID, uid, metaRaw, itemsRaw); err != nil {
				cleanupDraftStaging()
				common.MobileError(c, http.StatusInternalServerError, "保存撤回草稿失败")
				return
			}
		}

		_ = model.WriteAppLogTx(ctx, tx, "warn", "livery", "mod_pack_ruling", st.Username,
			fmt.Sprintf("审核员处理已上架涂装[%s]：action=%s 处罚=%s(%d天) 存草稿=%v 原因=%s", title, action, pKind, pDays, draftID != uuid.Nil, reason),
			map[string]any{"pack_id": packID.String(), "action": action, "target_user": targetUserID, "penalty": pKind, "days": pDays, "save_to_draft": draftID != uuid.Nil})

		if err := tx.Commit(ctx); err != nil {
			cleanupDraftStaging()
			common.MobileError(c, http.StatusInternalServerError, "提交审核裁决失败")
			return
		}

		go func() {
			for _, k := range prodKeys {
				service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, k.key, k.backend)
			}
		}()

		resp := gin.H{
			"deleted":      true,
			"action":       action,
			"penalty_kind": pKind,
			"penalty_days": pDays,
		}
		if draftID != uuid.Nil {
			resp["draft_submission_id"] = draftID.String()
		}
		c.JSON(http.StatusOK, resp)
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
			SELECT f.id, f.feedback_type, f.pack_id, COALESCE(NULLIF(p.title, ''), f.pack_title),
			       f.source, f.pack_is_original, f.content, f.status,
			       CASE WHEN f.source = 'moderator' AND f.handle_note = f.content THEN '' ELSE f.handle_note END,
			       COALESCE(hu.username, ''),
			       f.author_reply, f.author_handled_at,
			       f.penalty_kind, f.penalty_days,
			       f.proof_images_json, f.sponsor_amount_cents, f.granted_bonus_bytes,
			       f.created_at, f.updated_at, f.handled_at
			FROM livery_feedbacks f
			LEFT JOIN livery_packs p ON p.id = f.pack_id
			LEFT JOIN users hu ON hu.id = f.handled_by
			WHERE f.reporter_id = $1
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
			var fbType, packTitle, source, content, status, handleNote, handledUser, authorReply, pKind string
			var packIsOrig bool
			var pDays, spCents int
			var spBonus int64
			var proofsRaw []byte
			var createdAt, updatedAt time.Time
			var handledAt, authorHandledAt *time.Time
			if err := rows.Scan(
				&id, &fbType, &packID, &packTitle, &source, &packIsOrig, &content, &status,
				&handleNote, &handledUser, &authorReply, &authorHandledAt,
				&pKind, &pDays, &proofsRaw, &spCents, &spBonus, &createdAt, &updatedAt, &handledAt,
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
			proofs, _ := model.ParseProofImagesJSON(proofsRaw)
			sentItems = append(sentItems, gin.H{
				"id":                   id.String(),
				"feedback_type":        fbType,
				"pack_id":              packID,
				"pack_title":           packTitle,
				"source":               source,
				"pack_is_original":     packIsOrig,
				"content":              content,
				"status":               status,
				"handle_note":          handleNote,
				"handled_username":     handledUser,
				"author_reply":         authorReply,
				"author_handled_at":    authorHandledAtStr,
				"penalty_kind":         pKind,
				"penalty_days":         pDays,
				"proofs":               buildFeedbackProofEntries(id, proofs, false),
				"sponsor_amount_cents": spCents,
				"granted_bonus_bytes":  spBonus,
				"created_at":           common.FormatBeijing(createdAt),
				"updated_at":           common.FormatBeijing(updatedAt),
				"handled_at":           handledAtStr,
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
			  AND f.status IN ('forwarded_to_author', 'author_resolved', 'author_rejected', 'author_punished')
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
					"feedback_type":     "pack_issue",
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
					"proofs":            []any{},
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

// MobileLiverySponsorProofSubmit handles POST /v1/liveries/sponsor-proofs.
func MobileLiverySponsorProofSubmit(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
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

		releaseExpiredClaims(ctx, pool)

		var pendingExists bool
		_ = pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM livery_feedbacks
				WHERE reporter_id = $1 AND feedback_type = 'sponsor_proof' AND status IN ('pending', 'claimed')
			)
		`, uid).Scan(&pendingExists)
		if pendingExists {
			common.MobileError(c, http.StatusConflict, "您当前已有一条赞助证明正在等待核查，请勿重复提交")
			return
		}

		note := strings.TrimSpace(c.PostForm("note"))
		if utf8.RuneCountInString(note) > 300 {
			common.MobileError(c, http.StatusBadRequest, "审核备注最多 300 个字")
			return
		}

		fh, err := c.FormFile("file")
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "请选择赞助证明截图")
			return
		}
		if fh.Size > int64(service.MaxLiveryProofBytes) {
			common.MobileError(c, http.StatusRequestEntityTooLarge, "赞助截图不能超过 10MB")
			return
		}
		f, err := fh.Open()
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "读取上传截图失败")
			return
		}
		rawBytes, err := io.ReadAll(io.LimitReader(f, service.MaxLiveryProofBytes+1))
		_ = f.Close()
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "读取截图数据失败")
			return
		}

		fullJPEG, thumbJPEG, width, height, err := service.ProcessProofImage(rawBytes)
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, err.Error())
			return
		}

		fbID, _ := uuid.NewV7()
		proofID, _ := uuid.NewV7()
		fullKey := fmt.Sprintf("liveries/staging/sponsor/%s/%s_full.jpg", fbID.String(), proofID.String())
		thumbKey := fmt.Sprintf("liveries/staging/sponsor/%s/%s_thumb.jpg", fbID.String(), proofID.String())

		backend, fullErr := service.PutLiveryStagingObject(ctx, pool, garage, fullKey, fullJPEG, "image/jpeg")
		if fullErr != nil {
			common.MobileError(c, http.StatusBadGateway, fullErr.Error())
			return
		}
		thumbBackend, thumbErr := service.PutLiveryStagingObject(ctx, pool, garage, thumbKey, thumbJPEG, "image/jpeg")
		if thumbErr != nil {
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, fullKey, backend)
			common.MobileError(c, http.StatusBadGateway, thumbErr.Error())
			return
		}

		proofs := []model.ProofImageItem{{
			ID:             proofID.String(),
			FullKey:        fullKey,
			ThumbKey:       thumbKey,
			StorageBackend: backend,
			Width:          width,
			Height:         height,
		}}
		proofsRaw, _ := json.Marshal(proofs)

		if _, err := pool.Exec(ctx, `
			INSERT INTO livery_feedbacks (
				id, feedback_type, pack_id, pack_title, reporter_id, content, status,
				source, pack_is_original, proof_images_json
			) VALUES ($1, 'sponsor_proof', NULL, '赞助提额审核', $2, $3, 'pending', 'user', FALSE, $4)
		`, fbID, uid, note, proofsRaw); err != nil {
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, fullKey, backend)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, thumbKey, thumbBackend)
			common.MobileError(c, http.StatusInternalServerError, "提交赞助证明失败")
			return
		}

		model.WriteAppLog(pool, "info", "livery", "sponsor_proof_submit", st.Username,
			fmt.Sprintf("提交赞助提额证明：%s", note),
			map[string]any{"feedback_id": fbID.String()})
		service.ScheduleLiveryAuditNotify(pool)

		c.JSON(http.StatusOK, gin.H{
			"id":     fbID.String(),
			"status": "pending",
		})
	}
}

// MobileLiveryFeedbackProofGet handles GET /v1/liveries/feedbacks/:id/proofs/:proof_id.
func MobileLiveryFeedbackProofGet(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		fbID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		proofID := strings.TrimSpace(c.Param("proof_id"))
		variant := strings.TrimSpace(c.DefaultQuery("variant", "full"))

		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			c.Status(http.StatusUnauthorized)
			return
		}
		var reporterID uuid.UUID
		var proofsRaw []byte
		if err := pool.QueryRow(ctx, `
			SELECT reporter_id, proof_images_json FROM livery_feedbacks WHERE id = $1
		`, fbID).Scan(&reporterID, &proofsRaw); err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		if reporterID != uid && !st.IsLiveryModerator {
			c.Status(http.StatusForbidden)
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
					service.StreamLiveryObject(c, ctx, pool, garage, key, pr.StorageBackend, "image/jpeg", "private, max-age=86400, immutable", false)
					return
				}
				break
			}
		}
		c.Status(http.StatusNotFound)
	}
}

// ApiAdminLiveryFeedbackProofGet handles GET /api/paddock/liveries/feedbacks/:id/proofs/:proof_id.
func ApiAdminLiveryFeedbackProofGet(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		fbID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		proofID := strings.TrimSpace(c.Param("proof_id"))
		variant := strings.TrimSpace(c.DefaultQuery("variant", "full"))
		var proofsRaw []byte
		if err := pool.QueryRow(ctx, `SELECT proof_images_json FROM livery_feedbacks WHERE id = $1`, fbID).Scan(&proofsRaw); err != nil {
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

// MobileLiveryModFeedbackClaim handles POST /v1/liveries/mod/feedbacks/:id/claim.
func MobileLiveryModFeedbackClaim(pool *pgxpool.Pool) gin.HandlerFunc {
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
		releaseExpiredClaims(ctx, pool)

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "开启事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var otherClaimID uuid.UUID
		if qErr := tx.QueryRow(ctx, `
			SELECT id FROM livery_feedbacks
			WHERE status = 'claimed' AND claimed_by = $1 AND claim_expires_at > now() AND id <> $2
			LIMIT 1
		`, uid, fbID).Scan(&otherClaimID); qErr == nil {
			common.MobileError(c, http.StatusConflict, "你当前已有正在处理的反馈，请先完成处理或释放后再认领其他反馈")
			return
		}

		exp := time.Now().Add(1 * time.Hour)
		tag, err := tx.Exec(ctx, `
			UPDATE livery_feedbacks
			SET status = 'claimed', claimed_by = $2, claim_expires_at = $3, updated_at = now()
			WHERE id = $1
			  AND source = 'user'
			  AND (status = 'pending' OR (status = 'claimed' AND claimed_by = $2))
		`, fbID, uid, exp)
		if err != nil {
			if isPgUniqueViolation(err, "uq_livery_feedbacks_one_claim_per_mod") {
				common.MobileError(c, http.StatusConflict, "你当前已有正在处理的反馈，请先完成处理或释放后再认领其他反馈")
				return
			}
			common.MobileError(c, http.StatusInternalServerError, "认领反馈失败")
			return
		}
		if tag.RowsAffected() == 0 {
			common.MobileError(c, http.StatusConflict, "该反馈已被其他审核员认领或已处理完毕")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交反馈认领失败")
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"claimed":             true,
			"claim_expires_at":    common.FormatBeijing(exp),
			"claim_expires_at_ms": exp.UnixMilli(),
		})
	}
}

// MobileLiveryModFeedbackUnclaim handles POST /v1/liveries/mod/feedbacks/:id/unclaim.
func MobileLiveryModFeedbackUnclaim(pool *pgxpool.Pool) gin.HandlerFunc {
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
		_, _ = pool.Exec(ctx, `
			UPDATE livery_feedbacks
			SET status = 'pending', claimed_by = NULL, claim_expires_at = NULL, updated_at = now()
			WHERE id = $1 AND status = 'claimed' AND claimed_by = $2
		`, fbID, uid)
		c.Status(http.StatusNoContent)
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
		releaseExpiredClaims(ctx, pool)

		statusFilter := strings.TrimSpace(c.DefaultQuery("status", "pending"))
		limit, offset := parsePagination(c, 30, 100)
		whereSQL := "WHERE f.source = 'user' AND f.status IN ('pending', 'claimed')"
		orderSQL := "ORDER BY (f.claimed_by = $1) DESC, (f.status = 'pending') DESC, f.created_at ASC"
		args := []any{uid}
		isHistory := statusFilter == "history"
		var total int64
		if isHistory {
			whereSQL = "WHERE f.source = 'user' AND f.status NOT IN ('pending', 'claimed')"
			orderSQL = "ORDER BY COALESCE(f.handled_at, f.updated_at) DESC, f.id DESC"
			_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM livery_feedbacks f WHERE f.source = 'user' AND f.status NOT IN ('pending', 'claimed')`).Scan(&total)
			args = []any{}
		} else if statusFilter == "all" {
			whereSQL = "WHERE f.source = 'user'"
			orderSQL = "ORDER BY (f.claimed_by = $1) DESC, (f.status IN ('pending', 'claimed')) DESC, f.updated_at DESC"
		} else if statusFilter != "" && statusFilter != "pending" {
			whereSQL = "WHERE f.source = 'user' AND f.status = $2"
			args = append(args, statusFilter)
			orderSQL = "ORDER BY f.updated_at DESC"
		}

		limitClause := "LIMIT 100"
		if isHistory {
			limitClause = fmt.Sprintf("LIMIT %d OFFSET %d", limit, offset)
		}

		rows, err := pool.Query(ctx, fmt.Sprintf(`
			SELECT f.id, f.feedback_type, f.pack_id, COALESCE(NULLIF(p.title, ''), f.pack_title),
			       COALESCE((p.category = 'fictional' AND p.is_original), f.pack_is_original),
			       f.reporter_id, COALESCE(ru.username, ''), f.content, f.status,
			       f.handle_note, COALESCE(hu.username, ''), f.penalty_kind, f.penalty_days,
			       f.claimed_by, COALESCE(cu.username, ''), f.claim_expires_at,
			       f.proof_images_json, f.sponsor_amount_cents, f.granted_bonus_bytes,
			       f.created_at, f.updated_at, f.handled_at
			FROM livery_feedbacks f
			LEFT JOIN livery_packs p ON p.id = f.pack_id
			LEFT JOIN users ru ON ru.id = f.reporter_id
			LEFT JOIN users hu ON hu.id = f.handled_by
			LEFT JOIN users cu ON cu.id = f.claimed_by
			%s
			%s
			%s
		`, whereSQL, orderSQL, limitClause), args...)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询问题反馈列表失败")
			return
		}
		defer rows.Close()

		type fbRow struct {
			id          uuid.UUID
			fbType      string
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
			claimedBy   *uuid.UUID
			claimName   string
			claimExp    *time.Time
			proofsRaw   []byte
			spCents     int
			spBonus     int64
			createdAt   time.Time
			updatedAt   time.Time
			handledAt   *time.Time
		}
		var fbRows []fbRow
		var repIDs []uuid.UUID
		for rows.Next() {
			var r fbRow
			if err := rows.Scan(
				&r.id, &r.fbType, &r.packID, &r.packTitle, &r.packIsOrig, &r.repID, &r.repName, &r.content, &r.status,
				&r.handleNote, &r.handledName, &r.pKind, &r.pDays,
				&r.claimedBy, &r.claimName, &r.claimExp, &r.proofsRaw, &r.spCents, &r.spBonus,
				&r.createdAt, &r.updatedAt, &r.handledAt,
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
			var handledAtStr, claimExpStr *string
			if r.handledAt != nil {
				v := common.FormatBeijing(*r.handledAt)
				handledAtStr = &v
			}
			if r.claimExp != nil {
				v := common.FormatBeijing(*r.claimExp)
				claimExpStr = &v
			}
			violations := violationsByUser[r.repID]
			if violations == nil {
				violations = []string{}
			}
			proofs, _ := model.ParseProofImagesJSON(r.proofsRaw)
			items = append(items, gin.H{
				"id":                   r.id.String(),
				"feedback_type":        r.fbType,
				"pack_id":              r.packID,
				"pack_title":           r.packTitle,
				"pack_is_original":     r.packIsOrig,
				"reporter_id":          r.repID.String(),
				"reporter_username":    r.repName,
				"reporter_violations":  violations,
				"content":              r.content,
				"status":               r.status,
				"handle_note":          r.handleNote,
				"handled_username":     r.handledName,
				"penalty_kind":         r.pKind,
				"penalty_days":         r.pDays,
				"claimed_by_me":        r.claimedBy != nil && *r.claimedBy == uid,
				"claimed_username":     r.claimName,
				"claim_expires_at":     claimExpStr,
				"proofs":               buildFeedbackProofEntries(r.id, proofs, false),
				"sponsor_amount_cents": r.spCents,
				"granted_bonus_bytes":  r.spBonus,
				"created_at":           common.FormatBeijing(r.createdAt),
				"updated_at":           common.FormatBeijing(r.updatedAt),
				"handled_at":           handledAtStr,
			})
		}
		if isHistory {
			c.JSON(http.StatusOK, gin.H{"total": total, "items": items})
			return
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
			SELECT f.id, f.feedback_type, f.pack_id, COALESCE(NULLIF(p.title, ''), f.pack_title),
			       COALESCE((p.category = 'fictional' AND p.is_original), f.pack_is_original),
			       f.source, f.reporter_id, COALESCE(ru.username, ''), f.content, f.status,
			       f.handle_note, COALESCE(hu.username, ''), f.author_reply, f.penalty_kind, f.penalty_days,
			       f.proof_images_json, f.sponsor_amount_cents, f.granted_bonus_bytes,
			       f.created_at, f.updated_at, f.handled_at
			FROM livery_feedbacks f
			LEFT JOIN livery_packs p ON p.id = f.pack_id
			LEFT JOIN users ru ON ru.id = f.reporter_id
			LEFT JOIN users hu ON hu.id = f.handled_by
			%s
			ORDER BY (f.status IN ('pending', 'claimed')) DESC, f.updated_at DESC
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
			var fbType, packTitle, source, repName, content, status, handleNote, handledName, authorReply, pKind string
			var packIsOrig bool
			var pDays, spCents int
			var spBonus int64
			var proofsRaw []byte
			var createdAt, updatedAt time.Time
			var handledAt *time.Time
			if err := rows.Scan(
				&id, &fbType, &packID, &packTitle, &packIsOrig, &source, &repID, &repName, &content, &status,
				&handleNote, &handledName, &authorReply, &pKind, &pDays, &proofsRaw, &spCents, &spBonus, &createdAt, &updatedAt, &handledAt,
			); err != nil {
				continue
			}
			var handledAtStr *string
			if handledAt != nil {
				v := common.FormatBeijing(*handledAt)
				handledAtStr = &v
			}
			proofs, _ := model.ParseProofImagesJSON(proofsRaw)
			items = append(items, gin.H{
				"id":                   id.String(),
				"feedback_type":        fbType,
				"pack_id":              packID,
				"pack_title":           packTitle,
				"pack_is_original":     packIsOrig,
				"source":               source,
				"reporter_id":          repID.String(),
				"reporter_username":    repName,
				"content":              content,
				"status":               status,
				"handle_note":          handleNote,
				"handled_username":     handledName,
				"author_reply":         authorReply,
				"penalty_kind":         pKind,
				"penalty_days":         pDays,
				"proofs":               buildFeedbackProofEntries(id, proofs, true),
				"sponsor_amount_cents": spCents,
				"granted_bonus_bytes":  spBonus,
				"created_at":           common.FormatBeijing(createdAt),
				"updated_at":           common.FormatBeijing(updatedAt),
				"handled_at":           handledAtStr,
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
	case "resolved", "rejected", "invalid_punished", "forwarded_to_author", "author_punished", "sponsor_approved", "sponsor_unverified":
	default:
		return http.StatusBadRequest, "无效的处理状态", nil
	}

	releaseExpiredClaims(ctx, pool)

	tx, err := pool.Begin(ctx)
	if err != nil {
		return http.StatusInternalServerError, "创建事务失败", nil
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var reporterID uuid.UUID
	var packID, storedAuthorID, liveAuthorID, claimedBy *uuid.UUID
	var fbType, curStatus, packTitle, content string
	var storedOrig, effOrig bool
	if err := tx.QueryRow(ctx, `
		SELECT f.feedback_type, f.reporter_id, f.pack_id, f.pack_is_original, f.author_id,
		       f.status, f.claimed_by, f.pack_title, f.content,
		       COALESCE(p.category = 'fictional' AND p.is_original, f.pack_is_original),
		       p.owner_user_id
		FROM livery_feedbacks f
		LEFT JOIN livery_packs p ON p.id = f.pack_id
		WHERE f.id = $1 FOR UPDATE OF f
	`, fbID).Scan(
		&fbType, &reporterID, &packID, &storedOrig, &storedAuthorID,
		&curStatus, &claimedBy, &packTitle, &content, &effOrig, &liveAuthorID,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return http.StatusNotFound, "问题反馈不存在", nil
		}
		return http.StatusInternalServerError, "查询问题反馈失败", nil
	}

	if handlerUserID != nil {
		// 移动端审核员必须先认领才允许提交处理结果
		if curStatus != "claimed" || claimedBy == nil || *claimedBy != *handlerUserID {
			return http.StatusForbidden, "请先认领该反馈后再提交处理结果", nil
		}
	} else if curStatus != "pending" && curStatus != "claimed" {
		return http.StatusConflict, "该问题反馈已处理完成，请刷新列表", nil
	}

	if fbType == "sponsor_proof" {
		if status != "sponsor_approved" && status != "sponsor_unverified" {
			return http.StatusBadRequest, "赞助证明仅支持选择「核实并提额」或「暂无法验证」", nil
		}
		var grantedBytes int64
		var amountCents int
		if status == "sponsor_approved" {
			if req.SponsorAmountCents < 1 || req.SponsorAmountCents > 1000000 {
				return http.StatusBadRequest, "请输入有效的赞助金额（0.01–10000.00 元）", nil
			}
			amountCents = req.SponsorAmountCents
			qCfg := service.LoadLiveryQuotaConfig(ctx, tx)
			grantedBytes = service.CalcSponsorBonusBytes(amountCents, qCfg.SponsorBonusMBPerYuan)
			if grantedBytes <= 0 {
				return http.StatusBadRequest, "当前赞助提额配置不可用，请联系管理员检查", nil
			}
			grantNote := note
			if grantNote == "" {
				grantNote = fmt.Sprintf("已核实赞助 %.2f 元，永久提升每月下载流量 %.2f MB",
					float64(amountCents)/100.0, float64(grantedBytes)/(1024.0*1024.0))
			}
			grantID, _ := uuid.NewV7()
			if _, err := tx.Exec(ctx, `
				INSERT INTO user_livery_sponsor_grants (
					id, user_id, feedback_id, amount_cents, bonus_bytes, verified_by, actor_name, note
				) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			`, grantID, reporterID, fbID, amountCents, grantedBytes, handlerUserID, actorName, grantNote); err != nil {
				return http.StatusInternalServerError, "记录赞助提额失败", nil
			}
		} else {
			if note == "" {
				return http.StatusBadRequest, "选择暂无法验证时必须填写原因", nil
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE livery_feedbacks
			SET status = $2,
			    handled_by = $3,
			    handle_note = $4,
			    claimed_by = NULL,
			    claim_expires_at = NULL,
			    sponsor_amount_cents = $5,
			    granted_bonus_bytes = $6,
			    handled_at = now(),
			    updated_at = now()
			WHERE id = $1
		`, fbID, status, handlerUserID, note, amountCents, grantedBytes); err != nil {
			return http.StatusInternalServerError, "保存赞助审核结果失败", nil
		}

		_ = model.WriteAppLogTx(ctx, tx, "info", "livery", "handle_sponsor_proof", actorName,
			fmt.Sprintf("处理赞助提额审核[%s]：%.2f 元 -> +%d B (%s)", status, float64(amountCents)/100.0, grantedBytes, note),
			map[string]any{"feedback_id": fbID.String(), "status": status, "cents": amountCents, "bonus_bytes": grantedBytes})

		if err := tx.Commit(ctx); err != nil {
			return http.StatusInternalServerError, "提交赞助审核结果失败", nil
		}
		return http.StatusOK, "", gin.H{
			"status":               status,
			"sponsor_amount_cents": amountCents,
			"granted_bonus_bytes":  grantedBytes,
		}
	}

	if status == "sponsor_approved" || status == "sponsor_unverified" {
		return http.StatusBadRequest, "普通涂装反馈不支持赞助审核操作", nil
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
		    claimed_by = NULL,
		    claim_expires_at = NULL,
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
			var covKey, delCat string
			var delYear *int16
			var delGPID *int
			if qErr := tx.QueryRow(ctx, `SELECT cover_key, category, season_year, gp_id FROM livery_packs WHERE id = $1`, *packID).Scan(&covKey, &delCat, &delYear, &delGPID); qErr == nil {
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
				_, _ = tx.Exec(ctx, `
					UPDATE livery_submissions
					SET status = 'deleted_violation',
					    review_reason = $2,
					    penalty_kind = $3,
					    penalty_days = $4,
					    reviewed_by = $5,
					    reviewed_at = now(),
					    updated_at = now()
					WHERE target_pack_id = $1 AND submitter_id = $6 AND status = 'approved'
				`, *packID, note, pKind, pDays, handlerUserID, *effAuthorID)
				_, _ = tx.Exec(ctx, `DELETE FROM livery_packs WHERE id = $1`, *packID)
				_ = model.SyncCanonicalRealEraTitlesTx(ctx, tx, delCat, delYear, "", delGPID)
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
	service.ScheduleLiveryAuditNotify(pool)

	return http.StatusOK, "", gin.H{
		"status":       status,
		"penalty_kind": pKind,
		"penalty_days": pDays,
	}
}
