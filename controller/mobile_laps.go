package controller

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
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

// MobileLapsPost handles POST /v1/laps.
func MobileLapsPost(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid := middleware.MustMobileUID(c)
		var req struct {
			GPIndex     int16  `json:"gp_index"`
			VersionCode int32  `json:"version_code"`
			LapMs       int32  `json:"lap_ms"`
			CarID       *int16 `json:"car_id"`
			CarEra      *int16 `json:"car_era"`
			model.AssistConfig
			model.RawLapSetup
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求体 JSON 格式错误")
			return
		}
		if req.GPIndex < 0 || req.GPIndex >= constant.TrackCount {
			common.MobileError(c, http.StatusBadRequest, "赛道索引无效")
			return
		}
		if req.VersionCode <= 0 {
			common.MobileError(c, http.StatusBadRequest, "版本号无效")
			return
		}
		if req.LapMs <= 0 || req.LapMs > 36000000 {
			common.MobileError(c, http.StatusBadRequest, "圈速毫秒数超出合法范围")
			return
		}

		req.AssistConfig.Normalize()
		carID, carEra, err := model.ValidateCarPair(req.CarID, req.CarEra)
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, err.Error())
			return
		}
		setup, err := req.RawLapSetup.ExtractCompleteSetup()
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, err.Error())
			return
		}

		pedalLinear, tcOff, absOff, absLow, zeroAssist := req.AssistConfig.DerivedBooleans()
		isMissingAssist := req.PedalMode == nil || req.TCMode == nil || req.ABSMode == nil ||
			(*req.TCMode == "custom" && req.TCStrength == nil) ||
			(*req.ABSMode == "custom" && req.ABSStrength == nil)

		lapID, err := uuid.NewV7()
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "生成记录 ID 失败")
			return
		}

		ctx := c.Request.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "系统错误")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var username string
		var regSeq int64
		var hiddenMissingAt *time.Time
		var memberOpenID, tgUsername *string
		var tgID *int64
		if err := tx.QueryRow(ctx, `
			SELECT username, reg_seq, hidden_missing_at, member_openid, telegram_id, telegram_username
			FROM users WHERE id = $1
		`, uid).Scan(&username, &regSeq, &hiddenMissingAt, &memberOpenID, &tgID, &tgUsername); err != nil {
			common.MobileError(c, http.StatusUnauthorized, "车手不存在")
			return
		}

		autoHidden := hiddenMissingAt != nil && isMissingAssist

		var fw, rw, frh, rrh, bb, fs, rs, frb, rrb, fc, rc, ft, rt *float32
		if setup != nil {
			fw, rw = &setup.FrontWingAero, &setup.RearWingAero
			frh, rrh = &setup.FrontRideHeight, &setup.RearRideHeight
			bb = &setup.BrakeBias
			fs, rs = &setup.FrontStiffness, &setup.RearStiffness
			frb, rrb = &setup.FrontRollbar, &setup.RearRollbar
			fc, rc = &setup.FrontCamber, &setup.RearCamber
			ft, rt = &setup.FrontToe, &setup.RearToe
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO laps (
				id, user_id, gp_index, version_code, lap_ms,
				pedal_mode, tc_mode, tc_strength, abs_mode, abs_strength,
				car_id, car_era,
				setup_front_wing_aero, setup_rear_wing_aero,
				setup_front_ride_height, setup_rear_ride_height,
				setup_brake_bias,
				setup_front_stiffness, setup_rear_stiffness,
				setup_front_rollbar, setup_rear_rollbar,
				setup_front_camber, setup_rear_camber,
				setup_front_toe, setup_rear_toe
			) VALUES (
				$1,$2,$3,$4,$5,
				$6,$7,$8,$9,$10,
				$11,$12,
				$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25
			)
		`, lapID, uid, req.GPIndex, req.VersionCode, req.LapMs,
			req.PedalMode, req.TCMode, req.TCStrength, req.ABSMode, req.ABSStrength,
			carID, carEra,
			fw, rw, frh, rrh, bb, fs, rs, frb, rrb, fc, rc, ft, rt); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "写入圈速失败")
			return
		}

		var personalBest, serverBest bool
		var alltimeServer, versionServer, alltimePersonal, versionPersonal bool

		if !autoHidden {
			// Check existing personal best in ALL versions for alltime_personal detection.
			var prevAlltimePersonal *int32
			_ = tx.QueryRow(ctx, `SELECT MIN(lap_ms) FROM best_laps WHERE user_id = $1 AND gp_index = $2`, uid, req.GPIndex).Scan(&prevAlltimePersonal)

			// Check existing personal best in THIS version.
			var prevVerPersonal int32
			errVer := tx.QueryRow(ctx, `
				SELECT lap_ms FROM best_laps WHERE user_id = $1 AND gp_index = $2 AND version_code = $3
			`, uid, req.GPIndex, req.VersionCode).Scan(&prevVerPersonal)

			if errors.Is(errVer, pgx.ErrNoRows) || req.LapMs < prevVerPersonal {
				personalBest = true
				versionPersonal = true
				if prevAlltimePersonal == nil || req.LapMs < *prevAlltimePersonal {
					alltimePersonal = true
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO best_laps (user_id, gp_index, version_code, lap_ms, updated_at, pedal_linear, tc_off, abs_off, abs_low)
					VALUES ($1, $2, $3, $4, now(), $5, $6, $7, $8)
					ON CONFLICT (user_id, gp_index, version_code) DO UPDATE SET
						lap_ms = EXCLUDED.lap_ms,
						updated_at = now(),
						pedal_linear = EXCLUDED.pedal_linear,
						tc_off = EXCLUDED.tc_off,
						abs_off = EXCLUDED.abs_off,
						abs_low = EXCLUDED.abs_low
				`, uid, req.GPIndex, req.VersionCode, req.LapMs, pedalLinear, tcOff, absOff, absLow); err != nil {
					common.MobileError(c, http.StatusInternalServerError, "更新最佳圈速失败")
					return
				}
			}

			// Check & update server version record.
			var prevVerRecord int32
			errRecVer := tx.QueryRow(ctx, `
				SELECT lap_ms FROM records WHERE gp_index = $1 AND kind = 'version' AND version_code = $2 FOR UPDATE
			`, req.GPIndex, req.VersionCode).Scan(&prevVerRecord)
			if errors.Is(errRecVer, pgx.ErrNoRows) || req.LapMs < prevVerRecord {
				versionServer = true
				serverBest = true
				if _, err := tx.Exec(ctx, `
					INSERT INTO records (gp_index, kind, version_code, lap_ms, user_id, updated_at)
					VALUES ($1, 'version', $2, $3, $4, now())
					ON CONFLICT (gp_index, kind, version_code) DO UPDATE SET
						lap_ms = EXCLUDED.lap_ms, user_id = EXCLUDED.user_id, updated_at = now()
				`, req.GPIndex, req.VersionCode, req.LapMs, uid); err != nil {
					common.MobileError(c, http.StatusInternalServerError, "更新版本纪录失败")
					return
				}
			}

			// Check & update server alltime record.
			var prevAllRecord int32
			errRecAll := tx.QueryRow(ctx, `
				SELECT lap_ms FROM records WHERE gp_index = $1 AND kind = 'alltime' AND version_code = 0 FOR UPDATE
			`, req.GPIndex).Scan(&prevAllRecord)
			if errors.Is(errRecAll, pgx.ErrNoRows) || req.LapMs < prevAllRecord {
				alltimeServer = true
				serverBest = true
				if _, err := tx.Exec(ctx, `
					INSERT INTO records (gp_index, kind, version_code, lap_ms, user_id, updated_at)
					VALUES ($1, 'alltime', 0, $2, $3, now())
					ON CONFLICT (gp_index, kind, version_code) DO UPDATE SET
						lap_ms = EXCLUDED.lap_ms, user_id = EXCLUDED.user_id, updated_at = now()
				`, req.GPIndex, req.LapMs, uid); err != nil {
					common.MobileError(c, http.StatusInternalServerError, "更新全服纪录失败")
					return
				}
			}
		}

		trackName := constant.TrackName(int(req.GPIndex))
		lapDisp := common.FormatLapMs(req.LapMs)
		verName := constant.VersionDisplay(req.VersionCode)
		if verName == "" {
			verName = strconv.Itoa(int(req.VersionCode))
		}

		_ = model.WriteAppLogTx(ctx, tx, "info", "lap", "lap_upload", username,
			fmt.Sprintf("%s %s (%s)", trackName, lapDisp, verName),
			map[string]any{
				"lap_id":        lapID.String(),
				"gp_index":      req.GPIndex,
				"version_code":  req.VersionCode,
				"lap_ms":        req.LapMs,
				"personal_best": personalBest,
				"server_best":   serverBest,
				"auto_hidden":   autoHidden,
				"zero_assist":   zeroAssist,
			})

		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交事务失败")
			return
		}

		var toast any
		var toastLevel string
		switch {
		case alltimeServer:
			toastLevel = "alltime_server"
		case versionServer:
			toastLevel = "version_server"
		case alltimePersonal:
			toastLevel = "alltime_personal"
		case versionPersonal:
			toastLevel = "version_personal"
		}
		if toastLevel != "" {
			toast = gin.H{
				"level":  toastLevel,
				"track":  trackName,
				"lap_ms": req.LapMs,
			}
		}

		if alltimeServer || versionServer {
			evKind := "record_version"
			if alltimeServer {
				evKind = "record_alltime"
			}
			service.BroadcastRecordAsync(pool, service.RecordBroadcastEvent{
				EventKind:        evKind,
				GPIndex:          int(req.GPIndex),
				TrackName:        trackName,
				LapMs:            req.LapMs,
				LapDisplay:       lapDisp,
				VersionCode:      req.VersionCode,
				VersionName:      verName,
				ZeroAssist:       zeroAssist,
				UserID:           uid,
				Username:         username,
				RegSeq:           regSeq,
				MemberOpenID:     memberOpenID,
				TelegramID:       tgID,
				TelegramUsername: tgUsername,
			})
		}

		c.JSON(http.StatusOK, gin.H{
			"personal_best": personalBest,
			"server_best":   serverBest,
			"toast":         toast,
		})
	}
}

// MobilePointsLeaderboard handles GET /v1/leaderboard/points.
func MobilePointsLeaderboard(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		verParam := parseOptionalInt32(c.Query("version"))
		limit, offset := parsePagination(c, 50, 100)
		ctx := c.Request.Context()

		var total int64
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(DISTINCT user_id)::bigint
			FROM best_laps
			WHERE ($1::int IS NULL OR version_code = $1::int)
		`, verParam).Scan(&total); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询榜单失败")
			return
		}

		rows, err := pool.Query(ctx, model.ScoredBestLapsCTE+`,
			agg AS (
				SELECT
					s.user_id,
					COALESCE(SUM(s.pts), 0)::bigint AS points,
					COUNT(*)::int AS best_count,
					COUNT(*) FILTER (WHERE s.is_zero_assist)::int AS zero_count
				FROM scored s
				GROUP BY s.user_id
			)
			SELECT
				u.id,
				u.reg_seq,
				u.username,
				u.avatar_key,
				u.avatar_version,
				a.points,
				a.best_count,
				a.zero_count,
				(a.best_count > 0 AND a.zero_count * 2 >= a.best_count) AS gold
			FROM agg a
			JOIN users u ON u.id = a.user_id
			ORDER BY a.points DESC, a.best_count DESC, a.zero_count DESC, u.reg_seq ASC
			LIMIT $2 OFFSET $3
		`, verParam, limit, offset)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询积分榜失败")
			return
		}
		defer rows.Close()

		type pointsEntry struct {
			UserID    string `json:"user_id"`
			RegSeq    int64  `json:"reg_seq"`
			Username  string `json:"username"`
			AvatarURL string `json:"avatar_url"`
			Points    int64  `json:"points"`
			BestCount int    `json:"best_count"`
			ZeroCount int    `json:"zero_count"`
			Gold      bool   `json:"gold"`
		}
		entries := make([]pointsEntry, 0, limit)
		ossCfg, migrated, _ := service.LoadOSSConfig(ctx, pool)
		var ossBase string
		if ossCfg != nil && migrated {
			ossBase = ossCfg.EffectivePublicBase()
		}

		for rows.Next() {
			var uid uuid.UUID
			var regSeq, avatarVer, pts int64
			var uname string
			var akey *string
			var bestCnt, zeroCnt int
			var gold bool
			if err := rows.Scan(&uid, &regSeq, &uname, &akey, &avatarVer, &pts, &bestCnt, &zeroCnt, &gold); err != nil {
				common.MobileError(c, http.StatusInternalServerError, "读取榜单行失败")
				return
			}
			entries = append(entries, pointsEntry{
				UserID:    uid.String(),
				RegSeq:    regSeq,
				Username:  uname,
				AvatarURL: model.AvatarURL(uid, akey, avatarVer, ossBase),
				Points:    pts,
				BestCount: bestCnt,
				ZeroCount: zeroCnt,
				Gold:      gold,
			})
		}

		c.JSON(http.StatusOK, gin.H{
			"version": verParam,
			"entries": entries,
			"total":   total,
		})
	}
}

// MobileTrackLeaderboard handles GET /v1/leaderboard/track/:gp_index.
func MobileTrackLeaderboard(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		gpVal, err := strconv.Atoi(c.Param("gp_index"))
		if err != nil || gpVal < 0 || gpVal >= constant.TrackCount {
			common.MobileError(c, http.StatusBadRequest, "无效的赛道索引")
			return
		}
		gp := int16(gpVal)
		verParam := parseOptionalInt32(c.Query("version"))
		limit, offset := parsePagination(c, 50, 100)
		ctx := c.Request.Context()

		var total int64
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(DISTINCT user_id)::bigint
			FROM best_laps
			WHERE gp_index = $1 AND ($2::int IS NULL OR version_code = $2::int)
		`, gp, verParam).Scan(&total); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询赛道榜失败")
			return
		}

		rows, err := pool.Query(ctx, `
			WITH per_user AS (
				SELECT DISTINCT ON (b.user_id)
					b.user_id,
					b.lap_ms,
					b.updated_at,
					(b.pedal_linear AND b.tc_off AND b.abs_off) AS gold
				FROM best_laps b
				WHERE b.gp_index = $1 AND ($2::int IS NULL OR b.version_code = $2::int)
				ORDER BY b.user_id, b.lap_ms ASC, (b.pedal_linear AND b.tc_off AND b.abs_off) DESC, b.updated_at ASC
			),
			ranked AS (
				SELECT
					ROW_NUMBER() OVER (ORDER BY p.lap_ms ASC, p.updated_at ASC, u.reg_seq ASC) AS rk,
					u.id,
					u.reg_seq,
					u.username,
					u.avatar_key,
					u.avatar_version,
					p.lap_ms,
					p.gold
				FROM per_user p
				JOIN users u ON u.id = p.user_id
			)
			SELECT rk, id, reg_seq, username, avatar_key, avatar_version, lap_ms, gold
			FROM ranked
			ORDER BY rk ASC
			LIMIT $3 OFFSET $4
		`, gp, verParam, limit, offset)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询赛道榜失败")
			return
		}
		defer rows.Close()

		ossCfg, migrated, _ := service.LoadOSSConfig(ctx, pool)
		var ossBase string
		if ossCfg != nil && migrated {
			ossBase = ossCfg.EffectivePublicBase()
		}

		type trackEntry struct {
			Rank       int64  `json:"rank"`
			UserID     string `json:"user_id"`
			RegSeq     int64  `json:"reg_seq"`
			Username   string `json:"username"`
			AvatarURL  string `json:"avatar_url"`
			LapMs      int32  `json:"lap_ms"`
			LapDisplay string `json:"lap_display"`
			Gold       bool   `json:"gold"`
		}
		entries := make([]trackEntry, 0, limit)
		for rows.Next() {
			var rk, regSeq, avatarVer int64
			var uid uuid.UUID
			var uname string
			var akey *string
			var lapMs int32
			var gold bool
			if err := rows.Scan(&rk, &uid, &regSeq, &uname, &akey, &avatarVer, &lapMs, &gold); err != nil {
				common.MobileError(c, http.StatusInternalServerError, "读取赛道榜行失败")
				return
			}
			entries = append(entries, trackEntry{
				Rank:       rk,
				UserID:     uid.String(),
				RegSeq:     regSeq,
				Username:   uname,
				AvatarURL:  model.AvatarURL(uid, akey, avatarVer, ossBase),
				LapMs:      lapMs,
				LapDisplay: common.FormatLapMs(lapMs),
				Gold:       gold,
			})
		}

		c.JSON(http.StatusOK, gin.H{
			"gp_index":   gp,
			"track_name": constant.TrackName(gpVal),
			"version":    verParam,
			"entries":    entries,
			"total":      total,
		})
	}
}

// MobileDriverDetail handles GET /v1/driver/:user_id.
func MobileDriverDetail(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, err := uuid.Parse(c.Param("user_id"))
		if err != nil {
			common.MobileError(c, http.StatusNotFound, "车手不存在")
			return
		}
		ctx := c.Request.Context()

		var username string
		var regSeq, avatarVer int64
		var avatarKey *string
		err = pool.QueryRow(ctx, `
			SELECT username, reg_seq, avatar_key, avatar_version FROM users WHERE id = $1
		`, uid).Scan(&username, &regSeq, &avatarKey, &avatarVer)
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusNotFound, "车手不存在")
			return
		}
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询车手失败")
			return
		}

		// Compute total profile points/rank across all versions.
		var totalPoints int64
		var totalRank *int64
		var bestCount, zeroCount int
		var gold bool
		var nilVer *int32
		_ = pool.QueryRow(ctx, model.ScoredBestLapsCTE+`,
			agg AS (
				SELECT
					s.user_id,
					COALESCE(SUM(s.pts), 0)::bigint AS points,
					COUNT(*)::int AS best_count,
					COUNT(*) FILTER (WHERE s.is_zero_assist)::int AS zero_count
				FROM scored s
				GROUP BY s.user_id
			),
			ranked_users AS (
				SELECT
					a.user_id,
					a.points,
					a.best_count,
					a.zero_count,
					(a.best_count > 0 AND a.zero_count * 2 >= a.best_count) AS gold,
					ROW_NUMBER() OVER (ORDER BY a.points DESC, a.best_count DESC, a.zero_count DESC, u.reg_seq ASC) AS rk
				FROM agg a
				JOIN users u ON u.id = a.user_id
			)
			SELECT points, rk, best_count, zero_count, gold FROM ranked_users WHERE user_id = $2
		`, nilVer, uid).Scan(&totalPoints, &totalRank, &bestCount, &zeroCount, &gold)

		// Detect latest version code present in DB dynamically (nil if empty).
		var latestVer *int32
		_ = pool.QueryRow(ctx, `SELECT MAX(version_code) FROM best_laps`).Scan(&latestVer)
		var verName string
		var verPoints int64
		var verRank *int64
		var recCount int64
		var recRank *int64
		if latestVer != nil {
			verName = constant.VersionDisplay(*latestVer)
			_ = pool.QueryRow(ctx, model.ScoredBestLapsCTE+`,
				agg AS (
					SELECT s.user_id, COALESCE(SUM(s.pts), 0)::bigint AS points,
					       COUNT(*)::int AS best_count,
					       COUNT(*) FILTER (WHERE s.is_zero_assist)::int AS zero_count
					FROM scored s GROUP BY s.user_id
				),
				ranked_users AS (
					SELECT a.user_id, a.points,
					       ROW_NUMBER() OVER (ORDER BY a.points DESC, a.best_count DESC, a.zero_count DESC, u.reg_seq ASC) AS rk
					FROM agg a JOIN users u ON u.id = a.user_id
				)
				SELECT points, rk FROM ranked_users WHERE user_id = $2
			`, latestVer, uid).Scan(&verPoints, &verRank)
		}

		// Total version records held across ALL versions (version x track combinations).
		_ = pool.QueryRow(ctx, `
			WITH rec_agg AS (
				SELECT r.user_id, COUNT(*)::bigint AS cnt
				FROM records r
				WHERE r.kind = 'version' AND r.user_id IS NOT NULL
				GROUP BY r.user_id
			),
			rec_ranked AS (
				SELECT ra.user_id, ra.cnt,
				       ROW_NUMBER() OVER (ORDER BY ra.cnt DESC, u.reg_seq ASC) AS rk
				FROM rec_agg ra JOIN users u ON u.id = ra.user_id
			)
			SELECT cnt, rk FROM rec_ranked WHERE user_id = $1
		`, uid).Scan(&recCount, &recRank)

		// Filters for entries list
		gpFilter := parseOptionalInt16(c.Query("gp_index"))
		verFilter := parseOptionalInt32(c.Query("version"))
		zeroOnly := c.Query("assist") == "zero"
		bestOnly := c.Query("best") == "1" || c.Query("best") == "true"
		sortOrderSQL := "l.created_at DESC, l.id DESC"
		switch c.Query("sort") {
		case "time_asc":
			sortOrderSQL = "l.created_at ASC, l.id ASC"
		case "lap_asc":
			sortOrderSQL = "l.lap_ms ASC, l.created_at DESC, l.id DESC"
		case "lap_desc":
			sortOrderSQL = "l.lap_ms DESC, l.created_at DESC, l.id DESC"
		}
		limit, offset := parsePagination(c, 50, 100)

		filterSQL := fmt.Sprintf(`
			FROM laps l
			JOIN users u ON u.id = l.user_id
			LEFT JOIN best_laps b ON b.user_id = l.user_id AND b.gp_index = l.gp_index AND b.version_code = l.version_code
			WHERE l.user_id = $1
			  AND ($2::smallint IS NULL OR l.gp_index = $2::smallint)
			  AND ($3::int IS NULL OR l.version_code = $3::int)
			  AND ($4::boolean = FALSE OR (l.pedal_mode IN ('single', 'dual') AND l.tc_mode = 'custom' AND l.tc_strength = 'off' AND l.abs_mode = 'custom' AND l.abs_strength = 'off'))
			  AND ($5::boolean = FALSE OR (b.lap_ms = l.lap_ms AND NOT %s))
		`, model.AutoHiddenSQLExpr)

		var total int64
		if err := pool.QueryRow(ctx, "SELECT COUNT(*)::bigint "+filterSQL, uid, gpFilter, verFilter, zeroOnly, bestOnly).Scan(&total); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询车手成绩失败")
			return
		}

		querySQL := fmt.Sprintf(`
			SELECT
				l.id, l.gp_index, l.version_code, l.lap_ms,
				COALESCE((b.lap_ms IS NOT NULL AND l.lap_ms = b.lap_ms AND NOT %s), FALSE) AS personal_best,
				%s AS hidden,
				l.pedal_mode, l.tc_mode, l.tc_strength, l.abs_mode, l.abs_strength,
				COALESCE((l.pedal_mode IN ('single', 'dual') AND l.tc_mode = 'custom' AND l.tc_strength = 'off' AND l.abs_mode = 'custom' AND l.abs_strength = 'off'), FALSE) AS zero_assist,
				l.created_at,
				l.car_id, l.car_era,
				l.setup_front_wing_aero, l.setup_rear_wing_aero,
				l.setup_front_ride_height, l.setup_rear_ride_height,
				l.setup_brake_bias,
				l.setup_front_stiffness, l.setup_rear_stiffness,
				l.setup_front_rollbar, l.setup_rear_rollbar,
				l.setup_front_camber, l.setup_rear_camber,
				l.setup_front_toe, l.setup_rear_toe
			%s
			ORDER BY %s
			LIMIT $6 OFFSET $7
		`, model.AutoHiddenSQLExpr, model.AutoHiddenSQLExpr, filterSQL, sortOrderSQL)

		rows, err := pool.Query(ctx, querySQL, uid, gpFilter, verFilter, zeroOnly, bestOnly, limit, offset)
		if err != nil {
			common.SysError("driver", "query driver laps error: %v", err)
			common.MobileError(c, http.StatusInternalServerError, "读取车手成绩失败")
			return
		}
		defer rows.Close()

		type driverLap struct {
			LapID        string          `json:"lap_id"`
			GPIndex      int16           `json:"gp_index"`
			TrackName    string          `json:"track_name"`
			VersionCode  int32           `json:"version_code"`
			VersionName  string          `json:"version_name"`
			LapMs        int32           `json:"lap_ms"`
			LapDisplay   string          `json:"lap_display"`
			PersonalBest bool            `json:"personal_best"`
			Hidden       bool            `json:"hidden"`
			Pedal        string          `json:"pedal"`
			TC           string          `json:"tc"`
			ABS          string          `json:"abs"`
			ZeroAssist   bool            `json:"zero_assist"`
			Created      string          `json:"created"`
			CarID        *int16          `json:"car_id"`
			CarEra       *int16          `json:"car_era"`
			Setup        *model.CarSetup `json:"setup"`
		}

		entries := make([]driverLap, 0, limit)
		for rows.Next() {
			var lid uuid.UUID
			var gp int16
			var vc, lapMs int32
			var pb, hid, zero bool
			var pMode, tcMode, tcStr, absMode, absStr *string
			var createdAt time.Time
			var carID, carEra *int16
			var fw, rw, frh, rrh, bb, fs, rs, frb, rrb, fc, rc, ft, rt *float32

			if err := rows.Scan(
				&lid, &gp, &vc, &lapMs, &pb, &hid,
				&pMode, &tcMode, &tcStr, &absMode, &absStr,
				&zero, &createdAt, &carID, &carEra,
				&fw, &rw, &frh, &rrh, &bb, &fs, &rs, &frb, &rrb, &fc, &rc, &ft, &rt,
			); err != nil {
				common.SysError("driver", "scan driver lap error: %v", err)
				common.MobileError(c, http.StatusInternalServerError, "解析车手成绩失败")
				return
			}
			var setupObj *model.CarSetup
			if fw != nil && rw != nil && frh != nil && rrh != nil && bb != nil &&
				fs != nil && rs != nil && frb != nil && rrb != nil &&
				fc != nil && rc != nil && ft != nil && rt != nil {
				setupObj = &model.CarSetup{
					FrontWingAero:   *fw,
					RearWingAero:    *rw,
					FrontRideHeight: *frh,
					RearRideHeight:  *rrh,
					BrakeBias:       *bb,
					FrontStiffness:  *fs,
					RearStiffness:   *rs,
					FrontRollbar:    *frb,
					RearRollbar:     *rrb,
					FrontCamber:     *fc,
					RearCamber:      *rc,
					FrontToe:        *ft,
					RearToe:         *rt,
				}
			}

			entries = append(entries, driverLap{
				LapID:        lid.String(),
				GPIndex:      gp,
				TrackName:    constant.TrackName(int(gp)),
				VersionCode:  vc,
				VersionName:  constant.VersionDisplay(vc),
				LapMs:        lapMs,
				LapDisplay:   common.FormatLapMs(lapMs),
				PersonalBest: pb && !hid,
				Hidden:       hid,
				Pedal:        model.FormatPedalLabel(pMode),
				TC:           model.FormatAssistDimLabel(tcMode, tcStr),
				ABS:          model.FormatAssistDimLabel(absMode, absStr),
				ZeroAssist:   zero,
				Created:      common.FormatBeijing(createdAt),
				CarID:        carID,
				CarEra:       carEra,
				Setup:        setupObj,
			})
		}

		c.JSON(http.StatusOK, gin.H{
			"profile": gin.H{
				"user_id":        uid.String(),
				"username":       username,
				"reg_seq":        regSeq,
				"avatar_url":     service.AvatarPublicURL(ctx, pool, uid, avatarKey, avatarVer),
				"total_points":   totalPoints,
				"total_rank":     totalRank,
				"best_count":     bestCount,
				"zero_count":     zeroCount,
				"gold":           gold,
				"version_points": verPoints,
				"version_rank":   verRank,
				"version_code":   latestVer,
				"version_name":   verName,
				"record_count":   recCount,
				"record_rank":    recRank,
			},
			"entries": entries,
			"total":   total,
		})
	}
}

func parseOptionalInt32(raw string) *int32 {
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		return nil
	}
	r := int32(v)
	return &r
}

func parseOptionalInt16(raw string) *int16 {
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseInt(raw, 10, 16)
	if err != nil {
		return nil
	}
	r := int16(v)
	return &r
}

func parsePagination(c *gin.Context, defaultLimit, maxLimit int) (int, int) {
	limit := defaultLimit
	if v, err := strconv.Atoi(c.Query("limit")); err == nil && v > 0 {
		limit = min(v, maxLimit)
	}
	offset := 0
	if v, err := strconv.Atoi(c.Query("offset")); err == nil && v >= 0 {
		offset = v
	}
	return limit, offset
}
