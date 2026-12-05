-- 0022_livery_feedbacks.sql
-- 涂装问题反馈表：支持用户向审核员反馈在架涂装问题、审核员/后台核实处理或处罚无效反馈。

CREATE TABLE IF NOT EXISTS livery_feedbacks (
    id           UUID PRIMARY KEY,
    pack_id      UUID REFERENCES livery_packs(id) ON DELETE SET NULL,
    pack_title   TEXT NOT NULL DEFAULT '',
    reporter_id  UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    content      TEXT NOT NULL,
    status       TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'resolved', 'invalid_punished')),
    handled_by   UUID REFERENCES users(id) ON DELETE SET NULL,
    handle_note  TEXT NOT NULL DEFAULT '',
    penalty_kind TEXT NOT NULL DEFAULT 'none' CHECK (penalty_kind IN ('none', 'cooldown', 'livery_ban', 'paddock_ban')),
    penalty_days INTEGER NOT NULL DEFAULT 0,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    handled_at   TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_livery_feedbacks_status_created
    ON livery_feedbacks (status, created_at ASC);
CREATE INDEX IF NOT EXISTS idx_livery_feedbacks_reporter_updated
    ON livery_feedbacks (reporter_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_livery_feedbacks_pack
    ON livery_feedbacks (pack_id, created_at DESC);
