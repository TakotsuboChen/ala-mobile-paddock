-- 0026_livery_v4_quota_async_claims.sql
-- 涂装系统 v4 升级：
-- 1. 异步上架中间状态 publishing、审核直接撤回状态 mod_removed 与对应部分唯一索引
-- 2. 反馈认领机制（单审核员最多认领 1 条）与赞助提额证明流程（feedback_type / proof_images_json / 账本表）
-- 3. 涂装月度下载流量配额表与可调后台配置项

-- 1. livery_submissions 状态与唯一索引升级
DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN (
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'livery_submissions'::regclass
          AND contype = 'c'
          AND pg_get_constraintdef(oid) LIKE '%status%'
    ) LOOP
        EXECUTE format('ALTER TABLE livery_submissions DROP CONSTRAINT IF EXISTS %I', r.conname);
    END LOOP;
END $$;

ALTER TABLE livery_submissions
    ADD CONSTRAINT livery_submissions_status_check
    CHECK (status IN (
        'draft',
        'draft_expired',
        'pending',
        'claimed',
        'publishing',
        'approved',
        'rejected_editable',
        'deleted_violation',
        'withdrawn',
        'mod_removed'
    ));

DROP INDEX IF EXISTS uq_livery_submissions_one_active_update_per_pack;
CREATE UNIQUE INDEX uq_livery_submissions_one_active_update_per_pack
    ON livery_submissions (target_pack_id)
    WHERE target_pack_id IS NOT NULL AND status IN ('pending', 'claimed', 'publishing');

-- 2. livery_feedbacks 扩展：认领 + 赞助证明审核
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS feedback_type        TEXT NOT NULL DEFAULT 'pack_issue';
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS claimed_by           UUID REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS claim_expires_at     TIMESTAMPTZ;
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS proof_images_json    JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS sponsor_amount_cents INTEGER NOT NULL DEFAULT 0;
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS granted_bonus_bytes  BIGINT NOT NULL DEFAULT 0;

DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN (
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'livery_feedbacks'::regclass
          AND contype = 'c'
          AND (
              pg_get_constraintdef(oid) LIKE '%status%'
              OR pg_get_constraintdef(oid) LIKE '%feedback_type%'
          )
    ) LOOP
        EXECUTE format('ALTER TABLE livery_feedbacks DROP CONSTRAINT IF EXISTS %I', r.conname);
    END LOOP;
END $$;

ALTER TABLE livery_feedbacks
    ADD CONSTRAINT livery_feedbacks_type_check
    CHECK (feedback_type IN ('pack_issue', 'sponsor_proof'));

ALTER TABLE livery_feedbacks
    ADD CONSTRAINT livery_feedbacks_status_check
    CHECK (status IN (
        'pending',
        'claimed',
        'resolved',
        'rejected',
        'invalid_punished',
        'forwarded_to_author',
        'author_resolved',
        'author_rejected',
        'author_punished',
        'sponsor_approved',
        'sponsor_unverified'
    ));

CREATE UNIQUE INDEX IF NOT EXISTS uq_livery_feedbacks_one_claim_per_mod
    ON livery_feedbacks (claimed_by)
    WHERE status = 'claimed' AND claimed_by IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_livery_feedbacks_type_status
    ON livery_feedbacks (feedback_type, status, created_at ASC);

-- 3. 月度下载流量使用记录与赞助永久提额账本
CREATE TABLE IF NOT EXISTS user_livery_quota_usage (
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    year_month TEXT NOT NULL,
    used_bytes BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, year_month)
);

CREATE TABLE IF NOT EXISTS user_livery_sponsor_grants (
    id           UUID PRIMARY KEY,
    user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    feedback_id  UUID REFERENCES livery_feedbacks(id) ON DELETE SET NULL,
    amount_cents INTEGER NOT NULL CHECK (amount_cents > 0),
    bonus_bytes  BIGINT NOT NULL CHECK (bonus_bytes > 0),
    verified_by  UUID REFERENCES users(id) ON DELETE SET NULL,
    actor_name   TEXT NOT NULL DEFAULT '',
    note         TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_user_livery_sponsor_grants_user
    ON user_livery_sponsor_grants (user_id, created_at DESC);

-- 4. 可随时调整的涂装下载流量配置（默认基础 200MB/月，每次含文件过审贡献 +20MB/月，每赞助 1 元 +20MB/月）
INSERT INTO configs (key, value) VALUES
    ('livery_monthly_base_quota_mb', '200'),
    ('livery_contrib_bonus_mb', '20'),
    ('livery_sponsor_bonus_mb_per_yuan', '20')
ON CONFLICT (key) DO NOTHING;
