package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

func isLiveryStagingKey(key string) bool {
	return strings.HasPrefix(strings.TrimLeft(strings.TrimSpace(key), "/"), "liveries/staging/")
}

func isLiveryBlobKey(key string) bool {
	return strings.HasPrefix(strings.TrimLeft(strings.TrimSpace(key), "/"), "liveries/blobs/")
}

// PutLiveryStagingObject stores mutable draft previews, staged blobs, and review proofs.
// When R2 mode is active, staging artifacts stay in local Garage to avoid cross-border churn
// and keep unapproved drafts out of the public R2 bucket until moderation passes.
func PutLiveryStagingObject(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key string, body []byte, contentType string) (backend string, err error) {
	liveryCfg, cfgErr := LoadLiveryStorageConfig(ctx, pool)
	if cfgErr == nil && liveryCfg != nil && liveryCfg.Mode == LiveryStorageModeR2 {
		if garage == nil {
			return "", fmt.Errorf("R2 模式下草稿暂存需要本地 Garage，请联系管理员检查配置")
		}
		if err := garage.PutObject(ctx, key, body, contentType); err != nil {
			return "", fmt.Errorf("上传草稿至 Garage 失败: %w", err)
		}
		return "garage", nil
	}
	return putLiveryLegacy(ctx, pool, garage, key, body, contentType)
}

// PutLiveryObject writes published livery previews or immutable .aliv blobs.
// If key targets staging, it delegates to PutLiveryStagingObject. In R2 mode, published objects
// are written strictly fail-closed to R2 without dual-writing to local Garage.
func PutLiveryObject(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key string, body []byte, contentType string) (backend string, err error) {
	if isLiveryStagingKey(key) {
		return PutLiveryStagingObject(ctx, pool, garage, key, body, contentType)
	}
	liveryCfg, cfgErr := LoadLiveryStorageConfig(ctx, pool)
	if cfgErr != nil {
		return "", fmt.Errorf("读取涂装存储配置失败: %w", cfgErr)
	}
	if liveryCfg != nil && liveryCfg.Mode == LiveryStorageModeR2 {
		if liveryCfg.R2 == nil {
			return "", fmt.Errorf("已开启涂装 R2 存储模式但凭据未完整配置（Fail-Closed）")
		}
		if err := liveryCfg.R2.PutObject(ctx, key, body, contentType); err != nil {
			return "", fmt.Errorf("上传 R2 失败: %w", err)
		}
		return "r2", nil
	}
	return putLiveryLegacy(ctx, pool, garage, key, body, contentType)
}

func putLiveryLegacy(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key string, body []byte, contentType string) (string, error) {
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

// GetLiveryObjectBytes reads an object prioritizing preferBackend ("r2" | "oss" | "garage") with cross-backend fallback.
func GetLiveryObjectBytes(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key string, preferBackend string) ([]byte, string, error) {
	liveryCfg, _ := LoadLiveryStorageConfig(ctx, pool)
	ossCfg, migrated, _ := LoadOSSConfig(ctx, pool)

	tryR2 := func() ([]byte, string, error) {
		if liveryCfg != nil && liveryCfg.R2 != nil && !isLiveryStagingKey(key) {
			return liveryCfg.R2.GetObject(ctx, key)
		}
		return nil, "", os.ErrNotExist
	}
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

	var order []func() ([]byte, string, error)
	switch preferBackend {
	case "r2":
		order = []func() ([]byte, string, error){tryR2, tryOSS, tryGarage}
	case "oss":
		order = []func() ([]byte, string, error){tryOSS, tryGarage, tryR2}
	default:
		order = []func() ([]byte, string, error){tryGarage, tryOSS, tryR2}
	}

	var lastErr error = os.ErrNotExist
	for _, fn := range order {
		b, ct, err := fn()
		if err == nil {
			return b, ct, nil
		}
		lastErr = err
	}
	return nil, "", lastErr
}

// DeleteLiveryObject best-effort removes an object from its relevant backends.
// Staging keys never issue remote R2 deletes.
func DeleteLiveryObject(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key string) {
	DeleteLiveryObjectByBackend(ctx, pool, garage, key, "")
}

func isStagingKeyRetainedByReviewHistory(ctx context.Context, pool *pgxpool.Pool, key string) bool {
	if pool == nil || key == "" {
		return false
	}
	var retained bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM livery_submission_review_events
			WHERE retained_keys @> ARRAY[$1]::text[]
		)
	`, key).Scan(&retained); err != nil {
		return false
	}
	return retained
}

// DeleteLiveryObjectByBackend removes an object targeting the recorded backend when known.
func DeleteLiveryObjectByBackend(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key, backend string) {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return
	}
	if isLiveryStagingKey(clean) {
		if isStagingKeyRetainedByReviewHistory(ctx, pool, clean) {
			return
		}
		if garage != nil {
			_ = garage.DeleteObject(ctx, clean)
		}
		if backend == "oss" || backend == "" {
			if ossCfg, _, _ := LoadOSSConfig(ctx, pool); ossCfg != nil {
				_ = ossCfg.DeleteObject(ctx, clean)
			}
		}
		return
	}

	switch backend {
	case "r2":
		if liveryCfg, err := LoadLiveryStorageConfig(ctx, pool); err == nil && liveryCfg != nil && liveryCfg.R2 != nil {
			_ = liveryCfg.R2.DeleteObject(ctx, clean)
		}
		if garage != nil {
			_ = garage.DeleteObject(ctx, clean)
		}
	case "oss":
		if ossCfg, _, _ := LoadOSSConfig(ctx, pool); ossCfg != nil {
			_ = ossCfg.DeleteObject(ctx, clean)
		}
		if garage != nil {
			_ = garage.DeleteObject(ctx, clean)
		}
	case "garage":
		if garage != nil {
			_ = garage.DeleteObject(ctx, clean)
		}
	default:
		if liveryCfg, err := LoadLiveryStorageConfig(ctx, pool); err == nil && liveryCfg != nil && liveryCfg.R2 != nil {
			_ = liveryCfg.R2.DeleteObject(ctx, clean)
		}
		if ossCfg, _, _ := LoadOSSConfig(ctx, pool); ossCfg != nil {
			_ = ossCfg.DeleteObject(ctx, clean)
		}
		if garage != nil {
			_ = garage.DeleteObject(ctx, clean)
		}
	}
}

// StreamLiveryObject serves a stored object (302 to R2 CDN or OSS public URL when allowRedirect is true, else backend proxy stream).
func StreamLiveryObject(c *gin.Context, ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key, backend, fallbackCT, cacheControl string, allowRedirect bool) {
	cleanKey := strings.TrimLeft(strings.TrimSpace(key), "/")
	if cleanKey == "" || strings.Contains(cleanKey, "..") {
		c.Status(http.StatusNotFound)
		return
	}

	var liveryCfg *LiveryStorageConfig
	if backend == "r2" || !isLiveryStagingKey(cleanKey) {
		liveryCfg, _ = LoadLiveryStorageConfig(ctx, pool)
	}

	if allowRedirect {
		if backend == "r2" && liveryCfg != nil {
			var redirectTarget string
			if isLiveryBlobKey(cleanKey) {
				redirectTarget = liveryCfg.BuildSignedBlobRedirectURL(cleanKey, time.Now())
			} else if base := liveryCfg.EffectivePreviewBase(); base != "" {
				redirectTarget = base + "/" + EncodeObjectPath(cleanKey)
			}
			if redirectTarget != "" {
				if cacheControl != "" {
					c.Header("Cache-Control", cacheControl)
				}
				c.Redirect(http.StatusFound, redirectTarget)
				return
			}
		}
		if backend == "oss" {
			ossCfg, migrated, _ := LoadOSSConfig(ctx, pool)
			if ossCfg != nil && migrated {
				if cacheControl != "" {
					c.Header("Cache-Control", cacheControl)
				}
				c.Redirect(http.StatusFound, ossCfg.EffectivePublicBase()+"/"+EncodeObjectPath(cleanKey))
				return
			}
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

	// When direct/proxy streaming is active (e.g. ?proxy=1 fallback, warming gate, trial, or garage backend),
	// prioritize local Docker Garage hot mirror first (~50 MB/s internal) so requests avoid cross-border R2 roundtrips.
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
	}

	// Local Garage missed: read directly from R2 when recorded under r2 mode.
	if backend == "r2" && liveryCfg != nil && liveryCfg.R2 != nil {
		if data, ct, gErr := liveryCfg.R2.GetObject(ctx, cleanKey); gErr == nil {
			writeStreamBytes(c, data, ct, fallbackCT, cacheControl, etag)
			return
		}
	}

	// Historical pending drafts, proofs & trial blobs uploaded when OSS was active carry backend=="oss".
	// Read directly from OSS even for liveries/staging/... keys so pre-R2 pending submissions still preview and review seamlessly.
	if backend == "oss" {
		if ossCfg, migrated, _ := LoadOSSConfig(ctx, pool); ossCfg != nil && migrated {
			if data, ct, gErr := ossCfg.GetObject(ctx, cleanKey); gErr == nil {
				writeStreamBytes(c, data, ct, fallbackCT, cacheControl, etag)
				return
			}
		}
	}

	if data, ct, _, ok := readFallbackObjectBytes(ctx, pool, liveryCfg, cleanKey, backend); ok {
		writeStreamBytes(c, data, ct, fallbackCT, cacheControl, etag)
		return
	}
	c.Status(http.StatusNotFound)
}

func readFallbackObjectBytes(ctx context.Context, pool *pgxpool.Pool, liveryCfg *LiveryStorageConfig, cleanKey, backend string) ([]byte, string, string, bool) {
	if backend == "oss" || backend == "" || (backend == "garage" && !isLiveryStagingKey(cleanKey)) {
		if ossCfg, migrated, _ := LoadOSSConfig(ctx, pool); ossCfg != nil && migrated {
			if data, ct, err := ossCfg.GetObject(ctx, cleanKey); err == nil {
				return data, ct, "oss", true
			}
		}
	}
	if backend != "r2" && liveryCfg != nil && liveryCfg.R2 != nil && !isLiveryStagingKey(cleanKey) {
		if data, ct, err := liveryCfg.R2.GetObject(ctx, cleanKey); err == nil {
			return data, ct, "r2", true
		}
	}
	return nil, "", "", false
}

// SetStorageHTTPTransportForTest overrides the shared storageHTTPClient RoundTripper in tests.
func SetStorageHTTPTransportForTest(rt http.RoundTripper) func() {
	prev := storageHTTPClient.Transport
	storageHTTPClient.Transport = rt
	return func() {
		storageHTTPClient.Transport = prev
	}
}

func writeStreamBytes(c *gin.Context, data []byte, remoteCT, fallbackCT, cacheControl, etag string) {
	ct := remoteCT
	if ct == "" {
		ct = fallbackCT
	}
	c.Header("X-Content-Type-Options", "nosniff")
	if cacheControl != "" {
		c.Header("Cache-Control", cacheControl)
	}
	c.Header("ETag", etag)
	c.Data(http.StatusOK, ct, data)
}

// LiveryURLResolver resolves external preview and CDN download URLs for an HTTP request
// using storage configurations loaded once up front to eliminate per-row DB config queries.
type LiveryURLResolver struct {
	liveryCfg   *LiveryStorageConfig
	ossCfg      *OSSConfig
	ossMigrated bool
}

// ResolveLiveryURLResolver loads R2/CDN and OSS URL configuration once per request.
func ResolveLiveryURLResolver(ctx context.Context, pool *pgxpool.Pool) *LiveryURLResolver {
	if pool == nil {
		return &LiveryURLResolver{}
	}
	liveryCfg, _ := LoadLiveryStorageConfig(ctx, pool)
	ossCfg, migrated, _ := LoadOSSConfig(ctx, pool)
	return &LiveryURLResolver{
		liveryCfg:   liveryCfg,
		ossCfg:      ossCfg,
		ossMigrated: migrated,
	}
}

// PreviewURL resolves the external CDN / OSS / proxy URL for a published 256x256 preview image.
// Never signs Type-A parameters onto preview URLs so client sha256(rawUrl) disk caches remain stable.
func (r *LiveryURLResolver) PreviewURL(key, backend string) string {
	clean := strings.TrimLeft(strings.TrimSpace(key), "/")
	if clean == "" {
		return ""
	}
	if backend == "r2" {
		if r != nil && r.liveryCfg != nil {
			if base := r.liveryCfg.EffectivePreviewBase(); base != "" {
				return base + "/" + EncodeObjectPath(clean)
			}
		}
		return "/api/public/liveries/previews/" + EncodeObjectPath(clean)
	}
	if backend == "oss" {
		if r != nil && r.ossCfg != nil && r.ossMigrated {
			return r.ossCfg.EffectivePublicBase() + "/" + EncodeObjectPath(clean)
		}
	}
	return "/api/public/liveries/previews/" + EncodeObjectPath(clean)
}

// BlobCDNURL returns a direct CDN / OSS URL for an encrypted .aliv blob (pre-signed if Type-A is enabled),
// allowing new clients to skip an extra 302 redirect round-trip to the backend. Returns empty string
// when falling back to authenticated backend streaming is required.
func (r *LiveryURLResolver) BlobCDNURL(key, backend string, now time.Time) string {
	clean := strings.TrimLeft(strings.TrimSpace(key), "/")
	if clean == "" {
		return ""
	}
	if backend == "r2" && r != nil && r.liveryCfg != nil {
		return r.liveryCfg.BuildSignedBlobRedirectURL(clean, now)
	}
	if backend == "oss" && r != nil && r.ossCfg != nil && r.ossMigrated {
		return r.ossCfg.EffectivePublicBase() + "/" + EncodeObjectPath(clean)
	}
	return ""
}

// LiveryPreviewURL resolves the external CDN / OSS / proxy URL for a published 256x256 preview image.
// Prefer ResolveLiveryURLResolver when resolving multiple rows in one request.
func LiveryPreviewURL(ctx context.Context, pool *pgxpool.Pool, key, backend string) string {
	return ResolveLiveryURLResolver(ctx, pool).PreviewURL(key, backend)
}
