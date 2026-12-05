package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PutLiveryObject writes preview JPEG or .aliv container bytes using the same dual-storage strategy as doc assets.
func PutLiveryObject(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key string, body []byte, contentType string) (backend string, err error) {
	ossCfg, migrated, _ := LoadOSSConfig(ctx, pool)
	if ossCfg != nil && migrated {
		if err := ossCfg.PutObject(ctx, key, body, contentType); err != nil {
			return "", fmt.Errorf("上传 OSS 失败: %w", err)
		}
		if garage != nil {
			_ = garage.PutObject(ctx, key, body, contentType)
		}
		return "oss", nil
	}
	if garage != nil {
		if err := garage.PutObject(ctx, key, body, contentType); err != nil {
			return "", fmt.Errorf("上传 Garage 对象存储失败: %w", err)
		}
		return "garage", nil
	}
	return "", fmt.Errorf("对象存储未配置")
}

// GetLiveryObjectBytes reads an object from the designated backend (falling back cleanly across OSS / Garage).
func GetLiveryObjectBytes(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key string, preferBackend string) ([]byte, string, error) {
	ossCfg, migrated, _ := LoadOSSConfig(ctx, pool)
	tryOSS := func() ([]byte, string, error) {
		if ossCfg != nil && migrated {
			return ossCfg.GetObject(ctx, key)
		}
		return nil, "", os.ErrNotExist
	}
	tryGarage := func() ([]byte, string, error) {
		if garage != nil {
			return garage.GetObject(ctx, key)
		}
		return nil, "", os.ErrNotExist
	}

	if preferBackend == "oss" {
		if b, ct, err := tryOSS(); err == nil {
			return b, ct, nil
		}
		return tryGarage()
	}
	if b, ct, err := tryGarage(); err == nil {
		return b, ct, nil
	}
	return tryOSS()
}

// DeleteLiveryObject best-effort removes an object from OSS and/or Garage.
func DeleteLiveryObject(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key string) {
	if strings.TrimSpace(key) == "" {
		return
	}
	ossCfg, _, _ := LoadOSSConfig(ctx, pool)
	if ossCfg != nil {
		_ = ossCfg.DeleteObject(ctx, key)
	}
	if garage != nil {
		_ = garage.DeleteObject(ctx, key)
	}
}

// StreamLiveryObject serves a stored object (302 to OSS public URL when configured for immutable blobs/previews, else Garage proxy).
func StreamLiveryObject(c *gin.Context, ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key, backend, fallbackCT, cacheControl string, allowRedirect bool) {
	cleanKey := strings.TrimLeft(strings.TrimSpace(key), "/")
	if cleanKey == "" || strings.Contains(cleanKey, "..") {
		c.Status(http.StatusNotFound)
		return
	}
	if allowRedirect {
		ossCfg, migrated, _ := LoadOSSConfig(ctx, pool)
		if ossCfg != nil && migrated && backend == "oss" {
			if cacheControl != "" {
				c.Header("Cache-Control", cacheControl)
			}
			c.Redirect(http.StatusFound, ossCfg.EffectivePublicBase()+"/"+EncodeObjectPath(cleanKey))
			return
		}
	}
	sum := sha256.Sum256([]byte(cleanKey))
	etag := `"` + hex.EncodeToString(sum[:12]) + `"`
	if inm := strings.TrimSpace(c.GetHeader("If-None-Match")); inm != "" && (inm == etag || strings.TrimPrefix(inm, "W/") == etag) {
		if cacheControl != "" {
			c.Header("Cache-Control", cacheControl)
		}
		c.Header("ETag", etag)
		c.Status(http.StatusNotModified)
		return
	}
	if garage != nil {
		reader, remoteCT, contentLength, err := garage.OpenObjectStream(ctx, cleanKey)
		if err == nil {
			defer reader.Close()
			ct := remoteCT
			if ct == "" {
				ct = fallbackCT
			}
			extra := map[string]string{
				"X-Content-Type-Options": "nosniff",
				"ETag":                   etag,
			}
			if cacheControl != "" {
				extra["Cache-Control"] = cacheControl
			}
			c.DataFromReader(http.StatusOK, contentLength, ct, reader, extra)
			return
		}
		if err != nil && err != io.EOF {
			// Fallback to OSS buffered GET when Garage does not carry the object.
			if ossCfg, migrated, _ := LoadOSSConfig(ctx, pool); ossCfg != nil && migrated {
				if data, ct, gErr := ossCfg.GetObject(ctx, cleanKey); gErr == nil {
					if ct == "" {
						ct = fallbackCT
					}
					if cacheControl != "" {
						c.Header("Cache-Control", cacheControl)
					}
					c.Header("ETag", etag)
					c.Data(http.StatusOK, ct, data)
					return
				}
			}
		}
	} else {
		if ossCfg, migrated, _ := LoadOSSConfig(ctx, pool); ossCfg != nil && migrated {
			if data, ct, gErr := ossCfg.GetObject(ctx, cleanKey); gErr == nil {
				if ct == "" {
					ct = fallbackCT
				}
				if cacheControl != "" {
					c.Header("Cache-Control", cacheControl)
				}
				c.Header("ETag", etag)
				c.Data(http.StatusOK, ct, data)
				return
			}
		}
	}
	c.Status(http.StatusNotFound)
}

// LiveryPreviewURL resolves the external path or OSS URL for a published 256x256 preview image.
func LiveryPreviewURL(ctx context.Context, pool *pgxpool.Pool, key, backend string) string {
	clean := strings.TrimLeft(strings.TrimSpace(key), "/")
	if clean == "" {
		return ""
	}
	ossCfg, migrated, _ := LoadOSSConfig(ctx, pool)
	if ossCfg != nil && migrated && backend == "oss" {
		return ossCfg.EffectivePublicBase() + "/" + EncodeObjectPath(clean)
	}
	return "/api/public/liveries/previews/" + EncodeObjectPath(clean)
}
