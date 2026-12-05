package service

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const MaxDocAssetBytes = 50 * 1024 * 1024 // 50 MiB

var (
	ErrDocStorageUnavailable = errors.New("对象存储未配置（需要启用阿里云 OSS 或配置 Garage S3 凭据）")
	ErrDocAssetDisallowed    = errors.New("不允许上传可执行脚本或 HTML 页面类型文件")
)

var docAssetHTTPClient = newPooledStorageHTTPClient(120*time.Second, false)

var blockedAssetExts = map[string]struct{}{
	".html": {}, ".htm": {}, ".xhtml": {}, ".shtml": {},
	".js": {}, ".mjs": {}, ".cjs": {}, ".jsx": {}, ".tsx": {},
	".wasm": {}, ".php": {}, ".jsp": {}, ".asp": {}, ".aspx": {},
	".sh": {}, ".bat": {}, ".cmd": {}, ".ps1": {}, ".exe": {},
}

var safeInlineAssetTypes = map[string]bool{
	"image/png":       true,
	"image/jpeg":      true,
	"image/jpg":       true,
	"image/webp":      true,
	"image/gif":       true,
	"image/avif":      true,
	"image/bmp":       true,
	"video/mp4":       true,
	"video/webm":      true,
	"audio/mpeg":      true,
	"audio/ogg":       true,
	"audio/wav":       true,
	"application/pdf": true,
}

var unsafeFilenameCharsRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// SanitizeDocAssetFilename strips path components and non-URL-safe characters while keeping extension.
func SanitizeDocAssetFilename(raw string) string {
	base := filepath.Base(strings.TrimSpace(raw))
	if base == "" || base == "." || base == "/" {
		return "asset.bin"
	}
	ext := strings.ToLower(filepath.Ext(base))
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	stem = strings.Trim(unsafeFilenameCharsRe.ReplaceAllString(stem, "-"), "-.")
	if stem == "" {
		stem = "file"
	}
	if len(stem) > 64 {
		stem = stem[:64]
	}
	extClean := unsafeFilenameCharsRe.ReplaceAllString(ext, "")
	if len(extClean) > 16 {
		extClean = extClean[:16]
	}
	return stem + extClean
}

// DetectDocAssetContentType validates file extension/MIME and returns normalized content type.
func DetectDocAssetContentType(filename, declaredCT string, data []byte) (string, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	if _, blocked := blockedAssetExts[ext]; blocked {
		return "", ErrDocAssetDisallowed
	}

	sniffed := strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]))
	if sniffed == "text/html" {
		return "", ErrDocAssetDisallowed
	}

	ct := strings.ToLower(strings.TrimSpace(strings.Split(declaredCT, ";")[0]))
	if ct == "text/html" || ct == "application/xhtml+xml" || ct == "application/javascript" || ct == "text/javascript" {
		return "", ErrDocAssetDisallowed
	}
	if ext == ".svg" {
		return "image/svg+xml", nil
	}
	if ext == ".apk" {
		return "application/vnd.android.package-archive", nil
	}
	if ext != "" {
		if byExt := mime.TypeByExtension(ext); byExt != "" {
			byExtClean := strings.ToLower(strings.TrimSpace(strings.Split(byExt, ";")[0]))
			if byExtClean != "" && byExtClean != "application/octet-stream" {
				return byExtClean, nil
			}
		}
	}
	if ct != "" && ct != "application/octet-stream" {
		return ct, nil
	}
	if sniffed != "" {
		return sniffed, nil
	}
	return "application/octet-stream", nil
}

// IsSafeInlineDocAssetType reports whether the asset MIME can be displayed inline without attachment disposition.
func IsSafeInlineDocAssetType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	return safeInlineAssetTypes[ct]
}

// IsImageAssetContentType reports whether contentType is an image format suitable for Markdown ![]().
func IsImageAssetContentType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	return strings.HasPrefix(ct, "image/")
}

// BuildDocObjectKey constructs a scoped S3/OSS key under docs/<yyyy>/<mm>/<id>-<safeFilename>.
func BuildDocObjectKey(id uuid.UUID, filename string, now time.Time) string {
	utc := now.UTC()
	safeName := SanitizeDocAssetFilename(filename)
	return fmt.Sprintf("docs/%04d/%02d/%s-%s", utc.Year(), int(utc.Month()), id.String(), safeName)
}

// EncodeObjectPath URI-encodes an object key preserving path slashes.
func EncodeObjectPath(key string) string {
	return encodeObjectPath(key)
}

// DocPublicProxyPath returns the server proxy path for a docs/* object key.
func DocPublicProxyPath(key string) string {
	clean := strings.TrimLeft(key, "/")
	return "/api/public/docs/assets/" + encodeObjectPath(clean)
}

// PutDocObject stores binary asset bytes into OSS (when configured + migrated, with Garage backup) or Garage S3.
func PutDocObject(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key string, body []byte, contentType string) (backend string, publicURL string, err error) {
	ossCfg, migrated, _ := LoadOSSConfig(ctx, pool)
	if ossCfg != nil && migrated {
		if err := ossCfg.PutObject(ctx, key, body, contentType); err != nil {
			return "", "", err
		}
		if garage != nil {
			_ = garage.PutObject(ctx, key, body, contentType)
		}
		return "oss", ossCfg.EffectivePublicBase() + "/" + encodeObjectPath(strings.TrimLeft(key, "/")), nil
	}

	if garage != nil {
		if err := garage.PutObject(ctx, key, body, contentType); err != nil {
			return "", "", err
		}
		return "garage", DocPublicProxyPath(key), nil
	}

	return "", "", ErrDocStorageUnavailable
}

// DeleteDocObject removes an object from OSS and/or Garage S3 best-effort, returning error only if configured targets fail.
func DeleteDocObject(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, key string) error {
	var errs []string
	ossCfg, _, _ := LoadOSSConfig(ctx, pool)
	if ossCfg != nil {
		if err := ossCfg.DeleteObject(ctx, key); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if garage != nil {
		if err := garage.DeleteObject(ctx, key); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// OpenObjectStream opens a streaming GET response from Garage S3 without imposing a small memory cap.
func (g *GarageConfig) OpenObjectStream(ctx context.Context, key string) (io.ReadCloser, string, int64, error) {
	u, err := url.Parse(g.Endpoint)
	if err != nil {
		return nil, "", 0, err
	}
	cleanKey := strings.TrimLeft(key, "/")
	escapedKey := encodeObjectPath(cleanKey)
	path := "/" + urlPathSegment(g.Bucket) + "/" + escapedKey
	fullURL := strings.TrimRight(g.Endpoint, "/") + path

	now := time.Now().UTC()
	dateStamp := now.Format("20060102")
	amzDate := now.Format("20060102T150405Z")
	payloadHash := sha256HexBytes(nil)

	hdrMap := map[string]string{
		"host":                 strings.ToLower(u.Host),
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	keys := make([]string, 0, len(hdrMap))
	for k := range hdrMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonHdrs strings.Builder
	for _, k := range keys {
		canonHdrs.WriteString(k)
		canonHdrs.WriteByte(':')
		canonHdrs.WriteString(hdrMap[k])
		canonHdrs.WriteByte('\n')
	}
	signedHdrs := strings.Join(keys, ";")

	canonReq := strings.Join([]string{
		http.MethodGet,
		path,
		"",
		canonHdrs.String(),
		signedHdrs,
		payloadHash,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, g.Region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256HexBytes([]byte(canonReq)),
	}, "\n")

	kDate := hmacSHA256Raw([]byte("AWS4"+g.KeySecret), []byte(dateStamp))
	kRegion := hmacSHA256Raw(kDate, []byte(g.Region))
	kService := hmacSHA256Raw(kRegion, []byte("s3"))
	kSigning := hmacSHA256Raw(kService, []byte("aws4_request"))
	sig := hex.EncodeToString(hmacSHA256Raw(kSigning, []byte(stringToSign)))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, "", 0, err
	}
	req.Host = u.Host
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		g.KeyID, scope, signedHdrs, sig))

	resp, err := garageStreamHTTPClient.Do(req)
	if err != nil {
		return nil, "", 0, err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, "", 0, os.ErrNotExist
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, "", 0, fmt.Errorf("Garage GET %s -> HTTP %d: %s", key, resp.StatusCode, truncateErrBody(raw))
	}
	return resp.Body, resp.Header.Get("Content-Type"), resp.ContentLength, nil
}
