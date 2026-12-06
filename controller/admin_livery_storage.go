package controller

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ApiAdminSettingsLiveryStorageGet handles GET /api/paddock/settings/livery-storage.
func ApiAdminSettingsLiveryStorageGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		cfg, err := service.LoadLiveryStorageConfig(ctx, pool)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取涂装 R2 存储配置失败")
			return
		}
		stats, _ := service.QueryLiveryR2Stats(ctx, pool)
		quotaCfg := service.LoadLiveryQuotaConfig(ctx, pool)
		common.ApiSuccess(c, gin.H{
			"livery_storage_mode":             cfg.Mode,
			"livery_r2_endpoint":              cfg.RawR2Endpoint,
			"livery_r2_bucket":                cfg.RawR2Bucket,
			"livery_r2_key_id":                cfg.RawR2KeyID,
			"livery_r2_key_secret_set":        cfg.RawR2KeySet,
			"livery_r2_use_proxy":             cfg.R2UseProxy,
			"r2_configured":                   cfg.R2 != nil,
			"livery_public_base":              cfg.PublicBase,
			"livery_blob_public_base":         cfg.BlobPublicBase,
			"effective_preview_base":          cfg.EffectivePreviewBase(),
			"effective_blob_base":             cfg.EffectiveBlobBase(),
			"livery_cdn_auth_type":            string(cfg.CDNAuth.Type),
			"livery_cdn_auth_key_set":         cfg.CDNAuth.SecretKey != "",
			"livery_cdn_auth_param":           cfg.CDNAuth.ParamName,
			"livery_cdn_auth_ttl":             cfg.CDNAuth.EffectiveTTL(),
			"livery_cdn_auto_warm":            cfg.CDNAutoWarm,
			"livery_monthly_base_quota_mb":    quotaCfg.BaseQuotaMB,
			"livery_contrib_bonus_mb":         quotaCfg.ContribBonusMB,
			"livery_sponsor_bonus_mb_per_yuan": quotaCfg.SponsorBonusMBPerYuan,
			"stats":                           stats,
		})
	}
}

// ApiAdminSettingsLiveryStorageUpdate handles PUT /api/paddock/settings/livery-storage.
func ApiAdminSettingsLiveryStorageUpdate(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Mode               string `json:"livery_storage_mode"`
			Endpoint           string `json:"livery_r2_endpoint"`
			Bucket             string `json:"livery_r2_bucket"`
			KeyID              string `json:"livery_r2_key_id"`
			KeySecret          string `json:"livery_r2_key_secret"`
			ClearR2KeySecret   bool   `json:"clear_r2_key_secret"`
			UseProxy           bool   `json:"livery_r2_use_proxy"`
			PublicBase         string `json:"livery_public_base"`
			BlobPublicBase     string `json:"livery_blob_public_base"`
			CDNAuthType        string `json:"livery_cdn_auth_type"`
			CDNAuthKey         string `json:"livery_cdn_auth_key"`
			ClearCDNAuthKey    bool   `json:"clear_cdn_auth_key"`
			CDNAuthParam          string `json:"livery_cdn_auth_param"`
			CDNAuthTTL            int64  `json:"livery_cdn_auth_ttl"`
			CDNAutoWarm           *bool  `json:"livery_cdn_auto_warm"`
			MonthlyBaseQuotaMB    *int64 `json:"livery_monthly_base_quota_mb"`
			ContribBonusMB        *int64 `json:"livery_contrib_bonus_mb"`
			SponsorBonusMBPerYuan *int64 `json:"livery_sponsor_bonus_mb_per_yuan"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.ApiError(c, http.StatusBadRequest, "参数无效")
			return
		}

		ctx := c.Request.Context()
		existing, err := model.GetConfigs(ctx, pool, []string{"livery_r2_key_secret", "livery_cdn_auth_key"})
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取原配置失败")
			return
		}

		mode := service.NormalizeLiveryStorageMode(req.Mode)
		ep := service.NormalizeR2Endpoint(req.Endpoint)
		bucket := strings.TrimSpace(req.Bucket)
		keyID := strings.TrimSpace(req.KeyID)
		keySecret := strings.TrimSpace(req.KeySecret)
		if req.ClearR2KeySecret {
			keySecret = ""
		} else if keySecret == "" {
			keySecret = strings.TrimSpace(existing["livery_r2_key_secret"])
		}

		authType := service.NormalizeCDNAuthType(req.CDNAuthType)
		authKey := strings.TrimSpace(req.CDNAuthKey)
		if req.ClearCDNAuthKey {
			authKey = ""
		} else if authKey == "" {
			authKey = strings.TrimSpace(existing["livery_cdn_auth_key"])
		}

		ttl := req.CDNAuthTTL
		if ttl <= 0 {
			ttl = service.DefaultCDNAuthTTLSeconds
		}
		if ttl < 30 || ttl > 86400 {
			common.ApiError(c, http.StatusBadRequest, "CDN 鉴权 TTL 需在 30 ~ 86400 秒之间")
			return
		}

		if mode == service.LiveryStorageModeR2 {
			if ep == "" || bucket == "" || keyID == "" || keySecret == "" {
				common.ApiError(c, http.StatusBadRequest, "开启 R2 模式前，请完整填写 R2 Endpoint / Bucket / KeyID / KeySecret")
				return
			}
		}
		if authType != service.CDNAuthNone && authKey == "" {
			common.ApiError(c, http.StatusBadRequest, "已选择 Type-A URL 鉴权模式，请填写鉴权密钥或切回不启用")
			return
		}

		publicBase := service.NormalizePublicBaseURL(req.PublicBase)
		blobBase := service.NormalizePublicBaseURL(req.BlobPublicBase)

		pairs := map[string]string{
			"livery_storage_mode":     mode,
			"livery_r2_endpoint":      ep,
			"livery_r2_bucket":        bucket,
			"livery_r2_key_id":        keyID,
			"livery_r2_use_proxy":     boolToConfigFlag(req.UseProxy),
			"livery_public_base":      publicBase,
			"livery_blob_public_base": blobBase,
			"livery_cdn_auth_type":    string(authType),
			"livery_cdn_auth_param":   strings.TrimSpace(req.CDNAuthParam),
			"livery_cdn_auth_ttl":     strconv.FormatInt(ttl, 10),
		}
		if req.CDNAutoWarm != nil {
			pairs["livery_cdn_auto_warm"] = boolToConfigFlag(*req.CDNAutoWarm)
		}
		if req.MonthlyBaseQuotaMB != nil {
			if *req.MonthlyBaseQuotaMB < 1 || *req.MonthlyBaseQuotaMB > 102400 {
				common.ApiError(c, http.StatusBadRequest, "每月基础下载流量需在 1 ~ 102400 MB 之间")
				return
			}
			pairs["livery_monthly_base_quota_mb"] = strconv.FormatInt(*req.MonthlyBaseQuotaMB, 10)
		}
		if req.ContribBonusMB != nil {
			if *req.ContribBonusMB < 0 || *req.ContribBonusMB > 10240 {
				common.ApiError(c, http.StatusBadRequest, "每次贡献涂装提额需在 0 ~ 10240 MB 之间")
				return
			}
			pairs["livery_contrib_bonus_mb"] = strconv.FormatInt(*req.ContribBonusMB, 10)
		}
		if req.SponsorBonusMBPerYuan != nil {
			if *req.SponsorBonusMBPerYuan < 0 || *req.SponsorBonusMBPerYuan > 10240 {
				common.ApiError(c, http.StatusBadRequest, "每赞助 1 元提额需在 0 ~ 10240 MB 之间")
				return
			}
			pairs["livery_sponsor_bonus_mb_per_yuan"] = strconv.FormatInt(*req.SponsorBonusMBPerYuan, 10)
		}
		if req.ClearR2KeySecret {
			pairs["livery_r2_key_secret"] = ""
		} else if strings.TrimSpace(req.KeySecret) != "" {
			pairs["livery_r2_key_secret"] = strings.TrimSpace(req.KeySecret)
		}
		if req.ClearCDNAuthKey {
			pairs["livery_cdn_auth_key"] = ""
		} else if strings.TrimSpace(req.CDNAuthKey) != "" {
			pairs["livery_cdn_auth_key"] = strings.TrimSpace(req.CDNAuthKey)
		}

		if err := model.SetConfigsTx(ctx, pool, pairs); err != nil {
			common.ApiError(c, http.StatusInternalServerError, "保存涂装 R2 配置失败")
			return
		}
		model.WriteAppLog(pool, "info", "admin", "save_livery_storage_config", currentAdminUsername(c),
			"保存涂装 R2 存储与 CDN 热切配置", map[string]any{
				"mode":             mode,
				"bucket":           bucket,
				"endpoint":         ep,
				"use_proxy":        req.UseProxy,
				"public_base":      publicBase,
				"blob_public_base": blobBase,
				"cdn_auth_type":    string(authType),
			})
		common.ApiSuccessMessage(c, "涂装存储与 CDN 配置已保存", nil)
	}
}

func boolToConfigFlag(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// ApiAdminLiveryStorageTest handles POST /api/paddock/livery-storage/test.
func ApiAdminLiveryStorageTest(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
		defer cancel()

		cfg, err := service.LoadLiveryStorageConfig(ctx, pool)
		if err != nil {
			common.ApiError(c, http.StatusInternalServerError, "读取涂装存储配置失败")
			return
		}
		report, err := service.RunR2FullSelfTest(ctx, cfg)
		if err != nil {
			common.ApiError(c, http.StatusBadRequest, err.Error())
			return
		}
		common.ApiSuccessMessage(c, report.Summary, report)
	}
}

// ApiAdminLiveryR2MigrateStart handles POST /api/paddock/livery-storage/migrate.
func ApiAdminLiveryR2MigrateStart(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := service.LiveryR2Migrator.Start(pool, garage); err != nil {
			common.ApiError(c, http.StatusBadRequest, err.Error())
			return
		}
		model.WriteAppLog(pool, "info", "admin", "livery_r2_migrate_start", currentAdminUsername(c),
			"启动存量涂装迁移至 Cloudflare R2", map[string]any{})
		common.ApiSuccessMessage(c, "已启动存量涂装 R2 迁移任务", nil)
	}
}

// ApiAdminLiveryR2MigrateStatus handles GET /api/paddock/livery-storage/migrate/status.
func ApiAdminLiveryR2MigrateStatus() gin.HandlerFunc {
	return func(c *gin.Context) {
		common.ApiSuccess(c, service.LiveryR2Migrator.Status())
	}
}

// ApiAdminLiveryGarageCleanupStart handles POST /api/paddock/livery-storage/cleanup-garage.
func ApiAdminLiveryGarageCleanupStart(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := service.LiveryGarageCleaner.Start(pool, garage); err != nil {
			common.ApiError(c, http.StatusBadRequest, err.Error())
			return
		}
		model.WriteAppLog(pool, "warn", "admin", "livery_garage_cleanup_start", currentAdminUsername(c),
			"启动已迁移 R2 涂装的本地 Garage 副本释放任务", map[string]any{})
		common.ApiSuccessMessage(c, "已启动 Garage 旧副本核验与释放任务", nil)
	}
}

// ApiAdminLiveryGarageCleanupStatus handles GET /api/paddock/livery-storage/cleanup-garage/status.
func ApiAdminLiveryGarageCleanupStatus() gin.HandlerFunc {
	return func(c *gin.Context) {
		common.ApiSuccess(c, service.LiveryGarageCleaner.Status())
	}
}

// ApiAdminLiveryCDNWarmupStart handles POST /api/paddock/livery-storage/warmup.
func ApiAdminLiveryCDNWarmupStart(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := service.LiveryCDNWarmup.Start(pool); err != nil {
			common.ApiError(c, http.StatusBadRequest, err.Error())
			return
		}
		model.WriteAppLog(pool, "info", "admin", "livery_cdn_warmup_start", currentAdminUsername(c),
			"启动涂装 CDN 全国多边缘节点主动预热任务", map[string]any{})
		common.ApiSuccessMessage(c, "已启动全网多节点主动预热任务", nil)
	}
}

// ApiAdminLiveryCDNWarmupStatus handles GET /api/paddock/livery-storage/warmup/status.
func ApiAdminLiveryCDNWarmupStatus() gin.HandlerFunc {
	return func(c *gin.Context) {
		common.ApiSuccess(c, service.LiveryCDNWarmup.Status())
	}
}
