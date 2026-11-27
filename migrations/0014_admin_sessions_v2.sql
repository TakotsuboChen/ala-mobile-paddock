-- 0014: Go / NewAPI 架构升级 —— 多端管理员会话与安全版本控制。
-- 幂等执行，保留全部既有表与线上数据（users / laps / best_laps / records / configs / admins）。

ALTER TABLE admins ADD COLUMN IF NOT EXISTS auth_version BIGINT NOT NULL DEFAULT 1;
ALTER TABLE admins ADD COLUMN IF NOT EXISTS display_name TEXT NOT NULL DEFAULT '';
ALTER TABLE admins ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

CREATE TABLE IF NOT EXISTS admin_auth_sessions (
    sid                TEXT PRIMARY KEY,
    admin_id           UUID NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
    session_version    BIGINT NOT NULL DEFAULT 1,
    admin_auth_version BIGINT NOT NULL DEFAULT 1,
    status             SMALLINT NOT NULL DEFAULT 1,
    refresh_hash       TEXT NOT NULL,
    login_method       TEXT NOT NULL DEFAULT 'password',
    ip                 TEXT NOT NULL DEFAULT '',
    user_agent         TEXT NOT NULL DEFAULT '',
    created_at         BIGINT NOT NULL,
    last_active_at     BIGINT NOT NULL,
    expires_at         BIGINT NOT NULL,
    revoked_at         BIGINT NOT NULL DEFAULT 0,
    revoke_reason      TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_admin_auth_sessions_admin_status
    ON admin_auth_sessions(admin_id, status, expires_at);
