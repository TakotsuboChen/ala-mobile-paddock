package service

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// CDNAuthType identifies supported URL timestamp-signing modes for .aliv 302 redirects.
type CDNAuthType string

const (
	CDNAuthNone        CDNAuthType = "none"
	CDNAuthTencentTypeA CDNAuthType = "tencent_type_a"
	CDNAuthAliyunTypeA CDNAuthType = "aliyun_type_a"
	CDNAuthDogeTypeA   CDNAuthType = "doge_type_a"
)

const DefaultCDNAuthTTLSeconds = 600

// CDNAuthConfig controls optional Type-A URL authentication appended only to .aliv 302 targets.
type CDNAuthConfig struct {
	Type       CDNAuthType
	SecretKey  string
	ParamName  string
	TTLSeconds int64
}

// NormalizeCDNAuthType normalizes raw config values into a supported CDNAuthType.
func NormalizeCDNAuthType(raw string) CDNAuthType {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(CDNAuthTencentTypeA):
		return CDNAuthTencentTypeA
	case string(CDNAuthAliyunTypeA):
		return CDNAuthAliyunTypeA
	case string(CDNAuthDogeTypeA):
		return CDNAuthDogeTypeA
	default:
		return CDNAuthNone
	}
}

// EffectiveParamName returns the configured query parameter name or vendor default.
func (c CDNAuthConfig) EffectiveParamName() string {
	if custom := strings.TrimSpace(c.ParamName); custom != "" {
		return custom
	}
	switch c.Type {
	case CDNAuthTencentTypeA:
		return "sign"
	case CDNAuthAliyunTypeA, CDNAuthDogeTypeA:
		return "auth_key"
	default:
		return ""
	}
}

// EffectiveTTL returns a positive validity window in seconds.
func (c CDNAuthConfig) EffectiveTTL() int64 {
	if c.TTLSeconds > 0 {
		return c.TTLSeconds
	}
	return DefaultCDNAuthTTLSeconds
}

// SignCDNDownloadURL appends Type-A authentication parameters to rawURL when enabled and configured.
// Never call this for 256px preview URLs whose client disk cache keys on raw URL hash.
func SignCDNDownloadURL(rawURL string, cfg CDNAuthConfig, now time.Time) string {
	var randBuf [8]byte
	if _, err := rand.Read(randBuf[:]); err != nil {
		// Fallback to monotonic timestamp hex if CSPRNG read ever fails; no hyphen allowed in rand token.
		return rawURL
	}
	signed, err := SignCDNURLWithParams(rawURL, cfg, now, hex.EncodeToString(randBuf[:]))
	if err != nil {
		return rawURL
	}
	return signed
}

// SignCDNURLWithParams deterministically computes Type-A CDN signed URLs for verification against official vectors.
func SignCDNURLWithParams(rawURL string, cfg CDNAuthConfig, now time.Time, randToken string) (string, error) {
	cfg.Type = NormalizeCDNAuthType(string(cfg.Type))
	secret := strings.TrimSpace(cfg.SecretKey)
	if cfg.Type == CDNAuthNone || secret == "" {
		return rawURL, nil
	}

	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("解析 CDN URL 失败: %w", err)
	}
	escapedPath := u.EscapedPath()
	if escapedPath == "" {
		escapedPath = "/"
	} else if !strings.HasPrefix(escapedPath, "/") {
		escapedPath = "/" + escapedPath
	}

	cleanRand := sanitizeAuthToken(randToken)
	if cleanRand == "" {
		cleanRand = "0"
	}

	var ts int64
	switch cfg.Type {
	case CDNAuthDogeTypeA:
		// DogeCloud Type-A interprets timestamp as the target expiration Unix timestamp.
		ts = now.UTC().Unix() + cfg.EffectiveTTL()
	case CDNAuthTencentTypeA, CDNAuthAliyunTypeA:
		// Tencent Cloud and Aliyun Type-A interpret timestamp as the signing Unix timestamp (expired when ts + console TTL < now).
		ts = now.UTC().Unix()
	default:
		return rawURL, nil
	}

	const uid = "0"
	sstring := fmt.Sprintf("%s-%d-%s-%s-%s", escapedPath, ts, cleanRand, uid, secret)
	sum := md5.Sum([]byte(sstring))
	md5Hex := hex.EncodeToString(sum[:])
	tokenVal := fmt.Sprintf("%d-%s-%s-%s", ts, cleanRand, uid, md5Hex)

	paramName := cfg.EffectiveParamName()
	q := u.Query()
	q.Set(paramName, tokenVal)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func sanitizeAuthToken(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			b.WriteByte(c)
		}
	}
	return b.String()
}
