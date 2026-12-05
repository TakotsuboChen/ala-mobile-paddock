package service

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	LiveryStorageModeLegacy = "garage_oss"
	LiveryStorageModeR2     = "r2"

	r2Region      = "auto"
	r2MaxAttempts = 3
)

var (
	r2RetryBackoffs = []time.Duration{200 * time.Millisecond, 600 * time.Millisecond}

	r2DirectHTTPClient = &http.Client{
		Timeout: 45 * time.Second,
		Transport: &http.Transport{
			Proxy:                 nil, // Explicitly bypass HTTPS_PROXY/mihomo on VPS when direct mode is chosen.
			MaxIdleConns:          96,
			MaxIdleConnsPerHost:   48,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			ForceAttemptHTTP2:     true,
		},
	}

	r2ProxyHTTPClient = &http.Client{
		Timeout: 45 * time.Second,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConns:          32,
			MaxIdleConnsPerHost:   24,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			ForceAttemptHTTP2:     true,
		},
	}
)

// R2Config stores Cloudflare R2 S3-compatible API credentials and transport policy.
type R2Config struct {
	Endpoint  string
	Bucket    string
	KeyID     string
	KeySecret string
	UseProxy  bool
}

// LiveryStorageConfig aggregates decoupled livery storage, transport, multi-domain hot-switch, and CDN auth settings.
type LiveryStorageConfig struct {
	Mode           string
	R2             *R2Config
	RawR2Endpoint  string
	RawR2Bucket    string
	RawR2KeyID     string
	RawR2KeySet    bool
	R2UseProxy     bool
	CDNAutoWarm    bool
	PublicBase     string
	BlobPublicBase string
	CDNAuth        CDNAuthConfig
}

// NormalizeLiveryStorageMode restricts livery storage mode to recognized values.
func NormalizeLiveryStorageMode(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), LiveryStorageModeR2) {
		return LiveryStorageModeR2
	}
	return LiveryStorageModeLegacy
}

// NormalizeR2Endpoint ensures an https:// (or explicit http:// for tests) scheme without trailing slash.
func NormalizeR2Endpoint(raw string) string {
	ep := strings.TrimRight(strings.TrimSpace(raw), "/")
	if ep == "" {
		return ""
	}
	if !strings.HasPrefix(ep, "https://") && !strings.HasPrefix(ep, "http://") {
		return "https://" + ep
	}
	return ep
}

// NormalizePublicBaseURL keeps explicit http/https base URLs without trailing slash, auto-prefixing https:// when omitted.
func NormalizePublicBaseURL(raw string) string {
	b := strings.TrimRight(strings.TrimSpace(raw), "/")
	if b == "" {
		return ""
	}
	if !strings.HasPrefix(b, "https://") && !strings.HasPrefix(b, "http://") {
		return "https://" + b
	}
	return b
}

// LoadLiveryStorageConfig loads all decoupled livery R2 + CDN settings from configs in one roundtrip.
func LoadLiveryStorageConfig(ctx context.Context, pool *pgxpool.Pool) (*LiveryStorageConfig, error) {
	vals, err := model.GetConfigs(ctx, pool, []string{
		"livery_storage_mode",
		"livery_r2_endpoint",
		"livery_r2_bucket",
		"livery_r2_key_id",
		"livery_r2_key_secret",
		"livery_r2_use_proxy",
		"livery_public_base",
		"livery_blob_public_base",
		"livery_cdn_auth_type",
		"livery_cdn_auth_key",
		"livery_cdn_auth_param",
		"livery_cdn_auth_ttl",
		"livery_cdn_auto_warm",
	})
	if err != nil {
		return nil, err
	}

	ep := NormalizeR2Endpoint(vals["livery_r2_endpoint"])
	bucket := strings.TrimSpace(vals["livery_r2_bucket"])
	keyID := strings.TrimSpace(vals["livery_r2_key_id"])
	keySecret := strings.TrimSpace(vals["livery_r2_key_secret"])
	useProxy := vals["livery_r2_use_proxy"] == "1"

	var r2Cfg *R2Config
	if ep != "" && bucket != "" && keyID != "" && keySecret != "" {
		r2Cfg = &R2Config{
			Endpoint:  ep,
			Bucket:    bucket,
			KeyID:     keyID,
			KeySecret: keySecret,
			UseProxy:  useProxy,
		}
	}

	ttlVal, _ := strconv.ParseInt(strings.TrimSpace(vals["livery_cdn_auth_ttl"]), 10, 64)
	if ttlVal <= 0 {
		ttlVal = DefaultCDNAuthTTLSeconds
	}
	autoWarm := strings.TrimSpace(vals["livery_cdn_auto_warm"]) != "0"

	return &LiveryStorageConfig{
		Mode:           NormalizeLiveryStorageMode(vals["livery_storage_mode"]),
		R2:             r2Cfg,
		RawR2Endpoint:  ep,
		RawR2Bucket:    bucket,
		RawR2KeyID:     keyID,
		RawR2KeySet:    keySecret != "",
		R2UseProxy:     useProxy,
		CDNAutoWarm:    autoWarm,
		PublicBase:     NormalizePublicBaseURL(vals["livery_public_base"]),
		BlobPublicBase: NormalizePublicBaseURL(vals["livery_blob_public_base"]),
		CDNAuth: CDNAuthConfig{
			Type:       NormalizeCDNAuthType(vals["livery_cdn_auth_type"]),
			SecretKey:  strings.TrimSpace(vals["livery_cdn_auth_key"]),
			ParamName:  strings.TrimSpace(vals["livery_cdn_auth_param"]),
			TTLSeconds: ttlVal,
		},
	}, nil
}

// EffectivePreviewBase returns the public CDN origin for 256px livery previews/covers, or empty if unconfigured.
func (c *LiveryStorageConfig) EffectivePreviewBase() string {
	if c == nil {
		return ""
	}
	return c.PublicBase
}

// EffectiveBlobBase returns the public CDN origin for .aliv 302 targets (falling back to PublicBase).
func (c *LiveryStorageConfig) EffectiveBlobBase() string {
	if c == nil {
		return ""
	}
	if c.BlobPublicBase != "" {
		return c.BlobPublicBase
	}
	return c.PublicBase
}

// BuildSignedBlobRedirectURL resolves the final 302 target URL for an R2 .aliv object, applying Type-A auth if active.
func (c *LiveryStorageConfig) BuildSignedBlobRedirectURL(cleanKey string, now time.Time) string {
	base := c.EffectiveBlobBase()
	if base == "" {
		return ""
	}
	raw := base + "/" + encodeObjectPath(strings.TrimLeft(cleanKey, "/"))
	return SignCDNDownloadURL(raw, c.CDNAuth, now)
}

func r2ClientForProxy(useProxy bool) *http.Client {
	if useProxy {
		return r2ProxyHTTPClient
	}
	return r2DirectHTTPClient
}

func shouldSetImmutableLiveryCacheControl(key string) bool {
	clean := strings.TrimLeft(strings.TrimSpace(key), "/")
	if strings.Contains(clean, "__selftest_") || strings.Contains(clean, "__migrate_probe_") {
		return false
	}
	return strings.HasPrefix(clean, "liveries/previews/") || strings.HasPrefix(clean, "liveries/blobs/")
}

// SignS3V4Request builds an AWS4-HMAC-SHA256 path-style S3 HTTP request compatible with Cloudflare R2.
func SignS3V4Request(ctx context.Context, method, endpoint, bucket, key, region, ak, sk, contentType string, body []byte, now time.Time) (*http.Request, error) {
	u, err := url.Parse(NormalizeR2Endpoint(endpoint))
	if err != nil {
		return nil, fmt.Errorf("R2 Endpoint 无效: %w", err)
	}
	cleanKey := strings.TrimLeft(key, "/")
	escapedKey := encodeObjectPath(cleanKey)
	path := "/" + urlPathSegment(bucket) + "/" + escapedKey
	fullURL := strings.TrimRight(NormalizeR2Endpoint(endpoint), "/") + path

	utc := now.UTC()
	dateStamp := utc.Format("20060102")
	amzDate := utc.Format("20060102T150405Z")
	payloadHash := sha256HexBytes(body)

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
		strings.ToUpper(method),
		path,
		"",
		canonHdrs.String(),
		signedHdrs,
		payloadHash,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256HexBytes([]byte(canonReq)),
	}, "\n")

	kDate := hmacSHA256Raw([]byte("AWS4"+sk), []byte(dateStamp))
	kRegion := hmacSHA256Raw(kDate, []byte(region))
	kService := hmacSHA256Raw(kRegion, []byte("s3"))
	kSigning := hmacSHA256Raw(kService, []byte("aws4_request"))
	sig := hex.EncodeToString(hmacSHA256Raw(kSigning, []byte(stringToSign)))

	var r io.Reader
	if len(body) > 0 {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(method), fullURL, r)
	if err != nil {
		return nil, err
	}
	req.Host = u.Host
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		ak, scope, signedHdrs, sig))
	if strings.TrimSpace(contentType) != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if len(body) > 0 {
		req.ContentLength = int64(len(body))
	}
	return req, nil
}

func (r *R2Config) doWithProxy(ctx context.Context, method, key, contentType string, body []byte, useProxy bool) (int, []byte, string, error) {
	if r == nil {
		return 0, nil, "", errors.New("R2 未配置")
	}
	client := r2ClientForProxy(useProxy)
	var lastErr error
	var lastStatus int
	var lastBody []byte
	var lastCT string

	for attempt := 0; attempt < r2MaxAttempts; attempt++ {
		if attempt > 0 {
			wait := r2RetryBackoffs[attempt-1]
			select {
			case <-ctx.Done():
				return 0, nil, "", ctx.Err()
			case <-time.After(wait):
			}
		}

		req, err := SignS3V4Request(ctx, method, r.Endpoint, r.Bucket, key, r2Region, r.KeyID, r.KeySecret, contentType, body, time.Now())
		if err != nil {
			return 0, nil, "", err
		}
		if strings.EqualFold(method, http.MethodPut) && shouldSetImmutableLiveryCacheControl(key) {
			req.Header.Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return 0, nil, "", ctx.Err()
			}
			continue
		}

		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		lastStatus = resp.StatusCode
		lastBody = raw
		lastCT = resp.Header.Get("Content-Type")

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			continue
		}
		return lastStatus, lastBody, lastCT, nil
	}
	if lastStatus > 0 {
		return lastStatus, lastBody, lastCT, nil
	}
	return 0, nil, "", lastErr
}

// PutObject uploads immutable bytes to Cloudflare R2 with 3-attempt backoff retry.
func (r *R2Config) PutObject(ctx context.Context, key string, body []byte, contentType string) error {
	status, raw, _, err := r.doWithProxy(ctx, http.MethodPut, key, contentType, body, r.UseProxy)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("R2 PUT %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
	}
	return nil
}

// GetObject downloads object bytes from Cloudflare R2 with retry on transient errors.
func (r *R2Config) GetObject(ctx context.Context, key string) ([]byte, string, error) {
	status, raw, ct, err := r.doWithProxy(ctx, http.MethodGet, key, "", nil, r.UseProxy)
	if err != nil {
		return nil, "", err
	}
	if status == http.StatusNotFound {
		return nil, "", os.ErrNotExist
	}
	if status < 200 || status >= 300 {
		return nil, "", fmt.Errorf("R2 GET %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
	}
	return raw, ct, nil
}

// HeadObject probes whether key currently exists in the R2 bucket.
func (r *R2Config) HeadObject(ctx context.Context, key string) (bool, error) {
	status, raw, _, err := r.doWithProxy(ctx, http.MethodHead, key, "", nil, r.UseProxy)
	if err != nil {
		return false, err
	}
	if status == http.StatusNotFound {
		return false, nil
	}
	if status >= 200 && status < 300 {
		return true, nil
	}
	return false, fmt.Errorf("R2 HEAD %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
}

// DeleteObject removes key from the R2 bucket (404 treated as idempotent success).
func (r *R2Config) DeleteObject(ctx context.Context, key string) error {
	status, raw, _, err := r.doWithProxy(ctx, http.MethodDelete, key, "", nil, r.UseProxy)
	if err != nil {
		return err
	}
	if (status >= 200 && status < 300) || status == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("R2 DELETE %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
}

// R2TransportCheck summarizes one transport path benchmark during admin connectivity verification.
type R2TransportCheck struct {
	Configured bool   `json:"configured"`
	OK         bool   `json:"ok"`
	RTTMs      int64  `json:"rtt_ms"`
	Error      string `json:"error,omitempty"`
}

// R2CDNProbeCheck summarizes live end-to-end CDN origin-pull verification.
type R2CDNProbeCheck struct {
	Configured  bool              `json:"configured"`
	URL         string            `json:"url,omitempty"`
	Signed      bool              `json:"signed,omitempty"`
	OK          bool              `json:"ok"`
	HTTPStatus  int               `json:"http_status,omitempty"`
	RTTMs       int64             `json:"rtt_ms"`
	CacheHeader string            `json:"cache_header,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Error       string            `json:"error,omitempty"`
}

// R2SelfTestReport captures dual-transport RTT comparison and optional CDN penetration checks.
type R2SelfTestReport struct {
	Direct          R2TransportCheck `json:"direct"`
	Proxy           R2TransportCheck `json:"proxy"`
	RecommendedPath string           `json:"recommended_path"`
	PreviewCDN      R2CDNProbeCheck  `json:"preview_cdn"`
	BlobCDN         R2CDNProbeCheck  `json:"blob_cdn"`
	Summary         string           `json:"summary"`
}

func envHasProxy() bool {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return true
		}
	}
	return false
}

// RunR2FullSelfTest verifies R2 CRUD via direct transport, benchmarks proxy transport if configured,
// and performs end-to-end public pull validation against configured preview/blob CDN base URLs.
func RunR2FullSelfTest(ctx context.Context, cfg *LiveryStorageConfig) (*R2SelfTestReport, error) {
	if cfg == nil || cfg.R2 == nil {
		return nil, errors.New("R2 Endpoint / Bucket / KeyID / KeySecret 尚未完整保存")
	}

	probeID := uuid.NewString()
	previewKey := fmt.Sprintf("liveries/previews/__selftest_%s.jpg", probeID)
	blobKey := fmt.Sprintf("liveries/blobs/__selftest_%s.aliv", probeID)
	previewPayload := []byte("paddock-r2-preview-selftest-" + probeID)
	blobPayload := []byte("paddock-r2-blob-selftest-" + probeID)

	r2Direct := *cfg.R2
	r2Direct.UseProxy = false
	r2Proxy := *cfg.R2
	r2Proxy.UseProxy = true

	cleanup := func(key string) {
		cctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := r2Direct.DeleteObject(cctx, key); err != nil && envHasProxy() {
			_ = r2Proxy.DeleteObject(cctx, key)
		}
	}

	report := &R2SelfTestReport{
		Direct: R2TransportCheck{Configured: true},
		Proxy:  R2TransportCheck{Configured: envHasProxy()},
	}

	var wrotePreviewVia string
	// 1. Direct path probe (Put -> Head -> Get verify)
	tDirectStart := time.Now()
	if err := r2Direct.PutObject(ctx, previewKey, previewPayload, "image/jpeg"); err != nil {
		report.Direct.Error = err.Error()
		report.Direct.RTTMs = time.Since(tDirectStart).Milliseconds()
	} else {
		defer cleanup(previewKey)
		wrotePreviewVia = "direct"
		if ok, err := r2Direct.HeadObject(ctx, previewKey); err != nil || !ok {
			report.Direct.Error = fmt.Sprintf("HeadObject 失败 (ok=%v, err=%v)", ok, err)
		} else if got, _, gErr := r2Direct.GetObject(ctx, previewKey); gErr != nil {
			report.Direct.Error = "GetObject 失败: " + gErr.Error()
		} else if !bytes.Equal(got, previewPayload) {
			report.Direct.Error = "直连回读内容不一致"
		} else {
			report.Direct.OK = true
		}
		report.Direct.RTTMs = time.Since(tDirectStart).Milliseconds()
	}

	// 2. Proxy path benchmark if container proxy env exists
	if report.Proxy.Configured {
		tProxyStart := time.Now()
		if wrotePreviewVia == "" {
			if err := r2Proxy.PutObject(ctx, previewKey, previewPayload, "image/jpeg"); err != nil {
				report.Proxy.Error = err.Error()
			} else {
				defer cleanup(previewKey)
				wrotePreviewVia = "proxy"
				if got, _, gErr := r2Proxy.GetObject(ctx, previewKey); gErr != nil || !bytes.Equal(got, previewPayload) {
					report.Proxy.Error = fmt.Sprintf("经代理回读失败: %v", gErr)
				} else {
					report.Proxy.OK = true
				}
			}
		} else {
			if err := r2Proxy.PutObject(ctx, previewKey, previewPayload, "image/jpeg"); err != nil {
				report.Proxy.Error = err.Error()
			} else if ok, err := r2Proxy.HeadObject(ctx, previewKey); err != nil || !ok {
				report.Proxy.Error = fmt.Sprintf("经代理 HeadObject 失败: %v", err)
			} else if got, _, gErr := r2Proxy.GetObject(ctx, previewKey); gErr != nil || !bytes.Equal(got, previewPayload) {
				report.Proxy.Error = fmt.Sprintf("经代理回读校验失败: %v", gErr)
			} else {
				report.Proxy.OK = true
			}
		}
		report.Proxy.RTTMs = time.Since(tProxyStart).Milliseconds()
	}

	// Decide recommended transport path
	switch {
	case report.Direct.OK && (!report.Proxy.OK || report.Direct.RTTMs <= report.Proxy.RTTMs+120):
		report.RecommendedPath = "direct"
	case report.Proxy.OK && !report.Direct.OK:
		report.RecommendedPath = "proxy"
	case report.Proxy.OK && report.Direct.OK:
		report.RecommendedPath = "direct"
	default:
		report.RecommendedPath = "none"
	}

	// 3. End-to-end CDN origin-pull verification if object was written to R2
	writer := &r2Direct
	if wrotePreviewVia == "proxy" {
		writer = &r2Proxy
	}

	previewBase := cfg.EffectivePreviewBase()
	if previewBase != "" && wrotePreviewVia != "" {
		report.PreviewCDN.Configured = true
		probeURL := previewBase + "/" + encodeObjectPath(previewKey)
		report.PreviewCDN = probeCDNURL(ctx, probeURL, previewPayload, false)
	}

	blobBase := cfg.EffectiveBlobBase()
	needBlobProbe := blobBase != "" && wrotePreviewVia != "" &&
		(blobBase != previewBase || (cfg.CDNAuth.Type != CDNAuthNone && cfg.CDNAuth.SecretKey != ""))
	if needBlobProbe {
		if err := writer.PutObject(ctx, blobKey, blobPayload, "application/octet-stream"); err != nil {
			report.BlobCDN = R2CDNProbeCheck{
				Configured: true,
				Error:      "写入 .aliv 探针对象失败: " + err.Error(),
			}
		} else {
			defer cleanup(blobKey)
			signedURL := cfg.BuildSignedBlobRedirectURL(blobKey, time.Now())
			report.BlobCDN = probeCDNURL(ctx, signedURL, blobPayload, cfg.CDNAuth.Type != CDNAuthNone && cfg.CDNAuth.SecretKey != "")
		}
	}

	report.Summary = buildSelfTestSummary(report)
	return report, nil
}

func probeCDNURL(ctx context.Context, targetURL string, expected []byte, signed bool) R2CDNProbeCheck {
	out := R2CDNProbeCheck{
		Configured: true,
		URL:        targetURL,
		Signed:     signed,
	}
	t0 := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	req.Header.Set("User-Agent", "Paddock-R2-Probe/1.0")
	// Always probe public CDN directly from VPS without proxy to mirror real mainland pull behavior.
	resp, err := r2DirectHTTPClient.Do(req)
	out.RTTMs = time.Since(t0).Milliseconds()
	if err != nil {
		out.Error = err.Error()
		return out
	}
	defer resp.Body.Close()
	out.HTTPStatus = resp.StatusCode

	hdrs := make(map[string]string)
	for _, k := range []string{"Server", "Cache-Control", "X-Cache", "X-Cache-Lookup", "EO-LOG-UUID", "EO-Cache-Status", "Age", "X-Swift-CacheTime"} {
		if v := strings.TrimSpace(resp.Header.Get(k)); v != "" {
			hdrs[k] = v
		}
	}
	out.Headers = hdrs
	for _, ck := range []string{"X-Cache", "EO-Cache-Status", "X-Cache-Lookup", "Server"} {
		if v := strings.TrimSpace(resp.Header.Get(ck)); v != "" {
			out.CacheHeader = ck + ": " + v
			break
		}
	}

	body, rErr := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if rErr != nil {
		out.Error = rErr.Error()
		return out
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		out.Error = fmt.Sprintf("CDN 返回 HTTP %d: %s", resp.StatusCode, truncateErrBody(body))
		return out
	}
	if !bytes.Equal(body, expected) {
		out.Error = "CDN 返回体与 R2 原文不一致（可能命中错误源站规则或回源跳转页面）"
		return out
	}
	out.OK = true
	return out
}

func buildSelfTestSummary(r *R2SelfTestReport) string {
	var parts []string
	if r.Direct.OK {
		parts = append(parts, fmt.Sprintf("直连通过(%dms)", r.Direct.RTTMs))
	} else {
		parts = append(parts, "直连失败")
	}
	if r.Proxy.Configured {
		if r.Proxy.OK {
			parts = append(parts, fmt.Sprintf("代理通过(%dms)", r.Proxy.RTTMs))
		} else {
			parts = append(parts, "代理失败")
		}
	}
	if r.PreviewCDN.Configured {
		if r.PreviewCDN.OK {
			parts = append(parts, fmt.Sprintf("主域 CDN 穿透通过(%dms)", r.PreviewCDN.RTTMs))
		} else {
			parts = append(parts, fmt.Sprintf("主域 CDN 穿透失败(HTTP %d)", r.PreviewCDN.HTTPStatus))
		}
	}
	if r.BlobCDN.Configured {
		if r.BlobCDN.OK {
			parts = append(parts, fmt.Sprintf(".aliv 域穿透通过(%dms)", r.BlobCDN.RTTMs))
		} else {
			parts = append(parts, fmt.Sprintf(".aliv 域穿透失败(HTTP %d)", r.BlobCDN.HTTPStatus))
		}
	}
	return strings.Join(parts, " · ")
}
