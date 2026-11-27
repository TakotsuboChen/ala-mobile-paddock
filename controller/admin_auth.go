package controller

import (
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/middleware"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultPaddockSVGLogo = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" fill="none">
  <rect width="64" height="64" rx="14" fill="#18181b"/>
  <path d="M14 44L26 20h12l-6 12h12L30 44H14z" fill="#f97316"/>
  <circle cx="47" cy="21" r="5" fill="#fb923c"/>
</svg>`

// ApiStatus handles GET /api/status (public NewAPI site status endpoint).
func ApiStatus(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		cfgs, _ := model.GetConfigs(ctx, pool, []string{"site_title", "site_logo"})
		title := strings.TrimSpace(cfgs["site_title"])
		if title == "" {
			title = "围场"
		}
		logoURL := "/api/public/logo"
		if strings.TrimSpace(cfgs["site_logo"]) != "" {
			// Cache-bust logo URL cleanly using sha256 short prefix.
			logoURL = "/api/public/logo?v=" + common.SHA256HexString(cfgs["site_logo"])[:8]
		}
		common.ApiSuccess(c, gin.H{
			"system_name":                      title,
			"logo":                             logoURL,
			"version":                          constant.Version,
			"password_login_enabled":           true,
			"password_register_enabled":        false,
			"password_login_encryption_enabled": false,
			"footer_html":                      "",
			"tracks":                           constant.TrackNames,
			"versions":                         constant.KnownVersions,
		})
	}
}

// ApiPublicLogo serves configs["site_logo"] whether stored as data URI, SVG, raw base64, or fallback SVG.
func ApiPublicLogo(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, _ := model.GetConfig(c.Request.Context(), pool, "site_logo")
		raw = strings.TrimSpace(raw)
		c.Header("Cache-Control", "public, max-age=300")
		if raw == "" {
			c.Data(http.StatusOK, "image/svg+xml; charset=utf-8", []byte(defaultPaddockSVGLogo))
			return
		}
		if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
			c.Redirect(http.StatusFound, raw)
			return
		}
		if strings.HasPrefix(raw, "<svg") {
			c.Data(http.StatusOK, "image/svg+xml; charset=utf-8", []byte(raw))
			return
		}
		if strings.HasPrefix(raw, "data:") {
			meta, b64, ok := strings.Cut(strings.TrimPrefix(raw, "data:"), ",")
			if ok {
				mimeType := strings.Split(meta, ";")[0]
				if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
					if mimeType == "" {
						mimeType = http.DetectContentType(decoded)
					}
					c.Data(http.StatusOK, mimeType, decoded)
					return
				}
			}
		}
		if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil && len(decoded) > 0 {
			c.Data(http.StatusOK, http.DetectContentType(decoded), decoded)
			return
		}
		c.Data(http.StatusOK, "image/svg+xml; charset=utf-8", []byte(defaultPaddockSVGLogo))
	}
}

// ApiPublicOverview provides live Paddock highlights + leaderboard preview on the public landing page.
func ApiPublicOverview(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		var driversCount, lapsCount, activeTracks int64
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&driversCount)
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM laps`).Scan(&lapsCount)
		_ = pool.QueryRow(ctx, `SELECT COUNT(DISTINCT gp_index) FROM best_laps`).Scan(&activeTracks)

		rows, err := pool.Query(ctx, model.ScoredBestLapsCTE+`,
			agg AS (
				SELECT
					s.user_id,
					COALESCE(SUM(s.pts), 0)::bigint AS points,
					COUNT(*)::int AS best_count,
					COUNT(*) FILTER (WHERE s.is_zero_assist)::int AS zero_count
				FROM scored s GROUP BY s.user_id
			)
			SELECT u.id::text, u.reg_seq, u.username, u.avatar_key, u.avatar_version,
			       a.points, a.best_count, a.zero_count,
			       (a.best_count > 0 AND a.zero_count * 2 >= a.best_count) AS gold
			FROM agg a JOIN users u ON u.id = a.user_id
			ORDER BY a.points DESC, a.best_count DESC, a.zero_count DESC, u.reg_seq ASC
			LIMIT 10
		`, (*int32)(nil))

		type topRow struct {
			Rank      int    `json:"rank"`
			UserID    string `json:"user_id"`
			RegSeq    int64  `json:"reg_seq"`
			Username  string `json:"username"`
			AvatarURL string `json:"avatar_url"`
			Points    int64  `json:"points"`
			BestCount int    `json:"best_count"`
			ZeroCount int    `json:"zero_count"`
			Gold      bool   `json:"gold"`
		}
		topDrivers := make([]topRow, 0, 10)
		if err == nil {
			defer rows.Close()
			ossCfg, migrated, _ := service.LoadOSSConfig(ctx, pool)
			var ossBase string
			if ossCfg != nil && migrated {
				ossBase = ossCfg.EffectivePublicBase()
			}
			idx := 0
			for rows.Next() {
				idx++
				var uidStr, uname string
				var akey *string
				var regSeq, avatarVer, pts int64
				var bc, zc int
				var gold bool
				if err := rows.Scan(&uidStr, &regSeq, &uname, &akey, &avatarVer, &pts, &bc, &zc, &gold); err == nil {
					avatarURL := ""
					if akey != nil && *akey != "" {
						if ossBase != "" {
							avatarURL = ossBase + "/avatars/" + uidStr + "/" + formatInt64(avatarVer) + ".jpg"
						} else {
							avatarURL = "/v1/avatar/" + uidStr + "?v=" + formatInt64(avatarVer)
						}
					}
					topDrivers = append(topDrivers, topRow{
						Rank:      idx,
						UserID:    uidStr,
						RegSeq:    regSeq,
						Username:  uname,
						AvatarURL: avatarURL,
						Points:    pts,
						BestCount: bc,
						ZeroCount: zc,
						Gold:      gold,
					})
				}
			}
		}

		common.ApiSuccess(c, gin.H{
			"drivers_count": driversCount,
			"laps_count":    lapsCount,
			"active_tracks": activeTracks,
			"total_tracks":  constant.TrackCount,
			"version":       constant.Version,
			"top_drivers":   topDrivers,
		})
	}
}

// ApiAdminLogin handles POST /api/user/login cleanly verifying existing Postgres $argon2id$ admins.
func ApiAdminLogin(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}
		username := strings.TrimSpace(req.Username)
		if username == "" || req.Password == "" {
			common.ApiError(c, http.StatusBadRequest, "请输入用户名和密码")
			return
		}

		ctx := c.Request.Context()
		admin, err := model.GetAdminByUsername(ctx, pool, username)
		if err != nil {
			common.ApiError(c, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		ok, err := common.VerifyPassword(req.Password, admin.PassHash)
		if err != nil || !ok {
			common.ApiError(c, http.StatusUnauthorized, "用户名或密码错误")
			return
		}

		bundle, rawRefresh, err := service.CreateAdminSession(ctx, pool, admin, "password", c.ClientIP(), c.Request.UserAgent())
		if err != nil {
			common.SysError("auth", "CreateAdminSession failed for %s: %v", admin.Username, err)
			common.ApiError(c, http.StatusInternalServerError, "创建登录会话失败")
			return
		}

		service.WriteRefreshCookies(c, rawRefresh)
		model.WriteAppLog(pool, "info", "admin", "admin_login", admin.Username, "管理员登录控制台", map[string]any{
			"ip":  c.ClientIP(),
			"sid": bundle.Session.SID,
		})
		common.ApiSuccess(c, bundle)
	}
}

// ApiAdminRefresh handles POST /api/user/auth/refresh.
func ApiAdminRefresh(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		rawRefresh, err := c.Cookie(constant.AdminRefreshCookieName)
		if err != nil || strings.TrimSpace(rawRefresh) == "" {
			common.ApiError(c, http.StatusUnauthorized, "Missing refresh session")
			return
		}
		var req struct {
			ExpectedSID string `json:"expected_sid"`
		}
		_ = c.ShouldBindJSON(&req)

		bundle, nextRefresh, err := service.RefreshAdminSession(
			c.Request.Context(), pool, rawRefresh, req.ExpectedSID, c.ClientIP(), c.Request.UserAgent(),
		)
		if err != nil {
			service.ClearRefreshCookies(c)
			common.ApiError(c, http.StatusUnauthorized, err.Error())
			return
		}

		service.WriteRefreshCookies(c, nextRefresh)
		common.ApiSuccess(c, bundle)
	}
}

// ApiAdminLogout handles POST /api/user/auth/logout.
func ApiAdminLogout(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if rawRefresh, err := c.Cookie(constant.AdminRefreshCookieName); err == nil && rawRefresh != "" {
			if sid, _, ok := strings.Cut(rawRefresh, "."); ok && sid != "" {
				_, _ = pool.Exec(c.Request.Context(), `
					UPDATE admin_auth_sessions
					SET status = $2, revoked_at = $3, revoke_reason = 'logout'
					WHERE sid = $1 AND status = $4
				`, sid, constant.SessionStatusRevoked, time.Now().Unix(), constant.SessionStatusActive)
			}
		}
		service.ClearRefreshCookies(c)
		common.ApiSuccess(c, gin.H{"logged_out": true})
	}
}

// ApiAdminSelfGet handles GET /api/user/self.
func ApiAdminSelfGet() gin.HandlerFunc {
	return func(c *gin.Context) {
		v, _ := c.Get(middleware.CtxAdmin)
		admin, _ := v.(*model.Admin)
		if admin == nil {
			common.ApiError(c, http.StatusUnauthorized, "Unauthorized")
			return
		}
		common.ApiSuccess(c, service.AuthUserDTO{
			ID:          admin.ID.String(),
			Username:    admin.Username,
			DisplayName: admin.DisplayName,
			Role:        constant.AdminRoleSuperAdmin,
		})
	}
}

// ApiAdminSelfUpdate handles PUT /api/user/self (updates currently authenticated admin by ID, NOT hardcoded 'admin'!).
func ApiAdminSelfUpdate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		vAdmin, _ := c.Get(middleware.CtxAdmin)
		admin, _ := vAdmin.(*model.Admin)
		vSess, _ := c.Get(middleware.CtxAdminSession)
		sess, _ := vSess.(*model.AdminAuthSession)
		if admin == nil || sess == nil {
			common.ApiError(c, http.StatusUnauthorized, "Unauthorized")
			return
		}

		var req struct {
			Username        *string `json:"username"`
			DisplayName     *string `json:"display_name"`
			CurrentPassword *string `json:"current_password"`
			NewPassword     *string `json:"new_password"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数无效")
			return
		}

		ctx := c.Request.Context()
		newUsername := admin.Username
		if req.Username != nil {
			trimmed := strings.TrimSpace(*req.Username)
			if len(trimmed) < 2 || len(trimmed) > 32 {
				common.ApiError(c, http.StatusBadRequest, "管理员用户名长度需为 2~32 字符")
				return
			}
			newUsername = trimmed
		}
		newDisplayName := admin.DisplayName
		if req.DisplayName != nil {
			newDisplayName = strings.TrimSpace(*req.DisplayName)
		}

		newPassHash := admin.PassHash
		passwordChanged := false
		if req.NewPassword != nil && *req.NewPassword != "" {
			if req.CurrentPassword == nil || *req.CurrentPassword == "" {
				common.ApiError(c, http.StatusBadRequest, "修改密码必须验证当前密码")
				return
			}
			ok, _ := common.VerifyPassword(*req.CurrentPassword, admin.PassHash)
			if !ok {
				common.ApiError(c, http.StatusBadRequest, "当前密码不正确")
				return
			}
			if len(*req.NewPassword) < 6 {
				common.ApiError(c, http.StatusBadRequest, "新密码至少需要 6 个字符")
				return
			}
			hashed, err := common.HashPassword(*req.NewPassword)
			if err != nil {
				common.ApiError(c, http.StatusInternalServerError, "密码加密失败")
				return
			}
			newPassHash = hashed
			passwordChanged = true
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var updatedAuthVer int64
		if passwordChanged {
			err = tx.QueryRow(ctx, `
				UPDATE admins
				SET username = $2, display_name = $3, pass_hash = $4, auth_version = auth_version + 1, updated_at = now()
				WHERE id = $1
				RETURNING auth_version
			`, admin.ID, newUsername, newDisplayName, newPassHash).Scan(&updatedAuthVer)
		} else {
			err = tx.QueryRow(ctx, `
				UPDATE admins
				SET username = $2, display_name = $3, updated_at = now()
				WHERE id = $1
				RETURNING auth_version
			`, admin.ID, newUsername, newDisplayName).Scan(&updatedAuthVer)
		}
		if err != nil {
			common.ApiError(c, http.StatusConflict, "用户名已存在或更新失败")
			return
		}

		if passwordChanged {
			// Keep current session alive seamlessly while invalidating other older sessions.
			_, _ = tx.Exec(ctx, `
				UPDATE admin_auth_sessions SET admin_auth_version = $2 WHERE sid = $1
			`, sess.SID, updatedAuthVer)
			_, _ = tx.Exec(ctx, `
				UPDATE admin_auth_sessions
				SET status = $2, revoked_at = $3, revoke_reason = 'password_changed'
				WHERE admin_id = $1 AND sid <> $4 AND status = $5
			`, admin.ID, constant.SessionStatusRevoked, time.Now().Unix(), sess.SID, constant.SessionStatusActive)
			_ = model.WriteAppLogTx(ctx, tx, "info", "admin", "change_admin_password", newUsername, "修改管理员密码", map[string]any{"admin_id": admin.ID.String()})
		}
		if newUsername != admin.Username {
			_ = model.WriteAppLogTx(ctx, tx, "info", "admin", "change_admin_username", newUsername,
				"修改管理员用户名："+admin.Username+" -> "+newUsername,
				map[string]any{"old": admin.Username, "new": newUsername})
		}

		if err := tx.Commit(ctx); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存失败")
			return
		}

		admin.Username = newUsername
		admin.DisplayName = newDisplayName
		admin.AuthVersion = updatedAuthVer
		sess.AdminAuthVersion = updatedAuthVer

		bundle, err := service.BuildAuthBundleForSession(admin, sess)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "签发会话失败")
			return
		}
		common.ApiSuccess(c, bundle)
	}
}

// ApiAdminSessionsList handles GET /api/user/sessions.
func ApiAdminSessionsList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		vAdmin, _ := c.Get(middleware.CtxAdmin)
		admin, _ := vAdmin.(*model.Admin)
		vSess, _ := c.Get(middleware.CtxAdminSession)
		curSess, _ := vSess.(*model.AdminAuthSession)

		list, err := model.ListActiveAdminSessions(c.Request.Context(), pool, admin.ID)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取会话列表失败")
			return
		}
		out := make([]service.LoginSessionDTO, 0, len(list))
		for _, s := range list {
			out = append(out, service.LoginSessionDTO{
				SID:          s.SID,
				Version:      s.SessionVersion,
				LoginMethod:  s.LoginMethod,
				IP:           s.IP,
				UserAgent:    s.UserAgent,
				CreatedAt:    s.CreatedAt,
				LastActiveAt: s.LastActiveAt,
				ExpiresAt:    s.ExpiresAt,
				Current:      curSess != nil && s.SID == curSess.SID,
			})
		}
		common.ApiSuccess(c, out)
	}
}

// ApiAdminSessionRevoke handles DELETE /api/user/sessions/:sid.
func ApiAdminSessionRevoke(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		vAdmin, _ := c.Get(middleware.CtxAdmin)
		admin, _ := vAdmin.(*model.Admin)
		sid := c.Param("sid")
		if err := model.RevokeAdminAuthSession(c.Request.Context(), pool, admin.ID, sid, "manual_revoke"); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "撤销会话失败")
			return
		}
		common.ApiSuccess(c, gin.H{"revoked": sid})
	}
}

// ApiAdminSessionsRevokeOthers handles POST /api/user/sessions/revoke-others.
func ApiAdminSessionsRevokeOthers(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		vAdmin, _ := c.Get(middleware.CtxAdmin)
		admin, _ := vAdmin.(*model.Admin)
		vSess, _ := c.Get(middleware.CtxAdminSession)
		curSess, _ := vSess.(*model.AdminAuthSession)
		if curSess == nil {
			common.ApiError(c, http.StatusUnauthorized, "Unauthorized")
			return
		}
		cnt, err := model.RevokeOtherAdminSessions(c.Request.Context(), pool, admin.ID, curSess.SID, "revoke_others")
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "操作失败")
			return
		}
		common.ApiSuccess(c, gin.H{"revoked_count": cnt})
	}
}
