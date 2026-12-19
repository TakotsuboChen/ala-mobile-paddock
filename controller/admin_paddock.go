package controller

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/middleware"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var processStartTime = time.Now()

func currentAdminUsername(c *gin.Context) string {
	v, _ := c.Get(middleware.CtxAdmin)
	if a, ok := v.(*model.Admin); ok && a != nil {
		return a.Username
	}
	return "admin"
}

func formatInt64(v int64) string {
	return strconv.FormatInt(v, 10)
}

// ApiDashboardOverview handles GET /api/dashboard/overview.
func ApiDashboardOverview(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()

		var totalUsers, totalLaps, totalBestLaps, todayLaps, activeDrivers7d, zeroAssistBest int64
		var latestVer *int32
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&totalUsers)
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM laps`).Scan(&totalLaps)
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_laps`).Scan(&totalBestLaps)
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM best_laps WHERE pedal_linear AND tc_off AND abs_off`).Scan(&zeroAssistBest)
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM laps WHERE created_at >= (date_trunc('day', now() AT TIME ZONE 'Asia/Shanghai') AT TIME ZONE 'Asia/Shanghai')`).Scan(&todayLaps)
		_ = pool.QueryRow(ctx, `SELECT COUNT(DISTINCT user_id) FROM laps WHERE created_at >= now() - interval '7 days'`).Scan(&activeDrivers7d)
		_ = pool.QueryRow(ctx, `SELECT MAX(version_code) FROM best_laps`).Scan(&latestVer)

		// Daily laps last 30 days (Beijing dates).
		type dailyPoint struct {
			Date    string `json:"date"`
			Laps    int64  `json:"laps"`
			Drivers int64  `json:"drivers"`
		}
		dailyRows, err := pool.Query(ctx, `
			WITH days AS (
				SELECT generate_series(
					(now() AT TIME ZONE 'Asia/Shanghai')::date - interval '29 days',
					(now() AT TIME ZONE 'Asia/Shanghai')::date,
					interval '1 day'
				)::date AS d
			)
			SELECT
				to_char(days.d, 'YYYY-MM-DD') AS ds,
				COALESCE(COUNT(l.id), 0)::bigint AS laps,
				COALESCE(COUNT(DISTINCT l.user_id), 0)::bigint AS drivers
			FROM days
			LEFT JOIN laps l ON (l.created_at AT TIME ZONE 'Asia/Shanghai')::date = days.d
			GROUP BY days.d
			ORDER BY days.d ASC
		`)
		daily := make([]dailyPoint, 0, 30)
		if err == nil {
			defer dailyRows.Close()
			for dailyRows.Next() {
				var p dailyPoint
				if err := dailyRows.Scan(&p.Date, &p.Laps, &p.Drivers); err == nil {
					daily = append(daily, p)
				}
			}
		}

		// Track activity breakdown.
		type trackStat struct {
			GPIndex   int16  `json:"gp_index"`
			TrackName string `json:"track_name"`
			Laps      int64  `json:"laps"`
			BestCount int64  `json:"best_count"`
		}
		trackRows, err := pool.Query(ctx, `
			SELECT gp_index, COUNT(*)::bigint
			FROM laps
			GROUP BY gp_index
			ORDER BY gp_index ASC
		`)
		lapByTrack := map[int16]int64{}
		if err == nil {
			defer trackRows.Close()
			for trackRows.Next() {
				var gp int16
				var cnt int64
				if err := trackRows.Scan(&gp, &cnt); err == nil {
					lapByTrack[gp] = cnt
				}
			}
		}
		bestRows, err := pool.Query(ctx, `
			SELECT gp_index, COUNT(DISTINCT user_id)::bigint
			FROM best_laps GROUP BY gp_index
		`)
		bestByTrack := map[int16]int64{}
		if err == nil {
			defer bestRows.Close()
			for bestRows.Next() {
				var gp int16
				var cnt int64
				if err := bestRows.Scan(&gp, &cnt); err == nil {
					bestByTrack[gp] = cnt
				}
			}
		}
		tracks := make([]trackStat, constant.TrackCount)
		for i := 0; i < constant.TrackCount; i++ {
			gp := int16(i)
			tracks[i] = trackStat{
				GPIndex:   gp,
				TrackName: constant.TrackName(i),
				Laps:      lapByTrack[gp],
				BestCount: bestByTrack[gp],
			}
		}

		// Version distribution.
		type versionStat struct {
			VersionCode int32  `json:"version_code"`
			VersionName string `json:"version_name"`
			Count       int64  `json:"count"`
		}
		verRows, err := pool.Query(ctx, `
			SELECT version_code, COUNT(*)::bigint FROM laps GROUP BY version_code ORDER BY version_code DESC
		`)
		versions := []versionStat{}
		if err == nil {
			defer verRows.Close()
			for verRows.Next() {
				var vc int32
				var cnt int64
				if err := verRows.Scan(&vc, &cnt); err == nil {
					vn := constant.VersionDisplay(vc)
					if vn == "" {
						vn = strconv.Itoa(int(vc))
					}
					versions = append(versions, versionStat{VersionCode: vc, VersionName: vn, Count: cnt})
				}
			}
		}

		// Recent records held (alltime).
		type recItem struct {
			GPIndex    int16  `json:"gp_index"`
			TrackName  string `json:"track_name"`
			LapDisplay string `json:"lap_display"`
			Username   string `json:"username"`
			UpdatedAt  string `json:"updated_at"`
		}
		recRows, err := pool.Query(ctx, `
			SELECT r.gp_index, r.lap_ms, COALESCE(u.username, '已注销'), r.updated_at
			FROM records r
			LEFT JOIN users u ON u.id = r.user_id
			WHERE r.kind = 'alltime'
			ORDER BY r.updated_at DESC
			LIMIT 8
		`)
		recentRecs := []recItem{}
		if err == nil {
			defer recRows.Close()
			for recRows.Next() {
				var gp int16
				var ms int32
				var un string
				var upd time.Time
				if err := recRows.Scan(&gp, &ms, &un, &upd); err == nil {
					recentRecs = append(recentRecs, recItem{
						GPIndex:    gp,
						TrackName:  constant.TrackName(int(gp)),
						LapDisplay: common.FormatLapMs(ms),
						Username:   un,
						UpdatedAt:  common.FormatBeijing(upd),
					})
				}
			}
		}

		common.ApiSuccess(c, gin.H{
			"total_users":       totalUsers,
			"total_laps":        totalLaps,
			"total_best_laps":   totalBestLaps,
			"zero_assist_best":  zeroAssistBest,
			"today_laps":        todayLaps,
			"active_drivers_7d": activeDrivers7d,
			"latest_version":    latestVer,
			"daily_laps":        daily,
			"track_stats":       tracks,
			"version_stats":     versions,
			"recent_records":    recentRecs,
		})
	}
}

// ApiAdminUsersList handles GET /api/paddock/users.
func ApiAdminUsersList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		q := strings.TrimSpace(c.Query("q"))
		limit, offset := parsePagination(c, 30, 100)

		var where string
		var args []any
		if q != "" {
			like := "%" + q + "%"
			where = `WHERE u.username ILIKE $1 OR CAST(u.reg_seq AS TEXT) = $2 OR COALESCE(u.member_openid,'') ILIKE $1 OR COALESCE(u.telegram_username,'') ILIKE $1 OR COALESCE(CAST(u.telegram_id AS TEXT),'') = $2`
			args = append(args, like, q)
		}

		var total int64
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM users u "+where, args...).Scan(&total); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询用户总数失败")
			return
		}

		queryArgs := append(args, limit, offset)
		limPos := len(args) + 1
		offPos := len(args) + 2
		rows, err := pool.Query(ctx, fmt.Sprintf(`
			SELECT
				u.id, u.reg_seq, u.username, u.member_openid, u.telegram_id, u.telegram_username,
				u.avatar_key, u.avatar_version, u.hidden_missing_at, u.created_at,
				u.is_livery_moderator, u.livery_ban_until, u.livery_banned, u.paddock_banned, u.livery_ban_reason,
				u.feedback_ban_until, u.feedback_banned, u.feedback_ban_reason,
				COALESCE((SELECT COUNT(*) FROM laps l WHERE l.user_id = u.id), 0)::int AS lap_count,
				COALESCE((SELECT COUNT(*) FROM best_laps b WHERE b.user_id = u.id), 0)::int AS best_count
			FROM users u
			%s
			ORDER BY u.reg_seq ASC
			LIMIT $%d OFFSET $%d
		`, where, limPos, offPos), queryArgs...)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询用户列表失败")
			return
		}
		defer rows.Close()

		ossCfg, migrated, _ := service.LoadOSSConfig(ctx, pool)
		var ossBase string
		if ossCfg != nil && migrated {
			ossBase = ossCfg.EffectivePublicBase()
		}

		type adminUserRow struct {
			ID                 string  `json:"id"`
			RegSeq             int64   `json:"reg_seq"`
			Username           string  `json:"username"`
			MemberOpenID       *string `json:"member_openid"`
			TelegramID         *int64  `json:"telegram_id"`
			TelegramUsername   *string `json:"telegram_username"`
			HasAvatar          bool    `json:"has_avatar"`
			AvatarURL          string  `json:"avatar_url"`
			HiddenMissing      bool    `json:"hidden_missing"`
			IsLiveryModerator  bool    `json:"is_livery_moderator"`
			LiveryBanStatus    string  `json:"livery_ban_status"`
			LiveryBanUntil     *string `json:"livery_ban_until"`
			LiveryBanned       bool    `json:"livery_banned"`
			PaddockBanned      bool    `json:"paddock_banned"`
			LiveryBanReason    string  `json:"livery_ban_reason"`
			FeedbackBanStatus  string  `json:"feedback_ban_status"`
			FeedbackBanUntil   *string `json:"feedback_ban_until"`
			FeedbackBanned     bool    `json:"feedback_banned"`
			FeedbackBanReason  string  `json:"feedback_ban_reason"`
			CreatedAt          string  `json:"created_at"`
			LapCount           int     `json:"lap_count"`
			BestCount          int     `json:"best_count"`
		}
		items := make([]adminUserRow, 0, limit)
		now := time.Now()
		for rows.Next() {
			var uid uuid.UUID
			var regSeq, avatarVer int64
			var uname, banReason, fbReason string
			var openid, tgUN, akey *string
			var tgID *int64
			var hiddenAt, banUntil, fbUntil *time.Time
			var isMod, livBanned, padBanned, fbBanned bool
			var createdAt time.Time
			var lapCnt, bestCnt int
			if err := rows.Scan(
				&uid, &regSeq, &uname, &openid, &tgID, &tgUN,
				&akey, &avatarVer, &hiddenAt, &createdAt,
				&isMod, &banUntil, &livBanned, &padBanned, &banReason,
				&fbUntil, &fbBanned, &fbReason,
				&lapCnt, &bestCnt,
			); err != nil {
				common.ApiError(c, http.StatusInternalServerError, "解析用户行失败")
				return
			}
			banStatus, _, _ := model.FormatCooldownSummary(padBanned, livBanned, banUntil, banReason, now)
			var banUntilStr *string
			if banUntil != nil {
				s := common.FormatBeijing(*banUntil)
				banUntilStr = &s
			}
			fbBanStatus, _, _ := model.FormatFeedbackBanSummary(padBanned, fbBanned, fbUntil, fbReason, now)
			var fbUntilStr *string
			if fbUntil != nil {
				s := common.FormatBeijing(*fbUntil)
				fbUntilStr = &s
			}
			items = append(items, adminUserRow{
				ID:                 uid.String(),
				RegSeq:             regSeq,
				Username:           uname,
				MemberOpenID:       openid,
				TelegramID:         tgID,
				TelegramUsername:   tgUN,
				HasAvatar:          akey != nil && *akey != "",
				AvatarURL:          model.AvatarURL(uid, akey, avatarVer, ossBase),
				HiddenMissing:      hiddenAt != nil,
				IsLiveryModerator:  isMod,
				LiveryBanStatus:    banStatus,
				LiveryBanUntil:     banUntilStr,
				LiveryBanned:       livBanned,
				PaddockBanned:      padBanned,
				LiveryBanReason:    banReason,
				FeedbackBanStatus:  fbBanStatus,
				FeedbackBanUntil:   fbUntilStr,
				FeedbackBanned:     fbBanned,
				FeedbackBanReason:  fbReason,
				CreatedAt:          common.FormatBeijing(createdAt),
				LapCount:           lapCnt,
				BestCount:          bestCnt,
			})
		}

		common.ApiSuccess(c, gin.H{
			"items": items,
			"total": total,
		})
	}
}

// ApiAdminUserRename handles PUT /api/paddock/users/:id/username.
func ApiAdminUserRename(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的用户 ID")
			return
		}
		var req struct {
			Username string `json:"username"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}
		newName, msg := ValidateDriverUsername(req.Username)
		if msg != "" {
			common.ApiError(c, http.StatusBadRequest, msg)
			return
		}
		ctx := c.Request.Context()
		var oldName string
		if err := pool.QueryRow(ctx, `SELECT username FROM users WHERE id = $1`, uid).Scan(&oldName); err != nil {
			common.ApiError(c, http.StatusNotFound, "用户不存在")
			return
		}
		if _, err := pool.Exec(ctx, `UPDATE users SET username = $2 WHERE id = $1`, uid, newName); err != nil {
			common.ApiError(c, http.StatusConflict, "用户名已被占用")
			return
		}
		model.WriteAppLog(pool, "info", "admin", "rename_user", currentAdminUsername(c),
			fmt.Sprintf("重命名用户：%s -> %s", oldName, newName),
			map[string]any{"user_id": uid.String(), "old": oldName, "new": newName})
		common.ApiSuccess(c, gin.H{"username": newName})
	}
}

// ApiAdminUserResetPassword handles POST /api/paddock/users/:id/reset-password.
func ApiAdminUserResetPassword(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的用户 ID")
			return
		}
		var req struct {
			NewPassword string `json:"new_password"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数格式错误")
			return
		}
		if msg := ValidateDriverPassword(req.NewPassword); msg != "" {
			common.ApiError(c, http.StatusBadRequest, msg)
			return
		}
		hash, err := common.HashPassword(req.NewPassword)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "密码加密失败")
			return
		}

		ctx := c.Request.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var uname string
		if err := tx.QueryRow(ctx, `UPDATE users SET pass_hash = $2 WHERE id = $1 RETURNING username`, uid, hash).Scan(&uname); err != nil {
			common.ApiError(c, http.StatusNotFound, "用户不存在")
			return
		}
		_, _ = tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, uid)
		_ = model.WriteAppLogTx(ctx, tx, "info", "admin", "reset_password", currentAdminUsername(c),
			fmt.Sprintf("重置用户 %s 密码", uname), map[string]any{"user_id": uid.String(), "username": uname})
		if err := tx.Commit(ctx); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存失败")
			return
		}
		common.ApiSuccessMessage(c, "密码已重置并清理原会话", nil)
	}
}

// ApiAdminUserGenerateResetCode handles POST /api/paddock/users/:id/reset-code.
func ApiAdminUserGenerateResetCode(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的用户 ID")
			return
		}
		ctx := c.Request.Context()
		var uname string
		if err := pool.QueryRow(ctx, `SELECT username FROM users WHERE id = $1`, uid).Scan(&uname); err != nil {
			common.ApiError(c, http.StatusNotFound, "用户不存在")
			return
		}
		code, err := common.GenerateCode(8)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "生成重置码失败")
			return
		}
		_, _ = pool.Exec(ctx, `DELETE FROM reset_codes WHERE user_id = $1`, uid)
		if _, err := pool.Exec(ctx, `
			INSERT INTO reset_codes (code, user_id, expires_at) VALUES ($1, $2, $3)
		`, code, uid, time.Now().Add(constant.ResetCodeDuration)); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "写入重置码失败")
			return
		}
		model.WriteAppLog(pool, "info", "admin", "issue_reset_code", currentAdminUsername(c),
			fmt.Sprintf("为用户 %s 生成一次性重置码", uname), map[string]any{"user_id": uid.String()})
		common.ApiSuccess(c, gin.H{"code": code, "expires_in_secs": int(constant.ResetCodeDuration.Seconds())})
	}
}

// ApiAdminUserDelete handles DELETE /api/paddock/users/:id and recalculates impacted dimensions.
func ApiAdminUserDelete(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的用户 ID")
			return
		}
		ctx := c.Request.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var uname string
		var regSeq int64
		if err := tx.QueryRow(ctx, `SELECT username, reg_seq FROM users WHERE id = $1 FOR UPDATE`, uid).Scan(&uname, &regSeq); err != nil {
			common.ApiError(c, http.StatusNotFound, "用户不存在")
			return
		}

		rows, _ := tx.Query(ctx, `SELECT DISTINCT gp_index, version_code FROM laps WHERE user_id = $1`, uid)
		var dims []model.Dim
		for rows.Next() {
			var d model.Dim
			if err := rows.Scan(&d.GPIndex, &d.VersionCode); err == nil {
				dims = append(dims, d)
			}
		}
		rows.Close()

		if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "删除用户失败")
			return
		}
		if err := model.RecalcDimsTx(ctx, tx, dims); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "重算榜单失败")
			return
		}
		_ = model.WriteAppLogTx(ctx, tx, "warn", "admin", "delete_user", currentAdminUsername(c),
			fmt.Sprintf("删除用户 #%d %s（影响 %d 个榜单维度）", regSeq, uname, len(dims)),
			map[string]any{"user_id": uid.String(), "username": uname, "reg_seq": regSeq})

		if err := tx.Commit(ctx); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "提交事务失败")
			return
		}
		common.ApiSuccessMessage(c, "已删除车手并重算相关榜单", nil)
	}
}

// ApiAdminLapsList handles GET /api/paddock/laps with multi-filter & pagination.
func ApiAdminLapsList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		q := strings.TrimSpace(c.Query("q"))
		gpFilter := parseOptionalInt16(c.Query("gp_index"))
		verFilter := parseOptionalInt32(c.Query("version"))
		bestOnly := c.Query("best") == "1" || c.Query("best") == "true"
		missingOnly := c.Query("missing_assist") == "1" || c.Query("missing_assist") == "true"
		limit, offset := parsePagination(c, 50, 100)

		var conds []string
		var args []any
		argPos := 1

		if q != "" {
			like := "%" + q + "%"
			conds = append(conds, fmt.Sprintf("(u.username ILIKE $%d OR CAST(u.reg_seq AS TEXT) = $%d)", argPos, argPos+1))
			args = append(args, like, q)
			argPos += 2
		}
		if gpFilter != nil {
			conds = append(conds, fmt.Sprintf("l.gp_index = $%d", argPos))
			args = append(args, *gpFilter)
			argPos++
		}
		if verFilter != nil {
			conds = append(conds, fmt.Sprintf("l.version_code = $%d", argPos))
			args = append(args, *verFilter)
			argPos++
		}
		if bestOnly {
			conds = append(conds, fmt.Sprintf("(b.lap_ms = l.lap_ms AND NOT %s)", model.AutoHiddenSQLExpr))
		}
		if missingOnly {
			conds = append(conds, `(l.pedal_mode IS NULL OR l.tc_mode IS NULL OR l.abs_mode IS NULL OR (l.tc_mode = 'custom' AND l.tc_strength IS NULL) OR (l.abs_mode = 'custom' AND l.abs_strength IS NULL))`)
		}

		whereSQL := ""
		if len(conds) > 0 {
			whereSQL = "WHERE " + strings.Join(conds, " AND ")
		}

		fromJoin := `
			FROM laps l
			JOIN users u ON u.id = l.user_id
			LEFT JOIN best_laps b ON b.user_id = l.user_id AND b.gp_index = l.gp_index AND b.version_code = l.version_code
		`
		var total int64
		if err := pool.QueryRow(ctx, "SELECT COUNT(*)::bigint "+fromJoin+whereSQL, args...).Scan(&total); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询成绩数量失败")
			return
		}

		queryArgs := append(args, limit, offset)
		rows, err := pool.Query(ctx, fmt.Sprintf(`
			SELECT
				l.id, l.user_id, u.reg_seq, u.username,
				l.gp_index, l.version_code, l.lap_ms,
				COALESCE((b.lap_ms IS NOT NULL AND l.lap_ms = b.lap_ms AND NOT %s), FALSE) AS is_best,
				%s AS is_hidden,
				l.pedal_mode, l.tc_mode, l.tc_strength, l.abs_mode, l.abs_strength,
				l.car_id, l.car_era,
				l.setup_front_wing_aero, l.setup_rear_wing_aero,
				l.setup_front_ride_height, l.setup_rear_ride_height,
				l.setup_brake_bias,
				l.setup_front_stiffness, l.setup_rear_stiffness,
				l.setup_front_rollbar, l.setup_rear_rollbar,
				l.setup_front_camber, l.setup_rear_camber,
				l.setup_front_toe, l.setup_rear_toe,
				l.created_at
			%s
			%s
			ORDER BY l.created_at DESC, l.id DESC
			LIMIT $%d OFFSET $%d
		`, model.AutoHiddenSQLExpr, model.AutoHiddenSQLExpr, fromJoin, whereSQL, argPos, argPos+1), queryArgs...)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询成绩列表失败")
			return
		}
		defer rows.Close()

		type adminLapRow struct {
			ID          string          `json:"id"`
			UserID      string          `json:"user_id"`
			RegSeq      int64           `json:"reg_seq"`
			Username    string          `json:"username"`
			GPIndex     int16           `json:"gp_index"`
			TrackName   string          `json:"track_name"`
			VersionCode int32           `json:"version_code"`
			VersionName string          `json:"version_name"`
			LapMs       int32           `json:"lap_ms"`
			LapDisplay  string          `json:"lap_display"`
			IsBest      bool            `json:"is_best"`
			Hidden      bool            `json:"hidden"`
			PedalMode   *string         `json:"pedal_mode"`
			TCMode      *string         `json:"tc_mode"`
			TCStrength  *string         `json:"tc_strength"`
			ABSMode     *string         `json:"abs_mode"`
			ABSStrength *string         `json:"abs_strength"`
			PedalLabel  string          `json:"pedal_label"`
			TCLabel     string          `json:"tc_label"`
			ABSLabel    string          `json:"abs_label"`
			ZeroAssist  bool            `json:"zero_assist"`
			CarID       *int16          `json:"car_id"`
			CarEra      *int16          `json:"car_era"`
			Setup       *model.CarSetup `json:"setup"`
			CreatedAt   string          `json:"created_at"`
		}
		items := make([]adminLapRow, 0, limit)
		for rows.Next() {
			var lid, uid uuid.UUID
			var regSeq int64
			var uname string
			var gp int16
			var vc, ms int32
			var isBest, hid bool
			var pm, tcm, tcs, absm, abss *string
			var cid, cera *int16
			var fw, rw, frh, rrh, bb, fs, rs, frb, rrb, fc, rc, ft, rt *float32
			var createdAt time.Time
			if err := rows.Scan(
				&lid, &uid, &regSeq, &uname, &gp, &vc, &ms, &isBest, &hid,
				&pm, &tcm, &tcs, &absm, &abss, &cid, &cera,
				&fw, &rw, &frh, &rrh, &bb, &fs, &rs, &frb, &rrb, &fc, &rc, &ft, &rt,
				&createdAt,
			); err != nil {
				common.ApiError(c, http.StatusInternalServerError, "解析成绩失败")
				return
			}
			var setupObj *model.CarSetup
			if fw != nil && rw != nil && frh != nil && rrh != nil && bb != nil &&
				fs != nil && rs != nil && frb != nil && rrb != nil &&
				fc != nil && rc != nil && ft != nil && rt != nil {
				setupObj = &model.CarSetup{
					FrontWingAero: *fw, RearWingAero: *rw,
					FrontRideHeight: *frh, RearRideHeight: *rrh,
					BrakeBias:      *bb,
					FrontStiffness: *fs, RearStiffness: *rs,
					FrontRollbar: *frb, RearRollbar: *rrb,
					FrontCamber: *fc, RearCamber: *rc,
					FrontToe: *ft, RearToe: *rt,
				}
			}
			ac := model.AssistConfig{PedalMode: pm, TCMode: tcm, TCStrength: tcs, ABSMode: absm, ABSStrength: abss}
			_, _, _, _, zero := ac.DerivedBooleans()
			items = append(items, adminLapRow{
				ID:          lid.String(),
				UserID:      uid.String(),
				RegSeq:      regSeq,
				Username:    uname,
				GPIndex:     gp,
				TrackName:   constant.TrackName(int(gp)),
				VersionCode: vc,
				VersionName: constant.VersionDisplay(vc),
				LapMs:       ms,
				LapDisplay:  common.FormatLapMs(ms),
				IsBest:      isBest,
				Hidden:      hid,
				PedalMode:   pm,
				TCMode:      tcm,
				TCStrength:  tcs,
				ABSMode:     absm,
				ABSStrength: abss,
				PedalLabel:  model.FormatPedalLabel(pm),
				TCLabel:     model.FormatAssistDimLabel(tcm, tcs),
				ABSLabel:    model.FormatAssistDimLabel(absm, abss),
				ZeroAssist:  zero,
				CarID:       cid,
				CarEra:      cera,
				Setup:       setupObj,
				CreatedAt:   common.FormatBeijingFull(createdAt),
			})
		}

		common.ApiSuccess(c, gin.H{
			"items": items,
			"total": total,
		})
	}
}

// ApiAdminLapCreate handles POST /api/paddock/laps (admin manual lap backfill).
func ApiAdminLapCreate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			UserID      string `json:"user_id"`
			GPIndex     int16  `json:"gp_index"`
			VersionCode int32  `json:"version_code"`
			LapMs       int32  `json:"lap_ms"`
			model.AssistConfig
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数无效")
			return
		}
		uid, err := uuid.Parse(req.UserID)
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的车手 ID")
			return
		}
		if req.GPIndex < 0 || req.GPIndex >= constant.TrackCount || req.VersionCode <= 0 || req.LapMs <= 0 {
			common.ApiError(c, http.StatusBadRequest, "赛道/版本/圈速参数无效")
			return
		}
		req.AssistConfig.Normalize()
		lapID, err := uuid.NewV7()
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "系统错误")
			return
		}

		ctx := c.Request.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var uname string
		if err := tx.QueryRow(ctx, `SELECT username FROM users WHERE id = $1`, uid).Scan(&uname); err != nil {
			common.ApiError(c, http.StatusNotFound, "车手不存在")
			return
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO laps (id, user_id, gp_index, version_code, lap_ms, pedal_mode, tc_mode, tc_strength, abs_mode, abs_strength)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		`, lapID, uid, req.GPIndex, req.VersionCode, req.LapMs,
			req.PedalMode, req.TCMode, req.TCStrength, req.ABSMode, req.ABSStrength); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "补录成绩失败")
			return
		}

		if err := model.RecalcDimsTx(ctx, tx, []model.Dim{{GPIndex: req.GPIndex, VersionCode: req.VersionCode}}); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "重算榜单失败")
			return
		}
		_ = model.WriteAppLogTx(ctx, tx, "info", "admin", "add_lap", currentAdminUsername(c),
			fmt.Sprintf("补录成绩：%s %s %s", uname, constant.TrackName(int(req.GPIndex)), common.FormatLapMs(req.LapMs)),
			map[string]any{"lap_id": lapID.String(), "user_id": uid.String(), "lap_ms": req.LapMs})

		if err := tx.Commit(ctx); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存失败")
			return
		}
		service.BroadcastLapChange(pool, req.GPIndex, req.VersionCode, req.LapMs, uid)
		common.ApiSuccess(c, gin.H{"lap_id": lapID.String()})
	}
}

// ApiAdminLapUpdate handles PUT /api/paddock/laps/:id (edit lap time and/or assist config + full recalc).
func ApiAdminLapUpdate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		lid, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的成绩 ID")
			return
		}
		var req struct {
			LapMs       *int32  `json:"lap_ms"`
			PedalMode   *string `json:"pedal_mode"`
			TCMode      *string `json:"tc_mode"`
			TCStrength  *string `json:"tc_strength"`
			ABSMode     *string `json:"abs_mode"`
			ABSStrength *string `json:"abs_strength"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数无效")
			return
		}

		ctx := c.Request.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var lapUID uuid.UUID
		var gp int16
		var vc, oldMs int32
		var pm, tcm, tcs, absm, abss *string
		err = tx.QueryRow(ctx, `
			SELECT user_id, gp_index, version_code, lap_ms, pedal_mode, tc_mode, tc_strength, abs_mode, abs_strength
			FROM laps WHERE id = $1 FOR UPDATE
		`, lid).Scan(&lapUID, &gp, &vc, &oldMs, &pm, &tcm, &tcs, &absm, &abss)
		if err != nil {
			common.ApiError(c, http.StatusNotFound, "成绩不存在")
			return
		}

		newMs := oldMs
		if req.LapMs != nil {
			if *req.LapMs <= 0 {
				common.ApiError(c, http.StatusBadRequest, "圈速必须大于 0")
				return
			}
			newMs = *req.LapMs
		}
		ac := model.AssistConfig{
			PedalMode:   emptyPtrToNil(req.PedalMode),
			TCMode:      emptyPtrToNil(req.TCMode),
			TCStrength:  emptyPtrToNil(req.TCStrength),
			ABSMode:     emptyPtrToNil(req.ABSMode),
			ABSStrength: emptyPtrToNil(req.ABSStrength),
		}
		ac.Normalize()

		if _, err := tx.Exec(ctx, `
			UPDATE laps
			SET lap_ms = $2, pedal_mode = $3, tc_mode = $4, tc_strength = $5, abs_mode = $6, abs_strength = $7
			WHERE id = $1
		`, lid, newMs, ac.PedalMode, ac.TCMode, ac.TCStrength, ac.ABSMode, ac.ABSStrength); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "更新成绩失败")
			return
		}

		if err := model.RecalcDimsTx(ctx, tx, []model.Dim{{GPIndex: gp, VersionCode: vc}}); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "重算榜单失败")
			return
		}
		_ = model.WriteAppLogTx(ctx, tx, "info", "admin", "edit_lap", currentAdminUsername(c),
			fmt.Sprintf("编辑成绩：%s (%s -> %s)", constant.TrackName(int(gp)), common.FormatLapMs(oldMs), common.FormatLapMs(newMs)),
			map[string]any{"lap_id": lid.String(), "old_ms": oldMs, "new_ms": newMs})

		if err := tx.Commit(ctx); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "提交事务失败")
			return
		}
		service.BroadcastLapChange(pool, gp, vc, newMs, lapUID)
		common.ApiSuccessMessage(c, "成绩已更新并重算榜单", nil)
	}
}

// ApiAdminLapDelete handles DELETE /api/paddock/laps/:id (+ recalc).
func ApiAdminLapDelete(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		lid, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, "无效的成绩 ID")
			return
		}
		ctx := c.Request.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var gp int16
		var vc, ms int32
		err = tx.QueryRow(ctx, `
			DELETE FROM laps WHERE id = $1 RETURNING gp_index, version_code, lap_ms
		`, lid).Scan(&gp, &vc, &ms)
		if err == pgx.ErrNoRows {
			common.ApiError(c, http.StatusNotFound, "成绩不存在")
			return
		}
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "删除失败")
			return
		}

		beforeRecords := service.SnapshotDimRecordsTx(ctx, tx, gp, vc)

		if err := model.RecalcDimsTx(ctx, tx, []model.Dim{{GPIndex: gp, VersionCode: vc}}); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "重算榜单失败")
			return
		}
		_ = model.WriteAppLogTx(ctx, tx, "warn", "admin", "delete_lap", currentAdminUsername(c),
			fmt.Sprintf("删除成绩：%s %s", constant.TrackName(int(gp)), common.FormatLapMs(ms)),
			map[string]any{"lap_id": lid.String(), "gp_index": gp, "version_code": vc, "lap_ms": ms})

		if err := tx.Commit(ctx); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "提交事务失败")
			return
		}
		service.BroadcastLapChangeIfChanged(pool, gp, vc, beforeRecords)
		common.ApiSuccessMessage(c, "成绩已删除并重算榜单", nil)
	}
}

// ApiAdminLogsList handles GET /api/paddock/logs.
func ApiAdminLogsList(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit, offset := parsePagination(c, 50, 200)
		entries, total, err := model.QueryAppLogs(c.Request.Context(), pool, model.AppLogFilter{
			Level:    c.Query("level"),
			Category: c.Query("category"),
			Keyword:  c.Query("q"),
			Limit:    limit,
			Offset:   offset,
		})
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "查询业务日志失败")
			return
		}
		common.ApiSuccess(c, gin.H{
			"items": entries,
			"total": total,
		})
	}
}

// ApiAdminRuntimeLogs handles GET /api/paddock/logs/runtime?since_id=.
func ApiAdminRuntimeLogs() gin.HandlerFunc {
	return func(c *gin.Context) {
		var since uint64
		if raw := c.Query("since_id"); raw != "" {
			if parsed, err := strconv.ParseUint(raw, 10, 64); err == nil {
				since = parsed
			}
		}
		entries, latest := common.RuntimeLogs.Since(since)
		common.ApiSuccess(c, gin.H{
			"entries":   entries,
			"latest_id": latest,
		})
	}
}

// ApiAdminSettingsSiteGet / Update
func ApiAdminSettingsSiteGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		cfgs, err := model.GetConfigs(c.Request.Context(), pool, []string{"site_title", "site_logo"})
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取站点配置失败")
			return
		}
		common.ApiSuccess(c, gin.H{
			"site_title":   cfgs["site_title"],
			"has_logo":     strings.TrimSpace(cfgs["site_logo"]) != "",
			"logo_preview": "/api/public/logo?t=" + strconv.FormatInt(time.Now().UnixMilli(), 10),
		})
	}
}

func ApiAdminSettingsSiteUpdate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			SiteTitle string `json:"site_title"`
			SiteLogo  string `json:"site_logo"` // optional data URL or base64 or SVG
			ClearLogo bool   `json:"clear_logo"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数无效")
			return
		}
		title := strings.TrimSpace(req.SiteTitle)
		if title == "" {
			title = "围场"
		}
		ctx := c.Request.Context()
		pairs := map[string]string{"site_title": title}
		if req.ClearLogo {
			pairs["site_logo"] = ""
		} else if strings.TrimSpace(req.SiteLogo) != "" {
			logo := strings.TrimSpace(req.SiteLogo)
			if len(logo) > constant.MaxSiteLogoBytes*2 {
				common.ApiError(c, http.StatusBadRequest, "Logo 文件过大（上限 256KB）")
				return
			}
			// Basic check for data URI / SVG / base64
			if strings.HasPrefix(logo, "data:image/") {
				_, b64, ok := strings.Cut(logo, ",")
				if ok {
					if raw, err := base64.StdEncoding.DecodeString(b64); err != nil || len(raw) > constant.MaxSiteLogoBytes {
						common.ApiError(c, http.StatusBadRequest, "Logo 格式无效或超过 256KB")
						return
					}
				}
			}
			pairs["site_logo"] = logo
		}
		if err := model.SetConfigsTx(ctx, pool, pairs); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存站点配置失败")
			return
		}
		model.WriteAppLog(pool, "info", "admin", "save_brand", currentAdminUsername(c), "保存站点品牌设置", map[string]any{"site_title": title, "logo_updated": req.ClearLogo || req.SiteLogo != ""})
		common.ApiSuccessMessage(c, "已保存站点与品牌设置", nil)
	}
}

// ApiAdminSettingsQQGet / Update / RefreshGroups
func ApiAdminSettingsQQGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		cfgs, err := model.GetConfigs(ctx, pool, []string{
			"bot_app_id", "bot_app_secret", "bot_known_groups",
			"bot_broadcast_groups", "bot_welcome_groups", "bot_audit_groups", "bot_group_names",
		})
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取 QQ Bot 配置失败")
			return
		}
		namesMap := map[string]string{}
		if raw := cfgs["bot_group_names"]; raw != "" {
			_ = json.Unmarshal([]byte(raw), &namesMap)
		}
		known := splitNonEmptyCSV(cfgs["bot_known_groups"])
		// Auto-refresh missing names, stale "|0" counts, or when explicitly requested via ?refresh=1.
		missingName := false
		for _, gid := range known {
			label := strings.TrimSpace(namesMap[gid])
			if label == "" || strings.HasSuffix(label, "|0") {
				missingName = true
				break
			}
		}
		if (c.Query("refresh") == "1" || missingName) && cfgs["bot_app_id"] != "" && cfgs["bot_app_secret"] != "" && len(known) > 0 {
			if refreshed, _, rErr := service.RefreshAllQQGroupsInfo(ctx, pool); rErr == nil && refreshed != nil {
				namesMap = refreshed
			}
		}
		common.ApiSuccess(c, gin.H{
			"bot_app_id":       cfgs["bot_app_id"],
			"bot_secret_set":   strings.TrimSpace(cfgs["bot_app_secret"]) != "",
			"known_groups":     known,
			"broadcast_groups": splitNonEmptyCSV(cfgs["bot_broadcast_groups"]),
			"welcome_groups":   splitNonEmptyCSV(cfgs["bot_welcome_groups"]),
			"audit_groups":     splitNonEmptyCSV(cfgs["bot_audit_groups"]),
			"group_names":      namesMap,
		})
	}
}

func ApiAdminSettingsQQRefreshGroups(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		namesMap, errs, err := service.RefreshAllQQGroupsInfo(c.Request.Context(), pool)
		if err != nil {
			common.ApiError(c, http.StatusBadGateway, err.Error())
			return
		}
		common.ApiSuccess(c, gin.H{
			"group_names": namesMap,
			"errors":      errs,
		})
	}
}

func ApiAdminSettingsQQUpdate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			BotAppID        string            `json:"bot_app_id"`
			BotAppSecret    string            `json:"bot_app_secret"`
			KnownGroups     []string          `json:"known_groups"`
			BroadcastGroups []string          `json:"broadcast_groups"`
			WelcomeGroups   []string          `json:"welcome_groups"`
			AuditGroups     []string          `json:"audit_groups"`
			GroupNames      map[string]string `json:"group_names"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数无效")
			return
		}
		pairs := map[string]string{
			"bot_app_id":           strings.TrimSpace(req.BotAppID),
			"bot_known_groups":     joinUniqueCSV(req.KnownGroups),
			"bot_broadcast_groups": joinUniqueCSV(req.BroadcastGroups),
			"bot_welcome_groups":   joinUniqueCSV(req.WelcomeGroups),
			"bot_audit_groups":     joinUniqueCSV(req.AuditGroups),
		}
		if strings.TrimSpace(req.BotAppSecret) != "" {
			pairs["bot_app_secret"] = strings.TrimSpace(req.BotAppSecret)
		}
		if req.GroupNames != nil {
			if b, err := json.Marshal(req.GroupNames); err == nil {
				pairs["bot_group_names"] = string(b)
			}
		}
		if err := model.SetConfigsTx(c.Request.Context(), pool, pairs); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存 QQ Bot 配置失败")
			return
		}
		model.WriteAppLog(pool, "info", "admin", "save_bot_config", currentAdminUsername(c), "保存 QQ Bot 配置", map[string]any{
			"bot_app_id":      pairs["bot_app_id"],
			"secret_updated":  strings.TrimSpace(req.BotAppSecret) != "",
			"broadcast_count": len(req.BroadcastGroups),
			"welcome_count":   len(req.WelcomeGroups),
			"audit_count":     len(req.AuditGroups),
		})
		common.ApiSuccessMessage(c, "QQ Bot 配置已保存", nil)
	}
}

// ApiAdminSettingsTGGet / Update / Check / SetWebhook / Backfill / RefreshChats
func ApiAdminSettingsTGGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		cfgs, err := model.GetConfigs(ctx, pool, []string{
			"tg_bot_token", "tg_webhook_secret", "tg_known_chats",
			"tg_broadcast_chats", "tg_welcome_chats", "tg_chat_names",
		})
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取 Telegram 配置失败")
			return
		}
		namesMap := map[string]string{}
		if raw := cfgs["tg_chat_names"]; raw != "" {
			_ = json.Unmarshal([]byte(raw), &namesMap)
		}
		common.ApiSuccess(c, gin.H{
			"token_set":       strings.TrimSpace(cfgs["tg_bot_token"]) != "",
			"secret_set":      strings.TrimSpace(cfgs["tg_webhook_secret"]) != "",
			"known_chats":     splitNonEmptyCSV(cfgs["tg_known_chats"]),
			"broadcast_chats": splitNonEmptyCSV(cfgs["tg_broadcast_chats"]),
			"welcome_chats":   splitNonEmptyCSV(cfgs["tg_welcome_chats"]),
			"chat_names":      namesMap,
		})
	}
}

func ApiAdminSettingsTGRefreshChats(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		namesMap, errs, err := service.RefreshAllTelegramChatsInfo(c.Request.Context(), pool)
		if err != nil {
			common.ApiError(c, http.StatusBadGateway, err.Error())
			return
		}
		common.ApiSuccess(c, gin.H{
			"chat_names": namesMap,
			"errors":     errs,
		})
	}
}

func ApiAdminSettingsTGUpdate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Token          string            `json:"tg_bot_token"`
			WebhookSecret  string            `json:"tg_webhook_secret"`
			KnownChats     []string          `json:"known_chats"`
			BroadcastChats []string          `json:"broadcast_chats"`
			WelcomeChats   []string          `json:"welcome_chats"`
			ChatNames      map[string]string `json:"chat_names"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数无效")
			return
		}
		pairs := map[string]string{
			"tg_known_chats":     joinUniqueCSV(req.KnownChats),
			"tg_broadcast_chats": joinUniqueCSV(req.BroadcastChats),
			"tg_welcome_chats":   joinUniqueCSV(req.WelcomeChats),
		}
		if strings.TrimSpace(req.Token) != "" {
			pairs["tg_bot_token"] = strings.TrimSpace(req.Token)
		}
		if strings.TrimSpace(req.WebhookSecret) != "" {
			pairs["tg_webhook_secret"] = strings.TrimSpace(req.WebhookSecret)
		}
		if req.ChatNames != nil {
			if b, err := json.Marshal(req.ChatNames); err == nil {
				pairs["tg_chat_names"] = string(b)
			}
		}
		if err := model.SetConfigsTx(c.Request.Context(), pool, pairs); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存 Telegram 配置失败")
			return
		}
		model.WriteAppLog(pool, "info", "admin", "save_tg_config", currentAdminUsername(c), "保存 Telegram Bot 配置", map[string]any{
			"token_updated":   strings.TrimSpace(req.Token) != "",
			"secret_updated":  strings.TrimSpace(req.WebhookSecret) != "",
			"broadcast_count": len(req.BroadcastChats),
			"welcome_count":   len(req.WelcomeChats),
		})
		common.ApiSuccessMessage(c, "Telegram Bot 配置已保存", nil)
	}
}

func ApiAdminSettingsTGCheck(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		token, _ := model.GetConfig(ctx, pool, "tg_bot_token")
		if strings.TrimSpace(token) == "" {
			common.ApiError(c, http.StatusBadRequest, "请先保存 Telegram Bot Token")
			return
		}
		me, err := service.TelegramGetMe(ctx, token)
		if err != nil {
			common.ApiError(c, http.StatusBadGateway, err.Error())
			return
		}
		wh, err := service.TelegramWebhookInfo(ctx, token)
		if err != nil {
			common.ApiError(c, http.StatusBadGateway, err.Error())
			return
		}
		common.ApiSuccess(c, gin.H{"bot": me, "webhook": wh})
	}
}

func ApiAdminSettingsTGSetWebhook(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			WebhookURL string `json:"webhook_url"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil || strings.TrimSpace(req.WebhookURL) == "" {
			common.ApiError(c, http.StatusBadRequest, "请提供完整的 https Webhook URL")
			return
		}
		ctx := c.Request.Context()
		cfgs, _ := model.GetConfigs(ctx, pool, []string{"tg_bot_token", "tg_webhook_secret"})
		token := strings.TrimSpace(cfgs["tg_bot_token"])
		if token == "" {
			common.ApiError(c, http.StatusBadRequest, "请先保存 Telegram Bot Token")
			return
		}
		secret := strings.TrimSpace(cfgs["tg_webhook_secret"])
		if secret == "" {
			gen, _ := common.GenerateToken(32)
			secret = gen
			_ = model.SetConfig(ctx, pool, "tg_webhook_secret", secret)
		}
		if err := service.TelegramSetWebhook(ctx, token, strings.TrimSpace(req.WebhookURL), secret); err != nil {
			common.ApiError(c, http.StatusBadGateway, err.Error())
			return
		}
		model.WriteAppLog(pool, "info", "admin", "set_tg_webhook", currentAdminUsername(c), "设置 Telegram Webhook", map[string]any{"url": req.WebhookURL})
		common.ApiSuccessMessage(c, "Telegram Webhook 已注册", nil)
	}
}

func ApiAdminSettingsTGBackfill(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		scanned, updated, err := service.BackfillTelegramUsernames(c.Request.Context(), pool)
		if err != nil {
			common.ApiError(c, http.StatusBadGateway, err.Error())
			return
		}
		common.ApiSuccess(c, gin.H{
			"scanned": scanned,
			"updated": updated,
		})
	}
}

// ApiAdminSettingsRulesGet / Update
func ApiAdminSettingsRulesGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		rules, exists, err := service.LoadRules(c.Request.Context(), pool)
		if err != nil && !exists {
			common.ApiError(c, http.StatusInternalServerError, "加载消息规则失败")
			return
		}
		common.ApiSuccess(c, gin.H{
			"rules":        rules,
			"action_metas": service.ActionMetas(),
			"persisted":    exists,
		})
	}
}

func ApiAdminSettingsRulesUpdate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Rules []service.BotRule `json:"rules"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "规则 JSON 无效")
			return
		}
		if err := service.SaveRules(c.Request.Context(), pool, currentAdminUsername(c), req.Rules); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存规则失败")
			return
		}
		common.ApiSuccessMessage(c, "消息规则已保存", nil)
	}
}

// ApiAdminSettingsOSSGet / Update / Test / Migrate
func ApiAdminSettingsOSSGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		cfgs, err := model.GetConfigs(ctx, pool, []string{
			"oss_endpoint", "oss_bucket", "oss_region", "oss_key_id", "oss_key_secret", "oss_public_base", "oss_migrated",
		})
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取 OSS 配置失败")
			return
		}
		ossCfg, migrated, _ := service.LoadOSSConfig(ctx, pool)
		common.ApiSuccess(c, gin.H{
			"oss_endpoint":       cfgs["oss_endpoint"],
			"oss_bucket":         cfgs["oss_bucket"],
			"oss_region":         cfgs["oss_region"],
			"oss_key_id":         cfgs["oss_key_id"],
			"oss_key_secret_set": strings.TrimSpace(cfgs["oss_key_secret"]) != "",
			"oss_public_base":    cfgs["oss_public_base"],
			"effective_base":     ossCfg.EffectivePublicBase(),
			"oss_migrated":       migrated,
		})
	}
}

func ApiAdminSettingsOSSUpdate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Endpoint    string `json:"oss_endpoint"`
			Bucket      string `json:"oss_bucket"`
			Region      string `json:"oss_region"`
			KeyID       string `json:"oss_key_id"`
			KeySecret   string `json:"oss_key_secret"`
			PublicBase  string `json:"oss_public_base"`
			OssMigrated *bool  `json:"oss_migrated"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数无效")
			return
		}
		pairs := map[string]string{
			"oss_endpoint":    strings.TrimSpace(req.Endpoint),
			"oss_bucket":      strings.TrimSpace(req.Bucket),
			"oss_region":      strings.TrimSpace(req.Region),
			"oss_key_id":      strings.TrimSpace(req.KeyID),
			"oss_public_base": strings.TrimSpace(req.PublicBase),
		}
		if strings.TrimSpace(req.KeySecret) != "" {
			pairs["oss_key_secret"] = strings.TrimSpace(req.KeySecret)
		}
		if req.OssMigrated != nil {
			if *req.OssMigrated {
				pairs["oss_migrated"] = "1"
			} else {
				pairs["oss_migrated"] = "0"
			}
		}
		if err := model.SetConfigsTx(c.Request.Context(), pool, pairs); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存 OSS 配置失败")
			return
		}
		model.WriteAppLog(pool, "info", "admin", "save_oss_config", currentAdminUsername(c), "保存阿里云 OSS 配置", map[string]any{
			"bucket":   pairs["oss_bucket"],
			"endpoint": pairs["oss_endpoint"],
		})
		common.ApiSuccessMessage(c, "OSS 配置已保存", nil)
	}
}

func ApiAdminOSSTest(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ossCfg, _, err := service.LoadOSSConfig(c.Request.Context(), pool)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取 OSS 配置失败")
			return
		}
		if ossCfg == nil {
			common.ApiError(c, http.StatusBadRequest, "请先完整填写并保存 OSS Endpoint / Bucket / Region / KeyID / KeySecret")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
		defer cancel()
		if err := ossCfg.SelfTest(ctx); err != nil {
			common.ApiError(c, http.StatusBadGateway, err.Error())
			return
		}
		common.ApiSuccessMessage(c, "OSS V4 签名与读写删自检全部通过", gin.H{
			"effective_base": ossCfg.EffectivePublicBase(),
		})
	}
}

func ApiAdminOSSMigrateStart(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := service.Migrator.Start(pool, garage); err != nil {
			common.ApiError(c, http.StatusBadRequest, err.Error())
			return
		}
		model.WriteAppLog(pool, "info", "admin", "oss_migrate_start", currentAdminUsername(c), "发起头像迁移到阿里云 OSS", map[string]any{})
		common.ApiSuccessMessage(c, "已启动头像迁移后台任务", nil)
	}
}

func ApiAdminOSSMigrateStatus(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		common.ApiSuccess(c, service.Migrator.Status(c.Request.Context(), pool))
	}
}

// ApiSystemInfo handles GET /api/system/info.
func ApiSystemInfo(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		dbOK := pool.Ping(ctx) == nil
		var usersCnt, lapsCnt, logsCnt int64
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&usersCnt)
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM laps`).Scan(&lapsCnt)
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM app_logs`).Scan(&logsCnt)
		ossCfg, migrated, _ := service.LoadOSSConfig(ctx, pool)

		common.ApiSuccess(c, gin.H{
			"version":        constant.Version,
			"go_version":     runtime.Version(),
			"uptime_seconds": int64(time.Since(processStartTime).Seconds()),
			"postgres_ok":    dbOK,
			"garage_ready":   garage != nil,
			"oss_configured": ossCfg != nil,
			"oss_migrated":   migrated,
			"users_count":    usersCnt,
			"laps_count":     lapsCnt,
			"app_logs_count": logsCnt,
		})
	}
}

func emptyPtrToNil(s *string) *string {
	if s == nil {
		return nil
	}
	t := strings.TrimSpace(*s)
	if t == "" {
		return nil
	}
	return &t
}

func splitNonEmptyCSV(raw string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			if _, ok := seen[p]; !ok {
				seen[p] = struct{}{}
				out = append(out, p)
			}
		}
	}
	if out == nil {
		return []string{}
	}
	return out
}

func joinUniqueCSV(items []string) string {
	var out []string
	seen := map[string]struct{}{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item != "" {
			if _, ok := seen[item]; !ok {
				seen[item] = struct{}{}
				out = append(out, item)
			}
		}
	}
	return strings.Join(out, ",")
}
