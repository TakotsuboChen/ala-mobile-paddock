package controller

import (
	"fmt"
	"net/http"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/middleware"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MobileAccountGet handles GET /v1/me/account.
func MobileAccountGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid := middleware.MustMobileUID(c)
		ctx := c.Request.Context()

		var avatarAt, userAt, hiddenAt *time.Time
		if err := pool.QueryRow(ctx, `
			SELECT avatar_updated_at, username_updated_at, hidden_missing_at
			FROM users WHERE id = $1
		`, uid).Scan(&avatarAt, &userAt, &hiddenAt); err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}

		var hasCandidates bool
		_ = pool.QueryRow(ctx, fmt.Sprintf(`
			SELECT EXISTS (
				SELECT 1 FROM laps l
				WHERE l.user_id = $1
				  AND NOT EXISTS (SELECT 1 FROM hidden_missing_laps h WHERE h.lap_id = l.id)
				  AND %s
			)
		`, model.AssistMissingSQLExpr), uid).Scan(&hasCandidates)

		now := time.Now()
		c.JSON(http.StatusOK, gin.H{
			"avatar_cooldown_secs":   common.CooldownRemaining(avatarAt, constant.AccountCooldown, now),
			"username_cooldown_secs": common.CooldownRemaining(userAt, constant.AccountCooldown, now),
			"hidden_missing":         hiddenAt != nil,
			"has_hidden_candidates":  hasCandidates,
		})
	}
}

// MobileUsernameUpdate handles PUT /v1/me/username.
func MobileUsernameUpdate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid := middleware.MustMobileUID(c)
		var req struct {
			Username string `json:"username"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		newName, msg := ValidateDriverUsername(req.Username)
		if msg != "" {
			common.MobileError(c, http.StatusBadRequest, msg)
			return
		}

		ctx := c.Request.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var oldName string
		var updatedAt *time.Time
		if err := tx.QueryRow(ctx, `
			SELECT username, username_updated_at
			FROM users WHERE id = $1 FOR UPDATE
		`, uid).Scan(&oldName, &updatedAt); err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		if oldName == newName {
			common.MobileError(c, http.StatusBadRequest, "新用户名与当前相同")
			return
		}
		if rem := common.CooldownRemaining(updatedAt, constant.AccountCooldown, time.Now()); rem > 0 {
			common.MobileError(c, http.StatusTooManyRequests, common.FormatCooldownMessage("修改用户名", rem))
			return
		}

		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE username = $1 AND id <> $2)`, newName, uid).Scan(&taken); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查重失败")
			return
		}
		if taken {
			common.MobileError(c, http.StatusConflict, "用户名已被占用")
			return
		}

		if _, err := tx.Exec(ctx, `
			UPDATE users SET username = $2, username_updated_at = now() WHERE id = $1
		`, uid, newName); err != nil {
			common.MobileError(c, http.StatusConflict, "更新用户名失败")
			return
		}
		_ = model.WriteAppLogTx(ctx, tx, "info", "account", "rename_self", newName,
			fmt.Sprintf("车手自行改名：%s -> %s", oldName, newName),
			map[string]any{"user_id": uid.String(), "old": oldName, "new": newName})

		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交事务失败")
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"username":      newName,
			"cooldown_secs": int64(constant.AccountCooldown.Seconds()),
		})
	}
}

// MobileHideMissing handles POST /v1/me/hide-missing.
func MobileHideMissing(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid := middleware.MustMobileUID(c)
		ctx := c.Request.Context()

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var username string
		var hiddenAt *time.Time
		if err := tx.QueryRow(ctx, `
			SELECT username, hidden_missing_at
			FROM users WHERE id = $1 FOR UPDATE
		`, uid).Scan(&username, &hiddenAt); err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		if hiddenAt != nil {
			common.MobileError(c, http.StatusConflict, "已经执行过屏蔽操作")
			return
		}

		// Persist persistent auto-hide switch FIRST before recalculation so recalc excludes all missing laps consistently.
		if _, err := tx.Exec(ctx, `UPDATE users SET hidden_missing_at = now() WHERE id = $1`, uid); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "写入屏蔽标记失败")
			return
		}

		rows, err := tx.Query(ctx, fmt.Sprintf(`
			INSERT INTO hidden_missing_laps (user_id, lap_id)
			SELECT l.user_id, l.id
			FROM laps l
			WHERE l.user_id = $1 AND %s
			ON CONFLICT DO NOTHING
			RETURNING lap_id
		`, model.AssistMissingSQLExpr), uid)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "写入屏蔽记录失败")
			return
		}
		var hiddenCount int64
		for rows.Next() {
			hiddenCount++
		}
		rows.Close()

		// Collect all (gp_index, version_code) dimensions touched by this user's laps and rebuild best_laps & records.
		dimRows, err := tx.Query(ctx, `
			SELECT DISTINCT gp_index, version_code FROM laps WHERE user_id = $1
		`, uid)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "读取维度失败")
			return
		}
		var dims []model.Dim
		for dimRows.Next() {
			var d model.Dim
			if err := dimRows.Scan(&d.GPIndex, &d.VersionCode); err == nil {
				dims = append(dims, d)
			}
		}
		dimRows.Close()

		if err := model.RecalcDimsTx(ctx, tx, dims); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "重算榜单失败")
			return
		}

		_ = model.WriteAppLogTx(ctx, tx, "info", "account", "hide_missing", username,
			fmt.Sprintf("车手开启缺失配置屏蔽，共处理 %d 条圈速", hiddenCount),
			map[string]any{"user_id": uid.String(), "hidden": hiddenCount, "dims": len(dims)})

		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交事务失败")
			return
		}

		c.JSON(http.StatusOK, gin.H{"hidden": hiddenCount})
	}
}
