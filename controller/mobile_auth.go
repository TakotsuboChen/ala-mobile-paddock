package controller

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/middleware"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ValidateDriverUsername checks Paddock mobile username rules cleanly.
func ValidateDriverUsername(raw string) (string, string) {
	name := strings.TrimSpace(raw)
	runeCount := len([]rune(name))
	if runeCount < 1 || runeCount > constant.MaxUsernameLen {
		return "", "用户名长度需为 1 到 24 个字符"
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", "用户名不能包含控制字符"
		}
	}
	return name, ""
}

// ValidateDriverPassword checks password bounds cleanly.
func ValidateDriverPassword(pw string) string {
	if len(pw) < constant.MinPasswordLen || len(pw) > constant.MaxPasswordLen {
		return "密码长度需在 6 到 128 个字符之间"
	}
	return ""
}

// MobileHealth handles GET /v1/health.
func MobileHealth() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"status":  "ok",
			"version": constant.Version,
		})
	}
}

// MobileRegisterRequest handles POST /v1/auth/register-request.
func MobileRegisterRequest(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		username, msg := ValidateDriverUsername(req.Username)
		if msg != "" {
			common.MobileError(c, http.StatusBadRequest, msg)
			return
		}
		if msg := ValidateDriverPassword(req.Password); msg != "" {
			common.MobileError(c, http.StatusBadRequest, msg)
			return
		}

		ctx := c.Request.Context()
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE username = $1)`, username).Scan(&exists); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "数据库查询失败")
			return
		}
		if exists {
			common.MobileError(c, http.StatusConflict, "用户名已被注册")
			return
		}

		// Idempotent recovery: if active pending_reg exists for username, return same code when password matches.
		var pendingCode, pendingHash string
		err := pool.QueryRow(ctx, `
			SELECT reg_code, pass_hash
			FROM pending_regs
			WHERE username = $1 AND status = 'pending' AND expires_at > now()
			LIMIT 1
		`, username).Scan(&pendingCode, &pendingHash)
		if err == nil {
			ok, _ := common.VerifyPassword(req.Password, pendingHash)
			if !ok {
				common.MobileError(c, http.StatusConflict, "该用户名已有在途注册申请且密码不一致")
				return
			}
			c.JSON(http.StatusOK, gin.H{
				"reg_code":     pendingCode,
				"message_hint": "申请围场通行证#" + pendingCode,
			})
			return
		} else if !errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusInternalServerError, "数据库查询失败")
			return
		}

		// Clean expired pending applications for this username and insert fresh one.
		_, _ = pool.Exec(ctx, `DELETE FROM pending_regs WHERE username = $1 AND expires_at <= now()`, username)

		code, err := common.GenerateCode(8)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "生成校验码失败")
			return
		}
		passHash, err := common.HashPassword(req.Password)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "密码处理失败")
			return
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO pending_regs (reg_code, username, status, expires_at, pass_hash)
			VALUES ($1, $2, 'pending', $3, $4)
		`, code, username, time.Now().Add(constant.RegCodeDuration), passHash); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "创建注册申请失败")
			return
		}

		model.WriteAppLog(pool, "info", "auth", "register_request", username, "发起围场通行证申请", map[string]any{"reg_code": code})
		c.JSON(http.StatusOK, gin.H{
			"reg_code":     code,
			"message_hint": "申请围场通行证#" + code,
		})
	}
}

// MobileLogin handles POST /v1/auth/login.
func MobileLogin(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		username := strings.TrimSpace(req.Username)
		if username == "" || req.Password == "" {
			common.MobileError(c, http.StatusUnauthorized, "用户名或密码错误")
			return
		}

		ctx := c.Request.Context()
		var uidStr, passHash, banReason string
		var regSeq int64
		var avatarKey *string
		var paddockBanned bool
		err := pool.QueryRow(ctx, `
			SELECT id::text, pass_hash, reg_seq, avatar_key, paddock_banned, livery_ban_reason
			FROM users
			WHERE username = $1
		`, username).Scan(&uidStr, &passHash, &regSeq, &avatarKey, &paddockBanned, &banReason)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		ok, err := common.VerifyPassword(req.Password, passHash)
		if err != nil || !ok {
			common.MobileError(c, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		if paddockBanned {
			msg := "账号已被全站封禁"
			if strings.TrimSpace(banReason) != "" {
				msg += "：" + strings.TrimSpace(banReason)
			}
			common.MobileError(c, http.StatusForbidden, msg)
			return
		}

		tok, err := common.GenerateToken(48)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "签发凭据失败")
			return
		}
		tokHash := common.SHA256HexString(tok)
		if _, err := pool.Exec(ctx, `
			INSERT INTO sessions (token_hash, user_id, expires_at)
			VALUES ($1, $2::uuid, $3)
		`, tokHash, uidStr, time.Now().Add(constant.SessionDuration)); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "创建会话失败")
			return
		}

		model.WriteAppLog(pool, "info", "auth", "user_login", username, "车手登录成功", map[string]any{"user_id": uidStr, "reg_seq": regSeq})
		c.JSON(http.StatusOK, gin.H{
			"token":      tok,
			"user_id":    uidStr,
			"username":   username,
			"reg_seq":    regSeq,
			"has_avatar": avatarKey != nil && *avatarKey != "",
		})
	}
}

// MobileResetByCode handles POST /v1/auth/reset-by-code.
func MobileResetByCode(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			ResetCode   string `json:"reset_code"`
			NewPassword string `json:"new_password"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		code := strings.ToUpper(strings.TrimSpace(req.ResetCode))
		if code == "" {
			common.MobileError(c, http.StatusBadRequest, "请输入重置码")
			return
		}
		if msg := ValidateDriverPassword(req.NewPassword); msg != "" {
			common.MobileError(c, http.StatusBadRequest, msg)
			return
		}

		newHash, err := common.HashPassword(req.NewPassword)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "密码加密失败")
			return
		}

		ctx := c.Request.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var uidStr string
		err = tx.QueryRow(ctx, `
			DELETE FROM reset_codes
			WHERE code = $1 AND expires_at > now()
			RETURNING user_id::text
		`, code).Scan(&uidStr)
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusNotFound, "重置码无效或已过期")
			return
		}
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "数据库错误")
			return
		}

		var username string
		if err := tx.QueryRow(ctx, `
			UPDATE users SET pass_hash = $2 WHERE id = $1::uuid RETURNING username
		`, uidStr, newHash).Scan(&username); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "重置密码失败")
			return
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1::uuid`, uidStr); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "清理会话失败")
			return
		}
		_ = model.WriteAppLogTx(ctx, tx, "info", "auth", "user_reset_password", username, "车手通过重置码修改密码并注销所有会话", map[string]any{"user_id": uidStr})
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交事务失败")
			return
		}

		c.Status(http.StatusNoContent)
	}
}

// MobileMe handles GET /v1/me (Bearer).
func MobileMe(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid := middleware.MustMobileUID(c)
		ctx := c.Request.Context()

		var username, banReason string
		var regSeq, avatarVer int64
		var avatarKey *string
		var isMod, liveryBanned, paddockBanned bool
		var banUntil *time.Time
		err := pool.QueryRow(ctx, `
			SELECT username, reg_seq, avatar_key, avatar_version,
			       is_livery_moderator, livery_ban_until, livery_banned, paddock_banned, livery_ban_reason
			FROM users WHERE id = $1
		`, uid).Scan(&username, &regSeq, &avatarKey, &avatarVer, &isMod, &banUntil, &liveryBanned, &paddockBanned, &banReason)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "账号不存在")
			return
		}

		var totalPoints int64
		var verNull *int32
		_ = pool.QueryRow(ctx, model.ScoredBestLapsCTE+`
			SELECT COALESCE(SUM(pts), 0)::bigint FROM scored WHERE user_id = $2
		`, verNull, uid).Scan(&totalPoints)

		banStatus, remSec, banMsg := model.FormatCooldownSummary(paddockBanned, liveryBanned, banUntil, banReason, time.Now())
		effectiveMod := isMod && banStatus == "active"
		modPendingSubs, modPendingFeedbacks := 0, 0
		activeClaimedSubID := ""
		var activeClaimExpiresAtMs int64
		if effectiveMod {
			releaseExpiredClaims(ctx, pool)
			_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM livery_submissions WHERE status = 'pending'`).Scan(&modPendingSubs)
			_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM livery_feedbacks WHERE status = 'pending'`).Scan(&modPendingFeedbacks)
			var cExp *time.Time
			_ = pool.QueryRow(ctx, `
				SELECT id::text, claim_expires_at
				FROM livery_submissions
				WHERE status = 'claimed' AND claimed_by = $1 AND claim_expires_at > now()
				ORDER BY updated_at DESC
				LIMIT 1
			`, uid).Scan(&activeClaimedSubID, &cExp)
			if cExp != nil {
				activeClaimExpiresAtMs = cExp.UnixMilli()
			}
		}
		avatarURL := service.AvatarPublicURL(ctx, pool, uid, avatarKey, avatarVer)
		c.JSON(http.StatusOK, gin.H{
			"user_id":                     uid.String(),
			"username":                    username,
			"reg_seq":                     regSeq,
			"has_avatar":                  avatarKey != nil && *avatarKey != "",
			"avatar_url":                  avatarURL,
			"total_points":                totalPoints,
			"is_livery_moderator":         effectiveMod,
			"mod_pending_submissions":     modPendingSubs,
			"mod_pending_feedbacks":       modPendingFeedbacks,
			"mod_pending_count":           modPendingSubs + modPendingFeedbacks,
			"active_claimed_submission_id": activeClaimedSubID,
			"active_claim_expires_at_ms":  activeClaimExpiresAtMs,
			"livery_ban_status":           banStatus,
			"livery_ban_rem_sec":          remSec,
			"livery_ban_message":          banMsg,
		})
	}
}
