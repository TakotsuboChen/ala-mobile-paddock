package model

import (
	"context"
	"errors"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Admin represents an administrator account in admins table.
type Admin struct {
	ID          uuid.UUID `json:"id"`
	Username    string    `json:"username"`
	PassHash    string    `json:"-"`
	DisplayName string    `json:"display_name"`
	AuthVersion int64     `json:"auth_version"`
	CreatedAt   time.Time `json:"created_at"`
}

// AdminAuthSession represents an active/revoked NewAPI-style admin login session.
type AdminAuthSession struct {
	SID              string    `json:"sid"`
	AdminID          uuid.UUID `json:"admin_id"`
	SessionVersion   int64     `json:"session_version"`
	AdminAuthVersion int64     `json:"admin_auth_version"`
	Status           int16     `json:"status"`
	RefreshHash      string    `json:"-"`
	LoginMethod      string    `json:"login_method"`
	IP               string    `json:"ip"`
	UserAgent        string    `json:"user_agent"`
	CreatedAt        int64     `json:"created_at"`
	LastActiveAt     int64     `json:"last_active_at"`
	ExpiresAt        int64     `json:"expires_at"`
	RevokedAt        int64     `json:"revoked_at"`
	RevokeReason     string    `json:"revoke_reason,omitempty"`
}

// EnsureBootstrapAdmin creates an initial admin ONLY when admins table is empty.
// Production databases with existing admins (e.g. Takotsubo) are never altered.
func EnsureBootstrapAdmin(ctx context.Context, pool *pgxpool.Pool, username, password string) error {
	var count int64
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM admins`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	if username == "" {
		username = "admin"
	}
	if password == "" {
		return errors.New("admins table is empty and PADDOCK_ADMIN_PASS is not set")
	}
	hash, err := common.HashPassword(password)
	if err != nil {
		return err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO admins (id, username, pass_hash, display_name, auth_version)
		VALUES ($1, $2, $3, $4, 1)
		ON CONFLICT (username) DO NOTHING
	`, id, username, hash, username)
	if err == nil {
		common.SysInfo("auth", "bootstrapped initial admin user %q", username)
	}
	return err
}

// GetAdminByUsername loads an admin by exact username.
func GetAdminByUsername(ctx context.Context, pool *pgxpool.Pool, username string) (*Admin, error) {
	var a Admin
	err := pool.QueryRow(ctx, `
		SELECT id, username, pass_hash, COALESCE(NULLIF(display_name, ''), username), auth_version, created_at
		FROM admins
		WHERE username = $1
	`, username).Scan(&a.ID, &a.Username, &a.PassHash, &a.DisplayName, &a.AuthVersion, &a.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// GetAdminByID loads an admin by UUID.
func GetAdminByID(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) (*Admin, error) {
	var a Admin
	err := pool.QueryRow(ctx, `
		SELECT id, username, pass_hash, COALESCE(NULLIF(display_name, ''), username), auth_version, created_at
		FROM admins
		WHERE id = $1
	`, id).Scan(&a.ID, &a.Username, &a.PassHash, &a.DisplayName, &a.AuthVersion, &a.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// CreateAdminAuthSession inserts a new active admin session row and returns it.
func CreateAdminAuthSession(ctx context.Context, pool *pgxpool.Pool, sess *AdminAuthSession) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO admin_auth_sessions (
			sid, admin_id, session_version, admin_auth_version, status,
			refresh_hash, login_method, ip, user_agent, created_at, last_active_at, expires_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
	`, sess.SID, sess.AdminID, sess.SessionVersion, sess.AdminAuthVersion, sess.Status,
		sess.RefreshHash, sess.LoginMethod, sess.IP, sess.UserAgent,
		sess.CreatedAt, sess.LastActiveAt, sess.ExpiresAt)
	return err
}

// GetAdminAuthSession loads a session row by SID.
func GetAdminAuthSession(ctx context.Context, pool *pgxpool.Pool, sid string) (*AdminAuthSession, error) {
	var s AdminAuthSession
	err := pool.QueryRow(ctx, `
		SELECT sid, admin_id, session_version, admin_auth_version, status,
		       refresh_hash, login_method, ip, user_agent,
		       created_at, last_active_at, expires_at, revoked_at, revoke_reason
		FROM admin_auth_sessions
		WHERE sid = $1
	`, sid).Scan(
		&s.SID, &s.AdminID, &s.SessionVersion, &s.AdminAuthVersion, &s.Status,
		&s.RefreshHash, &s.LoginMethod, &s.IP, &s.UserAgent,
		&s.CreatedAt, &s.LastActiveAt, &s.ExpiresAt, &s.RevokedAt, &s.RevokeReason,
	)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// RotateAdminSessionRefresh atomically verifies the refresh hash and rotates session_version & hash.
func RotateAdminSessionRefresh(ctx context.Context, pool *pgxpool.Pool, sid, curHash, nextHash string, nowUnix, newExpiresAt int64, ip, ua string) (*AdminAuthSession, error) {
	var s AdminAuthSession
	err := pool.QueryRow(ctx, `
		UPDATE admin_auth_sessions
		SET refresh_hash = $3,
		    session_version = session_version + 1,
		    last_active_at = $4,
		    expires_at = $5,
		    ip = CASE WHEN $6 <> '' THEN $6 ELSE ip END,
		    user_agent = CASE WHEN $7 <> '' THEN $7 ELSE user_agent END
		WHERE sid = $1
		  AND refresh_hash = $2
		  AND status = $8
		  AND revoked_at = 0
		  AND expires_at > $4
		RETURNING sid, admin_id, session_version, admin_auth_version, status,
		          refresh_hash, login_method, ip, user_agent,
		          created_at, last_active_at, expires_at, revoked_at, revoke_reason
	`, sid, curHash, nextHash, nowUnix, newExpiresAt, ip, ua, constant.SessionStatusActive).Scan(
		&s.SID, &s.AdminID, &s.SessionVersion, &s.AdminAuthVersion, &s.Status,
		&s.RefreshHash, &s.LoginMethod, &s.IP, &s.UserAgent,
		&s.CreatedAt, &s.LastActiveAt, &s.ExpiresAt, &s.RevokedAt, &s.RevokeReason,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, pgx.ErrNoRows
	}
	return &s, err
}

// RevokeAdminAuthSession revokes a single admin session by SID.
func RevokeAdminAuthSession(ctx context.Context, pool *pgxpool.Pool, adminID uuid.UUID, sid, reason string) error {
	now := time.Now().Unix()
	_, err := pool.Exec(ctx, `
		UPDATE admin_auth_sessions
		SET status = $1, revoked_at = $2, revoke_reason = $3
		WHERE sid = $4 AND admin_id = $5 AND status = $6
	`, constant.SessionStatusRevoked, now, reason, sid, adminID, constant.SessionStatusActive)
	return err
}

// RevokeOtherAdminSessions revokes all active sessions for adminID except keepSID.
func RevokeOtherAdminSessions(ctx context.Context, pool *pgxpool.Pool, adminID uuid.UUID, keepSID, reason string) (int64, error) {
	now := time.Now().Unix()
	tag, err := pool.Exec(ctx, `
		UPDATE admin_auth_sessions
		SET status = $1, revoked_at = $2, revoke_reason = $3
		WHERE admin_id = $4 AND sid <> $5 AND status = $6
	`, constant.SessionStatusRevoked, now, reason, adminID, keepSID, constant.SessionStatusActive)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ListActiveAdminSessions lists active non-expired sessions for adminID.
func ListActiveAdminSessions(ctx context.Context, pool *pgxpool.Pool, adminID uuid.UUID) ([]AdminAuthSession, error) {
	now := time.Now().Unix()
	rows, err := pool.Query(ctx, `
		SELECT sid, admin_id, session_version, admin_auth_version, status,
		       refresh_hash, login_method, ip, user_agent,
		       created_at, last_active_at, expires_at, revoked_at, revoke_reason
		FROM admin_auth_sessions
		WHERE admin_id = $1 AND status = $2 AND revoked_at = 0 AND expires_at > $3
		ORDER BY last_active_at DESC
	`, adminID, constant.SessionStatusActive, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []AdminAuthSession
	for rows.Next() {
		var s AdminAuthSession
		if err := rows.Scan(
			&s.SID, &s.AdminID, &s.SessionVersion, &s.AdminAuthVersion, &s.Status,
			&s.RefreshHash, &s.LoginMethod, &s.IP, &s.UserAgent,
			&s.CreatedAt, &s.LastActiveAt, &s.ExpiresAt, &s.RevokedAt, &s.RevokeReason,
		); err != nil {
			return nil, err
		}
		list = append(list, s)
	}
	return list, rows.Err()
}

// PruneExpiredAdminSessions keeps admin_auth_sessions clean on login/cleanup.
func PruneExpiredAdminSessions(ctx context.Context, pool *pgxpool.Pool, adminID uuid.UUID) {
	now := time.Now().Unix()
	_, _ = pool.Exec(ctx, `
		DELETE FROM admin_auth_sessions
		WHERE admin_id = $1 AND (expires_at <= $2 OR (revoked_at > 0 AND revoked_at < $2 - 86400*30))
	`, adminID, now)
}
