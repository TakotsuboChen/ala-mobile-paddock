package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// GarageConfig stores S3-compatible Garage credentials injected via env vars.
type GarageConfig struct {
	Endpoint  string
	Bucket    string
	KeyID     string
	KeySecret string
	Region    string
}

// OSSConfig stores Aliyun OSS credentials loaded dynamically from configs table.
type OSSConfig struct {
	Endpoint   string
	Bucket     string
	Region     string
	KeyID      string
	KeySecret  string
	PublicBase string
}

// LoadGarageFromEnv reads Garage configuration matching deploy/docker-compose.vps.yml env vars.
func LoadGarageFromEnv() *GarageConfig {
	keyID := strings.TrimSpace(os.Getenv("GARAGE_KEY_ID"))
	secret := strings.TrimSpace(os.Getenv("GARAGE_SECRET"))
	if keyID == "" || secret == "" {
		return nil
	}
	ep := strings.TrimRight(strings.TrimSpace(os.Getenv("GARAGE_ENDPOINT")), "/")
	if ep == "" {
		ep = "http://garage:3900"
	}
	bucket := strings.TrimSpace(os.Getenv("GARAGE_BUCKET"))
	if bucket == "" {
		// Production Garage bucket alias on VPS is "avatars" (438 objects); override via GARAGE_BUCKET if needed.
		bucket = "avatars"
	}
	region := strings.TrimSpace(os.Getenv("GARAGE_REGION"))
	if region == "" {
		// Matches garage.toml [s3_api] s3_region = "paddock" in both repo and production VPS.
		region = "paddock"
	}
	return &GarageConfig{
		Endpoint:  ep,
		Bucket:    bucket,
		KeyID:     keyID,
		KeySecret: secret,
		Region:    region,
	}
}

// LoadOSSConfig reads Aliyun OSS configuration from configs table.
// Returns (cfg, migratedFlag, error). cfg is nil if required fields are absent.
func LoadOSSConfig(ctx context.Context, pool *pgxpool.Pool) (*OSSConfig, bool, error) {
	vals, err := model.GetConfigs(ctx, pool, []string{
		"oss_endpoint", "oss_bucket", "oss_region",
		"oss_key_id", "oss_key_secret", "oss_public_base", "oss_migrated",
	})
	if err != nil {
		return nil, false, err
	}
	migrated := vals["oss_migrated"] == "1"
	ep := strings.TrimSpace(vals["oss_endpoint"])
	ep = strings.TrimPrefix(ep, "https://")
	ep = strings.TrimPrefix(ep, "http://")
	ep = strings.TrimRight(ep, "/")
	bucket := strings.TrimSpace(vals["oss_bucket"])
	region := strings.TrimSpace(vals["oss_region"])
	ak := strings.TrimSpace(vals["oss_key_id"])
	sk := strings.TrimSpace(vals["oss_key_secret"])
	if ep == "" || bucket == "" || region == "" || ak == "" || sk == "" {
		return nil, migrated, nil
	}
	return &OSSConfig{
		Endpoint:   ep,
		Bucket:     bucket,
		Region:     region,
		KeyID:      ak,
		KeySecret:  sk,
		PublicBase: strings.TrimRight(strings.TrimSpace(vals["oss_public_base"]), "/"),
	}, migrated, nil
}

// EffectivePublicBase returns the public HTTPS URL prefix for virtual-hosted OSS objects.
func (o *OSSConfig) EffectivePublicBase() string {
	if o == nil {
		return ""
	}
	if o.PublicBase != "" {
		return strings.TrimRight(o.PublicBase, "/")
	}
	return fmt.Sprintf("https://%s.%s", o.Bucket, o.Endpoint)
}

// AvatarPublicURL resolves the client-facing avatar_url:
// direct OSS URL when OSS is configured AND migrated == true; else /v1/avatar/<userID>?v=<ver>.
func AvatarPublicURL(ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID, avatarKey *string, avatarVersion int64) string {
	if avatarKey == nil || *avatarKey == "" {
		return ""
	}
	ossCfg, migrated, err := LoadOSSConfig(ctx, pool)
	if err == nil && ossCfg != nil && migrated {
		return model.AvatarURL(userID, avatarKey, avatarVersion, ossCfg.EffectivePublicBase())
	}
	return model.AvatarURL(userID, avatarKey, avatarVersion, "")
}

func newPooledStorageHTTPClient(timeout time.Duration, bypassProxy bool) *http.Client {
	tr := &http.Transport{
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if bypassProxy {
		tr.Proxy = nil
	} else {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}
}

var (
	storageHTTPClient      = newPooledStorageHTTPClient(30*time.Second, false)
	garageHTTPClient       = newPooledStorageHTTPClient(30*time.Second, true)
	garageStreamHTTPClient = newPooledStorageHTTPClient(120*time.Second, true)
)

// BuildOSSV4CanonicalRequest constructs the OSS V4 CanonicalRequest string.
// Exported for deterministic unit testing against Aliyun's official & production vectors.
func BuildOSSV4CanonicalRequest(method, canonicalURI, canonicalQuery, canonicalHeaders, additionalHeaders string) string {
	const payloadHash = "UNSIGNED-PAYLOAD"
	return strings.Join([]string{
		strings.ToUpper(method),
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		additionalHeaders,
		payloadHash,
	}, "\n")
}

// ComputeOSSV4Signature derives the aliyun_v4 signing key chain and computes the hex signature.
func ComputeOSSV4Signature(sk, dateStamp, region, amzDate, canonicalRequest string) string {
	scope := fmt.Sprintf("%s/%s/oss/aliyun_v4_request", dateStamp, region)
	canonHash := sha256HexBytes([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"OSS4-HMAC-SHA256",
		amzDate,
		scope,
		canonHash,
	}, "\n")

	kDate := hmacSHA256Raw([]byte("aliyun_v4"+sk), []byte(dateStamp))
	kRegion := hmacSHA256Raw(kDate, []byte(region))
	kService := hmacSHA256Raw(kRegion, []byte("oss"))
	kSigning := hmacSHA256Raw(kService, []byte("aliyun_v4_request"))
	return hex.EncodeToString(hmacSHA256Raw(kSigning, []byte(stringToSign)))
}

// SignOSSV4 computes the OSS4-HMAC-SHA256 Authorization header and signed request headers.
// Exported for deterministic unit testing against Aliyun's official specification vector.
func SignOSSV4(method, bucket, key, host, region, ak, sk, contentType string, now time.Time, schemeHostBase string) (fullURL string, headers http.Header) {
	utc := now.UTC()
	dateStamp := utc.Format("20060102")
	amzDate := utc.Format("20060102T150405Z")

	cleanKey := strings.TrimLeft(key, "/")
	escapedKey := encodeObjectPath(cleanKey)
	canonicalURI := "/" + urlPathSegment(bucket) + "/" + escapedKey
	if schemeHostBase == "" {
		fullURL = "https://" + host + "/" + escapedKey
	} else {
		fullURL = strings.TrimRight(schemeHostBase, "/") + "/" + escapedKey
	}

	const payloadHash = "UNSIGNED-PAYLOAD"
	ct := strings.TrimSpace(contentType)
	// 按 OSS V4 规范：当请求携带 Content-Type 时，content-type 属于默认强制签名头，
	// 必须按字典序纳入 CanonicalHeaders（排在 x-oss-* 之前），且不列入 AdditionalHeaders；
	// host 不作为默认签名头参与签名（与生产验证过的 Rust 版及官方 SDK 默认行为一致）。
	var canonHeaders strings.Builder
	if ct != "" {
		canonHeaders.WriteString("content-type:")
		canonHeaders.WriteString(ct)
		canonHeaders.WriteByte('\n')
	}
	canonHeaders.WriteString("x-oss-content-sha256:")
	canonHeaders.WriteString(payloadHash)
	canonHeaders.WriteByte('\n')
	canonHeaders.WriteString("x-oss-date:")
	canonHeaders.WriteString(amzDate)
	canonHeaders.WriteByte('\n')

	canonicalRequest := BuildOSSV4CanonicalRequest(method, canonicalURI, "", canonHeaders.String(), "")
	scope := fmt.Sprintf("%s/%s/oss/aliyun_v4_request", dateStamp, region)
	sig := ComputeOSSV4Signature(sk, dateStamp, region, amzDate, canonicalRequest)

	authHeader := fmt.Sprintf("OSS4-HMAC-SHA256 Credential=%s/%s,Signature=%s", ak, scope, sig)

	h := make(http.Header)
	h.Set("x-oss-date", amzDate)
	h.Set("x-oss-content-sha256", payloadHash)
	h.Set("Authorization", authHeader)
	if ct != "" {
		h.Set("Content-Type", ct)
	}
	return fullURL, h
}

func (o *OSSConfig) do(ctx context.Context, method, key, contentType string, body []byte) (int, []byte, string, error) {
	host := o.Bucket + "." + o.Endpoint
	reqURL, hdrs := SignOSSV4(method, o.Bucket, key, host, o.Region, o.KeyID, o.KeySecret, contentType, time.Now(), "")

	var r io.Reader
	if len(body) > 0 {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL, r)
	if err != nil {
		return 0, nil, "", err
	}
	req.Host = host
	for k, vals := range hdrs {
		for _, v := range vals {
			req.Header.Set(k, v)
		}
	}
	if len(body) > 0 {
		req.ContentLength = int64(len(body))
	}

	resp, err := storageHTTPClient.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	return resp.StatusCode, raw, resp.Header.Get("Content-Type"), nil
}

// PutObject uploads object bytes to Aliyun OSS.
func (o *OSSConfig) PutObject(ctx context.Context, key string, body []byte, contentType string) error {
	status, raw, _, err := o.do(ctx, http.MethodPut, key, contentType, body)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("OSS PUT %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
	}
	return nil
}

// GetObject downloads an object from Aliyun OSS.
func (o *OSSConfig) GetObject(ctx context.Context, key string) ([]byte, string, error) {
	status, raw, ct, err := o.do(ctx, http.MethodGet, key, "", nil)
	if err != nil {
		return nil, "", err
	}
	if status < 200 || status >= 300 {
		return nil, "", fmt.Errorf("OSS GET %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
	}
	return raw, ct, nil
}

// HeadObject checks if an object exists on Aliyun OSS.
func (o *OSSConfig) HeadObject(ctx context.Context, key string) (bool, error) {
	status, raw, _, err := o.do(ctx, http.MethodHead, key, "", nil)
	if err != nil {
		return false, err
	}
	if status == http.StatusNotFound {
		return false, nil
	}
	if status >= 200 && status < 300 {
		return true, nil
	}
	return false, fmt.Errorf("OSS HEAD %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
}

// DeleteObject removes an object from Aliyun OSS.
func (o *OSSConfig) DeleteObject(ctx context.Context, key string) error {
	status, raw, _, err := o.do(ctx, http.MethodDelete, key, "", nil)
	if err != nil {
		return err
	}
	if status >= 200 && status < 300 || status == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("OSS DELETE %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
}

// SelfTest executes a Put + Get + Head + Delete roundtrip on Aliyun OSS to verify credentials & bucket ACL.
func (o *OSSConfig) SelfTest(ctx context.Context) error {
	testKey := "__paddock_selftest__.txt"
	payload := []byte("paddock-oss-v4-selftest-" + time.Now().Format(time.RFC3339))
	if err := o.PutObject(ctx, testKey, payload, "text/plain"); err != nil {
		return err
	}
	got, _, err := o.GetObject(ctx, testKey)
	if err != nil {
		_ = o.DeleteObject(ctx, testKey)
		return err
	}
	if !bytes.Equal(got, payload) {
		_ = o.DeleteObject(ctx, testKey)
		return fmt.Errorf("OSS roundtrip content mismatch")
	}
	ok, err := o.HeadObject(ctx, testKey)
	if err != nil || !ok {
		_ = o.DeleteObject(ctx, testKey)
		return fmt.Errorf("OSS head failed (exists=%v, err=%v)", ok, err)
	}
	return o.DeleteObject(ctx, testKey)
}

// Garage AWS4-HMAC-SHA256 client (path-style S3).
func (g *GarageConfig) do(ctx context.Context, method, key, contentType string, body []byte) (int, []byte, string, error) {
	u, err := url.Parse(g.Endpoint)
	if err != nil {
		return 0, nil, "", err
	}
	cleanKey := strings.TrimLeft(key, "/")
	escapedKey := encodeObjectPath(cleanKey)
	path := "/" + urlPathSegment(g.Bucket) + "/" + escapedKey
	fullURL := strings.TrimRight(g.Endpoint, "/") + path

	now := time.Now().UTC()
	dateStamp := now.Format("20060102")
	amzDate := now.Format("20060102T150405Z")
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

	var r io.Reader
	if len(body) > 0 {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, r)
	if err != nil {
		return 0, nil, "", err
	}
	req.Host = u.Host
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		g.KeyID, scope, signedHdrs, sig))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if len(body) > 0 {
		req.ContentLength = int64(len(body))
	}

	resp, err := garageHTTPClient.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	return resp.StatusCode, raw, resp.Header.Get("Content-Type"), nil
}

// PutObject uploads object bytes to Garage S3.
func (g *GarageConfig) PutObject(ctx context.Context, key string, body []byte, contentType string) error {
	status, raw, _, err := g.do(ctx, http.MethodPut, key, contentType, body)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Garage PUT %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
	}
	return nil
}

// GetObject fetches object bytes from Garage S3.
func (g *GarageConfig) GetObject(ctx context.Context, key string) ([]byte, string, error) {
	status, raw, ct, err := g.do(ctx, http.MethodGet, key, "", nil)
	if err != nil {
		return nil, "", err
	}
	if status == http.StatusNotFound {
		return nil, "", os.ErrNotExist
	}
	if status < 200 || status >= 300 {
		return nil, "", fmt.Errorf("Garage GET %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
	}
	return raw, ct, nil
}

// DeleteObject deletes object from Garage S3.
func (g *GarageConfig) DeleteObject(ctx context.Context, key string) error {
	status, raw, _, err := g.do(ctx, http.MethodDelete, key, "", nil)
	if err != nil {
		return err
	}
	if status >= 200 && status < 300 || status == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("Garage DELETE %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256Raw(key, msg []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(msg)
	return mac.Sum(nil)
}

func encodeObjectPath(key string) string {
	return uriEncode(key, false)
}

func urlPathSegment(s string) string {
	return uriEncode(s, true)
}

// uriEncode follows RFC 3986 unreserved characters (A-Za-z0-9-._~), encoding '/' only when encodeSlash is true.
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		isUnreserved := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~'
		if isUnreserved || (c == '/' && !encodeSlash) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func truncateErrBody(b []byte) string {
	s := strings.TrimSpace(string(b))
	// 保留足够长度以完整记录 OSS XML 错误体中的 <Code>/<Message>/<CanonicalRequest>
	if len(s) > 1024 {
		return s[:1024] + "..."
	}
	return s
}
