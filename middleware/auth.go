package middleware

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	CtxAdmin        = "admin"
	CtxAdminSession = "admin_session"
	CtxMobileUID    = "mobile_user_id"
	CtxMobileName   = "mobile_username"
	CtxMobileRegSeq = "mobile_reg_seq"
)

// MobileBearerAuth authenticates mobile module requests via 90-day sliding Bearer token.
func MobileBearerAuth(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw := strings.TrimSpace(c.GetHeader("Authorization"))
		token, ok := strings.CutPrefix(raw, "Bearer ")
		if !ok || token == "" {
			common.MobileError(c, http.StatusUnauthorized, "未登录或缺少凭据")
			c.Abort()
			return
		}
		token = strings.TrimSpace(token)
		tokenHash := common.SHA256HexString(token)

		var uid uuid.UUID
		var username string
		var regSeq int64
		var paddockBanned bool
		var banReason string
		err := pool.QueryRow(c.Request.Context(), `
			SELECT u.id, u.username, u.reg_seq, u.paddock_banned, u.livery_ban_reason
			FROM sessions s
			JOIN users u ON u.id = s.user_id
			WHERE s.token_hash = $1 AND s.expires_at > now()
		`, tokenHash).Scan(&uid, &username, &regSeq, &paddockBanned, &banReason)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "登录已过期，请重新登录")
			c.Abort()
			return
		}
		if paddockBanned {
			msg := "账号已被全站封禁"
			if strings.TrimSpace(banReason) != "" {
				msg += "：" + strings.TrimSpace(banReason)
			}
			common.MobileError(c, http.StatusForbidden, msg)
			c.Abort()
			return
		}

		// Sliding refresh asynchronously so requests stay fast.
		go func(h string) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _ = pool.Exec(ctx, `
				UPDATE sessions SET expires_at = $2 WHERE token_hash = $1
			`, h, time.Now().Add(constant.SessionDuration))
		}(tokenHash)

		c.Set(CtxMobileUID, uid)
		c.Set(CtxMobileName, username)
		c.Set(CtxMobileRegSeq, regSeq)
		c.Next()
	}
}

// AdminAuth authenticates web admin console endpoints via JWT Bearer token backed by admin_auth_sessions.
func AdminAuth(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw := strings.TrimSpace(c.GetHeader("Authorization"))
		token, ok := strings.CutPrefix(raw, "Bearer ")
		if !ok || token == "" {
			common.ApiError(c, http.StatusUnauthorized, "Unauthorized")
			c.Abort()
			return
		}
		admin, sess, err := service.ParseAndValidateAccessToken(c.Request.Context(), pool, strings.TrimSpace(token))
		if err != nil {
			common.ApiError(c, http.StatusUnauthorized, "Unauthorized")
			c.Abort()
			return
		}
		c.Set(CtxAdmin, admin)
		c.Set(CtxAdminSession, sess)
		c.Next()
	}
}

// MustMobileUID extracts authenticated mobile driver UUID from Gin context.
func MustMobileUID(c *gin.Context) uuid.UUID {
	v, _ := c.Get(CtxMobileUID)
	u, _ := v.(uuid.UUID)
	return u
}
