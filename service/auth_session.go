package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrSessionInvalid  = errors.New("登录会话无效")
	ErrSessionRevoked  = errors.New("登录会话已失效，请重新登录")
	ErrSessionMismatch = errors.New("登录会话不匹配")
	ErrRefreshRace     = errors.New("刷新令牌并发冲突，请重试")
)

var jwtSecret string

// SetJWTSecret configures the server HMAC secret used to sign admin access JWTs.
func SetJWTSecret(secret string) {
	jwtSecret = secret
}

// AuthClaims defines claims embedded in short-lived Bearer access JWTs.
type AuthClaims struct {
	SID              string `json:"sid"`
	AdminID          string `json:"uid"`
	SessionVersion   int64  `json:"ver"`
	AdminAuthVersion int64  `json:"aver"`
	Role             int    `json:"role"`
	jwt.RegisteredClaims
}

// AuthUserDTO mirrors NewAPI's AuthUser store shape adapted for Paddock admins.
type AuthUserDTO struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        int    `json:"role"`
}

// LoginSessionDTO mirrors NewAPI's session info returned to the frontend.
type LoginSessionDTO struct {
	SID          string `json:"sid"`
	Version      int64  `json:"version"`
	LoginMethod  string `json:"login_method"`
	IP           string `json:"ip"`
	UserAgent    string `json:"user_agent"`
	CreatedAt    int64  `json:"created_at"`
	LastActiveAt int64  `json:"last_active_at"`
	ExpiresAt    int64  `json:"expires_at"`
	Current      bool   `json:"current"`
}

// AuthBundle mirrors NewAPI's AuthBundle returned by /api/user/login and /api/user/auth/refresh.
type AuthBundle struct {
	User            AuthUserDTO     `json:"user"`
	AccessToken     string          `json:"access_token"`
	TokenType       string          `json:"token_type"`
	AccessExpiresAt int64           `json:"access_expires_at"`
	Session         LoginSessionDTO `json:"session"`
}

type refreshReplayEntry struct {
	curHash    string
	nextSecret string
	bundle     *AuthBundle
	expiresAt  time.Time
}

var (
	replayMu    sync.Mutex
	replayCache = map[string]refreshReplayEntry{}
)

// CreateAdminSession creates a persistent multi-device admin session + signed access JWT + refresh cookie value.
func CreateAdminSession(ctx context.Context, pool *pgxpool.Pool, admin *model.Admin, method, ip, userAgent string) (*AuthBundle, string, error) {
	model.PruneExpiredAdminSessions(ctx, pool, admin.ID)

	refreshSecret, err := common.GenerateToken(48)
	if err != nil {
		return nil, "", err
	}
	now := time.Now()
	nowUnix := now.Unix()
	sid := uuid.NewString()
	sess := &model.AdminAuthSession{
		SID:              sid,
		AdminID:          admin.ID,
		SessionVersion:   1,
		AdminAuthVersion: admin.AuthVersion,
		Status:           constant.SessionStatusActive,
		RefreshHash:      common.SHA256HexString(refreshSecret),
		LoginMethod:      truncateMeta(method, 32),
		IP:               truncateMeta(ip, 64),
		UserAgent:        truncateMeta(userAgent, 512),
		CreatedAt:        nowUnix,
		LastActiveAt:     nowUnix,
		ExpiresAt:        now.Add(constant.RefreshTokenTTL).Unix(),
	}
	if err := model.CreateAdminAuthSession(ctx, pool, sess); err != nil {
		return nil, "", err
	}
	bundle, err := buildAuthBundle(admin, sess, true)
	if err != nil {
		_ = model.RevokeAdminAuthSession(ctx, pool, admin.ID, sid, "token_issue_failed")
		return nil, "", err
	}
	return bundle, sid + "." + refreshSecret, nil
}

// RefreshAdminSession rotates the refresh secret in-place and mints a fresh access token.
func RefreshAdminSession(ctx context.Context, pool *pgxpool.Pool, rawRefresh, expectedSID, ip, ua string) (*AuthBundle, string, error) {
	sid, secret, ok := strings.Cut(strings.TrimSpace(rawRefresh), ".")
	if !ok || sid == "" || secret == "" {
		return nil, "", ErrSessionInvalid
	}
	if expectedSID != "" && expectedSID != sid {
		return nil, "", ErrSessionMismatch
	}
	curHash := common.SHA256HexString(secret)

	// Check tight concurrent refresh replay cache first.
	replayMu.Lock()
	if entry, exists := replayCache[sid]; exists && time.Now().Before(entry.expiresAt) && entry.curHash == curHash {
		replayMu.Unlock()
		return entry.bundle, sid + "." + entry.nextSecret, nil
	}
	replayMu.Unlock()

	sess, err := model.GetAdminAuthSession(ctx, pool, sid)
	if err != nil {
		return nil, "", ErrSessionInvalid
	}
	now := time.Now()
	if sess.Status != constant.SessionStatusActive || sess.RevokedAt != 0 || sess.ExpiresAt <= now.Unix() {
		return nil, "", ErrSessionRevoked
	}
	admin, err := model.GetAdminByID(ctx, pool, sess.AdminID)
	if err != nil {
		return nil, "", ErrSessionRevoked
	}
	if admin.AuthVersion != sess.AdminAuthVersion {
		_ = model.RevokeAdminAuthSession(ctx, pool, admin.ID, sess.SID, "credentials_changed")
		return nil, "", ErrSessionRevoked
	}

	nextSecret := deriveNextRefreshSecret(sid, secret)
	nextHash := common.SHA256HexString(nextSecret)
	newExp := now.Add(constant.RefreshTokenTTL).Unix()

	rotated, err := model.RotateAdminSessionRefresh(
		ctx, pool, sid, curHash, nextHash, now.Unix(), newExp,
		truncateMeta(ip, 64), truncateMeta(ua, 512),
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", ErrSessionRevoked
		}
		return nil, "", err
	}

	bundle, err := buildAuthBundle(admin, rotated, true)
	if err != nil {
		return nil, "", err
	}

	replayMu.Lock()
	replayCache[sid] = refreshReplayEntry{
		curHash:    curHash,
		nextSecret: nextSecret,
		bundle:     bundle,
		expiresAt:  now.Add(time.Duration(constant.RefreshReplayWindowSec) * time.Second),
	}
	replayMu.Unlock()

	return bundle, sid + "." + nextSecret, nil
}

// ParseAndValidateAccessToken verifies JWT signature and live session state against DB.
func ParseAndValidateAccessToken(ctx context.Context, pool *pgxpool.Pool, tokenStr string) (*model.Admin, *model.AdminAuthSession, error) {
	if jwtSecret == "" {
		return nil, nil, ErrSessionInvalid
	}
	claims := &AuthClaims{}
	parsed, err := jwt.ParseWithClaims(tokenStr, claims, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return []byte(jwtSecret), nil
	})
	if err != nil || !parsed.Valid {
		return nil, nil, ErrSessionInvalid
	}
	adminID, err := uuid.Parse(claims.AdminID)
	if err != nil {
		return nil, nil, ErrSessionInvalid
	}
	sess, err := model.GetAdminAuthSession(ctx, pool, claims.SID)
	if err != nil {
		return nil, nil, ErrSessionRevoked
	}
	nowUnix := time.Now().Unix()
	if sess.Status != constant.SessionStatusActive || sess.RevokedAt != 0 || sess.ExpiresAt <= nowUnix ||
		sess.SessionVersion != claims.SessionVersion || sess.AdminAuthVersion != claims.AdminAuthVersion ||
		sess.AdminID != adminID {
		return nil, nil, ErrSessionRevoked
	}
	admin, err := model.GetAdminByID(ctx, pool, adminID)
	if err != nil || admin.AuthVersion != claims.AdminAuthVersion {
		return nil, nil, ErrSessionRevoked
	}
	return admin, sess, nil
}

// BuildAuthBundleForSession constructs an updated AuthBundle after username/credential changes.
func BuildAuthBundleForSession(admin *model.Admin, sess *model.AdminAuthSession) (*AuthBundle, error) {
	return buildAuthBundle(admin, sess, true)
}

func buildAuthBundle(admin *model.Admin, sess *model.AdminAuthSession, current bool) (*AuthBundle, error) {
	if jwtSecret == "" {
		return nil, errors.New("jwt secret not initialized")
	}
	now := time.Now()
	exp := now.Add(constant.AccessTokenTTL)
	claims := AuthClaims{
		SID:              sess.SID,
		AdminID:          admin.ID.String(),
		SessionVersion:   sess.SessionVersion,
		AdminAuthVersion: sess.AdminAuthVersion,
		Role:             constant.AdminRoleSuperAdmin,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   admin.ID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString([]byte(jwtSecret))
	if err != nil {
		return nil, err
	}
	display := admin.DisplayName
	if display == "" {
		display = admin.Username
	}
	return &AuthBundle{
		User: AuthUserDTO{
			ID:          admin.ID.String(),
			Username:    admin.Username,
			DisplayName: display,
			Role:        constant.AdminRoleSuperAdmin,
		},
		AccessToken:     signed,
		TokenType:       "Bearer",
		AccessExpiresAt: exp.Unix(),
		Session: LoginSessionDTO{
			SID:          sess.SID,
			Version:      sess.SessionVersion,
			LoginMethod:  sess.LoginMethod,
			IP:           sess.IP,
			UserAgent:    sess.UserAgent,
			CreatedAt:    sess.CreatedAt,
			LastActiveAt: sess.LastActiveAt,
			ExpiresAt:    sess.ExpiresAt,
			Current:      current,
		},
	}, nil
}

func deriveNextRefreshSecret(sid, curSecret string) string {
	mac := hmac.New(sha256.New, []byte(jwtSecret))
	mac.Write([]byte(sid))
	mac.Write([]byte(":"))
	mac.Write([]byte(curSecret))
	return hex.EncodeToString(mac.Sum(nil))
}

func isHTTPSRequest(c *gin.Context) bool {
	if c.Request.TLS != nil {
		return true
	}
	return strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")
}

// WriteRefreshCookies writes HttpOnly refresh cookie scoped to /api/user/auth + JS hint cookie scoped to /.
func WriteRefreshCookies(c *gin.Context, rawRefresh string) {
	maxAge := int(constant.RefreshTokenTTL.Seconds())
	secure := isHTTPSRequest(c)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(constant.AdminRefreshCookieName, rawRefresh, maxAge, "/api/user/auth", "", secure, true)
	c.SetCookie(constant.AdminSessionHintCookie, "1", maxAge, "/", "", secure, false)
}

// ClearRefreshCookies clears both refresh and session hint cookies.
func ClearRefreshCookies(c *gin.Context) {
	secure := isHTTPSRequest(c)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(constant.AdminRefreshCookieName, "", -1, "/api/user/auth", "", secure, true)
	c.SetCookie(constant.AdminSessionHintCookie, "", -1, "/", "", secure, false)
}

func truncateMeta(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max]
}
