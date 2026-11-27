package controller

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/middleware"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MobileMeAvatarGet handles GET /v1/me/avatar.
func MobileMeAvatarGet(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid := middleware.MustMobileUID(c)
		ctx := c.Request.Context()

		var avatarKey *string
		var avatarVer int64
		err := pool.QueryRow(ctx, `SELECT avatar_key, avatar_version FROM users WHERE id = $1`, uid).Scan(&avatarKey, &avatarVer)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		url := service.AvatarPublicURL(ctx, pool, uid, avatarKey, avatarVer)
		c.JSON(http.StatusOK, gin.H{
			"uploaded": avatarKey != nil && *avatarKey != "",
			"url":      url,
		})
	}
}

// MobileMeAvatarUpload handles POST /v1/me/avatar.
func MobileMeAvatarUpload(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid := middleware.MustMobileUID(c)
		ctx := c.Request.Context()

		// Check 30-day cooldown BEFORE reading full payload or hitting S3/OSS.
		var username string
		var avatarUpdatedAt *time.Time
		if err := pool.QueryRow(ctx, `SELECT username, avatar_updated_at FROM users WHERE id = $1`, uid).Scan(&username, &avatarUpdatedAt); err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		if rem := common.CooldownRemaining(avatarUpdatedAt, constant.AccountCooldown, time.Now()); rem > 0 {
			common.MobileError(c, http.StatusTooManyRequests, common.FormatCooldownMessage("更换头像", rem))
			return
		}

		ct := strings.ToLower(strings.TrimSpace(strings.Split(c.GetHeader("Content-Type"), ";")[0]))
		if ct != "image/jpeg" && ct != "image/jpg" && ct != "image/png" {
			common.MobileError(c, http.StatusBadRequest, "仅支持 JPEG 或 PNG 格式图片")
			return
		}

		raw, err := io.ReadAll(io.LimitReader(c.Request.Body, constant.MaxAvatarBytes+1))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "读取图片失败")
			return
		}
		if len(raw) == 0 {
			common.MobileError(c, http.StatusBadRequest, "图片不能为空")
			return
		}
		if len(raw) > constant.MaxAvatarBytes {
			common.MobileError(c, http.StatusRequestEntityTooLarge, "图片大小不能超过 2MB")
			return
		}

		jpgBytes, err := service.TranscodeAvatarToJPEG(raw)
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, err.Error())
			return
		}

		ver := time.Now().UnixMilli()
		key := fmt.Sprintf("avatars/%s/%d.jpg", uid.String(), ver)

		ossCfg, migrated, _ := service.LoadOSSConfig(ctx, pool)
		uploaded := false
		if ossCfg != nil && migrated {
			if err := ossCfg.PutObject(ctx, key, jpgBytes, "image/jpeg"); err != nil {
				common.SysError("avatar", "OSS upload failed: %v", err)
				common.MobileError(c, http.StatusBadGateway, "上传头像到 OSS 失败")
				return
			}
			uploaded = true
			// Best-effort backup archive to Garage when available.
			if garage != nil {
				_ = garage.PutObject(ctx, key, jpgBytes, "image/jpeg")
			}
		} else if garage != nil {
			if err := garage.PutObject(ctx, key, jpgBytes, "image/jpeg"); err != nil {
				common.SysError("avatar", "Garage upload failed: %v", err)
				common.MobileError(c, http.StatusBadGateway, "上传头像到对象存储失败")
				return
			}
			uploaded = true
		}

		if !uploaded {
			common.MobileError(c, http.StatusServiceUnavailable, "头像存储服务未配置")
			return
		}

		if _, err := pool.Exec(ctx, `
			UPDATE users
			SET avatar_key = $2, avatar_version = $3, avatar_updated_at = now()
			WHERE id = $1
		`, uid, key, ver); err != nil {
			common.MobileError(c, http.StatusInternalServerError, "更新用户头像记录失败")
			return
		}

		model.WriteAppLog(pool, "info", "account", "avatar_update", username, "更换头像", map[string]any{
			"user_id": uid.String(),
			"bytes":   len(jpgBytes),
			"oss":     ossCfg != nil && migrated,
		})

		url := service.AvatarPublicURL(ctx, pool, uid, &key, ver)
		c.JSON(http.StatusOK, gin.H{
			"uploaded": true,
			"url":      url,
		})
	}
}

// MobileAvatarGet handles GET /v1/avatar/:user_id (302 to OSS when migrated, else 200 Garage proxy).
func MobileAvatarGet(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, err := uuid.Parse(c.Param("user_id"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		ctx := c.Request.Context()

		var avatarKey *string
		var avatarVer int64
		if err := pool.QueryRow(ctx, `SELECT avatar_key, avatar_version FROM users WHERE id = $1`, uid).Scan(&avatarKey, &avatarVer); err != nil || avatarKey == nil || *avatarKey == "" {
			c.Status(http.StatusNotFound)
			return
		}

		c.Header("Cache-Control", "public, max-age=604800, immutable")
		ossCfg, migrated, _ := service.LoadOSSConfig(ctx, pool)
		if ossCfg != nil && migrated {
			target := model.AvatarURL(uid, avatarKey, avatarVer, ossCfg.EffectivePublicBase())
			c.Redirect(http.StatusFound, target)
			return
		}

		if garage == nil {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		data, ct, err := garage.GetObject(ctx, *avatarKey)
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		if ct == "" {
			ct = "image/jpeg"
		}
		c.Data(http.StatusOK, ct, data)
	}
}
