package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

type liveryAccountState struct {
	UserID            uuid.UUID
	Username          string
	IsLiveryModerator bool
	LiveryBanUntil    *time.Time
	LiveryBanned      bool
	PaddockBanned     bool
	LiveryBanReason   string
	FeedbackBanUntil  *time.Time
	FeedbackBanned    bool
	FeedbackBanReason string
}

func loadLiveryAccountState(ctx context.Context, pool *pgxpool.Pool, uid uuid.UUID) (*liveryAccountState, error) {
	var st liveryAccountState
	st.UserID = uid
	err := pool.QueryRow(ctx, `
		SELECT username, is_livery_moderator,
		       livery_ban_until, livery_banned, paddock_banned, livery_ban_reason,
		       feedback_ban_until, feedback_banned, feedback_ban_reason
		FROM users
		WHERE id = $1
	`, uid).Scan(
		&st.Username, &st.IsLiveryModerator,
		&st.LiveryBanUntil, &st.LiveryBanned, &st.PaddockBanned, &st.LiveryBanReason,
		&st.FeedbackBanUntil, &st.FeedbackBanned, &st.FeedbackBanReason,
	)
	if err != nil {
		return nil, err
	}
	return &st, nil
}

func ensureCanUploadOrModerate(c *gin.Context, st *liveryAccountState, requireMod bool) bool {
	status, _, msg := model.FormatCooldownSummary(st.PaddockBanned, st.LiveryBanned, st.LiveryBanUntil, st.LiveryBanReason, time.Now())
	if status != "active" {
		common.MobileError(c, http.StatusForbidden, msg)
		return false
	}
	if requireMod && !st.IsLiveryModerator {
		common.MobileError(c, http.StatusForbidden, "仅指定涂装审核员可使用此功能")
		return false
	}
	return true
}

func releaseExpiredClaims(ctx context.Context, pool *pgxpool.Pool) {
	_, _ = pool.Exec(ctx, `
		UPDATE livery_submissions
		SET status = 'pending', claimed_by = NULL, claim_expires_at = NULL, updated_at = now()
		WHERE status = 'claimed' AND claim_expires_at <= now()
	`)
	_, _ = pool.Exec(ctx, `
		UPDATE livery_feedbacks
		SET status = 'pending', claimed_by = NULL, claim_expires_at = NULL, updated_at = now()
		WHERE status = 'claimed' AND (claim_expires_at IS NULL OR claim_expires_at <= now())
	`)
	_, _ = pool.Exec(ctx, `
		UPDATE livery_submissions
		SET status = 'pending', claimed_by = NULL, claim_expires_at = NULL, review_reason = '', reviewed_by = NULL, updated_at = now()
		WHERE status = 'publishing' AND updated_at <= now() - interval '3 minutes'
	`)
}

// ReleaseExpiredLiveryClaims exposes expired-claim cleanup for periodic background sweeps.
func ReleaseExpiredLiveryClaims(ctx context.Context, pool *pgxpool.Pool) {
	releaseExpiredClaims(ctx, pool)
}

// MobileLiveryCatalog handles GET /v1/liveries/catalog.
func MobileLiveryCatalog(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}

		seasons, seasonsETag, err := getCachedCatalogSeasons(ctx, pool)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询赛历字典失败")
			return
		}
		clientSeasonsETag := strings.TrimSpace(c.Query("seasons_etag"))
		seasonsUnchanged := clientSeasonsETag != "" && clientSeasonsETag == seasonsETag

		banStatus, remSec, banMsg := model.FormatCooldownSummary(st.PaddockBanned, st.LiveryBanned, st.LiveryBanUntil, st.LiveryBanReason, time.Now())
		var banUntilStr *string
		if st.LiveryBanUntil != nil {
			s := common.FormatBeijing(*st.LiveryBanUntil)
			banUntilStr = &s
		}
		fbBanStatus, fbRemSec, fbBanMsg := model.FormatFeedbackBanSummary(st.PaddockBanned, st.FeedbackBanned, st.FeedbackBanUntil, st.FeedbackBanReason, time.Now())
		var fbBanUntilStr *string
		if st.FeedbackBanUntil != nil {
			s := common.FormatBeijing(*st.FeedbackBanUntil)
			fbBanUntilStr = &s
		}
		isMod := st.IsLiveryModerator && banStatus == "active"
		modPendingSubs := 0
		modPendingFeedbacks := 0
		activeClaimedSubID := ""
		var activeClaimExpiresAtMs int64
		if isMod {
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
		modPendingCount := modPendingSubs + modPendingFeedbacks

		quota, _ := service.ComputeUserLiveryQuota(ctx, pool, uid, isMod, time.Now())

		respSeasons := seasons
		if seasonsUnchanged {
			respSeasons = nil
		}

		c.JSON(http.StatusOK, gin.H{
			"seasons":           respSeasons,
			"seasons_etag":      seasonsETag,
			"seasons_unchanged": seasonsUnchanged,
			"teams":             constant.LiveryTeams,
			"quota":             quota,
			"permissions": gin.H{
				"is_moderator":                 isMod,
				"mod_pending_count":            modPendingCount,
				"mod_pending_submissions":      modPendingSubs,
				"mod_pending_feedbacks":        modPendingFeedbacks,
				"active_claimed_submission_id": activeClaimedSubID,
				"active_claim_expires_at_ms":   activeClaimExpiresAtMs,
				"ban_status":                   banStatus,
				"remaining_sec":                remSec,
				"ban_until":                    banUntilStr,
				"ban_reason":                   st.LiveryBanReason,
				"ban_message":                  banMsg,
				"feedback_ban_status":          fbBanStatus,
				"feedback_remaining_sec":       fbRemSec,
				"feedback_ban_until":           fbBanUntilStr,
				"feedback_ban_reason":          st.FeedbackBanReason,
				"feedback_ban_message":         fbBanMsg,
			},
			"rules": gin.H{
				"max_png_bytes":       constant.MaxLiveryPNGBytes,
				"max_final_png_bytes": constant.MaxLiveryFinalPNGBytes,
				"cooldown_days":       []int{3, 7, 15, 30},
				"require_png_only":    false,
				"require_1_to_1":      true,
				"normalize_edges":     []int{1024, 2048},
			},
		})
	}
}

// MobileLiveryQuotaGet handles GET /v1/liveries/quota.
func MobileLiveryQuotaGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		banStatus, _, _ := model.FormatCooldownSummary(st.PaddockBanned, st.LiveryBanned, st.LiveryBanUntil, st.LiveryBanReason, time.Now())
		isMod := st.IsLiveryModerator && banStatus == "active"
		quota, err := service.ComputeUserLiveryQuota(ctx, pool, uid, isMod, time.Now())
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询下载流量配额失败")
			return
		}
		c.JSON(http.StatusOK, gin.H{"quota": quota})
	}
}

// MobileLiveryMarket handles GET /v1/liveries/market.
func MobileLiveryMarket(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		q := strings.TrimSpace(c.Query("q"))
		sortMode := strings.TrimSpace(c.DefaultQuery("sort", ""))
		if sortMode == "" {
			if q != "" {
				sortMode = "relevance"
			} else {
				sortMode = "recommended"
			}
		}
		switch sortMode {
		case "recommended", "relevance", "updated", "downloads":
		default:
			if q != "" {
				sortMode = "relevance"
			} else {
				sortMode = "recommended"
			}
		}
		if q != "" && sortMode == "recommended" {
			sortMode = "relevance"
		}
		if q == "" && sortMode == "relevance" {
			sortMode = "recommended"
		}

		typeFilter := strings.TrimSpace(c.DefaultQuery("type", "all"))
		yearFilterStr := strings.TrimSpace(c.DefaultQuery("year", "all"))
		eraFilter := strings.TrimSpace(c.DefaultQuery("era", "all"))
		limit, offset := parsePagination(c, 20, 50)

		var where []string
		var args []any
		addArg := func(v any) string {
			args = append(args, v)
			return fmt.Sprintf("$%d", len(args))
		}

		switch typeFilter {
		case "real":
			where = append(where, "p.category IN ('real_regular', 'real_special')")
		case "fictional":
			where = append(where, "p.category = 'fictional'")
		// Legacy filters kept for older clients compatibility.
		case "pack":
			where = append(where, "p.pack_kind IN ('full_set', 'pack')")
		case "livery":
			where = append(where, "EXISTS (SELECT 1 FROM livery_items i WHERE i.pack_id = p.id AND i.slot_type = 'livery')")
		case "helmet":
			where = append(where, "EXISTS (SELECT 1 FROM livery_items i WHERE i.pack_id = p.id AND i.slot_type IN ('helmet_1', 'helmet_2'))")
		case "suit":
			where = append(where, "EXISTS (SELECT 1 FROM livery_items i WHERE i.pack_id = p.id AND i.slot_type = 'suit')")
		}

		if yearFilterStr != "" && yearFilterStr != "all" {
			if yVal, err := strconv.Atoi(yearFilterStr); err == nil && yVal >= 1950 && yVal <= 2099 {
				where = append(where, fmt.Sprintf("p.season_year = %s", addArg(int16(yVal))))
			}
		}

		switch eraFilter {
		case "0":
			where = append(where, "EXISTS (SELECT 1 FROM livery_items i WHERE i.pack_id = p.id AND i.era = 0)")
		case "1":
			where = append(where, "EXISTS (SELECT 1 FROM livery_items i WHERE i.pack_id = p.id AND i.era = 1)")
		}

		var qLikeArg, matchAllTokens, fuzzyClause string
		if q != "" {
			qLikeArg = addArg("%" + q + "%")

			// Multi-token AND condition.
			tokens := strings.Fields(q)
			var tokenConds []string
			var anyTokenConds []string
			for _, tok := range tokens {
				if len(tokens) > 8 {
					break
				}
				tArg := addArg("%" + tok + "%")
				tokenConds = append(tokenConds, fmt.Sprintf("(p.title || ' ' || p.search_text) ILIKE %s", tArg))
				anyTokenConds = append(anyTokenConds, fmt.Sprintf("(p.title || ' ' || p.search_text) ILIKE %s", tArg))
			}

			fuzzyPat := constant.BuildFuzzySubseqPattern(q)
			var fuzzyCond string
			if fuzzyPat != "" {
				fArg := addArg(fuzzyPat)
				fuzzyCond = fmt.Sprintf("(p.title || ' ' || p.search_text) ~* %s", fArg)
			}

			matchAllTokens = "FALSE"
			if len(tokenConds) > 0 {
				matchAllTokens = "(" + strings.Join(tokenConds, " AND ") + ")"
			}
			matchAny := "FALSE"
			if len(anyTokenConds) > 0 {
				matchAny = "(" + strings.Join(anyTokenConds, " OR ") + ")"
			}
			fuzzyClause = "FALSE"
			if fuzzyCond != "" {
				fuzzyClause = fuzzyCond
			}

			where = append(where, fmt.Sprintf(`(
				p.title ILIKE %s
				OR p.search_text ILIKE %s
				OR EXISTS (SELECT 1 FROM livery_items li WHERE li.pack_id = p.id AND (li.display_team_name ILIKE %s OR li.driver_name ILIKE %s))
				OR %s
				OR %s
				OR %s
			)`, qLikeArg, qLikeArg, qLikeArg, qLikeArg, matchAllTokens, fuzzyClause, matchAny))
		}

		whereSQL := ""
		if len(where) > 0 {
			whereSQL = "WHERE " + strings.Join(where, " AND ")
		}

		var total int64
		countSQL := "SELECT COUNT(*) FROM livery_packs p " + whereSQL
		if err := pool.QueryRow(ctx, countSQL, args...).Scan(&total); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询涂装总数失败")
			return
		}

		type marketCard struct {
			ID            string  `json:"id"`
			Category      string  `json:"category"`
			PackKind      string  `json:"pack_kind"`
			IsOriginal    bool    `json:"is_original"`
			Era           *int16  `json:"era"`
			SeasonYear    *int16  `json:"season_year"`
			GPID          *int    `json:"gp_id"`
			GPName        string  `json:"gp_name"`
			Title         string  `json:"title"`
			CoverURL      string  `json:"cover_url"`
			CoverVersion  int64   `json:"cover_version"`
			BundleVersion int64   `json:"bundle_version"`
			DownloadCount int64   `json:"download_count"`
			OwnerUserID   string  `json:"owner_user_id"`
			OwnerUsername string  `json:"owner_username"`
			UpdatedAt     string  `json:"updated_at"`
			ItemCount     int     `json:"item_count"`
			HasLivery     bool    `json:"has_livery"`
			HasSuit       bool    `json:"has_suit"`
			HasHelmet     bool    `json:"has_helmet"`
			Eras          []int16 `json:"eras"`
		}

		// Personalized recommendation branch (browse mode only, no search query).
		if q == "" && sortMode == "recommended" {
			pageIDs := loadRecommendedPackPage(ctx, pool, uid, whereSQL, args, offset, limit)
			items := fetchMarketCardsByIDs(ctx, pool, pageIDs)
			c.JSON(http.StatusOK, gin.H{
				"total": total,
				"items": items,
			})
			return
		}

		rankExpr := "0"
		if q != "" {
			qPrefixArg := addArg(q + "%")
			qExactArg := addArg(q)
			rankExpr = fmt.Sprintf(`CASE
				WHEN lower(p.title) = lower(%s) THEN 0
				WHEN lower(p.title) LIKE lower(%s) THEN 1
				WHEN p.title ILIKE %s THEN 2
				WHEN p.search_text ILIKE %s THEN 3
				WHEN %s THEN 4
				WHEN %s THEN 5
				ELSE 6
			END`, qExactArg, qPrefixArg, qLikeArg, qLikeArg, matchAllTokens, fuzzyClause)
		}

		orderSQL := "p.updated_at DESC, p.download_count DESC"
		if q != "" && sortMode == "relevance" {
			orderSQL = "rel_rank ASC, p.download_count DESC, p.updated_at DESC"
		} else if sortMode == "downloads" {
			orderSQL = "p.download_count DESC, p.updated_at DESC"
		}

		outerOrderSQL := strings.ReplaceAll(orderSQL, "p.", "pg.")
		limArg := addArg(limit)
		offArg := addArg(offset)
		listSQL := fmt.Sprintf(`
			WITH paged AS (
				SELECT
					p.id, p.category, p.pack_kind, p.is_original, p.era, p.season_year, p.gp_id,
					COALESCE(g.gp_name, '') AS gp_name, p.title, p.cover_key, p.cover_backend,
					p.cover_version, p.bundle_version, p.download_count,
					p.owner_user_id, COALESCE(u.username, '') AS owner_username, p.updated_at,
					%s AS rel_rank
				FROM livery_packs p
				LEFT JOIN livery_gp_catalog g ON g.id = p.gp_id
				LEFT JOIN users u ON u.id = p.owner_user_id
				%s
				ORDER BY %s
				LIMIT %s OFFSET %s
			),
			item_stats AS (
				SELECT
					i.pack_id,
					COUNT(*)::int AS item_count,
					BOOL_OR(i.slot_type = 'livery') AS has_livery,
					BOOL_OR(i.slot_type = 'suit') AS has_suit,
					BOOL_OR(i.slot_type IN ('helmet_1', 'helmet_2')) AS has_helmet,
					COALESCE(ARRAY_AGG(DISTINCT i.era ORDER BY i.era), '{}'::smallint[]) AS eras
				FROM livery_items i
				INNER JOIN paged pg ON pg.id = i.pack_id
				GROUP BY i.pack_id
			)
			SELECT
				pg.id, pg.category, pg.pack_kind, pg.is_original, pg.era, pg.season_year, pg.gp_id,
				pg.gp_name, pg.title, pg.cover_key, pg.cover_backend,
				pg.cover_version, pg.bundle_version, pg.download_count,
				pg.owner_user_id, pg.owner_username, pg.updated_at,
				COALESCE(s.item_count, 0),
				COALESCE(s.has_livery, FALSE),
				COALESCE(s.has_suit, FALSE),
				COALESCE(s.has_helmet, FALSE),
				COALESCE(s.eras, '{}'::smallint[]),
				pg.rel_rank
			FROM paged pg
			LEFT JOIN item_stats s ON s.pack_id = pg.id
			ORDER BY %s
		`, rankExpr, whereSQL, orderSQL, limArg, offArg, outerOrderSQL)

		rows, err := pool.Query(ctx, listSQL, args...)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询涂装市场失败")
			return
		}
		defer rows.Close()

		urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
		items := make([]marketCard, 0, limit)
		for rows.Next() {
			var id, ownerID uuid.UUID
			var category, packKind, gpName, title, coverKey, coverBackend, ownerName string
			var isOrig bool
			var era, seasonYear *int16
			var gpID *int
			var coverVer, bundleVer, dlCount int64
			var updatedAt time.Time
			var itemCount, relRank int
			var hasLiv, hasSuit, hasHelm bool
			var eras []int16
			if err := rows.Scan(
				&id, &category, &packKind, &isOrig, &era, &seasonYear, &gpID,
				&gpName, &title, &coverKey, &coverBackend,
				&coverVer, &bundleVer, &dlCount,
				&ownerID, &ownerName, &updatedAt,
				&itemCount, &hasLiv, &hasSuit, &hasHelm, &eras, &relRank,
			); err != nil {
				common.MobileError(c, http.StatusInternalServerError, "解析市场条目失败")
				return
			}
			_ = relRank
			items = append(items, marketCard{
				ID:            id.String(),
				Category:      category,
				PackKind:      packKind,
				IsOriginal:    isOrig,
				Era:           era,
				SeasonYear:    seasonYear,
				GPID:          gpID,
				GPName:        gpName,
				Title:         title,
				CoverURL:      urlResolver.PreviewURL(coverKey, coverBackend),
				CoverVersion:  coverVer,
				BundleVersion: bundleVer,
				DownloadCount: dlCount,
				OwnerUserID:   ownerID.String(),
				OwnerUsername: ownerName,
				UpdatedAt:     common.FormatBeijing(updatedAt),
				ItemCount:     itemCount,
				HasLivery:     hasLiv,
				HasSuit:       hasSuit,
				HasHelmet:     hasHelm,
				Eras:          eras,
			})
		}

		c.JSON(http.StatusOK, gin.H{
			"total": total,
			"items": items,
		})
	}
}

type liveryMarketCardResp struct {
	ID            string  `json:"id"`
	Category      string  `json:"category"`
	PackKind      string  `json:"pack_kind"`
	IsOriginal    bool    `json:"is_original"`
	Era           *int16  `json:"era"`
	SeasonYear    *int16  `json:"season_year"`
	GPID          *int    `json:"gp_id"`
	GPName        string  `json:"gp_name"`
	Title         string  `json:"title"`
	CoverURL      string  `json:"cover_url"`
	CoverVersion  int64   `json:"cover_version"`
	BundleVersion int64   `json:"bundle_version"`
	DownloadCount int64   `json:"download_count"`
	OwnerUserID   string  `json:"owner_user_id"`
	OwnerUsername string  `json:"owner_username"`
	UpdatedAt     string  `json:"updated_at"`
	ItemCount     int     `json:"item_count"`
	HasLivery     bool    `json:"has_livery"`
	HasSuit       bool    `json:"has_suit"`
	HasHelmet     bool    `json:"has_helmet"`
	Eras          []int16 `json:"eras"`
}

func loadRecommendedPackPage(ctx context.Context, pool *pgxpool.Pool, uid uuid.UUID, whereSQL string, baseArgs []any, offset, limit int) []uuid.UUID {
	recArgs := append(append([]any{}, baseArgs...), uid)
	uidArg := fmt.Sprintf("$%d", len(recArgs))
	candSQL := fmt.Sprintf(`
		WITH cands AS (
			SELECT
				p.id, p.category, p.is_original, p.era, p.season_year, p.owner_user_id,
				p.download_count, p.view_count, p.bundle_version, p.created_at, p.updated_at,
				COALESCE(dl.downloaded_version, 0)::bigint AS dl_ver
			FROM livery_packs p
			LEFT JOIN livery_pack_downloads dl ON dl.pack_id = p.id AND dl.user_id = %s
			%s
			ORDER BY p.download_count DESC, p.updated_at DESC
			LIMIT 300
		),
		istats AS (
			SELECT
				i.pack_id,
				COUNT(*)::int AS item_count,
				COALESCE(ARRAY_AGG(DISTINCT i.era ORDER BY i.era), '{}'::smallint[]) AS eras
			FROM livery_items i
			INNER JOIN cands c ON c.id = i.pack_id
			GROUP BY i.pack_id
		)
		SELECT
			c.id, c.category, c.is_original, c.era, c.season_year, c.owner_user_id,
			c.download_count, c.view_count, COALESCE(s.item_count, 0),
			COALESCE(s.eras, '{}'::smallint[]), c.bundle_version, c.created_at, c.updated_at, c.dl_ver
		FROM cands c
		LEFT JOIN istats s ON s.pack_id = c.id
	`, uidArg, whereSQL)

	rows, err := pool.Query(ctx, candSQL, recArgs...)
	if err != nil {
		return nil
	}
	candidates := make([]service.RecommendCandidate, 0, 64)
	for rows.Next() {
		var rc service.RecommendCandidate
		if sErr := rows.Scan(
			&rc.ID, &rc.Category, &rc.IsOriginal, &rc.Era, &rc.SeasonYear, &rc.OwnerUserID,
			&rc.DownloadCount, &rc.ViewCount, &rc.ItemCount,
			&rc.Eras, &rc.BundleVersion, &rc.CreatedAt, &rc.UpdatedAt, &rc.DownloadedVersion,
		); sErr == nil {
			candidates = append(candidates, rc)
		}
	}
	rows.Close()

	now := time.Now()
	profile := service.NewUserRecommendProfile()
	// Download signals (weight 3.0).
	if dRows, dErr := pool.Query(ctx, `
		SELECT p.category, p.era, p.season_year, p.owner_user_id, d.last_downloaded_at,
		       COALESCE((SELECT ARRAY_AGG(DISTINCT i.era) FROM livery_items i WHERE i.pack_id = p.id), '{}'::smallint[])
		FROM livery_pack_downloads d
		JOIN livery_packs p ON p.id = d.pack_id
		WHERE d.user_id = $1
		ORDER BY d.last_downloaded_at DESC
		LIMIT 60
	`, uid); dErr == nil {
		for dRows.Next() {
			var cat string
			var era, year *int16
			var owner uuid.UUID
			var ts time.Time
			var eras []int16
			if dRows.Scan(&cat, &era, &year, &owner, &ts, &eras) == nil {
				days := max(0.0, now.Sub(ts).Hours()/24.0)
				_ = days
				profile.AddSignal(cat, era, eras, year, owner, 3.0)
			}
		}
		dRows.Close()
	}
	// View signals (weight 1.0 with 21-day decay).
	if vRows, vErr := pool.Query(ctx, `
		SELECT p.category, p.era, p.season_year, p.owner_user_id, v.last_viewed_at,
		       COALESCE((SELECT ARRAY_AGG(DISTINCT i.era) FROM livery_items i WHERE i.pack_id = p.id), '{}'::smallint[])
		FROM livery_pack_views v
		JOIN livery_packs p ON p.id = v.pack_id
		WHERE v.user_id = $1 AND v.last_viewed_at > now() - interval '60 days'
		ORDER BY v.last_viewed_at DESC
		LIMIT 80
	`, uid); vErr == nil {
		for vRows.Next() {
			var cat string
			var era, year *int16
			var owner uuid.UUID
			var ts time.Time
			var eras []int16
			if vRows.Scan(&cat, &era, &year, &owner, &ts, &eras) == nil {
				days := now.Sub(ts).Hours() / 24.0
				if days < 0 {
					days = 0
				}
				w := math.Exp(-days / 21.0)
				profile.AddSignal(cat, era, eras, year, owner, w)
			}
		}
		vRows.Close()
	}

	ranked := service.RankLiveryCandidates(candidates, profile, uid, now)
	if offset >= len(ranked) {
		return nil
	}
	end := offset + limit
	if end > len(ranked) {
		end = len(ranked)
	}
	return ranked[offset:end]
}

func fetchMarketCardsByIDs(ctx context.Context, pool *pgxpool.Pool, ids []uuid.UUID) []liveryMarketCardResp {
	if len(ids) == 0 {
		return []liveryMarketCardResp{}
	}
	rows, err := pool.Query(ctx, `
		WITH item_stats AS (
			SELECT
				i.pack_id,
				COUNT(*)::int AS item_count,
				BOOL_OR(i.slot_type = 'livery') AS has_livery,
				BOOL_OR(i.slot_type = 'suit') AS has_suit,
				BOOL_OR(i.slot_type IN ('helmet_1', 'helmet_2')) AS has_helmet,
				COALESCE(ARRAY_AGG(DISTINCT i.era ORDER BY i.era), '{}'::smallint[]) AS eras
			FROM livery_items i
			WHERE i.pack_id = ANY($1)
			GROUP BY i.pack_id
		)
		SELECT
			p.id, p.category, p.pack_kind, p.is_original, p.era, p.season_year, p.gp_id,
			COALESCE(g.gp_name, ''), p.title, p.cover_key, p.cover_backend,
			p.cover_version, p.bundle_version, p.download_count,
			p.owner_user_id, COALESCE(u.username, ''), p.updated_at,
			COALESCE(s.item_count, 0),
			COALESCE(s.has_livery, FALSE),
			COALESCE(s.has_suit, FALSE),
			COALESCE(s.has_helmet, FALSE),
			COALESCE(s.eras, '{}'::smallint[])
		FROM livery_packs p
		LEFT JOIN livery_gp_catalog g ON g.id = p.gp_id
		LEFT JOIN users u ON u.id = p.owner_user_id
		LEFT JOIN item_stats s ON s.pack_id = p.id
		WHERE p.id = ANY($1)
	`, ids)
	if err != nil {
		return []liveryMarketCardResp{}
	}
	defer rows.Close()

	urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
	byID := make(map[uuid.UUID]liveryMarketCardResp, len(ids))
	for rows.Next() {
		var id, ownerID uuid.UUID
		var category, packKind, gpName, title, coverKey, coverBackend, ownerName string
		var isOrig bool
		var era, seasonYear *int16
		var gpID *int
		var coverVer, bundleVer, dlCount int64
		var updatedAt time.Time
		var itemCount int
		var hasLiv, hasSuit, hasHelm bool
		var eras []int16
		if err := rows.Scan(
			&id, &category, &packKind, &isOrig, &era, &seasonYear, &gpID,
			&gpName, &title, &coverKey, &coverBackend,
			&coverVer, &bundleVer, &dlCount,
			&ownerID, &ownerName, &updatedAt,
			&itemCount, &hasLiv, &hasSuit, &hasHelm, &eras,
		); err != nil {
			continue
		}
		byID[id] = liveryMarketCardResp{
			ID:            id.String(),
			Category:      category,
			PackKind:      packKind,
			IsOriginal:    isOrig,
			Era:           era,
			SeasonYear:    seasonYear,
			GPID:          gpID,
			GPName:        gpName,
			Title:         title,
			CoverURL:      urlResolver.PreviewURL(coverKey, coverBackend),
			CoverVersion:  coverVer,
			BundleVersion: bundleVer,
			DownloadCount: dlCount,
			OwnerUserID:   ownerID.String(),
			OwnerUsername: ownerName,
			UpdatedAt:     common.FormatBeijing(updatedAt),
			ItemCount:     itemCount,
			HasLivery:     hasLiv,
			HasSuit:       hasSuit,
			HasHelmet:     hasHelm,
			Eras:          eras,
		}
	}
	out := make([]liveryMarketCardResp, 0, len(ids))
	for _, id := range ids {
		if card, ok := byID[id]; ok {
			out = append(out, card)
		}
	}
	return out
}

func recordLiveryPackViewAsync(pool *pgxpool.Pool, packID, uid uuid.UUID) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var bumped bool
		err := pool.QueryRow(ctx, `
			INSERT INTO livery_pack_views (pack_id, user_id, view_count, first_viewed_at, last_viewed_at)
			VALUES ($1, $2, 1, now(), now())
			ON CONFLICT (pack_id, user_id) DO UPDATE
			SET view_count = CASE
					WHEN livery_pack_views.last_viewed_at < now() - interval '60 seconds'
					THEN livery_pack_views.view_count + 1
					ELSE livery_pack_views.view_count
				END,
				last_viewed_at = now()
			RETURNING (xmax = 0) OR (view_count > 1 AND last_viewed_at >= now() - interval '1 second')
		`, packID, uid).Scan(&bumped)
		if err != nil {
			return
		}
		// Only increment pack total view_count once per 60s cooldown window per user.
		_, _ = pool.Exec(ctx, `
			UPDATE livery_packs p
			SET view_count = COALESCE((SELECT SUM(v.view_count) FROM livery_pack_views v WHERE v.pack_id = p.id), 0)
			WHERE p.id = $1
		`, packID)
		_ = bumped
	}()
}

// MobileLiveryPackDetail handles GET /v1/liveries/packs/:id.
func MobileLiveryPackDetail(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		packID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的涂装包 ID")
			return
		}

		var category, packKind, gpName, title, desc, coverKey, coverBackend, ownerName, lastUpdateNote string
		var isOriginal bool
		var era, seasonYear *int16
		var gpID *int
		var coverVer, bundleVer, dlCount int64
		var ownerID uuid.UUID
		var createdAt, updatedAt time.Time
		err = pool.QueryRow(ctx, `
			SELECT p.category, p.pack_kind, p.is_original, p.era, p.season_year, p.gp_id,
			       COALESCE(g.gp_name, ''), p.title, p.description, p.cover_key, p.cover_backend,
			       p.cover_version, p.bundle_version, p.download_count, p.last_update_note,
			       p.owner_user_id, COALESCE(u.username, ''), p.created_at, p.updated_at
			FROM livery_packs p
			LEFT JOIN livery_gp_catalog g ON g.id = p.gp_id
			LEFT JOIN users u ON u.id = p.owner_user_id
			WHERE p.id = $1
		`, packID).Scan(
			&category, &packKind, &isOriginal, &era, &seasonYear, &gpID,
			&gpName, &title, &desc, &coverKey, &coverBackend,
			&coverVer, &bundleVer, &dlCount, &lastUpdateNote,
			&ownerID, &ownerName, &createdAt, &updatedAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusNotFound, "涂装不存在或已下架")
			return
		}
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询涂装详情失败")
			return
		}

		var myVer int64
		_ = pool.QueryRow(ctx, `
			SELECT downloaded_version FROM livery_pack_downloads
			WHERE pack_id = $1 AND user_id = $2
		`, packID, uid).Scan(&myVer)

		isMod := false
		if acct, aErr := loadLiveryAccountState(ctx, pool, uid); aErr == nil {
			bStat, _, _ := model.FormatCooldownSummary(acct.PaddockBanned, acct.LiveryBanned, acct.LiveryBanUntil, acct.LiveryBanReason, time.Now())
			isMod = acct.IsLiveryModerator && bStat == "active"
		}
		var hasPendingUpdate bool
		_ = pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM livery_submissions
				WHERE target_pack_id = $1 AND status IN ('pending', 'claimed', 'publishing')
			)
		`, packID).Scan(&hasPendingUpdate)

		var totalBlobSize int64
		var uniqueAuthorCount int
		var soleAuthorIDStr string
		_ = pool.QueryRow(ctx, `
			SELECT COALESCE(SUM(blob_size), 0)::bigint,
			       COUNT(DISTINCT author_user_id)::int,
			       CASE WHEN COUNT(DISTINCT author_user_id) = 1 THEN MIN(author_user_id::text) ELSE '' END
			FROM livery_items
			WHERE pack_id = $1
		`, packID).Scan(&totalBlobSize, &uniqueAuthorCount, &soleAuthorIDStr)

		isEditLocked, editLockMessage := queryLockStatusSummary(ctx, pool, lockTargetSpec{
			Category:     category,
			TargetPackID: &packID,
		})

		etagSeed := fmt.Sprintf("%s|%d|%d|%d|%d|%v|%v|%v|%d|%d|%s|%v|%s|%s",
			packID.String(), bundleVer, updatedAt.UnixNano(), dlCount, myVer, isMod, hasPendingUpdate,
			ownerID == uid, totalBlobSize, uniqueAuthorCount, lastUpdateNote, isEditLocked, editLockMessage, title)
		etag := computeShortETag([]byte(etagSeed))
		recordLiveryPackViewAsync(pool, packID, uid)
		if headerMatchesETag(c, etag) {
			c.Header("ETag", etag)
			c.Header("Cache-Control", "private, no-cache")
			c.Status(http.StatusNotModified)
			return
		}

		rows, err := pool.Query(ctx, `
			SELECT i.id, i.era, i.team_id, i.slot_type, i.car_or_driver_id,
			       i.paint_metallic, i.finish_matte, i.canonical_name,
			       i.display_team_id, i.display_team_name, i.driver_id, i.driver_name,
			       i.preview_key, i.storage_backend, i.blob_sha256, i.blob_size,
			       i.item_version, i.author_user_id, COALESCE(u.username, ''), i.updated_at
			FROM livery_items i
			LEFT JOIN users u ON u.id = i.author_user_id
			WHERE i.pack_id = $1
			ORDER BY i.sort_order ASC, i.era ASC, i.team_id ASC, i.slot_type ASC
		`, packID)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询涂装子项失败")
			return
		}
		defer rows.Close()

		type detailItem struct {
			ID              string `json:"id"`
			Era             int16  `json:"era"`
			EraName         string `json:"era_name"`
			TeamID          int16  `json:"team_id"`
			TeamName        string `json:"team_name"`
			DisplayTeamID   string `json:"display_team_id"`
			DisplayTeamName string `json:"display_team_name"`
			DriverID        string `json:"driver_id"`
			DriverName      string `json:"driver_name"`
			SlotType        string `json:"slot_type"`
			SlotLabel       string `json:"slot_label"`
			CarOrDriverID   int16  `json:"car_or_driver_id"`
			PaintMetallic   int16  `json:"paint_metallic"`
			FinishMatte     int16  `json:"finish_matte"`
			CanonicalName   string `json:"canonical_name"`
			PreviewURL      string `json:"preview_url"`
			BlobSHA256      string `json:"blob_sha256"`
			BlobSize        int    `json:"blob_size"`
			ItemVersion     int64  `json:"item_version"`
			AuthorUserID    string `json:"author_user_id"`
			AuthorUsername  string `json:"author_username"`
			UpdatedAt       string `json:"updated_at"`
		}

		urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
		items := make([]detailItem, 0, 16)
		contribSeen := make(map[string]struct{})
		contributors := make([]string, 0, 8)
		for rows.Next() {
			var iid, aUID uuid.UUID
			var iEra, teamID, carDrvID, paintM, finishM int16
			var slotType, canon, dispTeamID, dispTeamName, drvID, drvName, prevKey, backend, sha, aName string
			var bSize int
			var itemVer int64
			var iUpdated time.Time
			if err := rows.Scan(
				&iid, &iEra, &teamID, &slotType, &carDrvID,
				&paintM, &finishM, &canon,
				&dispTeamID, &dispTeamName, &drvID, &drvName,
				&prevKey, &backend, &sha, &bSize,
				&itemVer, &aUID, &aName, &iUpdated,
			); err != nil {
				common.MobileError(c, http.StatusInternalServerError, "解析子项失败")
				return
			}
			teamName := fmt.Sprintf("Team #%d", teamID)
			if t, ok := constant.LookupLiveryTeam(teamID); ok {
				teamName = t.TeamName
			}
			if aName != "" {
				if _, ok := contribSeen[aName]; !ok {
					contribSeen[aName] = struct{}{}
					contributors = append(contributors, aName)
				}
			}
			items = append(items, detailItem{
				ID:              iid.String(),
				Era:             iEra,
				EraName:         constant.EraShortName(iEra),
				TeamID:          teamID,
				TeamName:        teamName,
				DisplayTeamID:   dispTeamID,
				DisplayTeamName: dispTeamName,
				DriverID:        drvID,
				DriverName:      drvName,
				SlotType:        slotType,
				SlotLabel:       constant.SlotDisplayLabel(slotType, drvName),
				CarOrDriverID:   carDrvID,
				PaintMetallic:   paintM,
				FinishMatte:     finishM,
				CanonicalName:   canon,
				PreviewURL:      urlResolver.PreviewURL(prevKey, backend),
				BlobSHA256:      sha,
				BlobSize:        bSize,
				ItemVersion:     itemVer,
				AuthorUserID:    aUID.String(),
				AuthorUsername:  aName,
				UpdatedAt:       common.FormatBeijing(iUpdated),
			})
		}

		c.Header("ETag", etag)
		c.Header("Cache-Control", "private, no-cache")
		c.JSON(http.StatusOK, gin.H{
			"pack": gin.H{
				"id":                    packID.String(),
				"category":              category,
				"pack_kind":             packKind,
				"is_original":           isOriginal,
				"era":                   era,
				"season_year":           seasonYear,
				"gp_id":                 gpID,
				"gp_name":               gpName,
				"title":                 title,
				"description":           desc,
				"cover_url":             urlResolver.PreviewURL(coverKey, coverBackend),
				"cover_version":         coverVer,
				"bundle_version":           bundleVer,
				"download_count":           dlCount,
				"last_update_note":         lastUpdateNote,
				"is_edit_locked":           isEditLocked,
				"edit_lock_message":        editLockMessage,
				"owner_user_id":         ownerID.String(),
				"owner_username":        ownerName,
				"contributors":          contributors,
				"created_at":            common.FormatBeijing(createdAt),
				"updated_at":            common.FormatBeijing(updatedAt),
				"my_downloaded_version": myVer,
				"has_update":            myVer > 0 && bundleVer > myVer,
				"can_owner_edit":           ownerID == uid && category == "fictional" && isOriginal,
				"can_collaborate":          category != "fictional" || !isOriginal,
				"is_moderator":             isMod,
				"has_pending_update":       hasPendingUpdate,
				"total_blob_size":          totalBlobSize,
				"unique_contributor_count": uniqueAuthorCount,
				"sole_contributor_user_id": soleAuthorIDStr,
				"is_sole_contributor_self": uniqueAuthorCount == 1 && soleAuthorIDStr == uid.String(),
			},
			"items": items,
		})
	}
}

// MobileLiveryMatchReal handles GET /v1/liveries/match-real.
func MobileLiveryMatchReal(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		category := strings.TrimSpace(c.Query("category"))
		yearVal, err := strconv.Atoi(c.Query("year"))
		if err != nil || yearVal < 1950 || yearVal > 2099 {
			common.MobileError(c, http.StatusBadRequest, "无效的年份")
			return
		}
		eraVal, err := strconv.Atoi(c.Query("era"))
		if err != nil || (eraVal != 0 && eraVal != 1) {
			common.MobileError(c, http.StatusBadRequest, "无效的车型时代")
			return
		}
		var gpIDPtr *int
		var gpName string
		if category == "real_special" {
			gVal, gErr := strconv.Atoi(c.Query("gp_id"))
			if gErr != nil || gVal <= 0 {
				common.MobileError(c, http.StatusBadRequest, "请选择大奖赛")
				return
			}
			_, _, _, gName, err := model.LookupGPCatalogEntry(ctx, pool, gVal)
			if err != nil {
				common.MobileError(c, http.StatusNotFound, "未找到所选大奖赛")
				return
			}
			gpIDPtr = &gVal
			gpName = gName
		} else if category != "real_regular" {
			common.MobileError(c, http.StatusBadRequest, "仅支持 real_regular / real_special 查询")
			return
		}

		var sessPtr *uuid.UUID
		if sStr := strings.TrimSpace(c.Query("session_id")); sStr != "" {
			if parsed, pErr := uuid.Parse(sStr); pErr == nil {
				sessPtr = &parsed
			}
		}
		y16 := int16(yearVal)
		e16 := int16(eraVal)

		oppExists, _ := model.HasOppositeRealEraPack(ctx, pool, category, y16, e16, gpIDPtr)
		expectedTitle := constant.StandardRealTitleWithEraSuffix(category, y16, gpName, e16, oppExists)
		packID, title, bundleVer, found, err := model.FindCanonicalRealPack(ctx, pool, category, int16(yearVal), int16(eraVal), gpIDPtr)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询现实涂装索引失败")
			return
		}
		if !found {
			conflict, _ := checkLiveryConflict(ctx, pool, lockTargetSpec{
				Category:   category,
				SeasonYear: &y16,
				Era:        &e16,
				GPID:       gpIDPtr,
			}, sessPtr, nil, false)
			isLocked := conflict != nil
			lockMsg := ""
			if conflict != nil {
				lockMsg = conflict.Message
			}
			c.JSON(http.StatusOK, gin.H{
				"exists":              false,
				"opposite_era_exists": oppExists,
				"expected_title":      expectedTitle,
				"occupied_slots":      []any{},
				"is_locked":           isLocked,
				"lock_message":        lockMsg,
			})
			return
		}

		rows, err := pool.Query(ctx, `
			SELECT i.era, i.team_id, i.slot_type, i.paint_metallic, i.finish_matte,
			       i.preview_key, i.storage_backend, i.item_version, COALESCE(u.username, '')
			FROM livery_items i
			LEFT JOIN users u ON u.id = i.author_user_id
			WHERE i.pack_id = $1
		`, packID)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "读取占用槽位失败")
			return
		}
		defer rows.Close()

		type occupiedSlot struct {
			SlotKey        string `json:"slot_key"`
			Era            int16  `json:"era"`
			TeamID         int16  `json:"team_id"`
			SlotType       string `json:"slot_type"`
			PaintMetallic  int16  `json:"paint_metallic"`
			FinishMatte    int16  `json:"finish_matte"`
			PreviewURL     string `json:"preview_url"`
			ItemVersion    int64  `json:"item_version"`
			AuthorUsername string `json:"author_username"`
		}
		urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
		var occupied []occupiedSlot
		for rows.Next() {
			var e, tID, pM, fM int16
			var sType, pKey, backend, author string
			var iVer int64
			if err := rows.Scan(&e, &tID, &sType, &pM, &fM, &pKey, &backend, &iVer, &author); err == nil {
				occupied = append(occupied, occupiedSlot{
					SlotKey:        constant.SlotCompositeKey(e, tID, sType),
					Era:            e,
					TeamID:         tID,
					SlotType:       sType,
					PaintMetallic:  pM,
					FinishMatte:    fM,
					PreviewURL:     urlResolver.PreviewURL(pKey, backend),
					ItemVersion:    iVer,
					AuthorUsername: author,
				})
			}
		}

		conflict, _ := checkLiveryConflict(ctx, pool, lockTargetSpec{
			Category:     category,
			TargetPackID: &packID,
			SeasonYear:   &y16,
			Era:          &e16,
			GPID:         gpIDPtr,
		}, sessPtr, nil, false)
		isLocked := conflict != nil
		lockMsg := ""
		if conflict != nil {
			lockMsg = conflict.Message
		}

		c.JSON(http.StatusOK, gin.H{
			"exists":              true,
			"opposite_era_exists": oppExists,
			"existing_pack_id":    packID.String(),
			"title":               title,
			"expected_title":      expectedTitle,
			"bundle_version":      bundleVer,
			"occupied_slots":      occupied,
			"is_locked":           isLocked,
			"lock_message":        lockMsg,
		})
	}
}

// MobileLiveryPackDownload handles POST /v1/liveries/packs/:id/download.
func MobileLiveryPackDownload(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		packID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的涂装包 ID")
			return
		}

		haveSet := make(map[string]struct{})
		if c.Request.Body != nil {
			if rawBody, rErr := io.ReadAll(io.LimitReader(c.Request.Body, 512*1024)); rErr == nil && len(bytesTrimSpace(rawBody)) > 0 {
				var req struct {
					HaveSHA256s []string `json:"have_sha256s"`
				}
				if json.Unmarshal(rawBody, &req) == nil {
					for _, s := range req.HaveSHA256s {
						clean := strings.ToLower(strings.TrimSpace(s))
						if len(clean) == 64 {
							haveSet[clean] = struct{}{}
						}
					}
				}
			}
		}

		isMod := false
		if acct, aErr := loadLiveryAccountState(ctx, pool, uid); aErr == nil {
			bStat, _, _ := model.FormatCooldownSummary(acct.PaddockBanned, acct.LiveryBanned, acct.LiveryBanUntil, acct.LiveryBanReason, time.Now())
			isMod = acct.IsLiveryModerator && bStat == "active"
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "创建事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var title, category, packKind, coverKey, coverBackend string
		var bundleVer, dlCount int64
		var era, seasonYear *int16
		err = tx.QueryRow(ctx, `
			SELECT title, category, pack_kind, era, season_year, cover_key, cover_backend, bundle_version, download_count
			FROM livery_packs WHERE id = $1
		`, packID).Scan(&title, &category, &packKind, &era, &seasonYear, &coverKey, &coverBackend, &bundleVer, &dlCount)
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusNotFound, "涂装不存在或已下架")
			return
		}
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询涂装失败")
			return
		}

		rows, err := tx.Query(ctx, `
			SELECT i.id, i.era, i.team_id, i.slot_type, i.car_or_driver_id,
			       i.paint_metallic, i.finish_matte, i.canonical_name,
			       i.display_team_id, i.display_team_name, i.driver_id, i.driver_name,
			       i.preview_key, i.blob_key, i.storage_backend, i.blob_sha256, i.blob_size,
			       i.item_version, COALESCE(u.username, '')
			FROM livery_items i
			LEFT JOIN users u ON u.id = i.author_user_id
			WHERE i.pack_id = $1
			ORDER BY i.sort_order ASC, i.era ASC, i.team_id ASC, i.slot_type ASC
		`, packID)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "读取涂装文件列表失败")
			return
		}

		type rawItemRow struct {
			iid             uuid.UUID
			era             int16
			teamID          int16
			slotType        string
			carDrvID        int16
			paintM          int16
			finishM         int16
			canon           string
			displayTeamID   string
			displayTeamName string
			driverID        string
			driverName      string
			prevKey         string
			blobKey         string
			backend         string
			sha             string
			bSize           int
			itemVer         int64
			author          string
		}
		var rawItems []rawItemRow
		var requiredBytes int64
		for rows.Next() {
			var r rawItemRow
			if err := rows.Scan(
				&r.iid, &r.era, &r.teamID, &r.slotType, &r.carDrvID,
				&r.paintM, &r.finishM, &r.canon,
				&r.displayTeamID, &r.displayTeamName, &r.driverID, &r.driverName,
				&r.prevKey, &r.blobKey, &r.backend,
				&r.sha, &r.bSize, &r.itemVer, &r.author,
			); err != nil {
				rows.Close()
				common.MobileError(c, http.StatusInternalServerError, "解析下载列表失败")
				return
			}
			rawItems = append(rawItems, r)
			if _, ok := haveSet[strings.ToLower(strings.TrimSpace(r.sha))]; !ok && r.bSize > 0 {
				requiredBytes += int64(r.bSize)
			}
		}
		rows.Close()

		dlNow := time.Now()
		ym := service.CurrentLiveryQuotaMonth(dlNow)
		if _, err := tx.Exec(ctx, `
			INSERT INTO user_livery_quota_usage (user_id, year_month, used_bytes)
			VALUES ($1, $2, 0)
			ON CONFLICT (user_id, year_month) DO NOTHING
		`, uid, ym); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "初始化本月下载流量记录失败")
			return
		}
		var lockedUsed int64
		if err := tx.QueryRow(ctx, `
			SELECT used_bytes FROM user_livery_quota_usage
			WHERE user_id = $1 AND year_month = $2
			FOR UPDATE
		`, uid, ym).Scan(&lockedUsed); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "锁定本月下载流量失败")
			return
		}
		quota, qErr := service.ComputeUserLiveryQuota(ctx, tx, uid, isMod, dlNow)
		if qErr != nil {
			common.MobileError(c, http.StatusInternalServerError, "计算下载流量配额失败")
			return
		}
		if !isMod && requiredBytes > 0 && quota.UsedBytes+requiredBytes > quota.LimitBytes {
			c.JSON(http.StatusTooManyRequests, gin.H{
				"error":          "本月下载流量不足",
				"code":           "quota_exceeded",
				"required_bytes": requiredBytes,
				"quota":          quota,
			})
			return
		}
		if requiredBytes > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE user_livery_quota_usage
				SET used_bytes = used_bytes + $3, updated_at = now()
				WHERE user_id = $1 AND year_month = $2
			`, uid, ym, requiredBytes); err != nil {
				common.MobileError(c, http.StatusInternalServerError, "扣减本月下载流量失败")
				return
			}
			quota.UsedBytes += requiredBytes
			if !quota.Unlimited {
				quota.RemainingBytes = max(int64(0), quota.LimitBytes-quota.UsedBytes)
			}
		}

		if _, err = tx.Exec(ctx, `
			INSERT INTO livery_pack_downloads (pack_id, user_id, downloaded_version)
			VALUES ($1, $2, $3)
			ON CONFLICT (pack_id, user_id) DO UPDATE
			SET downloaded_version = EXCLUDED.downloaded_version,
			    last_downloaded_at = now()
		`, packID, uid, bundleVer); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "记录下载失败")
			return
		}

		// Requirement #4: Count every download, repeat download, and update synchronization.
		_ = tx.QueryRow(ctx, `
			UPDATE livery_packs SET download_count = download_count + 1
			WHERE id = $1 RETURNING download_count
		`, packID).Scan(&dlCount)

		type downloadItem struct {
			ID              string `json:"id"`
			Era             int16  `json:"era"`
			TeamID          int16  `json:"team_id"`
			TeamName        string `json:"team_name"`
			DisplayTeamID   string `json:"display_team_id,omitempty"`
			DisplayTeamName string `json:"display_team_name,omitempty"`
			DriverID        string `json:"driver_id,omitempty"`
			DriverName      string `json:"driver_name,omitempty"`
			SlotType        string `json:"slot_type"`
			CarOrDriverID   int16  `json:"car_or_driver_id"`
			PaintMetallic   int16  `json:"paint_metallic"`
			FinishMatte     int16  `json:"finish_matte"`
			CanonicalName   string `json:"canonical_name"`
			PreviewURL      string `json:"preview_url"`
			BlobURL         string `json:"blob_url"`
			CDNURL          string `json:"cdn_url,omitempty"`
			BlobSHA256      string `json:"blob_sha256"`
			BlobSize        int    `json:"blob_size"`
			ItemVersion     int64  `json:"item_version"`
			AuthorUsername  string `json:"author_username"`
			Reused          bool   `json:"reused,omitempty"`
		}
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交下载计数失败")
			return
		}

		// Resolve CDN/OSS config strictly AFTER committing and releasing the tx connection
		// so >=MaxConns concurrent download requests can never self-deadlock the pgxpool.
		urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
		items := make([]downloadItem, 0, len(rawItems))
		for _, r := range rawItems {
			teamName := ""
			if t, ok := constant.LookupLiveryTeam(r.teamID); ok {
				teamName = t.TeamName
			}
			_, isReused := haveSet[strings.ToLower(strings.TrimSpace(r.sha))]
			blobURL := ""
			cdnURL := ""
			if !isReused {
				blobURL = fmt.Sprintf("/v1/liveries/blobs/%s/%d", r.iid.String(), r.itemVer)
				cdnURL = urlResolver.BlobCDNURL(r.blobKey, r.backend, dlNow)
			}
			items = append(items, downloadItem{
				ID:              r.iid.String(),
				Era:             r.era,
				TeamID:          r.teamID,
				TeamName:        teamName,
				DisplayTeamID:   r.displayTeamID,
				DisplayTeamName: r.displayTeamName,
				DriverID:        r.driverID,
				DriverName:      r.driverName,
				SlotType:        r.slotType,
				CarOrDriverID:   r.carDrvID,
				PaintMetallic:   r.paintM,
				FinishMatte:    r.finishM,
				CanonicalName:  r.canon,
				PreviewURL:     urlResolver.PreviewURL(r.prevKey, r.backend),
				BlobURL:        blobURL,
				CDNURL:         cdnURL,
				BlobSHA256:     r.sha,
				BlobSize:       r.bSize,
				ItemVersion:    r.itemVer,
				AuthorUsername: r.author,
				Reused:         isReused,
			})
		}

		c.JSON(http.StatusOK, gin.H{
			"pack_id":        packID.String(),
			"title":          title,
			"category":       category,
			"pack_kind":      packKind,
			"era":            era,
			"season_year":    seasonYear,
			"cover_url":      urlResolver.PreviewURL(coverKey, coverBackend),
			"bundle_version": bundleVer,
			"download_count": dlCount,
			"required_bytes": requiredBytes,
			"quota":          quota,
			"items":          items,
		})
	}
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

// MobileLiveryCheckUpdates handles POST /v1/liveries/downloads/check-updates.
func MobileLiveryCheckUpdates(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		var req struct {
			PackIDs []string `json:"pack_ids"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		if len(req.PackIDs) == 0 {
			c.JSON(http.StatusOK, gin.H{"packs": []any{}})
			return
		}
		if len(req.PackIDs) > 200 {
			req.PackIDs = req.PackIDs[:200]
		}
		uuids := make([]uuid.UUID, 0, len(req.PackIDs))
		for _, raw := range req.PackIDs {
			if id, err := uuid.Parse(raw); err == nil {
				uuids = append(uuids, id)
			}
		}
		if len(uuids) == 0 {
			c.JSON(http.StatusOK, gin.H{"packs": []any{}})
			return
		}

		rows, err := pool.Query(ctx, `
			SELECT id, title, bundle_version, cover_key, cover_backend, last_update_note, updated_at
			FROM livery_packs
			WHERE id = ANY($1)
		`, uuids)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "检查涂装更新失败")
			return
		}
		defer rows.Close()

		type verRow struct {
			PackID        string `json:"pack_id"`
			Title         string `json:"title"`
			BundleVersion int64  `json:"bundle_version"`
			CoverURL      string `json:"cover_url"`
			UpdateNote    string `json:"update_note"`
			UpdatedAt     string `json:"updated_at"`
		}
		urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
		var out []verRow
		for rows.Next() {
			var id uuid.UUID
			var title, coverKey, coverBackend, updateNote string
			var bVer int64
			var upd time.Time
			if err := rows.Scan(&id, &title, &bVer, &coverKey, &coverBackend, &updateNote, &upd); err == nil {
				out = append(out, verRow{
					PackID:        id.String(),
					Title:         title,
					BundleVersion: bVer,
					CoverURL:      urlResolver.PreviewURL(coverKey, coverBackend),
					UpdateNote:    updateNote,
					UpdatedAt:     common.FormatBeijing(upd),
				})
			}
		}
		c.JSON(http.StatusOK, gin.H{"packs": out})
	}
}

// MobileLiveryBlobGet handles GET /v1/liveries/blobs/:item_id/:version (encrypted ALIV1 bytes).
func MobileLiveryBlobGet(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		itemID, err := uuid.Parse(c.Param("item_id"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		var blobKey, backend string
		if err := pool.QueryRow(ctx, `
			SELECT blob_key, storage_backend FROM livery_items WHERE id = $1
		`, itemID).Scan(&blobKey, &backend); err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		allowRedirect := strings.TrimSpace(c.Query("proxy")) != "1"
		service.StreamLiveryObject(c, ctx, pool, garage, blobKey, backend, "application/octet-stream", "public, max-age=31536000, immutable", allowRedirect)
	}
}

// ApiPublicLiveryPreviewGet handles GET /api/public/liveries/previews/*filepath (strictly 256x256 published previews only).
func ApiPublicLiveryPreviewGet(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		key := strings.TrimPrefix(c.Param("filepath"), "/")
		if !strings.HasPrefix(key, "liveries/previews/") || strings.Contains(key, "..") || strings.ContainsRune(key, '\\') {
			c.Status(http.StatusNotFound)
			return
		}
		ctx := c.Request.Context()
		var backend string
		_ = pool.QueryRow(ctx, `
			SELECT COALESCE(
				(SELECT cover_backend FROM livery_packs WHERE cover_key = $1 LIMIT 1),
				(SELECT storage_backend FROM livery_items WHERE preview_key = $1 LIMIT 1),
				'garage'
			)
		`, key).Scan(&backend)
		if backend == "" {
			backend = "garage"
		}
		allowRedirect := strings.TrimSpace(c.Query("proxy")) != "1"
		service.StreamLiveryObject(c, ctx, pool, garage, key, backend, "image/jpeg", "public, max-age=31536000, immutable", allowRedirect)
	}
}

// MobileLiveryCreateOrUpdateDraft handles POST /v1/liveries/submissions.
func MobileLiveryCreateOrUpdateDraft(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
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
			SessionID           string                   `json:"session_id"`
			SubmissionID        string                   `json:"submission_id"`
			ActionType          string                   `json:"action_type"` // create_pack | merge_pack | update_item
			TargetPackID        string                   `json:"target_pack_id"`
			Category            string                   `json:"category"`
			PackKind            string                   `json:"pack_kind"`
			Era                 *int16                   `json:"era"`
			SeasonYear          *int16                   `json:"season_year"`
			GPID                *int                     `json:"gp_id"`
			Title               string                   `json:"title"`
			Description         string                   `json:"description"`
			DescriptionProvided bool                     `json:"description_provided"`
			ReviewNote          string                   `json:"review_note"`
			RequireUpdateNote   bool                     `json:"require_update_note"`
			IsOriginal          bool                     `json:"is_original"`
			DeletedSlotKeys     []string                 `json:"deleted_slot_keys"`
			FlagOverrides       []model.SlotFlagOverride `json:"slot_flag_overrides"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}
		var sessID uuid.UUID
		hasSess := false
		if sStr := strings.TrimSpace(req.SessionID); sStr != "" {
			parsedSess, sErr := uuid.Parse(sStr)
			if sErr != nil {
				common.MobileError(c, http.StatusBadRequest, "无效的会话锁 ID")
				return
			}
			sessID = parsedSess
			hasSess = true
		}

		if req.Category != "real_regular" && req.Category != "real_special" && req.Category != "fictional" {
			common.MobileError(c, http.StatusBadRequest, "无效的涂装分类")
			return
		}
		if req.ActionType == "" {
			req.ActionType = "create_pack"
		}
		if req.ActionType != "create_pack" && req.ActionType != "merge_pack" && req.ActionType != "update_item" {
			common.MobileError(c, http.StatusBadRequest, "无效的提交动作类型")
			return
		}

		var targetUUID *uuid.UUID
		var targetBundleVer *int64
		if strings.TrimSpace(req.TargetPackID) != "" {
			parsed, pErr := uuid.Parse(strings.TrimSpace(req.TargetPackID))
			if pErr != nil {
				common.MobileError(c, http.StatusBadRequest, "无效的目标套装 ID")
				return
			}
			targetUUID = &parsed
		}

		cleanDeletes, cleanFlags := sanitizeSubmissionEdits(req.DeletedSlotKeys, req.FlagOverrides)
		meta := model.SubmissionMeta{
			Category:            req.Category,
			PackKind:            req.PackKind,
			Era:                 req.Era,
			SeasonYear:          req.SeasonYear,
			GPID:                req.GPID,
			Title:               model.SanitizeLiveryTitle(req.Title),
			Description:         strings.TrimSpace(req.Description),
			DescriptionProvided: req.DescriptionProvided || strings.TrimSpace(req.Description) != "",
			ReviewNote:          strings.TrimSpace(req.ReviewNote),
			RequireUpdateNote:   req.RequireUpdateNote,
			IsOriginal:          req.Category == "fictional" && req.IsOriginal,
			DeletedSlotKeys:     cleanDeletes,
			FlagOverrides:       cleanFlags,
		}

		if strings.TrimSpace(req.SubmissionID) != "" {
			subID, sErr := uuid.Parse(strings.TrimSpace(req.SubmissionID))
			if sErr != nil {
				common.MobileError(c, http.StatusBadRequest, "无效的草稿 ID")
				return
			}
			if expired, exErr := checkAndExpireSingleDraft(ctx, pool, garage, subID, uid); exErr != nil {
				if errors.Is(exErr, pgx.ErrNoRows) {
					common.MobileError(c, http.StatusNotFound, "草稿不存在")
					return
				}
			} else if expired {
				common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
				return
			}
		}

		// Populate canonical metadata and check ownership/merge rules.
		switch meta.Category {
		case "real_regular":
			if meta.SeasonYear == nil || *meta.SeasonYear < 1950 || *meta.SeasonYear > 2099 {
				common.MobileError(c, http.StatusBadRequest, "请选择有效年份")
				return
			}
			if meta.Era == nil || (*meta.Era != 0 && *meta.Era != 1) {
				common.MobileError(c, http.StatusBadRequest, "现实涂装必须选定车型时代")
				return
			}
			meta.PackKind = "pack"
			oppReg, _ := model.HasOppositeRealEraPack(ctx, pool, "real_regular", *meta.SeasonYear, *meta.Era, nil)
			meta.Title = constant.StandardRealTitleWithEraSuffix("real_regular", *meta.SeasonYear, "", *meta.Era, oppReg)
			if existingID, _, bVer, found, fErr := model.FindCanonicalRealPack(ctx, pool, "real_regular", *meta.SeasonYear, *meta.Era, nil); fErr != nil {
				common.MobileError(c, http.StatusInternalServerError, "查询已有套装失败")
				return
			} else if found {
				targetUUID = &existingID
				targetBundleVer = &bVer
				if req.ActionType == "create_pack" {
					req.ActionType = "merge_pack"
				}
			}

		case "real_special":
			if meta.SeasonYear == nil || *meta.SeasonYear < 1950 || *meta.SeasonYear > 2099 {
				common.MobileError(c, http.StatusBadRequest, "请选择有效年份")
				return
			}
			if meta.Era == nil || (*meta.Era != 0 && *meta.Era != 1) {
				common.MobileError(c, http.StatusBadRequest, "现实涂装必须选定车型时代")
				return
			}
			if meta.GPID == nil || *meta.GPID <= 0 {
				common.MobileError(c, http.StatusBadRequest, "请选择官方大奖赛")
				return
			}
			gYear, _, gSlug, gName, gErr := model.LookupGPCatalogEntry(ctx, pool, *meta.GPID)
			if gErr != nil {
				common.MobileError(c, http.StatusNotFound, "所选大奖赛不存在")
				return
			}
			if gYear != *meta.SeasonYear {
				common.MobileError(c, http.StatusBadRequest, "所选大奖赛与年份不匹配")
				return
			}
			meta.GPSlug = gSlug
			meta.GPName = gName
			meta.PackKind = "pack"
			oppSpec, _ := model.HasOppositeRealEraPack(ctx, pool, "real_special", *meta.SeasonYear, *meta.Era, meta.GPID)
			meta.Title = constant.StandardRealTitleWithEraSuffix("real_special", *meta.SeasonYear, gName, *meta.Era, oppSpec)
			if existingID, _, bVer, found, fErr := model.FindCanonicalRealPack(ctx, pool, "real_special", *meta.SeasonYear, *meta.Era, meta.GPID); fErr != nil {
				common.MobileError(c, http.StatusInternalServerError, "查询已有分站套装失败")
				return
			} else if found {
				targetUUID = &existingID
				targetBundleVer = &bVer
				if req.ActionType == "create_pack" {
					req.ActionType = "merge_pack"
				}
			}

		case "fictional":
			if meta.PackKind != "pack" && meta.PackKind != "single" {
				meta.PackKind = "pack"
			}
			if targetUUID != nil {
				var ownerID uuid.UUID
				var pCat, pKind, pTitle string
				var pIsOriginal bool
				var pEra *int16
				var pBundleVer int64
				if err := pool.QueryRow(ctx, `
					SELECT owner_user_id, category, pack_kind, era, title, is_original, bundle_version
					FROM livery_packs WHERE id = $1
				`, *targetUUID).Scan(&ownerID, &pCat, &pKind, &pEra, &pTitle, &pIsOriginal, &pBundleVer); err != nil {
					common.MobileError(c, http.StatusNotFound, "目标虚构涂装不存在")
					return
				}
				if pCat != "fictional" {
					common.MobileError(c, http.StatusBadRequest, "目标套装不属于虚构涂装分类")
					return
				}
				if pIsOriginal && ownerID != uid {
					common.MobileError(c, http.StatusForbidden, "仅原作者可更新自己的原创虚构涂装")
					return
				}
				targetBundleVer = &pBundleVer
				meta.IsOriginal = pIsOriginal
				meta.PackKind = pKind
				if meta.Era == nil {
					meta.Era = pEra
				}
				if meta.Title == "" {
					meta.Title = pTitle
				}
			} else if meta.Title != "" {
				// Allow partial or blank title while saving drafts; ValidateReadyForSubmit enforces 2..48 chars on submit.
				runes := []rune(meta.Title)
				if len(runes) > 48 {
					meta.Title = string(runes[:48])
				}
			}
		}

		metaRaw, _ := json.Marshal(meta)
		lockSpec := lockTargetSpec{
			Category:     meta.Category,
			TargetPackID: targetUUID,
			SeasonYear:   meta.SeasonYear,
			Era:          meta.Era,
			GPID:         meta.GPID,
			Title:        meta.Title,
		}

		tx, txErr := pool.Begin(ctx)
		if txErr != nil {
			common.MobileError(c, http.StatusInternalServerError, "开启草稿事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		checkActiveEditorLockOnlyTx := func(targetLockKey string) *liveryLockConflictErr {
			if targetLockKey == "" {
				return nil
			}
			var holderName string
			if lErr := tx.QueryRow(ctx, `
				SELECT COALESCE(u.username, '')
				FROM livery_edit_locks l
				LEFT JOIN users u ON u.id = l.holder_user_id
				WHERE l.lock_key = $1 AND l.expires_at > now()
			`, targetLockKey).Scan(&holderName); lErr == nil {
				who := strings.TrimSpace(holderName)
				if who == "" {
					who = "其他车手"
				}
				return &liveryLockConflictErr{
					Code:    "active_edit_lock",
					Message: fmt.Sprintf("当前正由「%s」编辑中，请等待其提交或退出后再试", who),
				}
			}
			return nil
		}

		if strings.TrimSpace(req.SubmissionID) != "" {
			subID, sErr := uuid.Parse(strings.TrimSpace(req.SubmissionID))
			if sErr != nil {
				common.MobileError(c, http.StatusBadRequest, "无效的草稿 ID")
				return
			}
			var curStatus, curPenaltyKind string
			var prevMetaRaw, curItemsRaw []byte
			if qErr := tx.QueryRow(ctx, `
				SELECT status, penalty_kind, meta_json, items_json
				FROM livery_submissions
				WHERE id = $1 AND submitter_id = $2
				FOR UPDATE
			`, subID, uid).Scan(&curStatus, &curPenaltyKind, &prevMetaRaw, &curItemsRaw); qErr != nil {
				common.MobileError(c, http.StatusNotFound, "草稿不存在")
				return
			}
			if !isSubmissionEditableState(curStatus, curPenaltyKind, prevMetaRaw, curItemsRaw) {
				common.MobileError(c, http.StatusConflict, "当前状态不可编辑")
				return
			}
			var prevMeta model.SubmissionMeta
			if json.Unmarshal(prevMetaRaw, &prevMeta) == nil && prevMeta.SkipProofRequirement &&
				targetUUID == nil && meta.Category == "fictional" && meta.IsOriginal {
				meta.SkipProofRequirement = true
			}
			metaRaw, _ = json.Marshal(meta)

			if hasSess {
				_, conflict, lockErr := acquireOrRefreshEditLockTx(ctx, tx, uid, sessID, lockSpec, &subID, meta.Title, targetUUID == nil)
				if lockErr != nil {
					common.MobileError(c, http.StatusInternalServerError, "校验编辑锁失败")
					return
				}
				if conflict != nil {
					body := gin.H{"error": conflict.Message, "code": conflict.Code}
					if conflict.ExistingPackID != nil {
						body["existing_pack_id"] = conflict.ExistingPackID.String()
					}
					c.JSON(http.StatusConflict, body)
					return
				}
			} else if conflict := checkActiveEditorLockOnlyTx(computeLiveryLockKey(lockSpec)); conflict != nil {
				c.JSON(http.StatusConflict, gin.H{"error": conflict.Message, "code": conflict.Code})
				return
			}

			tag, uErr := tx.Exec(ctx, `
				UPDATE livery_submissions
				SET action_type         = $3,
				    target_pack_id      = $4,
				    base_bundle_version = COALESCE(base_bundle_version, $6),
				    meta_json           = $5,
				    updated_at          = now()
				WHERE id = $1 AND submitter_id = $2
			`, subID, uid, req.ActionType, targetUUID, metaRaw, targetBundleVer)
			if uErr != nil || tag.RowsAffected() == 0 {
				common.MobileError(c, http.StatusInternalServerError, "更新草稿失败")
				return
			}
			if cErr := tx.Commit(ctx); cErr != nil {
				common.MobileError(c, http.StatusInternalServerError, "提交草稿事务失败")
				return
			}
			c.JSON(http.StatusOK, gin.H{
				"submission_id":  subID.String(),
				"action_type":    req.ActionType,
				"target_pack_id": targetUUID,
				"meta":           meta,
			})
			return
		}

		subID, _ := uuid.NewV7()
		var acquiredLockKey string
		if hasSess {
			var conflict *liveryLockConflictErr
			var lockErr error
			acquiredLockKey, conflict, lockErr = acquireOrRefreshEditLockTx(ctx, tx, uid, sessID, lockSpec, nil, meta.Title, targetUUID == nil)
			if lockErr != nil {
				common.MobileError(c, http.StatusInternalServerError, "校验编辑锁失败")
				return
			}
			if conflict != nil {
				body := gin.H{"error": conflict.Message, "code": conflict.Code}
				if conflict.ExistingPackID != nil {
					body["existing_pack_id"] = conflict.ExistingPackID.String()
				}
				c.JSON(http.StatusConflict, body)
				return
			}
		} else if conflict := checkActiveEditorLockOnlyTx(computeLiveryLockKey(lockSpec)); conflict != nil {
			c.JSON(http.StatusConflict, gin.H{"error": conflict.Message, "code": conflict.Code})
			return
		}

		emptyItems := []byte("[]")
		if _, err := tx.Exec(ctx, `
			INSERT INTO livery_submissions (
				id, submitter_id, action_type, target_pack_id, base_bundle_version, status, meta_json, items_json
			) VALUES ($1, $2, $3, $4, $5, 'draft', $6, $7)
		`, subID, uid, req.ActionType, targetUUID, targetBundleVer, metaRaw, emptyItems); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "创建涂装草稿失败")
			return
		}
		if hasSess && acquiredLockKey != "" {
			if _, lUpdErr := tx.Exec(ctx, `
				UPDATE livery_edit_locks SET submission_id = $2
				WHERE lock_key = $1 AND session_id = $3 AND holder_user_id = $4
			`, acquiredLockKey, subID, sessID, uid); lUpdErr != nil {
				common.MobileError(c, http.StatusInternalServerError, "关联草稿编辑锁失败")
				return
			}
		}
		if cErr := tx.Commit(ctx); cErr != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交草稿事务失败")
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"submission_id":  subID.String(),
			"action_type":    req.ActionType,
			"target_pack_id": targetUUID,
			"meta":           meta,
		})
	}
}

// MobileLiveryUploadSlotFile handles POST /v1/liveries/submissions/:id/files.
func MobileLiveryUploadSlotFile(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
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

		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}

		eraInt, err := strconv.Atoi(c.PostForm("era"))
		if err != nil || (eraInt != 0 && eraInt != 1) {
			common.MobileError(c, http.StatusBadRequest, "无效的车型时代")
			return
		}
		teamInt, err := strconv.Atoi(c.PostForm("team_id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的车队 ID")
			return
		}
		slotType := strings.TrimSpace(c.PostForm("slot_type"))
		paintMetallic := int16(0)
		if c.PostForm("paint_metallic") == "1" {
			paintMetallic = 1
		}
		finishMatte := int16(0)
		if c.PostForm("finish_matte") == "1" {
			finishMatte = 1
		}

		carOrDriverID, slotErr := constant.ValidateSlot(int16(eraInt), int16(teamInt), slotType)
		if slotErr != "" {
			common.MobileError(c, http.StatusBadRequest, slotErr)
			return
		}

		if expired, exErr := checkAndExpireSingleDraft(ctx, pool, garage, subID, uid); exErr != nil {
			if errors.Is(exErr, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "提交单不存在")
				return
			}
		} else if expired {
			common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
			return
		}

		// Quick pre-check before streaming file bytes.
		var curStatus, curPenaltyKind string
		var metaRaw, curItemsRaw []byte
		err = pool.QueryRow(ctx, `
			SELECT status, penalty_kind, meta_json, items_json FROM livery_submissions WHERE id = $1 AND submitter_id = $2
		`, subID, uid).Scan(&curStatus, &curPenaltyKind, &metaRaw, &curItemsRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if !isSubmissionEditableState(curStatus, curPenaltyKind, metaRaw, curItemsRaw) {
			common.MobileError(c, http.StatusConflict, "当前状态不允许修改文件")
			return
		}
		var meta model.SubmissionMeta
		_ = json.Unmarshal(metaRaw, &meta)
		if (meta.Category == "real_regular" || meta.Category == "real_special") && meta.Era != nil && *meta.Era != int16(eraInt) {
			common.MobileError(c, http.StatusBadRequest, "现实涂装禁止跨车型时代混传")
			return
		}

		fh, err := c.FormFile("file")
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "缺少图片文件字段 file")
			return
		}
		if fh.Size > int64(constant.MaxLiveryPNGBytes) {
			common.MobileError(c, http.StatusRequestEntityTooLarge, "单个涂装图片不能超过 32MB")
			return
		}
		f, err := fh.Open()
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "读取上传文件失败")
			return
		}
		rawPNG, err := io.ReadAll(io.LimitReader(f, constant.MaxLiveryPNGBytes+1))
		_ = f.Close()
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "读取图片数据失败")
			return
		}

		processed, err := service.ProcessAndEncryptLiveryPNG(slotType, rawPNG)
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, err.Error())
			return
		}

		nonceID, _ := uuid.NewV7()
		slotKey := constant.SlotCompositeKey(int16(eraInt), int16(teamInt), slotType)
		safeSlotSlug := fmt.Sprintf("%d_%d_%s_%s", eraInt, teamInt, slotType, nonceID.String())
		previewKey := fmt.Sprintf("liveries/staging/%s/%s.jpg", subID.String(), safeSlotSlug)
		blobKey := fmt.Sprintf("liveries/staging/%s/%s.aliv", subID.String(), safeSlotSlug)

		var backend, blobBackend string
		var prevErr, blobErr error
		var upWg sync.WaitGroup
		upWg.Add(2)
		go func() {
			defer upWg.Done()
			backend, prevErr = service.PutLiveryStagingObject(ctx, pool, garage, previewKey, processed.PreviewJPEG, "image/jpeg")
		}()
		go func() {
			defer upWg.Done()
			blobBackend, blobErr = service.PutLiveryStagingObject(ctx, pool, garage, blobKey, processed.EncryptedBox, "application/octet-stream")
		}()
		upWg.Wait()
		if prevErr != nil || blobErr != nil {
			if prevErr == nil {
				service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, previewKey, backend)
			}
			if blobErr == nil {
				service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, blobKey, blobBackend)
			}
			errToShow := prevErr
			if errToShow == nil {
				errToShow = blobErr
			}
			common.MobileError(c, http.StatusBadGateway, errToShow.Error())
			return
		}

		var yearVal int16
		if meta.SeasonYear != nil {
			yearVal = *meta.SeasonYear
		}
		displayTeamID := strings.TrimSpace(c.PostForm("display_team_id"))
		displayTeamName := ""
		if displayTeamID != "" {
			if name, ok := constant.LookupHistoryConstructorName(displayTeamID); ok {
				displayTeamName = name
			}
		}
		driverID := strings.TrimSpace(c.PostForm("driver_id"))
		driverName := ""
		if driverID != "" {
			if name, ok := constant.LookupHistoryDriverName(driverID); ok {
				driverName = name
			}
		}
		canonName := constant.BuildCanonicalName(int16(eraInt), int16(teamInt), slotType, yearVal, meta.GPSlug)
		newItem := model.StagedSubmissionItem{
			SlotKey:         slotKey,
			Era:             int16(eraInt),
			TeamID:          int16(teamInt),
			SlotType:        slotType,
			CarOrDriverID:   carOrDriverID,
			PaintMetallic:   paintMetallic,
			FinishMatte:     finishMatte,
			Width:           processed.Width,
			Height:          processed.Height,
			CanonicalName:   canonName,
			PreviewKey:      previewKey,
			BlobKey:         blobKey,
			StorageBackend:  backend,
			BlobSHA256:      processed.BlobSHA256,
			BlobSize:        processed.BlobSize,
			DisplayTeamID:   displayTeamID,
			DisplayTeamName: displayTeamName,
			DriverID:        driverID,
			DriverName:      driverName,
		}

		// Lock row to merge items_json safely even under concurrent uploads.
		tx, err := pool.Begin(ctx)
		if err != nil {
			service.DeleteLiveryObject(ctx, pool, garage, previewKey)
			service.DeleteLiveryObject(ctx, pool, garage, blobKey)
			common.MobileError(c, http.StatusInternalServerError, "保存文件记录失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var lockedStatus, lockedPenaltyKind string
		var lockedMetaRaw, itemsRaw, backupRaw []byte
		if err := tx.QueryRow(ctx, `
			SELECT status, penalty_kind, meta_json, items_json, draft_backup_json FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&lockedStatus, &lockedPenaltyKind, &lockedMetaRaw, &itemsRaw, &backupRaw); err != nil {
			_ = tx.Rollback(ctx)
			service.DeleteLiveryObjectByBackend(ctx, pool, garage, previewKey, backend)
			service.DeleteLiveryObjectByBackend(ctx, pool, garage, blobKey, blobBackend)
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if !isSubmissionEditableState(lockedStatus, lockedPenaltyKind, lockedMetaRaw, itemsRaw) {
			_ = tx.Rollback(ctx)
			service.DeleteLiveryObjectByBackend(ctx, pool, garage, previewKey, backend)
			service.DeleteLiveryObjectByBackend(ctx, pool, garage, blobKey, blobBackend)
			common.MobileError(c, http.StatusConflict, "当前状态不允许修改文件")
			return
		}

		items, _ := model.ParseStagedItemsJSON(itemsRaw)
		var oldPrev, oldBlob string
		replaced := false
		for i := range items {
			if items[i].SlotKey == slotKey {
				oldPrev = items[i].PreviewKey
				oldBlob = items[i].BlobKey
				items[i] = newItem
				replaced = true
				break
			}
		}
		if !replaced {
			items = append(items, newItem)
		}
		model.SortStagedItems(items)
		updatedRaw, _ := json.Marshal(items)

		if _, err := tx.Exec(ctx, `
			UPDATE livery_submissions SET items_json = $2, updated_at = now() WHERE id = $1
		`, subID, updatedRaw); err != nil {
			_ = tx.Rollback(ctx)
			service.DeleteLiveryObjectByBackend(ctx, pool, garage, previewKey, backend)
			service.DeleteLiveryObjectByBackend(ctx, pool, garage, blobKey, blobBackend)
			common.MobileError(c, http.StatusInternalServerError, "更新槽位清单失败")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			_ = tx.Rollback(ctx)
			service.DeleteLiveryObjectByBackend(ctx, pool, garage, previewKey, backend)
			service.DeleteLiveryObjectByBackend(ctx, pool, garage, blobKey, blobBackend)
			common.MobileError(c, http.StatusInternalServerError, "提交文件事务失败")
			return
		}

		backupKeys := collectBackupObjectKeys(backupRaw)
		toDel := make(map[string]struct{}, 2)
		if oldPrev != "" {
			toDel[oldPrev] = struct{}{}
		}
		if oldBlob != "" {
			toDel[oldBlob] = struct{}{}
		}
		deleteStagingKeysNotInSet(pool, garage, toDel, backupKeys)

		c.JSON(http.StatusOK, gin.H{
			"slot_key":    slotKey,
			"width":       processed.Width,
			"height":      processed.Height,
			"blob_size":   processed.BlobSize,
			"item_count":  len(items),
			"preview_url": buildSubmissionPreviewURL(subID, slotKey, processed.BlobSHA256, previewKey),
		})
	}
}

// MobileLiveryUpdateSlotFlags handles PATCH /v1/liveries/submissions/:id/files/:slot_key.
func MobileLiveryUpdateSlotFlags(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		slotKey := strings.TrimSpace(c.Param("slot_key"))
		var req struct {
			PaintMetallic *int16  `json:"paint_metallic"`
			FinishMatte   *int16  `json:"finish_matte"`
			DisplayTeamID *string `json:"display_team_id"`
			DriverID      *string `json:"driver_id"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "参数错误")
			return
		}
		if expired, exErr := checkAndExpireSingleDraft(ctx, pool, garage, subID, uid); exErr != nil {
			if errors.Is(exErr, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "提交单不存在")
				return
			}
		} else if expired {
			common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "开启事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var lockedStatus, lockedPenaltyKind string
		var lockedMetaRaw, itemsRaw []byte
		if err := tx.QueryRow(ctx, `
			SELECT status, penalty_kind, meta_json, items_json FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&lockedStatus, &lockedPenaltyKind, &lockedMetaRaw, &itemsRaw); err != nil {
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if !isSubmissionEditableState(lockedStatus, lockedPenaltyKind, lockedMetaRaw, itemsRaw) {
			common.MobileError(c, http.StatusConflict, "当前状态不可编辑")
			return
		}
		items, _ := model.ParseStagedItemsJSON(itemsRaw)
		found := false
		for i := range items {
			if items[i].SlotKey == slotKey {
				if req.PaintMetallic != nil {
					if *req.PaintMetallic == 1 {
						items[i].PaintMetallic = 1
					} else {
						items[i].PaintMetallic = 0
					}
				}
				if req.FinishMatte != nil {
					if *req.FinishMatte == 1 {
						items[i].FinishMatte = 1
					} else {
						items[i].FinishMatte = 0
					}
				}
				if req.DisplayTeamID != nil {
					dt := strings.TrimSpace(*req.DisplayTeamID)
					items[i].DisplayTeamID = dt
					if dt != "" {
						items[i].DisplayTeamName, _ = constant.LookupHistoryConstructorName(dt)
					} else {
						items[i].DisplayTeamName = ""
					}
				}
				if req.DriverID != nil {
					dv := strings.TrimSpace(*req.DriverID)
					items[i].DriverID = dv
					if dv != "" {
						items[i].DriverName, _ = constant.LookupHistoryDriverName(dv)
					} else {
						items[i].DriverName = ""
					}
				}
				found = true
				break
			}
		}
		if !found {
			common.MobileError(c, http.StatusNotFound, "未找到该槽位文件")
			return
		}
		updatedRaw, _ := json.Marshal(items)
		_, _ = tx.Exec(ctx, `UPDATE livery_submissions SET items_json = $2, updated_at = now() WHERE id = $1`, subID, updatedRaw)
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "保存失败")
			return
		}
		c.Status(http.StatusNoContent)
	}
}

// MobileLiveryDeleteSlotFile handles DELETE /v1/liveries/submissions/:id/files/:slot_key.
func MobileLiveryDeleteSlotFile(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		slotKey := strings.TrimSpace(c.Param("slot_key"))
		if expired, exErr := checkAndExpireSingleDraft(ctx, pool, garage, subID, uid); exErr != nil {
			if errors.Is(exErr, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "提交单不存在")
				return
			}
		} else if expired {
			common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "开启事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var lockedStatus, lockedPenaltyKind string
		var lockedMetaRaw, itemsRaw, backupRaw []byte
		if err := tx.QueryRow(ctx, `
			SELECT status, penalty_kind, meta_json, items_json, draft_backup_json FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&lockedStatus, &lockedPenaltyKind, &lockedMetaRaw, &itemsRaw, &backupRaw); err != nil {
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if !isSubmissionEditableState(lockedStatus, lockedPenaltyKind, lockedMetaRaw, itemsRaw) {
			common.MobileError(c, http.StatusConflict, "当前状态不可删除文件")
			return
		}

		items, _ := model.ParseStagedItemsJSON(itemsRaw)
		var kept []model.StagedSubmissionItem
		var removedPrev, removedBlob string
		for _, it := range items {
			if it.SlotKey == slotKey {
				removedPrev = it.PreviewKey
				removedBlob = it.BlobKey
				continue
			}
			kept = append(kept, it)
		}
		model.SortStagedItems(kept)
		updatedRaw, _ := json.Marshal(kept)
		_, _ = tx.Exec(ctx, `UPDATE livery_submissions SET items_json = $2, updated_at = now() WHERE id = $1`, subID, updatedRaw)
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "保存失败")
			return
		}

		backupKeys := collectBackupObjectKeys(backupRaw)
		toDel := make(map[string]struct{}, 2)
		if removedPrev != "" {
			toDel[removedPrev] = struct{}{}
		}
		if removedBlob != "" {
			toDel[removedBlob] = struct{}{}
		}
		deleteStagingKeysNotInSet(pool, garage, toDel, backupKeys)
		c.JSON(http.StatusOK, gin.H{"item_count": len(kept)})
	}
}

// MobileLiverySubmitDraft handles POST /v1/liveries/submissions/:id/submit.
func MobileLiverySubmitDraft(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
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

		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		var sessPtr *uuid.UUID
		if c.Request.Body != nil {
			var body struct {
				SessionID string `json:"session_id"`
			}
			if decErr := common.DecodeJSON(c.Request.Body, &body); decErr == nil {
				if sStr := strings.TrimSpace(body.SessionID); sStr != "" {
					parsedSess, pErr := uuid.Parse(sStr)
					if pErr != nil {
						common.MobileError(c, http.StatusBadRequest, "无效的会话锁 ID")
						return
					}
					sessPtr = &parsedSess
				}
			}
		}
		if expired, exErr := checkAndExpireSingleDraft(ctx, pool, garage, subID, uid); exErr != nil {
			if errors.Is(exErr, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "提交单不存在")
				return
			}
		} else if expired {
			common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "创建事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var actionType, status, penaltyKind string
		var targetPackID *uuid.UUID
		var baseBundleVer *int64
		var metaRaw, itemsRaw, proofsRaw, backupRaw []byte
		if err := tx.QueryRow(ctx, `
			SELECT action_type, target_pack_id, base_bundle_version, status, penalty_kind, meta_json, items_json, proof_images_json, draft_backup_json
			FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&actionType, &targetPackID, &baseBundleVer, &status, &penaltyKind, &metaRaw, &itemsRaw, &proofsRaw, &backupRaw); err != nil {
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if status == "draft_expired" {
			common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
			return
		}
		if !isSubmissionEditableState(status, penaltyKind, metaRaw, itemsRaw) {
			common.MobileError(c, http.StatusConflict, "该提交单已处于审核或完结状态")
			return
		}

		var meta model.SubmissionMeta
		_ = json.Unmarshal(metaRaw, &meta)
		if status == "draft" && checkSubmissionExpired(ctx, tx, status, targetPackID, baseBundleVer, meta) {
			common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
			return
		}
		items, _ := model.ParseStagedItemsJSON(itemsRaw)
		proofs, _ := model.ParseProofImagesJSON(proofsRaw)

		// Re-check canonical real pack right before entering pending queue.
		if meta.Category == "real_regular" && meta.SeasonYear != nil && meta.Era != nil {
			if exID, _, _, found, _ := model.FindCanonicalRealPack(ctx, tx, "real_regular", *meta.SeasonYear, *meta.Era, nil); found {
				if targetPackID == nil {
					common.MobileError(c, http.StatusConflict, "该分类在市场已有在架涂装，草稿已失效")
					return
				}
				targetPackID = &exID
				if actionType == "create_pack" {
					actionType = "merge_pack"
				}
			}
		} else if meta.Category == "real_special" && meta.SeasonYear != nil && meta.Era != nil && meta.GPID != nil {
			if exID, _, _, found, _ := model.FindCanonicalRealPack(ctx, tx, "real_special", *meta.SeasonYear, *meta.Era, meta.GPID); found {
				if targetPackID == nil {
					common.MobileError(c, http.StatusConflict, "该分类在市场已有在架涂装，草稿已失效")
					return
				}
				targetPackID = &exID
				if actionType == "create_pack" {
					actionType = "merge_pack"
				}
			}
		}

		// Requirement #14: Only one active (pending/claimed) update request per target pack at a time.
		if targetPackID != nil {
			var conflictExists bool
			_ = tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM livery_submissions
					WHERE target_pack_id = $1 AND status IN ('pending', 'claimed', 'publishing') AND id <> $2
				)
			`, *targetPackID, subID).Scan(&conflictExists)
			if conflictExists {
				common.MobileError(c, http.StatusConflict, "该涂装当前已有正在审核或上架中的更新请求，请等待完成后再提交")
				return
			}
		}

		normalizedMeta, valErr := model.ValidateReadyForSubmit(actionType, targetPackID, meta, items)
		if valErr != "" {
			common.MobileError(c, http.StatusBadRequest, valErr)
			return
		}
		if (normalizedMeta.Category == "real_regular" || normalizedMeta.Category == "real_special") &&
			normalizedMeta.SeasonYear != nil && normalizedMeta.Era != nil {
			oppExists, _ := model.HasOppositeRealEraPack(ctx, tx, normalizedMeta.Category, *normalizedMeta.SeasonYear, *normalizedMeta.Era, normalizedMeta.GPID)
			normalizedMeta.Title = constant.StandardRealTitleWithEraSuffix(normalizedMeta.Category, *normalizedMeta.SeasonYear, normalizedMeta.GPName, *normalizedMeta.Era, oppExists)
		}
		if targetPackID == nil && normalizedMeta.Category == "fictional" && normalizedMeta.IsOriginal && !normalizedMeta.SkipProofRequirement && len(proofs) == 0 {
			common.MobileError(c, http.StatusBadRequest, "原创虚构涂装请至少上传 1 张工程文件截图作为原创证明")
			return
		}
		if targetPackID != nil {
			var liveTitle, liveDesc string
			if pErr := tx.QueryRow(ctx, `SELECT title, description FROM livery_packs WHERE id = $1`, *targetPackID).Scan(&liveTitle, &liveDesc); pErr != nil {
				common.MobileError(c, http.StatusNotFound, "目标套装不存在")
				return
			}
			liveItems, lErr := loadLivePackItems(ctx, tx, *targetPackID)
			if lErr != nil {
				common.MobileError(c, http.StatusInternalServerError, "读取目标套装槽位失败")
				return
			}
			stagedSet := make(map[string]struct{}, len(items))
			for _, it := range items {
				stagedSet[it.SlotKey] = struct{}{}
			}
			deletedSet := make(map[string]struct{}, len(normalizedMeta.DeletedSlotKeys))
			for _, k := range normalizedMeta.DeletedSlotKeys {
				if _, reup := stagedSet[k]; !reup {
					deletedSet[k] = struct{}{}
				}
			}
			liveMap := make(map[string]livePackItemSnapshot, len(liveItems))
			resultingKeys := make(map[string]struct{}, len(liveItems)+len(items))
			deletedLiveCount := 0
			for _, li := range liveItems {
				liveMap[li.SlotKey] = li
				if _, del := deletedSet[li.SlotKey]; del {
					deletedLiveCount++
					continue
				}
				resultingKeys[li.SlotKey] = struct{}{}
			}
			for _, it := range items {
				resultingKeys[it.SlotKey] = struct{}{}
			}
			if len(resultingKeys) == 0 {
				common.MobileError(c, http.StatusBadRequest, "改后套装至少需保留 1 个涂装槽位")
				return
			}
			if normalizedMeta.Category == "fictional" && normalizedMeta.PackKind == "single" && len(resultingKeys) != 1 {
				common.MobileError(c, http.StatusBadRequest, "虚构单张涂装必须仅包含 1 个槽位文件")
				return
			}
			flagDiff := false
			for _, fo := range normalizedMeta.FlagOverrides {
				if _, del := deletedSet[fo.SlotKey]; del {
					continue
				}
				if _, reup := stagedSet[fo.SlotKey]; reup {
					continue
				}
				if li, ok := liveMap[fo.SlotKey]; ok && (li.PaintMetallic != fo.PaintMetallic || li.FinishMatte != fo.FinishMatte ||
					(fo.DisplayTeamID != "" && fo.DisplayTeamID != li.DisplayTeamID) ||
					(fo.DriverID != "" && fo.DriverID != li.DriverID)) {
					flagDiff = true
					break
				}
			}
			// Cross-team display team uniqueness check against kept live items in same pack.
			if constant.NeedsDisplayTeamSplit(normalizedMeta.Category, normalizedMeta.SeasonYear) {
				flagByKey := make(map[string]model.SlotFlagOverride, len(normalizedMeta.FlagOverrides))
				for _, fo := range normalizedMeta.FlagOverrides {
					flagByKey[fo.SlotKey] = fo
				}
				stagedByKey := make(map[string]model.StagedSubmissionItem, len(items))
				for _, it := range items {
					stagedByKey[it.SlotKey] = it
				}
				m2d := map[int16]string{}
				d2m := map[string]int16{}
				for key := range resultingKeys {
					var tid int16
					var dt string
					if it, ok := stagedByKey[key]; ok {
						tid, dt = it.TeamID, strings.TrimSpace(it.DisplayTeamID)
					} else if li, ok := liveMap[key]; ok {
						tid = li.TeamID
						dt = strings.TrimSpace(li.DisplayTeamID)
						if fo, hasFo := flagByKey[key]; hasFo && strings.TrimSpace(fo.DisplayTeamID) != "" {
							dt = strings.TrimSpace(fo.DisplayTeamID)
						}
					}
					if dt == "" {
						continue
					}
					if prev, ok := m2d[tid]; ok && prev != dt {
						common.MobileError(c, http.StatusBadRequest, "同一模型车队的槽位必须对应同一涂装车队")
						return
					}
					if prevM, ok := d2m[dt]; ok && prevM != tid {
						common.MobileError(c, http.StatusBadRequest, "同一涂装包内不同的模型车队不能配对同一涂装车队")
						return
					}
					m2d[tid] = dt
					d2m[dt] = tid
				}
			}
			descChanged := normalizedMeta.DescriptionProvided && normalizedMeta.Description != liveDesc
			titleChanged := normalizedMeta.Category == "fictional" && normalizedMeta.Title != "" && normalizedMeta.Title != liveTitle
			if len(items) == 0 && deletedLiveCount == 0 && !flagDiff && !descChanged && !titleChanged {
				common.MobileError(c, http.StatusBadRequest, "未检测到任何改动内容")
				return
			}
		}
		newMetaRaw, _ := json.Marshal(normalizedMeta)

		lockSpec := lockTargetSpec{
			Category:     normalizedMeta.Category,
			TargetPackID: targetPackID,
			SeasonYear:   normalizedMeta.SeasonYear,
			Era:          normalizedMeta.Era,
			GPID:         normalizedMeta.GPID,
			Title:        normalizedMeta.Title,
		}
		lockKey := computeLiveryLockKey(lockSpec)
		conflict, cErr := checkLiveryConflict(ctx, tx, lockSpec, sessPtr, &subID, targetPackID == nil)
		if cErr != nil {
			common.MobileError(c, http.StatusInternalServerError, "校验涂装并发锁失败")
			return
		}
		if conflict != nil {
			c.JSON(http.StatusConflict, gin.H{
				"error": conflict.Message,
				"code":  conflict.Code,
			})
			return
		}

		if _, err := tx.Exec(ctx, `
			UPDATE livery_submissions
			SET action_type = $2,
			    target_pack_id = $3,
			    status = 'pending',
			    lock_key = NULLIF($5, ''),
			    meta_json = $4,
			    draft_backup_json = NULL,
			    claimed_by = NULL,
			    claim_expires_at = NULL,
			    review_reason = '',
			    updated_at = now()
			WHERE id = $1
		`, subID, actionType, targetPackID, newMetaRaw, lockKey); err != nil {
			if isPgUniqueViolation(err, "uq_livery_submissions_one_active_update_per_pack") ||
				isPgUniqueViolation(err, "uq_livery_submissions_active_lock_key") {
				common.MobileError(c, http.StatusConflict, "该涂装当前已有正在审核的提交，请等待当前审核完成后再提交")
				return
			}
			common.MobileError(c, http.StatusInternalServerError, "提交审核失败")
			return
		}
		_, _ = tx.Exec(ctx, `
			DELETE FROM livery_edit_locks
			WHERE submission_id = $1
			   OR ($2::uuid IS NOT NULL AND session_id = $2)
			   OR ($3 <> '' AND lock_key = $3 AND holder_user_id = $4)
		`, subID, sessPtr, lockKey, uid)

		_ = model.WriteAppLogTx(ctx, tx, "info", "livery", "submit_livery", st.Username,
			fmt.Sprintf("提交涂装审核：%s (%d 件)", normalizedMeta.Title, len(items)),
			map[string]any{"submission_id": subID.String(), "category": normalizedMeta.Category, "items": len(items)})

		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "提交审核失败")
			return
		}

		keepKeys := collectDraftObjectKeys(itemsRaw, proofsRaw)
		backupKeys := collectBackupObjectKeys(backupRaw)
		deleteStagingKeysNotInSet(pool, garage, backupKeys, keepKeys)
		service.ScheduleLiveryAuditNotify(pool)

		c.JSON(http.StatusOK, gin.H{
			"submission_id": subID.String(),
			"status":        "pending",
			"title":         normalizedMeta.Title,
			"item_count":    len(items),
		})
	}
}

func buildProofEntries(subID uuid.UUID, proofs []model.ProofImageItem, adminPrefix bool) []gin.H {
	if len(proofs) == 0 {
		return []gin.H{}
	}
	base := "/v1/liveries/submissions/" + subID.String() + "/proofs/"
	if adminPrefix {
		base = "/api/paddock/liveries/submissions/" + subID.String() + "/proofs/"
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

// MobileLiveryMySubmissions handles GET /v1/liveries/my/submissions.
func MobileLiveryMySubmissions(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		releaseExpiredClaims(ctx, pool)

		rows, err := pool.Query(ctx, `
			SELECT s.id, s.action_type, s.target_pack_id, s.base_bundle_version, s.status, s.meta_json, s.items_json,
			       s.proof_images_json, s.draft_backup_json, s.approved_bundle_version, p.bundle_version, p.is_original, COALESCE(p.title, ''),
			       s.review_reason, s.penalty_kind, s.penalty_days, s.created_at, s.updated_at, s.reviewed_at
			FROM livery_submissions s
			LEFT JOIN livery_packs p ON p.id = s.target_pack_id
			WHERE s.submitter_id = $1
			ORDER BY s.updated_at DESC
			LIMIT 200
		`, uid)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询上传记录失败")
			return
		}
		defer rows.Close()

		type subRow struct {
			id                uuid.UUID
			actionType        string
			targetPackID      *uuid.UUID
			baseBundleVer     *int64
			status            string
			meta              model.SubmissionMeta
			staged            []model.StagedSubmissionItem
			itemsRaw          []byte
			proofs            []model.ProofImageItem
			proofsRaw         []byte
			backupRaw         []byte
			approvedBundleVer *int64
			packBundleVer     *int64
			packIsOriginal    *bool
			reviewReason      string
			penaltyKind       string
			penaltyDays       int
			createdAt         time.Time
			updatedAt         time.Time
			reviewedAt        *time.Time
		}
		var subRows []subRow
		for rows.Next() {
			var id uuid.UUID
			var actionType, status, packTitle, reviewReason, penaltyKind string
			var targetPackID *uuid.UUID
			var metaRaw, itemsRaw, proofsRaw, backupRaw []byte
			var baseVer, approvedVer, packVer *int64
			var packIsOrig *bool
			var penaltyDays int
			var createdAt, updatedAt time.Time
			var reviewedAt *time.Time
			if err := rows.Scan(
				&id, &actionType, &targetPackID, &baseVer, &status, &metaRaw, &itemsRaw,
				&proofsRaw, &backupRaw, &approvedVer, &packVer, &packIsOrig, &packTitle,
				&reviewReason, &penaltyKind, &penaltyDays, &createdAt, &updatedAt, &reviewedAt,
			); err != nil {
				continue
			}
			var meta model.SubmissionMeta
			_ = json.Unmarshal(metaRaw, &meta)
			if packTitle != "" {
				meta.Title = packTitle
			}
			staged, _ := model.ParseStagedItemsJSON(itemsRaw)
			proofs, _ := model.ParseProofImagesJSON(proofsRaw)
			subRows = append(subRows, subRow{
				id:                id,
				actionType:        actionType,
				targetPackID:      targetPackID,
				baseBundleVer:     baseVer,
				status:            status,
				meta:              meta,
				staged:            staged,
				itemsRaw:          itemsRaw,
				proofs:            proofs,
				proofsRaw:         proofsRaw,
				backupRaw:         backupRaw,
				approvedBundleVer: approvedVer,
				packBundleVer:     packVer,
				packIsOriginal:    packIsOrig,
				reviewReason:      reviewReason,
				penaltyKind:       penaltyKind,
				penaltyDays:       penaltyDays,
				createdAt:         createdAt,
				updatedAt:         updatedAt,
				reviewedAt:        reviewedAt,
			})
		}
		rows.Close()

		// Lazily transition any stale drafts to draft_expired cleanly.
		for i := range subRows {
			r := &subRows[i]
			if r.status != "draft" {
				continue
			}
			if checkSubmissionExpired(ctx, pool, r.status, r.targetPackID, r.baseBundleVer, r.meta) {
				if expired, _ := checkAndExpireSingleDraft(ctx, pool, garage, r.id, uid); expired {
					r.status = "draft_expired"
					r.staged = nil
					r.proofs = nil
				}
			}
		}

		urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
		pubLiveByPack := make(map[uuid.UUID][]livePackItemSnapshot)
		loadPackLiveCached := func(packID uuid.UUID) []livePackItemSnapshot {
			if m, ok := pubLiveByPack[packID]; ok {
				return m
			}
			live, err := loadLivePackItems(ctx, pool, packID)
			if err != nil {
				live = nil
			}
			pubLiveByPack[packID] = live
			return live
		}

		items := make([]gin.H, 0, len(subRows))
		for _, r := range subRows {
			isLatestVersion := r.status == "approved" &&
				r.targetPackID != nil &&
				r.packBundleVer != nil &&
				r.approvedBundleVer != nil &&
				*r.approvedBundleVer == *r.packBundleVer

			canReeditOrigModRemoved := r.status == "mod_removed" && r.penaltyKind == "none" && (r.meta.SkipProofRequirement || len(r.staged) > 0)
			isEditableOrActive := r.status == "draft" || r.status == "pending" || r.status == "claimed" || r.status == "rejected_editable" || canReeditOrigModRemoved
			allowPreviews := isEditableOrActive || isLatestVersion || r.status == "publishing"

			var liveItems []livePackItemSnapshot
			livePrevByKey := make(map[string]string)
			if allowPreviews && r.targetPackID != nil {
				liveItems = loadPackLiveCached(*r.targetPackID)
				for _, li := range liveItems {
					if u := urlResolver.PreviewURL(li.PreviewKey, li.StorageBackend); u != "" {
						livePrevByKey[li.SlotKey] = u
					}
				}
			}

			stagedKeySet := make(map[string]struct{}, len(r.staged))
			slotPreviews := make([]gin.H, 0, len(r.staged))
			previewURLs := make([]string, 0, len(r.staged)+len(liveItems))
			for _, s := range r.staged {
				stagedKeySet[s.SlotKey] = struct{}{}
				teamName := ""
				if t, ok := constant.LookupLiveryTeam(s.TeamID); ok {
					teamName = t.TeamName
				}
				prevURL := ""
				if allowPreviews {
					switch {
					case r.status == "approved":
						prevURL = livePrevByKey[s.SlotKey]
					case s.PreviewKey != "":
						prevURL = buildSubmissionPreviewURL(r.id, s.SlotKey, s.BlobSHA256, s.PreviewKey)
					}
				}
				if prevURL != "" {
					previewURLs = append(previewURLs, prevURL)
				}
				slotPreviews = append(slotPreviews, gin.H{
					"slot_key":          s.SlotKey,
					"era":               s.Era,
					"team_id":           s.TeamID,
					"team_name":         teamName,
					"display_team_id":   s.DisplayTeamID,
					"display_team_name": s.DisplayTeamName,
					"driver_id":         s.DriverID,
					"driver_name":       s.DriverName,
					"slot_type":         s.SlotType,
					"slot_label":        constant.SlotDisplayLabel(s.SlotType, s.DriverName),
					"paint_metallic":    s.PaintMetallic,
					"finish_matte":      s.FinishMatte,
					"width":             s.Width,
					"height":            s.Height,
					"preview_url":       prevURL,
				})
			}

			// Include inherited non-deleted slots in previewURLs for draft/rejected/pending/claimed/approved cards.
			if allowPreviews && r.targetPackID != nil {
				delSet := make(map[string]struct{}, len(r.meta.DeletedSlotKeys))
				for _, k := range r.meta.DeletedSlotKeys {
					delSet[k] = struct{}{}
				}
				for _, li := range liveItems {
					if _, replaced := stagedKeySet[li.SlotKey]; replaced {
						continue
					}
					if _, deleted := delSet[li.SlotKey]; deleted {
						continue
					}
					u := livePrevByKey[li.SlotKey]
					if u == "" {
						continue
					}
					previewURLs = append(previewURLs, u)
					if len(slotPreviews) == 0 && r.status == "approved" {
						teamName := ""
						if t, ok := constant.LookupLiveryTeam(li.TeamID); ok {
							teamName = t.TeamName
						}
						slotPreviews = append(slotPreviews, gin.H{
							"slot_key":          li.SlotKey,
							"era":               li.Era,
							"team_id":           li.TeamID,
							"team_name":         teamName,
							"display_team_id":   li.DisplayTeamID,
							"display_team_name": li.DisplayTeamName,
							"driver_id":         li.DriverID,
							"driver_name":       li.DriverName,
							"slot_type":         li.SlotType,
							"slot_label":        constant.SlotDisplayLabel(li.SlotType, li.DriverName),
							"paint_metallic":    li.PaintMetallic,
							"finish_matte":      li.FinishMatte,
							"width":             0,
							"height":            0,
							"preview_url":       u,
						})
					}
				}
			}

			effectiveIsOrig := r.meta.IsOriginal
			if r.packIsOriginal != nil {
				effectiveIsOrig = *r.packIsOriginal
			}
			proofsOut := []gin.H{}
			if isEditableOrActive && r.targetPackID == nil {
				proofsOut = buildProofEntries(r.id, r.proofs, false)
			}

			var revStr *string
			if r.reviewedAt != nil {
				s := common.FormatBeijing(*r.reviewedAt)
				revStr = &s
			}
			items = append(items, gin.H{
				"id":                     r.id.String(),
				"action_type":            r.actionType,
				"target_pack_id":         r.targetPackID,
				"status":                 r.status,
				"meta":                   r.meta,
				"is_original":            effectiveIsOrig,
				"is_latest_version":      isLatestVersion,
				"skip_proof_requirement": r.meta.SkipProofRequirement,
				"item_count":             len(r.staged),
				"slots":             slotPreviews,
				"preview_urls":      previewURLs,
				"proofs":            proofsOut,
				"review_reason":     r.reviewReason,
				"penalty_kind":      r.penaltyKind,
				"penalty_days":      r.penaltyDays,
				"created_at":        common.FormatBeijing(r.createdAt),
				"updated_at":        common.FormatBeijing(r.updatedAt),
				"reviewed_at":       revStr,
			})
		}

		c.JSON(http.StatusOK, gin.H{"items": items})
	}
}

// MobileLiveryReopenSubmission handles POST /v1/liveries/submissions/:id/reopen.
func MobileLiveryReopenSubmission(pool *pgxpool.Pool) gin.HandlerFunc {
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
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		var sessPtr *uuid.UUID
		if c.Request.Body != nil {
			var body struct {
				SessionID string `json:"session_id"`
			}
			if decErr := common.DecodeJSON(c.Request.Body, &body); decErr == nil {
				if sStr := strings.TrimSpace(body.SessionID); sStr != "" {
					parsedSess, pErr := uuid.Parse(sStr)
					if pErr != nil {
						common.MobileError(c, http.StatusBadRequest, "无效的会话锁 ID")
						return
					}
					sessPtr = &parsedSess
				}
			}
		}
		releaseExpiredClaims(ctx, pool)

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "开启事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var status string
		var targetPackID *uuid.UUID
		var metaRaw []byte
		err = tx.QueryRow(ctx, `
			SELECT status, target_pack_id, meta_json FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&status, &targetPackID, &metaRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询提交单失败")
			return
		}
		if status == "claimed" {
			common.MobileError(c, http.StatusConflict, "该提交单已被审核员认领，审核中无法重新编辑")
			return
		}
		if status != "pending" {
			common.MobileError(c, http.StatusConflict, "当前状态不允许转回重新编辑")
			return
		}

		if sessPtr != nil {
			var meta model.SubmissionMeta
			_ = json.Unmarshal(metaRaw, &meta)
			spec := lockTargetSpec{
				Category:     meta.Category,
				TargetPackID: targetPackID,
				SeasonYear:   meta.SeasonYear,
				Era:          meta.Era,
				GPID:         meta.GPID,
				Title:        meta.Title,
			}
			_, conflict, lockErr := acquireOrRefreshEditLockTx(ctx, tx, uid, *sessPtr, spec, &subID, meta.Title, targetPackID == nil)
			if lockErr != nil {
				common.MobileError(c, http.StatusInternalServerError, "校验编辑锁失败")
				return
			}
			if conflict != nil {
				c.JSON(http.StatusConflict, gin.H{"error": conflict.Message, "code": conflict.Code})
				return
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE livery_submissions
			SET status = 'draft',
			    lock_key = NULL,
			    claimed_by = NULL,
			    claim_expires_at = NULL,
			    updated_at = now()
			WHERE id = $1
		`, subID); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "转回草稿失败")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "保存失败")
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "draft"})
	}
}

// MobileLiveryUploadProofImage handles POST /v1/liveries/submissions/:id/proofs.
func MobileLiveryUploadProofImage(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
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
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}

		if expired, exErr := checkAndExpireSingleDraft(ctx, pool, garage, subID, uid); exErr != nil {
			if errors.Is(exErr, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "提交单不存在")
				return
			}
		} else if expired {
			common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
			return
		}

		var curStatus, curPenaltyKind string
		var targetPackID *uuid.UUID
		var metaRaw, itemsRaw, proofsRaw []byte
		if err := pool.QueryRow(ctx, `
			SELECT status, penalty_kind, target_pack_id, meta_json, items_json, proof_images_json FROM livery_submissions WHERE id = $1 AND submitter_id = $2
		`, subID, uid).Scan(&curStatus, &curPenaltyKind, &targetPackID, &metaRaw, &itemsRaw, &proofsRaw); err != nil {
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if targetPackID != nil {
			common.MobileError(c, http.StatusBadRequest, "仅全新上传原创虚构涂装需要上传原创作品证明")
			return
		}
		if !isSubmissionEditableState(curStatus, curPenaltyKind, metaRaw, itemsRaw) {
			common.MobileError(c, http.StatusConflict, "当前状态不允许上传证明截图")
			return
		}
		existingProofs, _ := model.ParseProofImagesJSON(proofsRaw)
		if len(existingProofs) >= 6 {
			common.MobileError(c, http.StatusBadRequest, "最多上传 6 张原创作品证明截图")
			return
		}

		fh, err := c.FormFile("file")
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "缺少截图文件字段 file")
			return
		}
		if fh.Size > int64(service.MaxLiveryProofBytes) {
			common.MobileError(c, http.StatusRequestEntityTooLarge, "单张证明截图不能超过 10MB")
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

		proofID, _ := uuid.NewV7()
		fullKey := fmt.Sprintf("liveries/staging/%s/proof_%s_full.jpg", subID.String(), proofID.String())
		thumbKey := fmt.Sprintf("liveries/staging/%s/proof_%s_thumb.jpg", subID.String(), proofID.String())

		var backend, thumbBackend string
		var fullErr, thumbErr error
		var pfWg sync.WaitGroup
		pfWg.Add(2)
		go func() {
			defer pfWg.Done()
			backend, fullErr = service.PutLiveryStagingObject(ctx, pool, garage, fullKey, fullJPEG, "image/jpeg")
		}()
		go func() {
			defer pfWg.Done()
			thumbBackend, thumbErr = service.PutLiveryStagingObject(ctx, pool, garage, thumbKey, thumbJPEG, "image/jpeg")
		}()
		pfWg.Wait()
		if fullErr != nil || thumbErr != nil {
			if fullErr == nil {
				service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, fullKey, backend)
			}
			if thumbErr == nil {
				service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, thumbKey, thumbBackend)
			}
			errToShow := fullErr
			if errToShow == nil {
				errToShow = thumbErr
			}
			common.MobileError(c, http.StatusBadGateway, errToShow.Error())
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, fullKey, backend)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, thumbKey, backend)
			common.MobileError(c, http.StatusInternalServerError, "开启事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var lockedStatus, lockedPenaltyKind string
		var lockedMetaRaw, lockedItemsRaw, lockedProofsRaw []byte
		if err := tx.QueryRow(ctx, `
			SELECT status, penalty_kind, meta_json, items_json, proof_images_json FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&lockedStatus, &lockedPenaltyKind, &lockedMetaRaw, &lockedItemsRaw, &lockedProofsRaw); err != nil {
			_ = tx.Rollback(ctx)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, fullKey, backend)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, thumbKey, backend)
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if !isSubmissionEditableState(lockedStatus, lockedPenaltyKind, lockedMetaRaw, lockedItemsRaw) {
			_ = tx.Rollback(ctx)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, fullKey, backend)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, thumbKey, backend)
			common.MobileError(c, http.StatusConflict, "当前状态不允许上传证明截图")
			return
		}
		proofs, _ := model.ParseProofImagesJSON(lockedProofsRaw)
		if len(proofs) >= 6 {
			_ = tx.Rollback(ctx)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, fullKey, backend)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, thumbKey, backend)
			common.MobileError(c, http.StatusBadRequest, "最多上传 6 张原创作品证明截图")
			return
		}

		proofs = append(proofs, model.ProofImageItem{
			ID:             proofID.String(),
			FullKey:        fullKey,
			ThumbKey:       thumbKey,
			StorageBackend: backend,
			Width:          width,
			Height:         height,
		})
		updatedRaw, _ := json.Marshal(proofs)
		if _, err := tx.Exec(ctx, `
			UPDATE livery_submissions SET proof_images_json = $2, updated_at = now() WHERE id = $1
		`, subID, updatedRaw); err != nil {
			_ = tx.Rollback(ctx)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, fullKey, backend)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, thumbKey, backend)
			common.MobileError(c, http.StatusInternalServerError, "保存证明截图失败")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			_ = tx.Rollback(ctx)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, fullKey, backend)
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, thumbKey, backend)
			common.MobileError(c, http.StatusInternalServerError, "提交证明截图事务失败")
			return
		}

		base := "/v1/liveries/submissions/" + subID.String() + "/proofs/" + proofID.String()
		c.JSON(http.StatusOK, gin.H{
			"id":        proofID.String(),
			"thumb_url": base + "?variant=thumb",
			"full_url":  base,
			"width":     width,
			"height":    height,
			"count":     len(proofs),
		})
	}
}

// MobileLiveryDeleteProofImage handles DELETE /v1/liveries/submissions/:id/proofs/:proof_id.
func MobileLiveryDeleteProofImage(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		proofID := strings.TrimSpace(c.Param("proof_id"))
		if expired, exErr := checkAndExpireSingleDraft(ctx, pool, garage, subID, uid); exErr != nil {
			if errors.Is(exErr, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "提交单不存在")
				return
			}
		} else if expired {
			common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "开启事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var lockedStatus, lockedPenaltyKind string
		var lockedMetaRaw, lockedItemsRaw, proofsRaw, backupRaw []byte
		if err := tx.QueryRow(ctx, `
			SELECT status, penalty_kind, meta_json, items_json, proof_images_json, draft_backup_json FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&lockedStatus, &lockedPenaltyKind, &lockedMetaRaw, &lockedItemsRaw, &proofsRaw, &backupRaw); err != nil {
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if !isSubmissionEditableState(lockedStatus, lockedPenaltyKind, lockedMetaRaw, lockedItemsRaw) {
			common.MobileError(c, http.StatusConflict, "当前状态不允许删除证明截图")
			return
		}

		proofs, _ := model.ParseProofImagesJSON(proofsRaw)
		kept := make([]model.ProofImageItem, 0, len(proofs))
		var removedFull, removedThumb string
		for _, pr := range proofs {
			if pr.ID == proofID {
				removedFull = pr.FullKey
				removedThumb = pr.ThumbKey
				continue
			}
			kept = append(kept, pr)
		}
		updatedRaw, _ := json.Marshal(kept)
		_, _ = tx.Exec(ctx, `UPDATE livery_submissions SET proof_images_json = $2, updated_at = now() WHERE id = $1`, subID, updatedRaw)
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "保存失败")
			return
		}

		backupKeys := collectBackupObjectKeys(backupRaw)
		toDel := make(map[string]struct{}, 2)
		if removedFull != "" {
			toDel[removedFull] = struct{}{}
		}
		if removedThumb != "" {
			toDel[removedThumb] = struct{}{}
		}
		deleteStagingKeysNotInSet(pool, garage, toDel, backupKeys)
		c.JSON(http.StatusOK, gin.H{"count": len(kept)})
	}
}

// MobileLiverySubmissionProofGet handles GET /v1/liveries/submissions/:id/proofs/:proof_id (submitter or moderator).
func MobileLiverySubmissionProofGet(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		subID, err := uuid.Parse(c.Param("id"))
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

		var submitterID uuid.UUID
		var proofsRaw []byte
		err = pool.QueryRow(ctx, `
			SELECT submitter_id, proof_images_json FROM livery_submissions WHERE id = $1
		`, subID).Scan(&submitterID, &proofsRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			err = pool.QueryRow(ctx, `
				SELECT submitter_id, proof_images_json FROM livery_submission_review_events WHERE id = $1
			`, subID).Scan(&submitterID, &proofsRaw)
		}
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		if submitterID != uid && !st.IsLiveryModerator {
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

// MobileLiveryDeleteSubmission handles DELETE /v1/liveries/submissions/:id (soft withdraw by default; hard discard when ?discard=1 on drafts).
func MobileLiveryDeleteSubmission(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		discard := strings.TrimSpace(c.Query("discard")) == "1"
		releaseExpiredClaims(ctx, pool)

		var metaRaw, itemsRaw, proofsRaw, backupRaw []byte
		var status, penaltyKind string
		err = pool.QueryRow(ctx, `
			SELECT status, penalty_kind, meta_json, items_json, proof_images_json, draft_backup_json FROM livery_submissions WHERE id = $1 AND submitter_id = $2
		`, subID, uid).Scan(&status, &penaltyKind, &metaRaw, &itemsRaw, &proofsRaw, &backupRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		_, _ = pool.Exec(ctx, `DELETE FROM livery_edit_locks WHERE submission_id = $1`, subID)
		if discard && status == "draft" {
			if _, err := pool.Exec(ctx, `DELETE FROM livery_submissions WHERE id = $1 AND submitter_id = $2 AND status = 'draft'`, subID, uid); err != nil {
				common.MobileError(c, http.StatusInternalServerError, "删除草稿失败")
				return
			}
		} else {
			if status != "pending" && !isSubmissionEditableState(status, penaltyKind, metaRaw, itemsRaw) {
				common.MobileError(c, http.StatusConflict, "当前状态不允许撤回删除")
				return
			}
			if _, err := pool.Exec(ctx, `
				UPDATE livery_submissions
				SET status = 'withdrawn',
				    lock_key = NULL,
				    items_json = '[]'::jsonb,
				    proof_images_json = '[]'::jsonb,
				    draft_backup_json = NULL,
				    claimed_by = NULL,
				    claim_expires_at = NULL,
				    updated_at = now()
				WHERE id = $1 AND submitter_id = $2
			`, subID, uid); err != nil {
				common.MobileError(c, http.StatusInternalServerError, "撤回失败")
				return
			}
		}

		keysToDelete := collectDraftObjectKeys(itemsRaw, proofsRaw)
		for k := range collectBackupObjectKeys(backupRaw) {
			keysToDelete[k] = struct{}{}
		}
		deleteStagingKeysNotInSet(pool, garage, keysToDelete, nil)
		service.ScheduleLiveryAuditNotify(pool)
		c.Status(http.StatusNoContent)
	}
}

// MobileLiverySubmissionPreviewGet handles GET /v1/liveries/submissions/:id/preview/:slot_key (submitter or moderator only).
func MobileLiverySubmissionPreviewGet(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		slotKey := strings.TrimSpace(c.Param("slot_key"))
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			c.Status(http.StatusUnauthorized)
			return
		}

		var submitterID uuid.UUID
		var targetPackID *uuid.UUID
		var status string
		var itemsRaw []byte
		err = pool.QueryRow(ctx, `
			SELECT submitter_id, target_pack_id, status, items_json FROM livery_submissions WHERE id = $1
		`, subID).Scan(&submitterID, &targetPackID, &status, &itemsRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			err = pool.QueryRow(ctx, `
				SELECT submitter_id, target_pack_id, status, items_json FROM livery_submission_review_events WHERE id = $1
			`, subID).Scan(&submitterID, &targetPackID, &status, &itemsRaw)
		}
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		if submitterID != uid && !st.IsLiveryModerator {
			c.Status(http.StatusForbidden)
			return
		}
		items, _ := model.ParseStagedItemsJSON(itemsRaw)
		if status == "approved" && targetPackID != nil {
			for _, s := range items {
				if s.SlotKey == slotKey {
					if s.ApprovedPreviewKey != "" {
						service.StreamLiveryObject(c, ctx, pool, garage, s.ApprovedPreviewKey, s.ApprovedStorageBackend, "image/jpeg", "public, max-age=86400, immutable", false)
						return
					}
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
				service.StreamLiveryObject(c, ctx, pool, garage, s.PreviewKey, s.StorageBackend, "image/jpeg", "private, max-age=86400, immutable", false)
				return
			}
		}
		c.Status(http.StatusNotFound)
	}
}

// ── Shared helpers for incremental pack edits / mod preview / approval ──

type livePackItemSnapshot struct {
	ID             uuid.UUID
	SlotKey        string
	Era            int16
	TeamID         int16
	SlotType       string
	CarOrDriverID  int16
	PaintMetallic   int16
	FinishMatte     int16
	CanonicalName   string
	DisplayTeamID   string
	DisplayTeamName string
	DriverID        string
	DriverName      string
	PreviewKey      string
	BlobKey        string
	StorageBackend string
	BlobSHA256     string
	BlobSize       int
	ItemVersion    int64
	AuthorUserID   uuid.UUID
	AuthorUsername string
}

type liveryRowQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func loadLivePackItems(ctx context.Context, q liveryRowQuerier, packID uuid.UUID) ([]livePackItemSnapshot, error) {
	rows, err := q.Query(ctx, `
		SELECT i.id, i.era, i.team_id, i.slot_type, i.car_or_driver_id,
		       i.paint_metallic, i.finish_matte, i.canonical_name,
		       i.display_team_id, i.display_team_name, i.driver_id, i.driver_name,
		       i.preview_key, i.blob_key, i.storage_backend, i.blob_sha256, i.blob_size,
		       i.item_version, i.author_user_id, COALESCE(u.username, '')
		FROM livery_items i
		LEFT JOIN users u ON u.id = i.author_user_id
		WHERE i.pack_id = $1
		ORDER BY i.sort_order ASC, i.era ASC, i.team_id ASC, i.slot_type ASC
	`, packID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []livePackItemSnapshot
	for rows.Next() {
		var it livePackItemSnapshot
		if err := rows.Scan(
			&it.ID, &it.Era, &it.TeamID, &it.SlotType, &it.CarOrDriverID,
			&it.PaintMetallic, &it.FinishMatte, &it.CanonicalName,
			&it.DisplayTeamID, &it.DisplayTeamName, &it.DriverID, &it.DriverName,
			&it.PreviewKey, &it.BlobKey, &it.StorageBackend, &it.BlobSHA256, &it.BlobSize,
			&it.ItemVersion, &it.AuthorUserID, &it.AuthorUsername,
		); err != nil {
			continue
		}
		it.SlotKey = constant.SlotCompositeKey(it.Era, it.TeamID, it.SlotType)
		out = append(out, it)
	}
	return out, nil
}

func sanitizeSubmissionEdits(deletedKeys []string, flagOverrides []model.SlotFlagOverride) ([]string, []model.SlotFlagOverride) {
	delSeen := make(map[string]struct{}, len(deletedKeys))
	var cleanDel []string
	for _, raw := range deletedKeys {
		era, tid, st, ok := constant.ParseSlotCompositeKey(raw)
		if !ok {
			continue
		}
		k := constant.SlotCompositeKey(era, tid, st)
		if _, exists := delSeen[k]; !exists {
			delSeen[k] = struct{}{}
			cleanDel = append(cleanDel, k)
		}
	}
	slices.Sort(cleanDel)

	flagMap := make(map[string]model.SlotFlagOverride, len(flagOverrides))
	var flagOrder []string
	for _, fo := range flagOverrides {
		era, tid, st, ok := constant.ParseSlotCompositeKey(fo.SlotKey)
		if !ok {
			continue
		}
		k := constant.SlotCompositeKey(era, tid, st)
		pm := int16(0)
		if fo.PaintMetallic == 1 {
			pm = 1
		}
		fm := int16(0)
		if fo.FinishMatte == 1 {
			fm = 1
		}
		if _, exists := flagMap[k]; !exists {
			flagOrder = append(flagOrder, k)
		}
		dispTID := strings.TrimSpace(fo.DisplayTeamID)
		dispTName := ""
		if dispTID != "" {
			dispTName, _ = constant.LookupHistoryConstructorName(dispTID)
		}
		drvID := strings.TrimSpace(fo.DriverID)
		drvName := ""
		if drvID != "" {
			drvName, _ = constant.LookupHistoryDriverName(drvID)
		}
		flagMap[k] = model.SlotFlagOverride{
			SlotKey:         k,
			PaintMetallic:   pm,
			FinishMatte:     fm,
			DisplayTeamID:   dispTID,
			DisplayTeamName: dispTName,
			DriverID:        drvID,
			DriverName:      drvName,
		}
	}
	slices.Sort(flagOrder)
	cleanFlags := make([]model.SlotFlagOverride, 0, len(flagOrder))
	for _, k := range flagOrder {
		cleanFlags = append(cleanFlags, flagMap[k])
	}
	return cleanDel, cleanFlags
}

func buildModMergedSlots(
	urlResolver *service.LiveryURLResolver,
	subID uuid.UUID,
	submitterName string,
	meta model.SubmissionMeta,
	staged []model.StagedSubmissionItem,
	liveItems []livePackItemSnapshot,
	showAllFlagOverrides bool,
	isApprovedHistory bool,
	isCreatePack bool,
) ([]gin.H, []gin.H) {
	liveByKey := make(map[string]livePackItemSnapshot, len(liveItems))
	for _, li := range liveItems {
		liveByKey[li.SlotKey] = li
	}
	stagedByKey := make(map[string]model.StagedSubmissionItem, len(staged))
	for _, s := range staged {
		stagedByKey[s.SlotKey] = s
	}
	delSet := make(map[string]struct{}, len(meta.DeletedSlotKeys))
	for _, k := range meta.DeletedSlotKeys {
		if _, reup := stagedByKey[k]; !reup {
			delSet[k] = struct{}{}
		}
	}
	delSnapByKey := make(map[string]model.DeletedSlotSnapshot, len(meta.DeletedSlotSnapshots))
	for _, ds := range meta.DeletedSlotSnapshots {
		delSnapByKey[ds.SlotKey] = ds
	}
	flagMap := make(map[string]model.SlotFlagOverride, len(meta.FlagOverrides))
	for _, fo := range meta.FlagOverrides {
		flagMap[fo.SlotKey] = fo
	}

	changedSlots := make([]gin.H, 0, len(staged)+len(meta.FlagOverrides))
	keptSlots := make([]gin.H, 0, len(liveItems))
	deletedSlots := make([]gin.H, 0, len(delSet))
	emittedDelKeys := make(map[string]struct{}, len(delSet))

	for _, s := range staged {
		teamName := ""
		if t, ok := constant.LookupLiveryTeam(s.TeamID); ok {
			teamName = t.TeamName
		}
		changeStatus := "added"
		previewURL := buildSubmissionPreviewURL(subID, s.SlotKey, s.BlobSHA256, s.PreviewKey)
		oldPrevURL := ""
		var oldPaintM, oldFinishM int16
		oldDTName := s.DisplayTeamName
		oldDrvName := s.DriverName
		teamMetaChanged := false
		driverMetaChanged := false
		if isApprovedHistory {
			if s.ApprovedPreviewKey != "" {
				previewURL = urlResolver.PreviewURL(s.ApprovedPreviewKey, s.ApprovedStorageBackend)
			}
			// Never compare an approved submission against the post-merge live image itself.
			if isCreatePack {
				changeStatus = "added"
			} else if s.ChangeStatus == "replaced" || s.ChangeStatus == "added" {
				changeStatus = s.ChangeStatus
				if s.OldPaintMetallic != nil {
					oldPaintM = *s.OldPaintMetallic
				}
				if s.OldFinishMatte != nil {
					oldFinishM = *s.OldFinishMatte
				}
				if s.ChangeStatus == "replaced" && s.OldPreviewKey != "" {
					oldPrevURL = urlResolver.PreviewURL(s.OldPreviewKey, s.OldStorageBackend)
				}
				if s.OldDisplayTeamName != nil {
					oldDTName = *s.OldDisplayTeamName
					teamMetaChanged = oldDTName != s.DisplayTeamName
				}
				if s.OldDriverName != nil {
					oldDrvName = *s.OldDriverName
					driverMetaChanged = oldDrvName != s.DriverName
				}
			} else if liveOld, existed := liveByKey[s.SlotKey]; existed && liveOld.BlobSHA256 == s.BlobSHA256 && liveOld.ItemVersion > 1 {
				// Fallback for legacy approved history rows without snapshotted change_status.
				changeStatus = "replaced"
			}
		} else if liveOld, existed := liveByKey[s.SlotKey]; existed {
			changeStatus = "replaced"
			oldPrevURL = urlResolver.PreviewURL(liveOld.PreviewKey, liveOld.StorageBackend)
			oldPaintM = liveOld.PaintMetallic
			oldFinishM = liveOld.FinishMatte
			oldDTName = liveOld.DisplayTeamName
			teamMetaChanged = oldDTName != s.DisplayTeamName
			oldDrvName = liveOld.DriverName
			driverMetaChanged = oldDrvName != s.DriverName
		}
		changedSlots = append(changedSlots, gin.H{
			"slot_key":              s.SlotKey,
			"era":                   s.Era,
			"era_name":              constant.EraShortName(s.Era),
			"team_id":               s.TeamID,
			"team_name":             teamName,
			"display_team_id":       s.DisplayTeamID,
			"display_team_name":     s.DisplayTeamName,
			"old_display_team_name": oldDTName,
			"display_team_changed":  teamMetaChanged,
			"driver_id":             s.DriverID,
			"driver_name":           s.DriverName,
			"old_driver_name":       oldDrvName,
			"driver_changed":        driverMetaChanged,
			"slot_type":             s.SlotType,
			"slot_label":            constant.SlotDisplayLabel(s.SlotType, s.DriverName),
			"car_or_driver":         s.CarOrDriverID,
			"paint_metallic":        s.PaintMetallic,
			"finish_matte":          s.FinishMatte,
			"width":                 s.Width,
			"height":                s.Height,
			"change_status":         changeStatus,
			"author_username":       submitterName,
			"preview_url":           previewURL,
			"old_preview_url":       oldPrevURL,
			"old_paint_metallic":    oldPaintM,
			"old_finish_matte":      oldFinishM,
		})
	}

	for _, li := range liveItems {
		if _, replaced := stagedByKey[li.SlotKey]; replaced {
			continue
		}
		teamName := ""
		if t, ok := constant.LookupLiveryTeam(li.TeamID); ok {
			teamName = t.TeamName
		}
		livePrevURL := urlResolver.PreviewURL(li.PreviewKey, li.StorageBackend)
		if _, deleted := delSet[li.SlotKey]; deleted {
			emittedDelKeys[li.SlotKey] = struct{}{}
			delURL := livePrevURL
			pm, fm := li.PaintMetallic, li.FinishMatte
			dtid, dtname := li.DisplayTeamID, li.DisplayTeamName
			drvid, drvname := li.DriverID, li.DriverName
			if isApprovedHistory {
				delURL = ""
				if snap, hasSnap := delSnapByKey[li.SlotKey]; hasSnap {
					pm, fm = snap.PaintMetallic, snap.FinishMatte
					dtid, dtname = snap.DisplayTeamID, snap.DisplayTeamName
					drvid, drvname = snap.DriverID, snap.DriverName
					if snap.PreviewKey != "" {
						delURL = urlResolver.PreviewURL(snap.PreviewKey, snap.StorageBackend)
					}
				}
			}
			deletedSlots = append(deletedSlots, gin.H{
				"slot_key":          li.SlotKey,
				"era":               li.Era,
				"era_name":          constant.EraShortName(li.Era),
				"team_id":           li.TeamID,
				"team_name":         teamName,
				"display_team_id":   dtid,
				"display_team_name": dtname,
				"driver_id":         drvid,
				"driver_name":       drvname,
				"slot_type":         li.SlotType,
				"slot_label":        constant.SlotLabel(li.SlotType),
				"author_username":   li.AuthorUsername,
				"preview_url":       delURL,
				"paint_metallic":    pm,
				"finish_matte":      fm,
			})
			continue
		}
		pm, fm := li.PaintMetallic, li.FinishMatte
		oldPM, oldFM := li.PaintMetallic, li.FinishMatte
		dtid, dtname := li.DisplayTeamID, li.DisplayTeamName
		oldDTName := li.DisplayTeamName
		drvid, drvname := li.DriverID, li.DriverName
		oldDrvName := li.DriverName
		teamMetaChanged := false
		driverMetaChanged := false
		changeStatus := "kept"
		if fo, ok := flagMap[li.SlotKey]; ok {
			if fo.OldPaintMetallic != nil {
				oldPM = *fo.OldPaintMetallic
			}
			if fo.OldFinishMatte != nil {
				oldFM = *fo.OldFinishMatte
			}
			if fo.OldDisplayTeamName != nil {
				oldDTName = *fo.OldDisplayTeamName
			}
			if fo.OldDriverName != nil {
				oldDrvName = *fo.OldDriverName
			}
			finishChanged := fo.PaintMetallic != oldPM || fo.FinishMatte != oldFM
			teamMetaChanged = (fo.DisplayTeamID != "" && fo.DisplayTeamID != li.DisplayTeamID) ||
				(fo.OldDisplayTeamName != nil && fo.DisplayTeamName != "" && fo.DisplayTeamName != *fo.OldDisplayTeamName)
			driverMetaChanged = (fo.DriverID != "" && fo.DriverID != li.DriverID) ||
				(fo.OldDriverName != nil && fo.DriverName != "" && fo.DriverName != *fo.OldDriverName)
			metaChanged := teamMetaChanged || driverMetaChanged
			if finishChanged || metaChanged || showAllFlagOverrides {
				pm = fo.PaintMetallic
				fm = fo.FinishMatte
				if fo.DisplayTeamID != "" {
					dtid, dtname = fo.DisplayTeamID, fo.DisplayTeamName
				}
				if fo.DriverID != "" {
					drvid, drvname = fo.DriverID, fo.DriverName
				}
				if finishChanged || (showAllFlagOverrides && !metaChanged) {
					changeStatus = "updated_flags"
				} else {
					changeStatus = "updated_meta"
				}
			}
		}
		oldURLForFlag := livePrevURL
		if changeStatus == "updated_flags" && oldPM == pm && oldFM == fm {
			oldURLForFlag = ""
		} else if changeStatus == "updated_meta" {
			oldURLForFlag = ""
		}
		entry := gin.H{
			"slot_key":              li.SlotKey,
			"era":                   li.Era,
			"era_name":              constant.EraShortName(li.Era),
			"team_id":               li.TeamID,
			"team_name":             teamName,
			"display_team_id":       dtid,
			"display_team_name":     dtname,
			"old_display_team_name": oldDTName,
			"display_team_changed":  teamMetaChanged,
			"driver_id":             drvid,
			"driver_name":           drvname,
			"old_driver_name":       oldDrvName,
			"driver_changed":        driverMetaChanged,
			"slot_type":             li.SlotType,
			"slot_label":            constant.SlotDisplayLabel(li.SlotType, drvname),
			"car_or_driver":         li.CarOrDriverID,
			"paint_metallic":        pm,
			"finish_matte":          fm,
			"width":                 0,
			"height":                0,
			"change_status":         changeStatus,
			"author_username":       li.AuthorUsername,
			"preview_url":           livePrevURL,
			"old_preview_url":       oldURLForFlag,
			"old_paint_metallic":    oldPM,
			"old_finish_matte":      oldFM,
		}
		if changeStatus == "updated_flags" || changeStatus == "updated_meta" {
			changedSlots = append(changedSlots, entry)
		} else {
			keptSlots = append(keptSlots, entry)
		}
	}

	if isApprovedHistory {
		for _, k := range meta.DeletedSlotKeys {
			if _, reup := stagedByKey[k]; reup {
				continue
			}
			if _, emitted := emittedDelKeys[k]; emitted {
				continue
			}
			era, tid, sType, ok := constant.ParseSlotCompositeKey(k)
			if !ok {
				continue
			}
			teamName := ""
			if t, found := constant.LookupLiveryTeam(tid); found {
				teamName = t.TeamName
			}
			var pm, fm int16
			var dtid, dtname, drvid, drvname, delPrevURL string
			if snap, hasSnap := delSnapByKey[k]; hasSnap {
				pm, fm = snap.PaintMetallic, snap.FinishMatte
				dtid, dtname = snap.DisplayTeamID, snap.DisplayTeamName
				drvid, drvname = snap.DriverID, snap.DriverName
				if snap.PreviewKey != "" {
					delPrevURL = urlResolver.PreviewURL(snap.PreviewKey, snap.StorageBackend)
				}
			}
			deletedSlots = append(deletedSlots, gin.H{
				"slot_key":          k,
				"era":               era,
				"era_name":          constant.EraShortName(era),
				"team_id":           tid,
				"team_name":         teamName,
				"display_team_id":   dtid,
				"display_team_name": dtname,
				"driver_id":         drvid,
				"driver_name":       drvname,
				"slot_type":         sType,
				"slot_label":        constant.SlotLabel(sType),
				"author_username":   "",
				"preview_url":       delPrevURL,
				"paint_metallic":    pm,
				"finish_matte":      fm,
			})
		}
	}

	merged := make([]gin.H, 0, len(changedSlots)+len(keptSlots))
	merged = append(merged, changedSlots...)
	merged = append(merged, keptSlots...)
	return merged, deletedSlots
}

// ── Moderator endpoints (/v1/liveries/mod/*) ──

// MobileLiveryModQueue handles GET /v1/liveries/mod/submissions.
// Supports scope=pending (default) | scope=history (paginated, visible to all moderators).
func MobileLiveryModQueue(pool *pgxpool.Pool) gin.HandlerFunc {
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

		scopeMode := strings.TrimSpace(c.DefaultQuery("scope", "pending"))
		isHistory := scopeMode == "history"
		limit, offset := parsePagination(c, 30, 100)

		var total int64
		var rows pgx.Rows
		if isHistory {
			_ = pool.QueryRow(ctx, `
				SELECT (
					SELECT COUNT(*) FROM livery_submissions s
					WHERE s.status IN ('approved', 'deleted_violation')
					   OR (
					       s.status IN ('rejected_editable', 'mod_removed')
					       AND NOT EXISTS (
					           SELECT 1 FROM livery_submission_review_events e
					           WHERE e.submission_id = s.id AND e.status = s.status
					       )
					   )
				) + (
					SELECT COUNT(*) FROM livery_submission_review_events
				)
			`).Scan(&total)
			rows, err = pool.Query(ctx, `
				WITH history_entries AS (
					SELECT s.id, s.submitter_id, s.action_type, s.target_pack_id,
					       s.status, s.meta_json, s.items_json, s.proof_images_json,
					       s.claimed_by, s.claim_expires_at, s.created_at, s.updated_at,
					       s.reviewed_by, s.review_reason, s.penalty_kind, s.penalty_days, s.reviewed_at
					FROM livery_submissions s
					WHERE s.status IN ('approved', 'deleted_violation')
					   OR (
					       s.status IN ('rejected_editable', 'mod_removed')
					       AND NOT EXISTS (
					           SELECT 1 FROM livery_submission_review_events e
					           WHERE e.submission_id = s.id AND e.status = s.status
					       )
					   )
					UNION ALL
					SELECT e.id, e.submitter_id, e.action_type, e.target_pack_id,
					       e.status, e.meta_json, e.items_json, e.proof_images_json,
					       NULL::uuid AS claimed_by, NULL::timestamptz AS claim_expires_at,
					       e.submitted_at AS created_at, e.reviewed_at AS updated_at,
					       e.reviewed_by, e.review_reason, e.penalty_kind, e.penalty_days, e.reviewed_at
					FROM livery_submission_review_events e
				)
				SELECT h.id, h.submitter_id, COALESCE(su.username, ''), h.action_type, h.target_pack_id,
				       h.status, h.meta_json, h.items_json, h.proof_images_json, p.is_original, COALESCE(p.title, ''), COALESCE(p.description, ''),
				       h.claimed_by, COALESCE(cu.username, ''),
				       h.claim_expires_at, h.created_at, h.updated_at,
				       COALESCE(ru.username, ''), h.review_reason, h.penalty_kind, h.penalty_days, h.reviewed_at
				FROM history_entries h
				LEFT JOIN livery_packs p ON p.id = h.target_pack_id
				LEFT JOIN users su ON su.id = h.submitter_id
				LEFT JOIN users cu ON cu.id = h.claimed_by
				LEFT JOIN users ru ON ru.id = h.reviewed_by
				ORDER BY COALESCE(h.reviewed_at, h.updated_at) DESC, h.id DESC
				LIMIT $1 OFFSET $2
			`, limit, offset)
		} else {
			rows, err = pool.Query(ctx, `
				SELECT s.id, s.submitter_id, COALESCE(su.username, ''), s.action_type, s.target_pack_id,
				       s.status, s.meta_json, s.items_json, s.proof_images_json, p.is_original, COALESCE(p.title, ''), COALESCE(p.description, ''),
				       s.claimed_by, COALESCE(cu.username, ''),
				       s.claim_expires_at, s.created_at, s.updated_at,
				       COALESCE(ru.username, ''), s.review_reason, s.penalty_kind, s.penalty_days, s.reviewed_at
				FROM livery_submissions s
				LEFT JOIN livery_packs p ON p.id = s.target_pack_id
				LEFT JOIN users su ON su.id = s.submitter_id
				LEFT JOIN users cu ON cu.id = s.claimed_by
				LEFT JOIN users ru ON ru.id = s.reviewed_by
				WHERE s.status IN ('pending', 'claimed')
				ORDER BY (s.claimed_by = $1) DESC, s.status DESC, s.created_at ASC
				LIMIT 100
			`, uid)
		}
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询审核队列失败")
			return
		}
		defer rows.Close()

		type modQueueRow struct {
			id           uuid.UUID
			subUID       uuid.UUID
			subName      string
			actionType   string
			targetPackID *uuid.UUID
			status       string
			meta         model.SubmissionMeta
			staged       []model.StagedSubmissionItem
			proofs       []model.ProofImageItem
			packIsOrig   *bool
			packTitle    string
			packDesc     string
			claimedBy    *uuid.UUID
			claimName    string
			claimExp     *time.Time
			createdAt    time.Time
			updatedAt    time.Time
			reviewedName string
			reviewReason string
			penaltyKind  string
			penaltyDays  int
			reviewedAt   *time.Time
		}
		var qRows []modQueueRow
		for rows.Next() {
			var r modQueueRow
			var metaRaw, itemsRaw, proofsRaw []byte
			if err := rows.Scan(
				&r.id, &r.subUID, &r.subName, &r.actionType, &r.targetPackID,
				&r.status, &metaRaw, &itemsRaw, &proofsRaw, &r.packIsOrig, &r.packTitle, &r.packDesc,
				&r.claimedBy, &r.claimName, &r.claimExp, &r.createdAt, &r.updatedAt,
				&r.reviewedName, &r.reviewReason, &r.penaltyKind, &r.penaltyDays, &r.reviewedAt,
			); err != nil {
				continue
			}
			_ = json.Unmarshal(metaRaw, &r.meta)
			r.staged, _ = model.ParseStagedItemsJSON(itemsRaw)
			r.proofs, _ = model.ParseProofImagesJSON(proofsRaw)
			qRows = append(qRows, r)
		}
		rows.Close()

		liveByPack := make(map[uuid.UUID][]livePackItemSnapshot)
		subUIDs := make([]uuid.UUID, 0, len(qRows))
		for _, r := range qRows {
			subUIDs = append(subUIDs, r.subUID)
		}
		violationsByUser := loadUsersViolationSummaries(ctx, pool, subUIDs)

		urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
		out := make([]gin.H, 0, len(qRows))
		for _, r := range qRows {
			var liveItems []livePackItemSnapshot
			isApprovedHist := isHistory && r.status == "approved"
			needLiveItems := r.targetPackID != nil && (!isApprovedHist || (r.actionType != "create_pack" && len(r.staged) > 0) || len(r.meta.FlagOverrides) > 0)
			if needLiveItems {
				if cached, ok := liveByPack[*r.targetPackID]; ok {
					liveItems = cached
				} else {
					loaded, lErr := loadLivePackItems(ctx, pool, *r.targetPackID)
					if lErr == nil {
						liveByPack[*r.targetPackID] = loaded
						liveItems = loaded
					}
				}
			}
			slots, deletedSlots := buildModMergedSlots(urlResolver, r.id, r.subName, r.meta, r.staged, liveItems, false, isApprovedHist, r.actionType == "create_pack")
			effectiveIsOrig := r.meta.IsOriginal
			if r.packIsOrig != nil {
				effectiveIsOrig = *r.packIsOrig
			}

			proofsOut := []gin.H{}
			if r.targetPackID == nil {
				proofsOut = buildProofEntries(r.id, r.proofs, false)
			}
			violations := violationsByUser[r.subUID]
			if violations == nil {
				violations = []string{}
			}

			var expStr, revAtStr *string
			if r.claimExp != nil {
				v := common.FormatBeijing(*r.claimExp)
				expStr = &v
			}
			if r.reviewedAt != nil {
				v := common.FormatBeijing(*r.reviewedAt)
				revAtStr = &v
			}
			oldTitle := ""
			titleChanged := false
			if r.targetPackID != nil && r.meta.Category == "fictional" && r.meta.Title != "" {
				if r.meta.OldTitle != nil {
					oldTitle = *r.meta.OldTitle
					titleChanged = oldTitle != r.meta.Title
				} else if !(isHistory && r.status == "approved") && r.packTitle != "" {
					oldTitle = r.packTitle
					titleChanged = oldTitle != r.meta.Title
				}
			}
			oldDesc := r.packDesc
			descChanged := false
			if r.meta.OldDescription != nil {
				oldDesc = *r.meta.OldDescription
				descChanged = r.targetPackID != nil && oldDesc != r.meta.Description
			} else if isHistory && r.status == "approved" {
				oldDesc = ""
			} else if r.targetPackID != nil && r.meta.DescriptionProvided {
				descChanged = oldDesc != r.meta.Description
			}
			out = append(out, gin.H{
				"id":                   r.id.String(),
				"submitter_id":         r.subUID.String(),
				"submitter_username":   r.subName,
				"submitter_violations": violations,
				"action_type":          r.actionType,
				"target_pack_id":       r.targetPackID,
				"status":               r.status,
				"meta":                 r.meta,
				"old_title":            oldTitle,
				"title_changed":        titleChanged,
				"old_description":      oldDesc,
				"description_changed":  descChanged,
				"is_original":          effectiveIsOrig,
				"item_count":           len(slots),
				"slots":                slots,
				"deleted_slots":        deletedSlots,
				"proofs":               proofsOut,
				"claimed_by":           r.claimedBy,
				"claimed_username":     r.claimName,
				"claimed_by_me":        r.claimedBy != nil && *r.claimedBy == uid,
				"claim_expires_at":     expStr,
				"reviewed_username":    r.reviewedName,
				"review_reason":        r.reviewReason,
				"penalty_kind":         r.penaltyKind,
				"penalty_days":         r.penaltyDays,
				"reviewed_at":          revAtStr,
				"is_history":           isHistory,
				"created_at":           common.FormatBeijing(r.createdAt),
				"updated_at":           common.FormatBeijing(r.updatedAt),
			})
		}

		if isHistory {
			c.JSON(http.StatusOK, gin.H{"total": total, "items": out})
			return
		}
		payloadBytes, _ := json.Marshal(gin.H{"items": out})
		etag := computeShortETag(payloadBytes)
		if headerMatchesETag(c, etag) {
			c.Header("ETag", etag)
			c.Header("Cache-Control", "private, no-cache")
			c.Status(http.StatusNotModified)
			return
		}
		c.Header("ETag", etag)
		c.Header("Cache-Control", "private, no-cache")
		c.Data(http.StatusOK, "application/json; charset=utf-8", payloadBytes)
	}
}

// MobileLiveryModSubmissionDetail handles GET /v1/liveries/mod/submissions/:id (pending or history read-only).
func MobileLiveryModSubmissionDetail(pool *pgxpool.Pool) gin.HandlerFunc {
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
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的审核单 ID")
			return
		}
		var rSubUID uuid.UUID
		var subName, actionType, status, packTitle, packDesc, claimName, revName, revReason, pKind string
		var targetPackID, claimedBy *uuid.UUID
		var metaRaw, itemsRaw, proofsRaw []byte
		var packIsOrig *bool
		var claimExp, revAt *time.Time
		var createdAt, updatedAt time.Time
		var pDays int
		err = pool.QueryRow(ctx, `
			SELECT s.submitter_id, COALESCE(su.username, ''), s.action_type, s.target_pack_id,
			       s.status, s.meta_json, s.items_json, s.proof_images_json, p.is_original, COALESCE(p.title, ''), COALESCE(p.description, ''),
			       s.claimed_by, COALESCE(cu.username, ''),
			       s.claim_expires_at, s.created_at, s.updated_at,
			       COALESCE(ru.username, ''), s.review_reason, s.penalty_kind, s.penalty_days, s.reviewed_at
			FROM livery_submissions s
			LEFT JOIN livery_packs p ON p.id = s.target_pack_id
			LEFT JOIN users su ON su.id = s.submitter_id
			LEFT JOIN users cu ON cu.id = s.claimed_by
			LEFT JOIN users ru ON ru.id = s.reviewed_by
			WHERE s.id = $1
			  AND s.status IN ('pending', 'claimed', 'publishing', 'approved', 'rejected_editable', 'deleted_violation', 'mod_removed')
		`, subID).Scan(
			&rSubUID, &subName, &actionType, &targetPackID,
			&status, &metaRaw, &itemsRaw, &proofsRaw, &packIsOrig, &packTitle, &packDesc,
			&claimedBy, &claimName, &claimExp, &createdAt, &updatedAt,
			&revName, &revReason, &pKind, &pDays, &revAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			err = pool.QueryRow(ctx, `
				SELECT e.submitter_id, COALESCE(su.username, ''), e.action_type, e.target_pack_id,
				       e.status, e.meta_json, e.items_json, e.proof_images_json, p.is_original, COALESCE(p.title, ''), COALESCE(p.description, ''),
				       NULL::uuid, '',
				       NULL::timestamptz, e.submitted_at, e.reviewed_at,
				       COALESCE(ru.username, ''), e.review_reason, e.penalty_kind, e.penalty_days, e.reviewed_at
				FROM livery_submission_review_events e
				LEFT JOIN livery_packs p ON p.id = e.target_pack_id
				LEFT JOIN users su ON su.id = e.submitter_id
				LEFT JOIN users ru ON ru.id = e.reviewed_by
				WHERE e.id = $1
			`, subID).Scan(
				&rSubUID, &subName, &actionType, &targetPackID,
				&status, &metaRaw, &itemsRaw, &proofsRaw, &packIsOrig, &packTitle, &packDesc,
				&claimedBy, &claimName, &claimExp, &createdAt, &updatedAt,
				&revName, &revReason, &pKind, &pDays, &revAt,
			)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			common.MobileError(c, http.StatusNotFound, "审核单不存在")
			return
		}
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "查询审核单失败")
			return
		}
		var meta model.SubmissionMeta
		_ = json.Unmarshal(metaRaw, &meta)
		staged, _ := model.ParseStagedItemsJSON(itemsRaw)
		proofs, _ := model.ParseProofImagesJSON(proofsRaw)
		isHistory := status == "approved" || status == "rejected_editable" || status == "deleted_violation" || status == "mod_removed"

		var liveItems []livePackItemSnapshot
		isApprovedHist := isHistory && status == "approved"
		needLiveItems := targetPackID != nil && (!isApprovedHist || (actionType != "create_pack" && len(staged) > 0) || len(meta.FlagOverrides) > 0)
		if needLiveItems {
			if loaded, lErr := loadLivePackItems(ctx, pool, *targetPackID); lErr == nil {
				liveItems = loaded
			}
		}
		urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
		slots, deletedSlots := buildModMergedSlots(urlResolver, subID, subName, meta, staged, liveItems, isApprovedHist, isApprovedHist, actionType == "create_pack")
		effectiveIsOrig := meta.IsOriginal
		if packIsOrig != nil {
			effectiveIsOrig = *packIsOrig
		}
		proofsOut := []gin.H{}
		if targetPackID == nil {
			proofsOut = buildProofEntries(subID, proofs, false)
		}
		violations := loadUsersViolationSummaries(ctx, pool, []uuid.UUID{rSubUID})[rSubUID]
		if violations == nil {
			violations = []string{}
		}
		var expStr, revAtStr *string
		if claimExp != nil {
			v := common.FormatBeijing(*claimExp)
			expStr = &v
		}
		if revAt != nil {
			v := common.FormatBeijing(*revAt)
			revAtStr = &v
		}
		oldTitle := ""
		titleChanged := false
		if targetPackID != nil && meta.Category == "fictional" && meta.Title != "" {
			if meta.OldTitle != nil {
				oldTitle = *meta.OldTitle
				titleChanged = oldTitle != meta.Title
			} else if !(isHistory && status == "approved") && packTitle != "" {
				oldTitle = packTitle
				titleChanged = oldTitle != meta.Title
			}
		}
		oldDesc := packDesc
		descChanged := false
		if meta.OldDescription != nil {
			oldDesc = *meta.OldDescription
			descChanged = targetPackID != nil && oldDesc != meta.Description
		} else if isHistory && status == "approved" {
			oldDesc = ""
		} else if targetPackID != nil && meta.DescriptionProvided {
			descChanged = oldDesc != meta.Description
		}
		c.JSON(http.StatusOK, gin.H{
			"id":                   subID.String(),
			"submitter_id":         rSubUID.String(),
			"submitter_username":   subName,
			"submitter_violations": violations,
			"action_type":          actionType,
			"target_pack_id":       targetPackID,
			"status":               status,
			"meta":                 meta,
			"old_title":            oldTitle,
			"title_changed":        titleChanged,
			"old_description":      oldDesc,
			"description_changed":  descChanged,
			"is_original":          effectiveIsOrig,
			"item_count":           len(slots),
			"slots":                slots,
			"deleted_slots":        deletedSlots,
			"proofs":               proofsOut,
			"claimed_by":           claimedBy,
			"claimed_username":     claimName,
			"claimed_by_me":        claimedBy != nil && *claimedBy == uid,
			"claim_expires_at":     expStr,
			"reviewed_username":    revName,
			"review_reason":        revReason,
			"penalty_kind":         pKind,
			"penalty_days":         pDays,
			"reviewed_at":          revAtStr,
			"is_history":           isHistory,
			"created_at":           common.FormatBeijing(createdAt),
			"updated_at":           common.FormatBeijing(updatedAt),
		})
	}
}

// MobileLiveryModClaim handles POST /v1/liveries/mod/submissions/:id/claim.
func MobileLiveryModClaim(pool *pgxpool.Pool) gin.HandlerFunc {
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
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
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
			SELECT id FROM livery_submissions
			WHERE status = 'claimed' AND claimed_by = $1 AND claim_expires_at > now() AND id <> $2
			LIMIT 1
		`, uid, subID).Scan(&otherClaimID); qErr == nil {
			common.MobileError(c, http.StatusConflict, "你当前已有正在审核的涂装，请先完成裁决或释放后再认领其他审核单")
			return
		}

		exp := time.Now().Add(1 * time.Hour)
		tag, err := tx.Exec(ctx, `
			UPDATE livery_submissions
			SET status = 'claimed', claimed_by = $2, claim_expires_at = $3, updated_at = now()
			WHERE id = $1
			  AND (status = 'pending' OR (status = 'claimed' AND claimed_by = $2))
		`, subID, uid, exp)
		if err != nil {
			if isPgUniqueViolation(err, "uq_livery_submissions_one_claim_per_mod") {
				common.MobileError(c, http.StatusConflict, "你当前已有正在审核的涂装，请先完成裁决或释放后再认领其他审核单")
				return
			}
			common.MobileError(c, http.StatusInternalServerError, "认领失败")
			return
		}
		if tag.RowsAffected() == 0 {
			common.MobileError(c, http.StatusConflict, "该申请已被其他审核员认领或已处理完毕")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "认领提交失败")
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"claimed":             true,
			"claim_expires_at":    common.FormatBeijing(exp),
			"claim_expires_at_ms": exp.UnixMilli(),
		})
	}
}

// MobileLiveryModUnclaim handles POST /v1/liveries/mod/submissions/:id/unclaim.
func MobileLiveryModUnclaim(pool *pgxpool.Pool) gin.HandlerFunc {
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
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}
		_, _ = pool.Exec(ctx, `
			UPDATE livery_submissions
			SET status = 'pending', claimed_by = NULL, claim_expires_at = NULL, updated_at = now()
			WHERE id = $1 AND status = 'claimed' AND claimed_by = $2
		`, subID, uid)
		c.Status(http.StatusNoContent)
	}
}

// MobileLiveryModTrialManifest handles GET /v1/liveries/mod/submissions/:id/trial-manifest.
func MobileLiveryModTrialManifest(pool *pgxpool.Pool) gin.HandlerFunc {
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
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}

		releaseExpiredClaims(ctx, pool)

		var status string
		var targetPackID, claimedBy *uuid.UUID
		var claimExp *time.Time
		var metaRaw, itemsRaw []byte
		if err := pool.QueryRow(ctx, `
			SELECT status, target_pack_id, claimed_by, claim_expires_at, meta_json, items_json
			FROM livery_submissions WHERE id = $1
		`, subID).Scan(&status, &targetPackID, &claimedBy, &claimExp, &metaRaw, &itemsRaw); err != nil {
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if status != "claimed" || claimedBy == nil || *claimedBy != uid || claimExp == nil || !claimExp.After(time.Now()) {
			common.MobileError(c, http.StatusForbidden, "认领已过期或不属于你，请重新认领该审核单")
			return
		}
		var meta model.SubmissionMeta
		_ = json.Unmarshal(metaRaw, &meta)
		staged, _ := model.ParseStagedItemsJSON(itemsRaw)

		stagedSet := make(map[string]struct{}, len(staged))
		for _, s := range staged {
			stagedSet[s.SlotKey] = struct{}{}
		}
		delSet := make(map[string]struct{}, len(meta.DeletedSlotKeys))
		for _, k := range meta.DeletedSlotKeys {
			if _, reup := stagedSet[k]; !reup {
				delSet[k] = struct{}{}
			}
		}
		flagMap := make(map[string]model.SlotFlagOverride, len(meta.FlagOverrides))
		for _, fo := range meta.FlagOverrides {
			flagMap[fo.SlotKey] = fo
		}

		trialItems := make([]gin.H, 0, len(staged)+16)
		for _, s := range staged {
			trialItems = append(trialItems, gin.H{
				"slot_key":         s.SlotKey,
				"era":              s.Era,
				"team_id":          s.TeamID,
				"slot_type":        s.SlotType,
				"car_or_driver_id": s.CarOrDriverID,
				"paint_metallic":   s.PaintMetallic,
				"finish_matte":     s.FinishMatte,
				"blob_sha256":      s.BlobSHA256,
				"blob_size":        s.BlobSize,
				"trial_blob_url":   fmt.Sprintf("/v1/liveries/mod/submissions/%s/trial-blob/%s", subID.String(), s.SlotKey),
			})
		}
		if targetPackID != nil {
			if liveItems, lErr := loadLivePackItems(ctx, pool, *targetPackID); lErr == nil {
				urlResolver := service.ResolveLiveryURLResolver(ctx, pool)
				dlNow := time.Now()
				for _, li := range liveItems {
					if _, replaced := stagedSet[li.SlotKey]; replaced {
						continue
					}
					if _, deleted := delSet[li.SlotKey]; deleted {
						continue
					}
					pm, fm := li.PaintMetallic, li.FinishMatte
					if fo, ok := flagMap[li.SlotKey]; ok {
						pm, fm = fo.PaintMetallic, fo.FinishMatte
					}
					itemObj := gin.H{
						"slot_key":         li.SlotKey,
						"era":              li.Era,
						"team_id":          li.TeamID,
						"slot_type":        li.SlotType,
						"car_or_driver_id": li.CarOrDriverID,
						"paint_metallic":   pm,
						"finish_matte":     fm,
						"blob_sha256":      li.BlobSHA256,
						"blob_size":        li.BlobSize,
						"trial_blob_url":   fmt.Sprintf("/v1/liveries/mod/submissions/%s/trial-blob/%s", subID.String(), li.SlotKey),
					}
					if cdnURL := urlResolver.BlobCDNURL(li.BlobKey, li.StorageBackend, dlNow); cdnURL != "" {
						itemObj["cdn_url"] = cdnURL
					}
					trialItems = append(trialItems, itemObj)
				}
			}
		}

		c.JSON(http.StatusOK, gin.H{
			"submission_id":       subID.String(),
			"title":               meta.Title,
			"claim_expires_at_ms": claimExp.UnixMilli(),
			"items":               trialItems,
		})
	}
}

// MobileLiveryModTrialBlob handles GET /v1/liveries/mod/submissions/:id/trial-blob/:slot_key.
func MobileLiveryModTrialBlob(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			c.Status(http.StatusUnauthorized)
			return
		}
		if !st.IsLiveryModerator || st.PaddockBanned || st.LiveryBanned {
			c.Status(http.StatusForbidden)
			return
		}
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		slotKey := strings.TrimSpace(c.Param("slot_key"))
		releaseExpiredClaims(ctx, pool)

		var status string
		var targetPackID, claimedBy *uuid.UUID
		var claimExp *time.Time
		var metaRaw, itemsRaw []byte
		if err := pool.QueryRow(ctx, `
			SELECT status, target_pack_id, claimed_by, claim_expires_at, meta_json, items_json FROM livery_submissions WHERE id = $1
		`, subID).Scan(&status, &targetPackID, &claimedBy, &claimExp, &metaRaw, &itemsRaw); err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		if status != "claimed" || claimedBy == nil || *claimedBy != uid || claimExp == nil || !claimExp.After(time.Now()) {
			c.Status(http.StatusForbidden)
			return
		}
		staged, _ := model.ParseStagedItemsJSON(itemsRaw)
		for _, s := range staged {
			if s.SlotKey == slotKey && s.BlobKey != "" {
				service.StreamLiveryObject(c, ctx, pool, garage, s.BlobKey, s.StorageBackend, "application/octet-stream", "no-store", false)
				return
			}
		}
		if targetPackID != nil {
			var meta model.SubmissionMeta
			_ = json.Unmarshal(metaRaw, &meta)
			isDeleted := slices.Contains(meta.DeletedSlotKeys, slotKey)
			if !isDeleted {
				if era, tid, sType, ok := constant.ParseSlotCompositeKey(slotKey); ok {
					var blobKey, backend string
					if qErr := pool.QueryRow(ctx, `
						SELECT blob_key, storage_backend FROM livery_items
						WHERE pack_id = $1 AND era = $2 AND team_id = $3 AND slot_type = $4
					`, *targetPackID, era, tid, sType).Scan(&blobKey, &backend); qErr == nil && blobKey != "" {
						allowRedirect := strings.TrimSpace(c.Query("proxy")) != "1"
						service.StreamLiveryObject(c, ctx, pool, garage, blobKey, backend, "application/octet-stream", "no-store", allowRedirect)
						return
					}
				}
			}
		}
		c.Status(http.StatusNotFound)
	}
}

// MobileLiveryModDecide handles POST /v1/liveries/mod/submissions/:id/decide.
func MobileLiveryModDecide(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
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
		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}

		var req decideSubmissionReq
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "请求参数无效")
			return
		}

		httpCode, msg, respBody := executeSubmissionDecision(ctx, pool, garage, subID, &uid, st.Username, false, req)
		if msg != "" {
			common.MobileError(c, httpCode, msg)
			return
		}
		c.JSON(httpCode, respBody)
	}
}

type decideSubmissionReq struct {
	Decision    string `json:"decision"` // approve | reject_editable | delete_violation
	Reason      string `json:"reason"`
	PenaltyKind string `json:"penalty_kind"` // none | cooldown | livery_ban | paddock_ban
	PenaltyDays int    `json:"penalty_days"` // 3 | 7 | 15 | 30
	ForceMerge  bool   `json:"force_merge"`
}

// executeSubmissionDecision centralizes approve / reject_editable / delete_violation for both
// designated mobile moderators and web admins.
func executeSubmissionDecision(
	ctx context.Context,
	pool *pgxpool.Pool,
	garage *service.GarageConfig,
	subID uuid.UUID,
	reviewerUserID *uuid.UUID,
	actorName string,
	isAdmin bool,
	req decideSubmissionReq,
) (int, string, gin.H) {
	req.Decision = strings.TrimSpace(req.Decision)
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Decision != "approve" && req.Decision != "reject_editable" && req.Decision != "delete_violation" {
		return http.StatusBadRequest, "无效的审核决定", nil
	}
	if req.Decision != "approve" && req.Reason == "" {
		return http.StatusBadRequest, "打回或违规删除必须填写具体理由", nil
	}
	if req.Decision == "delete_violation" {
		pKind, pDays, ok := normalizeLiveryPenalty(req.PenaltyKind, req.PenaltyDays, "cooldown")
		if !ok {
			return http.StatusBadRequest, "无效的处罚类型", nil
		}
		req.PenaltyKind = pKind
		req.PenaltyDays = pDays
	} else {
		req.PenaltyKind = "none"
		req.PenaltyDays = 0
	}

	releaseExpiredClaims(ctx, pool)

	var submitterID uuid.UUID
	var actionType, status string
	var targetPackID, claimedBy *uuid.UUID
	var metaRaw, itemsRaw, proofsRaw []byte
	err := pool.QueryRow(ctx, `
		SELECT submitter_id, action_type, target_pack_id, status, meta_json, items_json, proof_images_json, claimed_by
		FROM livery_submissions WHERE id = $1
	`, subID).Scan(&submitterID, &actionType, &targetPackID, &status, &metaRaw, &itemsRaw, &proofsRaw, &claimedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return http.StatusNotFound, "提交单不存在", nil
	}
	if err != nil {
		return http.StatusInternalServerError, "查询提交单失败", nil
	}
	if !isAdmin {
		if status != "claimed" || claimedBy == nil || reviewerUserID == nil || *claimedBy != *reviewerUserID {
			return http.StatusForbidden, "仅认领人可提交裁决结果", nil
		}
	} else if status != "pending" && status != "claimed" && status != "rejected_editable" {
		return http.StatusConflict, "该提交单已终结，不可重复裁决", nil
	}

	var meta model.SubmissionMeta
	_ = json.Unmarshal(metaRaw, &meta)
	staged, _ := model.ParseStagedItemsJSON(itemsRaw)
	proofs, _ := model.ParseProofImagesJSON(proofsRaw)

	if req.Decision == "reject_editable" {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return http.StatusInternalServerError, "创建事务失败", nil
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var submittedAt, reviewedAt time.Time
		if err := tx.QueryRow(ctx, `
			UPDATE livery_submissions
			SET status = 'rejected_editable',
			    lock_key = NULL,
			    claimed_by = NULL,
			    claim_expires_at = NULL,
			    reviewed_by = $2,
			    review_reason = $3,
			    penalty_kind = 'none',
			    penalty_days = 0,
			    reviewed_at = now(),
			    updated_at = now()
			WHERE id = $1
			RETURNING created_at, reviewed_at
		`, subID, reviewerUserID, req.Reason).Scan(&submittedAt, &reviewedAt); err != nil {
			return http.StatusInternalServerError, "保存打回结果失败", nil
		}
		if err := insertLiveryReviewEventTx(
			ctx, tx,
			subID, submitterID, actionType, targetPackID, "rejected_editable",
			metaRaw, staged, proofs,
			reviewerUserID, req.Reason, "none", 0,
			submittedAt, reviewedAt,
		); err != nil {
			return http.StatusInternalServerError, "保存打回历史失败", nil
		}
		_ = model.WriteAppLogTx(ctx, tx, "info", "livery", "reject_livery", actorName,
			fmt.Sprintf("打回涂装：%s（%s）", meta.Title, req.Reason),
			map[string]any{"submission_id": subID.String()})
		if err := tx.Commit(ctx); err != nil {
			return http.StatusInternalServerError, "保存打回结果失败", nil
		}
		service.ScheduleLiveryAuditNotify(pool)
		return http.StatusOK, "", gin.H{"status": "rejected_editable"}
	}

	if req.Decision == "delete_violation" {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return http.StatusInternalServerError, "创建事务失败", nil
		}
		defer func() { _ = tx.Rollback(ctx) }()

		clearedRaw, _ := json.Marshal([]model.StagedSubmissionItem{})
		if _, err := tx.Exec(ctx, `
			UPDATE livery_submissions
			SET status = 'deleted_violation',
			    lock_key = NULL,
			    items_json = $2,
			    proof_images_json = '[]'::jsonb,
			    claimed_by = NULL,
			    claim_expires_at = NULL,
			    reviewed_by = $3,
			    review_reason = $4,
			    penalty_kind = $5,
			    penalty_days = $6,
			    reviewed_at = now(),
			    updated_at = now()
			WHERE id = $1
		`, subID, clearedRaw, reviewerUserID, req.Reason, req.PenaltyKind, req.PenaltyDays); err != nil {
			return http.StatusInternalServerError, "记录违规删除失败", nil
		}

		if req.PenaltyKind != "none" {
			applyLiveryUserPenaltyTx(ctx, tx, submitterID, req.PenaltyKind, req.PenaltyDays, req.Reason)
			recordLiveryViolationTx(ctx, tx, submitterID, "submission", &subID, req.Reason, req.PenaltyKind, req.PenaltyDays, actorName)
		}

		_ = model.WriteAppLogTx(ctx, tx, "warn", "livery", "delete_violation", actorName,
			fmt.Sprintf("违规删除涂装：%s，处罚：%s(%d天) 理由：%s", meta.Title, req.PenaltyKind, req.PenaltyDays, req.Reason),
			map[string]any{"submission_id": subID.String(), "submitter_id": submitterID.String(), "penalty": req.PenaltyKind, "days": req.PenaltyDays})

		if err := tx.Commit(ctx); err != nil {
			return http.StatusInternalServerError, "提交处罚失败", nil
		}

		for _, s := range staged {
			service.DeleteLiveryObject(context.Background(), pool, garage, s.PreviewKey)
			service.DeleteLiveryObject(context.Background(), pool, garage, s.BlobKey)
		}
		for _, pr := range proofs {
			service.DeleteLiveryObject(context.Background(), pool, garage, pr.FullKey)
			service.DeleteLiveryObject(context.Background(), pool, garage, pr.ThumbKey)
		}
		service.ScheduleLiveryAuditNotify(pool)
		return http.StatusOK, "", gin.H{"status": "deleted_violation", "penalty_kind": req.PenaltyKind, "penalty_days": req.PenaltyDays}
	}

	// ── Approve & Promote staging objects into production storage (Async 2-phase) ──
	if (targetPackID == nil || actionType == "create_pack") && len(staged) == 0 {
		return http.StatusBadRequest, "无可上架的涂装文件", nil
	}

	// Check canonical real pack conflict before entering publishing state.
	if (meta.Category == "real_regular" || meta.Category == "real_special") && meta.SeasonYear != nil && meta.Era != nil {
		if exID, _, _, found, fErr := model.FindCanonicalRealPack(ctx, pool, meta.Category, *meta.SeasonYear, *meta.Era, meta.GPID); fErr == nil && found {
			if targetPackID == nil || *targetPackID != exID {
				targetPackID = &exID
				if actionType == "create_pack" && !req.ForceMerge {
					return http.StatusConflict, "同规则现实主套装已存在，请确认合并覆盖槽位（force_merge=true）后重试", nil
				}
				actionType = "merge_pack"
			}
		}
	}
	if len(staged) == 0 {
		normalizedMeta, valErr := model.ValidateReadyForSubmit(actionType, targetPackID, meta, staged)
		if valErr != "" {
			return http.StatusBadRequest, valErr, nil
		}
		meta = normalizedMeta
	} else if targetPackID == nil || actionType == "create_pack" {
		canonicalMeta, valErr := model.ValidateReadyForSubmit("create_pack", nil, meta, staged)
		if valErr != "" {
			return http.StatusBadRequest, valErr, nil
		}
		meta = canonicalMeta
	}

	liveryCfg, cfgErr := service.LoadLiveryStorageConfig(ctx, pool)
	isR2Mode := cfgErr == nil && liveryCfg != nil && liveryCfg.Mode == service.LiveryStorageModeR2
	if isR2Mode && liveryCfg.R2 == nil {
		return http.StatusBadGateway, "已开启涂装 R2 存储模式但凭据未完整配置（Fail-Closed）", nil
	}

	if targetPackID != nil && actionType != "create_pack" {
		var existingCategory string
		var existingIsOriginal bool
		var existingOwner uuid.UUID
		if err := pool.QueryRow(ctx, `
			SELECT category, owner_user_id, is_original
			FROM livery_packs WHERE id = $1
		`, *targetPackID).Scan(&existingCategory, &existingOwner, &existingIsOriginal); err != nil {
			return http.StatusNotFound, "目标套装不存在", nil
		}
		if existingCategory == "fictional" && existingIsOriginal && existingOwner != submitterID {
			return http.StatusForbidden, "无权更新他人原创虚构涂装", nil
		}
		if liveItems, lErr := loadLivePackItems(ctx, pool, *targetPackID); lErr == nil {
			stagedSet := make(map[string]struct{}, len(staged))
			for _, s := range staged {
				stagedSet[s.SlotKey] = struct{}{}
			}
			delSet := make(map[string]struct{}, len(meta.DeletedSlotKeys))
			for _, dk := range meta.DeletedSlotKeys {
				if _, reup := stagedSet[dk]; !reup {
					delSet[dk] = struct{}{}
				}
			}
			kept := len(staged)
			for _, li := range liveItems {
				if _, reup := stagedSet[li.SlotKey]; reup {
					continue
				}
				if _, del := delSet[li.SlotKey]; !del {
					kept++
				}
			}
			if kept <= 0 {
				return http.StatusBadRequest, "改后套装至少需保留 1 个涂装槽位", nil
			}
		}
	}

	approveReason := strings.TrimSpace(req.Reason)

	tx, err := pool.Begin(ctx)
	if err != nil {
		return http.StatusInternalServerError, "创建事务失败", nil
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE livery_submissions
		SET action_type = $2,
		    target_pack_id = $3,
		    status = 'publishing',
		    claimed_by = NULL,
		    claim_expires_at = NULL,
		    reviewed_by = $4,
		    review_reason = $5,
		    penalty_kind = 'none',
		    penalty_days = 0,
		    updated_at = now()
		WHERE id = $1 AND status = $6
	`, subID, actionType, targetPackID, reviewerUserID, approveReason, status)
	if err != nil {
		if isPgUniqueViolation(err, "uq_livery_submissions_one_active_update_per_pack") ||
			isPgUniqueViolation(err, "uq_livery_submissions_active_lock_key") {
			return http.StatusConflict, "目标涂装已有更新正在处理中，请稍后重试", nil
		}
		return http.StatusInternalServerError, "提交上架任务失败", nil
	}
	if tag.RowsAffected() == 0 {
		return http.StatusConflict, "审核状态已变更，请刷新列表后重试", nil
	}
	if err := tx.Commit(ctx); err != nil {
		return http.StatusInternalServerError, "提交上架状态失败", nil
	}

	var targetCopy *uuid.UUID
	if targetPackID != nil {
		v := *targetPackID
		targetCopy = &v
	}
	var reviewerCopy *uuid.UUID
	if reviewerUserID != nil {
		v := *reviewerUserID
		reviewerCopy = &v
	}
	enqueueAsyncSubmissionPublish(pool, garage, asyncPublishJob{
		subID:          subID,
		submitterID:    submitterID,
		actionType:     actionType,
		targetPackID:   targetCopy,
		meta:           meta,
		staged:         staged,
		proofs:         proofs,
		reviewerUserID: reviewerCopy,
		actorName:      actorName,
		approveReason:  approveReason,
	})

	return http.StatusOK, "", gin.H{
		"status":        "publishing",
		"submission_id": subID.String(),
	}
}

type asyncPublishJob struct {
	subID          uuid.UUID
	submitterID    uuid.UUID
	actionType     string
	targetPackID   *uuid.UUID
	meta           model.SubmissionMeta
	staged         []model.StagedSubmissionItem
	proofs         []model.ProofImageItem
	reviewerUserID *uuid.UUID
	actorName      string
	approveReason  string
}

var (
	asyncPublishWg          sync.WaitGroup
	asyncPublishDelayMu     sync.Mutex
	asyncPublishRetryDelays = []time.Duration{0, 1 * time.Second, 3 * time.Second}
	asyncPublishActiveCount atomic.Int64
)

// WaitAsyncLiveryPublishesForTest waits for all background submission publish jobs to finish.
func WaitAsyncLiveryPublishesForTest() {
	asyncPublishWg.Wait()
}

// SetAsyncPublishRetryDelaysForTest overrides background publish retry backoff delays in tests.
func SetAsyncPublishRetryDelaysForTest(delays []time.Duration) func() {
	asyncPublishDelayMu.Lock()
	prev := append([]time.Duration(nil), asyncPublishRetryDelays...)
	if len(delays) > 0 {
		asyncPublishRetryDelays = append([]time.Duration(nil), delays...)
	}
	asyncPublishDelayMu.Unlock()
	return func() {
		asyncPublishDelayMu.Lock()
		asyncPublishRetryDelays = prev
		asyncPublishDelayMu.Unlock()
	}
}

func getAsyncPublishRetryDelays() []time.Duration {
	asyncPublishDelayMu.Lock()
	defer asyncPublishDelayMu.Unlock()
	return append([]time.Duration(nil), asyncPublishRetryDelays...)
}

func enqueueAsyncSubmissionPublish(pool *pgxpool.Pool, garage *service.GarageConfig, job asyncPublishJob) {
	asyncPublishWg.Add(1)
	asyncPublishActiveCount.Add(1)
	go func() {
		defer asyncPublishWg.Done()
		defer asyncPublishActiveCount.Add(-1)
		delays := getAsyncPublishRetryDelays()
		var lastErr error
		activeCount := max(1, asyncPublishActiveCount.Load())
		attemptTimeout := 3 * time.Minute
		if scaled := time.Duration(len(job.staged))*6*time.Second + time.Duration(activeCount)*45*time.Second + 90*time.Second; scaled > attemptTimeout {
			attemptTimeout = scaled
		}
		if attemptTimeout > 12*time.Minute {
			attemptTimeout = 12 * time.Minute
		}
		for attempt, wait := range delays {
			if wait > 0 {
				time.Sleep(wait)
			}
			ctx, cancel := context.WithTimeout(context.Background(), attemptTimeout)
			lastErr = executeAsyncPublishAttempt(ctx, pool, garage, job)
			cancel()
			if lastErr == nil {
				return
			}
			common.SysWarn("livery-publish", "submission=%s attempt=%d failed: %v", job.subID.String(), attempt+1, lastErr)
		}

		// All retries failed: roll submission back to pending so moderators can re-claim without orphaned R2/Garage state.
		rbCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = pool.Exec(rbCtx, `
			UPDATE livery_submissions
			SET status = 'pending',
			    lock_key = CASE WHEN lock_key IS NOT NULL AND lock_key <> '' THEN lock_key ELSE NULL END,
			    claimed_by = NULL,
			    claim_expires_at = NULL,
			    reviewed_by = NULL,
			    review_reason = '',
			    updated_at = now()
			WHERE id = $1 AND status = 'publishing'
		`, job.subID)
		errText := ""
		if lastErr != nil {
			errText = lastErr.Error()
		}
		model.WriteAppLog(pool, "error", "livery", "approve_publish_failed", job.actorName,
			fmt.Sprintf("后台异步上架涂装失败，已退回待审队列：%s（%s）", job.meta.Title, errText),
			map[string]any{"submission_id": job.subID.String(), "error": errText})
		service.ScheduleLiveryAuditNotify(pool)
	}()
}

func executeAsyncPublishAttempt(ctx context.Context, pool *pgxpool.Pool, garage *service.GarageConfig, job asyncPublishJob) error {
	subID := job.subID
	submitterID := job.submitterID
	actionType := job.actionType
	targetPackID := job.targetPackID
	meta := job.meta
	staged := job.staged
	proofs := job.proofs

	hbCtx, cancelHeartbeat := context.WithCancel(ctx)
	defer cancelHeartbeat()
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				uCtx, uCancel := context.WithTimeout(hbCtx, 5*time.Second)
				_, _ = pool.Exec(uCtx, `
					UPDATE livery_submissions SET updated_at = now()
					WHERE id = $1 AND status = 'publishing'
				`, subID)
				uCancel()
			}
		}
	}()

	type promotedSlot struct {
		staged        model.StagedSubmissionItem
		itemID        uuid.UUID
		newVersion    int64
		newPreviewKey string
		newBlobKey    string
		newBackend    string
	}
	type keyBackendPair struct {
		key     string
		backend string
	}

	promoted := make([]promotedSlot, len(staged))
	var createdMu sync.Mutex
	var createdKeys []keyBackendPair
	recordCreated := func(key, backend string) {
		createdMu.Lock()
		createdKeys = append(createdKeys, keyBackendPair{key: key, backend: backend})
		createdMu.Unlock()
	}
	cleanupCreated := func() {
		createdMu.Lock()
		toDelete := append([]keyBackendPair(nil), createdKeys...)
		createdMu.Unlock()
		if len(toDelete) == 0 {
			return
		}
		var clWg sync.WaitGroup
		sem := make(chan struct{}, min(8, len(toDelete)))
		for _, k := range toDelete {
			clWg.Add(1)
			go func(item keyBackendPair) {
				defer clWg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, item.key, item.backend)
			}(k)
		}
		clWg.Wait()
	}

	type existingItemMeta struct {
		id  uuid.UUID
		ver int64
	}
	existingMetaMap := make(map[string]existingItemMeta)
	if targetPackID != nil && len(staged) > 0 {
		if mRows, qErr := pool.Query(ctx, `
			SELECT id, era, team_id, slot_type, item_version
			FROM livery_items WHERE pack_id = $1
		`, *targetPackID); qErr == nil {
			for mRows.Next() {
				var eid uuid.UUID
				var eEra, eTeam int16
				var eSlot string
				var eVer int64
				if mRows.Scan(&eid, &eEra, &eTeam, &eSlot, &eVer) == nil {
					existingMetaMap[constant.SlotCompositeKey(eEra, eTeam, eSlot)] = existingItemMeta{id: eid, ver: eVer}
				}
			}
			mRows.Close()
		}
	}

	liveryCfg, cfgErr := service.LoadLiveryStorageConfig(ctx, pool)
	isR2Mode := cfgErr == nil && liveryCfg != nil && liveryCfg.Mode == service.LiveryStorageModeR2
	if isR2Mode && liveryCfg.R2 == nil {
		return errors.New("已开启涂装 R2 存储模式但凭据未完整配置（Fail-Closed）")
	}

	var warmSummary service.WarmupGateSummary
	warmedViaGate := false
	if len(staged) > 0 {
		var nationWarm *service.NationwidePublishWarmSession
		var cancelWarm context.CancelFunc
		if isR2Mode {
			var warmCtx context.Context
			warmCtx, cancelWarm = context.WithCancel(ctx)
			defer cancelWarm()
			nationWarm = service.NewNationwidePublishWarmSession(warmCtx, liveryCfg)
		}

		promoCtx, cancelPromo := context.WithCancel(ctx)
		defer cancelPromo()
		var promoErrMu sync.Mutex
		var promoErrMsg string
		setPromoErr := func(msg string) {
			promoErrMu.Lock()
			if promoErrMsg == "" {
				promoErrMsg = msg
				cancelPromo()
			}
			promoErrMu.Unlock()
		}

		maxPromoWorkers := 6
		if isR2Mode {
			maxPromoWorkers = 16
		}
		var promoWg sync.WaitGroup
		sem := make(chan struct{}, min(maxPromoWorkers, len(staged)))
		for idx, s := range staged {
			promoWg.Add(1)
			go func(slotIdx int, stItem model.StagedSubmissionItem) {
				defer promoWg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-promoCtx.Done():
					return
				}

				var prevBytes, blobBytes []byte
				var pErr, bErr error
				var readWg sync.WaitGroup
				readWg.Add(2)
				go func() {
					defer readWg.Done()
					prevBytes, _, pErr = service.GetLiveryObjectBytes(promoCtx, pool, garage, stItem.PreviewKey, stItem.StorageBackend)
				}()
				go func() {
					defer readWg.Done()
					blobBytes, _, bErr = service.GetLiveryObjectBytes(promoCtx, pool, garage, stItem.BlobKey, stItem.StorageBackend)
				}()
				readWg.Wait()
				if pErr != nil {
					setPromoErr("读取待审预览图失败: " + pErr.Error())
					return
				}
				if bErr != nil {
					setPromoErr("读取待审密文容器失败: " + bErr.Error())
					return
				}

				itemUUID, _ := uuid.NewV7()
				nextVer := int64(1)
				if em, ok := existingMetaMap[constant.SlotCompositeKey(stItem.Era, stItem.TeamID, stItem.SlotType)]; ok {
					itemUUID = em.id
					nextVer = em.ver + 1
				}

				pubPrevKey := fmt.Sprintf("liveries/previews/%s_%d.jpg", itemUUID.String(), nextVer)
				pubBlobKey := fmt.Sprintf("liveries/blobs/%s_%d.aliv", itemUUID.String(), nextVer)

				var backend, blobBackend string
				var prevUpErr, blobUpErr error
				var putWg sync.WaitGroup
				putWg.Add(2)
				go func() {
					defer putWg.Done()
					backend, prevUpErr = service.PutLiveryObject(promoCtx, pool, garage, pubPrevKey, prevBytes, "image/jpeg")
					if prevUpErr == nil {
						recordCreated(pubPrevKey, backend)
						if backend == service.LiveryStorageModeR2 {
							if garage != nil && promoCtx.Err() == nil {
								_ = garage.PutObject(promoCtx, pubPrevKey, prevBytes, "image/jpeg")
							}
							if nationWarm != nil {
								nationWarm.Submit(pubPrevKey)
							}
						}
					}
				}()
				go func() {
					defer putWg.Done()
					blobBackend, blobUpErr = service.PutLiveryObject(promoCtx, pool, garage, pubBlobKey, blobBytes, "application/octet-stream")
					if blobUpErr == nil {
						recordCreated(pubBlobKey, blobBackend)
						if blobBackend == service.LiveryStorageModeR2 {
							if garage != nil && promoCtx.Err() == nil {
								_ = garage.PutObject(promoCtx, pubBlobKey, blobBytes, "application/octet-stream")
							}
							if nationWarm != nil {
								nationWarm.Submit(pubBlobKey)
							}
						}
					}
				}()
				putWg.Wait()

				if prevUpErr != nil {
					setPromoErr(prevUpErr.Error())
					return
				}
				if blobUpErr != nil {
					setPromoErr(blobUpErr.Error())
					return
				}

				promoted[slotIdx] = promotedSlot{
					staged:        stItem,
					itemID:        itemUUID,
					newVersion:    nextVer,
					newPreviewKey: pubPrevKey,
					newBlobKey:    pubBlobKey,
					newBackend:    backend,
				}
			}(idx, s)
		}
		promoWg.Wait()
		if promoErrMsg != "" {
			if cancelWarm != nil {
				cancelWarm()
			}
			if nationWarm != nil {
				nationWarm.Cancel()
				_, _ = nationWarm.CloseAndWait()
			}
			cleanupCreated()
			return errors.New(promoErrMsg)
		}
		if nationWarm != nil {
			var warmErr error
			warmSummary, warmErr = nationWarm.CloseAndWait()
			if warmErr != nil {
				common.SysWarn("cdn-warmup", "publish nationwide gate failed: sub=%s err=%v", subID.String(), warmErr)
				cleanupCreated()
				return warmErr
			}
			warmedViaGate = true
			if len(warmSummary.FailedVIPs) > 0 {
				common.SysWarn("cdn-warmup", "publish nationwide gate passed with tolerated node failures: sub=%s keys=%d vips=%d warmed=%d hit=%d failed=%d failed_vips=%v",
					subID.String(), warmSummary.KeyCount, warmSummary.VIPCount, warmSummary.Warmed, warmSummary.HITCount, warmSummary.Failed, warmSummary.FailedVIPs)
			} else {
				common.SysInfo("cdn-warmup", "publish nationwide gate passed: sub=%s keys=%d vips=%d warmed=%d hit=%d failed=%d",
					subID.String(), warmSummary.KeyCount, warmSummary.VIPCount, warmSummary.Warmed, warmSummary.HITCount, warmSummary.Failed)
			}
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		cleanupCreated()
		return fmt.Errorf("创建事务失败: %w", err)
	}
	var cleanupNeeded bool
	defer func() {
		_ = tx.Rollback(ctx)
		if cleanupNeeded {
			cleanupCreated()
		}
	}()

	var curSubStatus string
	if err := tx.QueryRow(ctx, `SELECT status FROM livery_submissions WHERE id = $1 FOR UPDATE`, subID).Scan(&curSubStatus); err != nil {
		cleanupNeeded = true
		return fmt.Errorf("提交单不存在: %w", err)
	}
	if curSubStatus != "publishing" {
		cleanupNeeded = true
		return nil
	}

	var packID uuid.UUID
	var approvedBundleVer int64
	var existingCoverKey string
	var coverKeyForWarm string
	var oldKeysToDelete []keyBackendPair
	removedPrevKeys := make(map[string]struct{})
	stagedKeySet := make(map[string]struct{}, len(promoted))
	for _, p := range promoted {
		stagedKeySet[p.staged.SlotKey] = struct{}{}
	}

	if targetPackID == nil || actionType == "create_pack" {
		if len(promoted) == 0 {
			cleanupCreated()
			return errors.New("无可上架的涂装文件")
		}
		packID, _ = uuid.NewV7()
		first := promoted[0]
		canonicalMeta, valErr := model.ValidateReadyForSubmit("create_pack", nil, meta, staged)
		if valErr != "" {
			cleanupCreated()
			return errors.New(valErr)
		}
		isOrigPack := canonicalMeta.Category == "fictional" && canonicalMeta.IsOriginal
		if _, err := tx.Exec(ctx, `
			INSERT INTO livery_packs (
				id, category, pack_kind, is_original, era, season_year, gp_id,
				title, description, cover_key, cover_backend, cover_version,
				bundle_version, owner_user_id
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 1, 1, $12)
		`, packID, canonicalMeta.Category, canonicalMeta.PackKind, isOrigPack, canonicalMeta.Era, canonicalMeta.SeasonYear, canonicalMeta.GPID,
			canonicalMeta.Title, canonicalMeta.Description, first.newPreviewKey, first.newBackend, submitterID); err != nil {
			cleanupNeeded = true
			return fmt.Errorf("创建主套装失败: %w", err)
		}
		approvedBundleVer = 1
		existingCoverKey = first.newPreviewKey
		coverKeyForWarm = first.newPreviewKey
	} else {
		packID = *targetPackID
		var existingCategory, existingTitle, existingCoverBackend string
		var existingIsOriginal bool
		var existingOwner uuid.UUID
		if err := tx.QueryRow(ctx, `
			SELECT category, title, owner_user_id, cover_key, cover_backend, is_original
			FROM livery_packs WHERE id = $1 FOR UPDATE
		`, packID).Scan(&existingCategory, &existingTitle, &existingOwner, &existingCoverKey, &existingCoverBackend, &existingIsOriginal); err != nil {
			cleanupNeeded = true
			return fmt.Errorf("目标套装不存在: %w", err)
		}
		coverKeyForWarm = existingCoverKey
		if existingCategory == "fictional" && existingIsOriginal && existingOwner != submitterID {
			cleanupNeeded = true
			return errors.New("无权更新他人原创虚构涂装")
		}

		metaFlagsSnapshotted := false
		var deletedSnaps []model.DeletedSlotSnapshot
		for _, delKey := range meta.DeletedSlotKeys {
			if _, reup := stagedKeySet[delKey]; reup {
				continue
			}
			era, tid, sType, ok := constant.ParseSlotCompositeKey(delKey)
			if !ok {
				continue
			}
			var delPrev, delBlob, delBackend string
			var delPM, delFM int16
			var delDTID, delDTName, delDrvID, delDrvName string
			if qErr := tx.QueryRow(ctx, `
				DELETE FROM livery_items
				WHERE pack_id = $1 AND era = $2 AND team_id = $3 AND slot_type = $4
				RETURNING preview_key, blob_key, storage_backend, paint_metallic, finish_matte,
				          COALESCE(display_team_id, ''), COALESCE(display_team_name, ''),
				          COALESCE(driver_id, ''), COALESCE(driver_name, '')
			`, packID, era, tid, sType).Scan(
				&delPrev, &delBlob, &delBackend, &delPM, &delFM,
				&delDTID, &delDTName, &delDrvID, &delDrvName,
			); qErr == nil {
				deletedSnaps = append(deletedSnaps, model.DeletedSlotSnapshot{
					SlotKey:         delKey,
					Era:             era,
					TeamID:          tid,
					SlotType:        sType,
					PaintMetallic:   delPM,
					FinishMatte:     delFM,
					DisplayTeamID:   delDTID,
					DisplayTeamName: delDTName,
					DriverID:        delDrvID,
					DriverName:      delDrvName,
					PreviewKey:      delPrev,
					StorageBackend:  delBackend,
				})
				// Retain removed 256x256 preview thumbnails so approval history keeps long-press compare;
				// track them separately so cover fallback still triggers when the cover slot is deleted.
				if delPrev != "" {
					removedPrevKeys[delPrev] = struct{}{}
				}
				if delBlob != "" {
					oldKeysToDelete = append(oldKeysToDelete, keyBackendPair{key: delBlob, backend: delBackend})
				}
			}
		}
		if len(deletedSnaps) > 0 {
			meta.DeletedSlotSnapshots = deletedSnaps
			metaFlagsSnapshotted = true
		}

		for i := range meta.FlagOverrides {
			fo := &meta.FlagOverrides[i]
			if _, reup := stagedKeySet[fo.SlotKey]; reup {
				continue
			}
			era, tid, sType, ok := constant.ParseSlotCompositeKey(fo.SlotKey)
			if !ok {
				continue
			}
			var prevPM, prevFM int16
			var prevDTName, prevDrvName string
			if qErr := tx.QueryRow(ctx, `
				SELECT paint_metallic, finish_matte, COALESCE(display_team_name, ''), COALESCE(driver_name, '')
				FROM livery_items
				WHERE pack_id = $1 AND era = $2 AND team_id = $3 AND slot_type = $4
			`, packID, era, tid, sType).Scan(&prevPM, &prevFM, &prevDTName, &prevDrvName); qErr == nil {
				if fo.OldPaintMetallic == nil || fo.OldFinishMatte == nil {
					oldPMCopy, oldFMCopy := prevPM, prevFM
					fo.OldPaintMetallic = &oldPMCopy
					fo.OldFinishMatte = &oldFMCopy
					metaFlagsSnapshotted = true
				}
				if fo.OldDisplayTeamName == nil && fo.DisplayTeamID != "" {
					dtCopy := prevDTName
					fo.OldDisplayTeamName = &dtCopy
					metaFlagsSnapshotted = true
				}
				if fo.OldDriverName == nil && fo.DriverID != "" {
					drvCopy := prevDrvName
					fo.OldDriverName = &drvCopy
					metaFlagsSnapshotted = true
				}
			}
			_, _ = tx.Exec(ctx, `
				UPDATE livery_items
				SET paint_metallic    = $5,
				    finish_matte      = $6,
				    display_team_id   = CASE WHEN $7 <> '' THEN $7 ELSE display_team_id END,
				    display_team_name = CASE WHEN $7 <> '' THEN $8 ELSE display_team_name END,
				    driver_id         = CASE WHEN $9 <> '' THEN $9 ELSE driver_id END,
				    driver_name       = CASE WHEN $9 <> '' THEN $10 ELSE driver_name END,
				    item_version      = item_version + 1,
				    updated_at        = now()
				WHERE pack_id = $1 AND era = $2 AND team_id = $3 AND slot_type = $4
				  AND (paint_metallic <> $5 OR finish_matte <> $6
				       OR ($7 <> '' AND display_team_id <> $7)
				       OR ($9 <> '' AND driver_id <> $9))
			`, packID, era, tid, sType, fo.PaintMetallic, fo.FinishMatte, fo.DisplayTeamID, fo.DisplayTeamName, fo.DriverID, fo.DriverName)
		}
		if meta.OldTitle == nil && meta.Category == "fictional" && meta.Title != "" {
			var prevTitle string
			if qErr := tx.QueryRow(ctx, `SELECT COALESCE(title, '') FROM livery_packs WHERE id = $1`, packID).Scan(&prevTitle); qErr == nil {
				titleCopy := prevTitle
				meta.OldTitle = &titleCopy
				metaFlagsSnapshotted = true
			}
		}
		if meta.OldDescription == nil && (meta.DescriptionProvided || meta.Description != "") {
			var prevDesc string
			if qErr := tx.QueryRow(ctx, `SELECT COALESCE(description, '') FROM livery_packs WHERE id = $1`, packID).Scan(&prevDesc); qErr == nil {
				descCopy := prevDesc
				meta.OldDescription = &descCopy
				metaFlagsSnapshotted = true
			}
		}
		if metaFlagsSnapshotted {
			if updatedMetaRaw, mErr := json.Marshal(meta); mErr == nil {
				_, _ = tx.Exec(ctx, `UPDATE livery_submissions SET meta_json = $2 WHERE id = $1`, subID, updatedMetaRaw)
			}
		}
	}

	stagedIdxByKey := make(map[string]int, len(staged))
	for i := range staged {
		stagedIdxByKey[staged[i].SlotKey] = i
	}
	stagedSnapshotted := false

	for _, p := range promoted {
		var oldPrev, oldBlob, oldBackend string
		var oldPM, oldFM int16
		var oldDTName, oldDrvName string
		existedBefore := false
		if qErr := tx.QueryRow(ctx, `
			SELECT preview_key, blob_key, storage_backend, paint_metallic, finish_matte,
			       COALESCE(display_team_name, ''), COALESCE(driver_name, '')
			FROM livery_items
			WHERE pack_id = $1 AND era = $2 AND team_id = $3 AND slot_type = $4
		`, packID, p.staged.Era, p.staged.TeamID, p.staged.SlotType).Scan(
			&oldPrev, &oldBlob, &oldBackend, &oldPM, &oldFM, &oldDTName, &oldDrvName,
		); qErr == nil {
			existedBefore = true
			// Retain old 256x256 preview thumbnails so approval history keeps long-press compare;
			// only delete the bulky replaced .aliv blob.
			if oldPrev != "" && oldPrev != p.newPreviewKey {
				removedPrevKeys[oldPrev] = struct{}{}
			}
			if oldBlob != "" && oldBlob != p.newBlobKey {
				oldKeysToDelete = append(oldKeysToDelete, keyBackendPair{key: oldBlob, backend: oldBackend})
			}
		}
		if idx, ok := stagedIdxByKey[p.staged.SlotKey]; ok {
			staged[idx].ApprovedPreviewKey = p.newPreviewKey
			staged[idx].ApprovedStorageBackend = p.newBackend
			if targetPackID != nil && actionType != "create_pack" && existedBefore {
				staged[idx].ChangeStatus = "replaced"
				staged[idx].OldPreviewKey = oldPrev
				staged[idx].OldStorageBackend = oldBackend
				pmCopy, fmCopy := oldPM, oldFM
				staged[idx].OldPaintMetallic = &pmCopy
				staged[idx].OldFinishMatte = &fmCopy
				dtCopy, drvCopy := oldDTName, oldDrvName
				staged[idx].OldDisplayTeamName = &dtCopy
				staged[idx].OldDriverName = &drvCopy
			} else {
				staged[idx].ChangeStatus = "added"
				staged[idx].OldPreviewKey = ""
				staged[idx].OldStorageBackend = ""
				staged[idx].OldPaintMetallic = nil
				staged[idx].OldFinishMatte = nil
				staged[idx].OldDisplayTeamName = nil
				staged[idx].OldDriverName = nil
			}
			stagedSnapshotted = true
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO livery_items (
				id, pack_id, era, team_id, slot_type, car_or_driver_id,
				paint_metallic, finish_matte, canonical_name, preview_key, blob_key,
				storage_backend, blob_sha256, blob_size, item_version, author_user_id, sort_order,
				display_team_id, display_team_name, driver_id, driver_name
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
			ON CONFLICT (pack_id, era, team_id, slot_type) DO UPDATE
			SET paint_metallic    = EXCLUDED.paint_metallic,
			    finish_matte      = EXCLUDED.finish_matte,
			    canonical_name    = EXCLUDED.canonical_name,
			    preview_key       = EXCLUDED.preview_key,
			    blob_key          = EXCLUDED.blob_key,
			    storage_backend   = EXCLUDED.storage_backend,
			    blob_sha256       = EXCLUDED.blob_sha256,
			    blob_size         = EXCLUDED.blob_size,
			    item_version      = livery_items.item_version + 1,
			    author_user_id    = EXCLUDED.author_user_id,
			    display_team_id   = EXCLUDED.display_team_id,
			    display_team_name = EXCLUDED.display_team_name,
			    driver_id         = EXCLUDED.driver_id,
			    driver_name       = EXCLUDED.driver_name,
			    updated_at        = now()
		`, p.itemID, packID, p.staged.Era, p.staged.TeamID, p.staged.SlotType, p.staged.CarOrDriverID,
			p.staged.PaintMetallic, p.staged.FinishMatte, p.staged.CanonicalName, p.newPreviewKey, p.newBlobKey,
			p.newBackend, p.staged.BlobSHA256, p.staged.BlobSize, p.newVersion, submitterID, p.staged.SortOrder,
			p.staged.DisplayTeamID, p.staged.DisplayTeamName, p.staged.DriverID, p.staged.DriverName); err != nil {
			cleanupNeeded = true
			return fmt.Errorf("写入涂装槽位失败: %w", err)
		}
	}

	if targetPackID != nil && actionType != "create_pack" {
		var remainingCount int
		_ = tx.QueryRow(ctx, `SELECT COUNT(*) FROM livery_items WHERE pack_id = $1`, packID).Scan(&remainingCount)
		if remainingCount == 0 {
			cleanupNeeded = true
			return errors.New("改后套装至少需保留 1 个涂装槽位")
		}

		coverMissingOrDeleted := existingCoverKey == ""
		if !coverMissingOrDeleted {
			if _, removed := removedPrevKeys[existingCoverKey]; removed {
				coverMissingOrDeleted = true
			}
		}
		var fallbackPrev, fallbackBackend string
		if coverMissingOrDeleted {
			_ = tx.QueryRow(ctx, `
				SELECT preview_key, storage_backend FROM livery_items
				WHERE pack_id = $1
				ORDER BY sort_order ASC, era ASC, team_id ASC, slot_type ASC
				LIMIT 1
			`, packID).Scan(&fallbackPrev, &fallbackBackend)
			if fallbackPrev != "" {
				coverKeyForWarm = fallbackPrev
			}
		}

		descUpdate := meta.DescriptionProvided || meta.Description != ""
		updateNote := ""
		if actionType != "create_pack" {
			updateNote = strings.TrimSpace(meta.ReviewNote)
		}
		if meta.Category == "fictional" {
			computedEra, _ := model.ComputePackEraFromItemsTx(ctx, tx, packID)
			_ = tx.QueryRow(ctx, `
				UPDATE livery_packs
				SET title            = CASE WHEN $2 <> '' THEN $2 ELSE title END,
				    description      = CASE WHEN $3 THEN $4 ELSE description END,
				    era              = $5,
				    cover_key        = CASE WHEN $6 <> '' THEN $6 ELSE cover_key END,
				    cover_backend    = CASE WHEN $6 <> '' AND $7 <> '' THEN $7 ELSE cover_backend END,
				    last_update_note = $8,
				    bundle_version   = bundle_version + 1,
				    updated_at       = now()
				WHERE id = $1
				RETURNING bundle_version
			`, packID, meta.Title, descUpdate, meta.Description, computedEra, fallbackPrev, fallbackBackend, updateNote).Scan(&approvedBundleVer)
		} else {
			_ = tx.QueryRow(ctx, `
				UPDATE livery_packs
				SET description      = CASE WHEN $2 THEN $3 ELSE description END,
				    cover_key        = CASE WHEN $4 <> '' THEN $4 ELSE cover_key END,
				    cover_backend    = CASE WHEN $4 <> '' AND $5 <> '' THEN $5 ELSE cover_backend END,
				    last_update_note = $6,
				    bundle_version   = bundle_version + 1,
				    updated_at       = now()
				WHERE id = $1
				RETURNING bundle_version
			`, packID, descUpdate, meta.Description, fallbackPrev, fallbackBackend, updateNote).Scan(&approvedBundleVer)
		}
	}

	if err := model.RebuildPackSearchTextTx(ctx, tx, packID); err != nil {
		cleanupNeeded = true
		return fmt.Errorf("更新检索引擎文本失败: %w", err)
	}

	if stagedSnapshotted {
		if updatedItemsRaw, iErr := json.Marshal(staged); iErr == nil {
			_, _ = tx.Exec(ctx, `UPDATE livery_submissions SET items_json = $2 WHERE id = $1`, subID, updatedItemsRaw)
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE livery_submissions
		SET target_pack_id = $2,
		    status = 'approved',
		    lock_key = NULL,
		    approved_bundle_version = $5,
		    proof_images_json = '[]'::jsonb,
		    claimed_by = NULL,
		    claim_expires_at = NULL,
		    reviewed_by = $3,
		    review_reason = $4,
		    penalty_kind = 'none',
		    penalty_days = 0,
		    reviewed_at = now(),
		    updated_at = now()
		WHERE id = $1
	`, subID, packID, job.reviewerUserID, job.approveReason, approvedBundleVer); err != nil {
		cleanupNeeded = true
		return fmt.Errorf("更新审核状态失败: %w", err)
	}

	if meta.Category == "real_regular" || meta.Category == "real_special" {
		if syncErr := model.SyncCanonicalRealEraTitlesTx(ctx, tx, meta.Category, meta.SeasonYear, meta.GPName, meta.GPID); syncErr != nil {
			cleanupNeeded = true
			return fmt.Errorf("同步现实涂装时代后缀标题失败: %w", syncErr)
		}
	}

	expiredDraftKeys := expireAffectedDraftsTx(ctx, tx, &packID, meta.Category, meta.SeasonYear, meta.Era, meta.GPID, false)

	_ = model.WriteAppLogTx(ctx, tx, "info", "livery", "approve_livery", job.actorName,
		fmt.Sprintf("审核通过上架涂装：%s (%d 件)", meta.Title, len(promoted)),
		map[string]any{"submission_id": subID.String(), "pack_id": packID.String()})

	if err := tx.Commit(ctx); err != nil {
		cleanupNeeded = true
		return fmt.Errorf("提交审核上架事务失败: %w", err)
	}
	service.ScheduleLiveryAuditNotify(pool)

	var localCleanupTargets, remoteCleanupTargets []keyBackendPair
	classifyCleanup := func(pair keyBackendPair) {
		if pair.key == "" {
			return
		}
		if pair.backend == "" || pair.backend == "garage" {
			localCleanupTargets = append(localCleanupTargets, pair)
		} else {
			remoteCleanupTargets = append(remoteCleanupTargets, pair)
		}
	}
	for _, s := range staged {
		classifyCleanup(keyBackendPair{key: s.PreviewKey, backend: s.StorageBackend})
		classifyCleanup(keyBackendPair{key: s.BlobKey, backend: s.StorageBackend})
	}
	for _, pr := range proofs {
		classifyCleanup(keyBackendPair{key: pr.FullKey, backend: pr.StorageBackend})
		classifyCleanup(keyBackendPair{key: pr.ThumbKey, backend: pr.StorageBackend})
	}
	for _, okPair := range oldKeysToDelete {
		classifyCleanup(okPair)
	}
	for _, expK := range expiredDraftKeys {
		classifyCleanup(keyBackendPair{key: expK, backend: "garage"})
	}

	deleteBatch := func(targets []keyBackendPair) {
		var cleanWg sync.WaitGroup
		sem := make(chan struct{}, min(12, len(targets)))
		for _, tgt := range targets {
			cleanWg.Add(1)
			go func(item keyBackendPair) {
				defer cleanWg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, item.key, item.backend)
			}(tgt)
		}
		cleanWg.Wait()
	}
	if len(localCleanupTargets) > 0 {
		deleteBatch(localCleanupTargets)
	}
	if len(remoteCleanupTargets) > 0 {
		go deleteBatch(remoteCleanupTargets)
	}

	if warmedViaGate {
		if len(warmSummary.RecoverableTargets) > 0 {
			service.EnqueueLiveryPublishWarmupTargets(pool, warmSummary.RecoverableTargets)
		}
	} else {
		var r2WarmKeys []string
		for _, p := range promoted {
			if p.newBackend == service.LiveryStorageModeR2 {
				r2WarmKeys = append(r2WarmKeys, p.newPreviewKey, p.newBlobKey)
			}
		}
		if len(r2WarmKeys) > 0 {
			service.EnqueueLiveryPublishWarmupWithCover(pool, coverKeyForWarm, r2WarmKeys)
		}
	}
	if isR2Mode && garage != nil {
		go func() {
			pCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			_ = service.PruneGarageHotMirrorIfNeeded(pCtx, pool, garage, service.DefaultMaxHotGarageMirrorBytes)
		}()
	}
	return nil
}

type packMetadataForWithdraw struct {
	ID          uuid.UUID
	Category    string
	PackKind    string
	IsOriginal  bool
	Era         *int16
	SeasonYear  *int16
	GPID        *int
	GPName      string
	GPSlug      string
	Title       string
	Description string
	CoverKey    string
	OwnerUserID uuid.UUID
}

type stagedKeyCleanupPair struct {
	key     string
	backend string
}

// snapshotPackToDraftStaging copies all live pack items into new staging objects for a draft.
func snapshotPackToDraftStaging(
	ctx context.Context,
	pool *pgxpool.Pool,
	garage *service.GarageConfig,
	pack packMetadataForWithdraw,
	liveItems []livePackItemSnapshot,
	skipProof bool,
) (uuid.UUID, model.SubmissionMeta, []model.StagedSubmissionItem, []stagedKeyCleanupPair, error) {
	newDraftID, _ := uuid.NewV7()
	meta := model.SubmissionMeta{
		Category:             pack.Category,
		PackKind:             pack.PackKind,
		Era:                  pack.Era,
		SeasonYear:           pack.SeasonYear,
		GPID:                 pack.GPID,
		GPName:               pack.GPName,
		GPSlug:               pack.GPSlug,
		Title:                pack.Title,
		Description:          pack.Description,
		DescriptionProvided:  strings.TrimSpace(pack.Description) != "",
		IsOriginal:           pack.Category == "fictional" && pack.IsOriginal,
		SkipProofRequirement: skipProof,
	}
	staged := make([]model.StagedSubmissionItem, len(liveItems))
	var createdMu sync.Mutex
	var created []stagedKeyCleanupPair
	recordCreated := func(key, backend string) {
		createdMu.Lock()
		created = append(created, stagedKeyCleanupPair{key: key, backend: backend})
		createdMu.Unlock()
	}
	cleanupCreated := func() {
		createdMu.Lock()
		list := append([]stagedKeyCleanupPair(nil), created...)
		createdMu.Unlock()
		for _, p := range list {
			service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, p.key, p.backend)
		}
	}

	copyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var errMu sync.Mutex
	var firstErr error
	setErr := func(e error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
			cancel()
		}
		errMu.Unlock()
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, min(8, max(1, len(liveItems))))
	for idx, li := range liveItems {
		wg.Add(1)
		go func(i int, item livePackItemSnapshot) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-copyCtx.Done():
				return
			}
			var prevBytes, blobBytes []byte
			var pErr, bErr error
			var rWg sync.WaitGroup
			rWg.Add(2)
			go func() {
				defer rWg.Done()
				prevBytes, _, pErr = service.GetLiveryObjectBytes(copyCtx, pool, garage, item.PreviewKey, item.StorageBackend)
			}()
			go func() {
				defer rWg.Done()
				blobBytes, _, bErr = service.GetLiveryObjectBytes(copyCtx, pool, garage, item.BlobKey, item.StorageBackend)
			}()
			rWg.Wait()
			if pErr != nil {
				setErr(fmt.Errorf("读取涂装预览图失败: %w", pErr))
				return
			}
			if bErr != nil {
				setErr(fmt.Errorf("读取涂装密文失败: %w", bErr))
				return
			}

			nonceID, _ := uuid.NewV7()
			slug := fmt.Sprintf("%d_%d_%s_%s", item.Era, item.TeamID, item.SlotType, nonceID.String())
			stPrevKey := fmt.Sprintf("liveries/staging/%s/%s.jpg", newDraftID.String(), slug)
			stBlobKey := fmt.Sprintf("liveries/staging/%s/%s.aliv", newDraftID.String(), slug)

			var pBack, bBack string
			var puErr, buErr error
			var wWg sync.WaitGroup
			wWg.Add(2)
			go func() {
				defer wWg.Done()
				pBack, puErr = service.PutLiveryStagingObject(copyCtx, pool, garage, stPrevKey, prevBytes, "image/jpeg")
				if puErr == nil {
					recordCreated(stPrevKey, pBack)
				}
			}()
			go func() {
				defer wWg.Done()
				bBack, buErr = service.PutLiveryStagingObject(copyCtx, pool, garage, stBlobKey, blobBytes, "application/octet-stream")
				if buErr == nil {
					recordCreated(stBlobKey, bBack)
				}
			}()
			wWg.Wait()
			if puErr != nil {
				setErr(puErr)
				return
			}
			if buErr != nil {
				setErr(buErr)
				return
			}

			staged[i] = model.StagedSubmissionItem{
				SlotKey:        item.SlotKey,
				Era:            item.Era,
				TeamID:         item.TeamID,
				SlotType:       item.SlotType,
				CarOrDriverID:  item.CarOrDriverID,
				PaintMetallic:  item.PaintMetallic,
				FinishMatte:    item.FinishMatte,
				CanonicalName:  item.CanonicalName,
				PreviewKey:     stPrevKey,
				BlobKey:        stBlobKey,
				StorageBackend: pBack,
				BlobSHA256:     item.BlobSHA256,
				BlobSize:       item.BlobSize,
				SortOrder:      i,
			}
		}(idx, li)
	}
	wg.Wait()
	if firstErr != nil {
		cleanupCreated()
		return uuid.Nil, meta, nil, nil, firstErr
	}
	model.SortStagedItems(staged)
	return newDraftID, meta, staged, created, nil
}

// MobileLiveryAuthorWithdrawPack handles POST /v1/liveries/packs/:id/withdraw.
// 原创虚构涂装作者从市场撤回下架：可选择彻底删除或保存完整副本至自己的草稿（免重传原创证明）。
func MobileLiveryAuthorWithdrawPack(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		packID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的涂装包 ID")
			return
		}
		var req struct {
			SaveToDraft bool `json:"save_to_draft"`
		}
		if c.Request.Body != nil {
			if rawBody, rErr := io.ReadAll(io.LimitReader(c.Request.Body, 64*1024)); rErr == nil && len(bytesTrimSpace(rawBody)) > 0 {
				if err := json.Unmarshal(rawBody, &req); err != nil {
					common.MobileError(c, http.StatusBadRequest, "请求参数无效")
					return
				}
			}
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
		if pack.Category != "fictional" || !pack.IsOriginal || pack.OwnerUserID != uid {
			common.MobileError(c, http.StatusForbidden, "仅原创虚构涂装原作者可撤回下架")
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

		liveItems, err := loadLivePackItems(ctx, pool, packID)
		if err != nil {
			common.MobileError(c, http.StatusInternalServerError, "读取涂装槽位失败")
			return
		}

		var draftID uuid.UUID
		var draftMeta model.SubmissionMeta
		var draftStaged []model.StagedSubmissionItem
		var draftStagingKeys []stagedKeyCleanupPair
		if req.SaveToDraft && len(liveItems) > 0 {
			draftID, draftMeta, draftStaged, draftStagingKeys, err = snapshotPackToDraftStaging(ctx, pool, garage, pack, liveItems, true)
			if err != nil {
				common.MobileError(c, http.StatusBadGateway, "保存到草稿失败: "+err.Error())
				return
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
		defer func() {
			_ = tx.Rollback(ctx)
		}()

		var lockedTitle, lockedCoverKey, lockedCoverBackend string
		if err := tx.QueryRow(ctx, `
			SELECT title, cover_key, cover_backend FROM livery_packs WHERE id = $1 FOR UPDATE
		`, packID).Scan(&lockedTitle, &lockedCoverKey, &lockedCoverBackend); err != nil {
			_ = tx.Rollback(ctx)
			cleanupDraftStaging()
			common.MobileError(c, http.StatusNotFound, "涂装不存在或已下架")
			return
		}

		var busyInTx bool
		_ = tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM livery_submissions
				WHERE target_pack_id = $1 AND status IN ('claimed', 'publishing')
			)
		`, packID).Scan(&busyInTx)
		if busyInTx {
			_ = tx.Rollback(ctx)
			cleanupDraftStaging()
			common.MobileError(c, http.StatusConflict, "该涂装有更新正在审核或上架同步中，请稍后重试")
			return
		}

		var prodKeysToDelete []stagedKeyCleanupPair
		if lockedCoverKey != "" {
			prodKeysToDelete = append(prodKeysToDelete, stagedKeyCleanupPair{key: lockedCoverKey, backend: lockedCoverBackend})
		}
		iRows, _ := tx.Query(ctx, `SELECT preview_key, blob_key, storage_backend FROM livery_items WHERE pack_id = $1`, packID)
		if iRows != nil {
			for iRows.Next() {
				var pk, bk, sb string
				if iRows.Scan(&pk, &bk, &sb) == nil {
					if pk != "" {
						prodKeysToDelete = append(prodKeysToDelete, stagedKeyCleanupPair{key: pk, backend: sb})
					}
					if bk != "" {
						prodKeysToDelete = append(prodKeysToDelete, stagedKeyCleanupPair{key: bk, backend: sb})
					}
				}
			}
			iRows.Close()
		}

		for _, expK := range expireAffectedDraftsTx(ctx, tx, &packID, "", nil, nil, nil, true) {
			prodKeysToDelete = append(prodKeysToDelete, stagedKeyCleanupPair{key: expK, backend: "garage"})
		}

		_, _ = tx.Exec(ctx, `
			UPDATE livery_submissions
			SET status = 'withdrawn',
			    review_reason = '作者已主动撤回下架',
			    updated_at = now()
			WHERE target_pack_id = $1 AND status = 'approved'
		`, packID)

		if _, err := tx.Exec(ctx, `DELETE FROM livery_packs WHERE id = $1`, packID); err != nil {
			_ = tx.Rollback(ctx)
			cleanupDraftStaging()
			common.MobileError(c, http.StatusInternalServerError, "下架涂装失败")
			return
		}

		if draftID != uuid.Nil {
			metaRaw, _ := json.Marshal(draftMeta)
			itemsRaw, _ := json.Marshal(draftStaged)
			if _, err := tx.Exec(ctx, `
				INSERT INTO livery_submissions (
					id, submitter_id, action_type, target_pack_id, base_bundle_version,
					status, meta_json, items_json, proof_images_json
				) VALUES ($1, $2, 'create_pack', NULL, NULL, 'draft', $3, $4, '[]'::jsonb)
			`, draftID, uid, metaRaw, itemsRaw); err != nil {
				_ = tx.Rollback(ctx)
				cleanupDraftStaging()
				common.MobileError(c, http.StatusInternalServerError, "保存撤回草稿记录失败")
				return
			}
		}

		_ = model.WriteAppLogTx(ctx, tx, "info", "livery", "author_withdraw_pack", st.Username,
			fmt.Sprintf("作者主动撤回下架原创涂装[%s]（存草稿=%v）", lockedTitle, draftID != uuid.Nil),
			map[string]any{"pack_id": packID.String(), "save_to_draft": draftID != uuid.Nil})

		if err := tx.Commit(ctx); err != nil {
			_ = tx.Rollback(ctx)
			cleanupDraftStaging()
			common.MobileError(c, http.StatusInternalServerError, "提交撤回下架失败")
			return
		}

		go func() {
			for _, k := range prodKeysToDelete {
				service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, k.key, k.backend)
			}
		}()

		resp := gin.H{"withdrawn": true}
		if draftID != uuid.Nil {
			resp["draft_submission_id"] = draftID.String()
		}
		c.JSON(http.StatusOK, resp)
	}
}
