-- 0024_livery_v3.sql
-- 涂装系统 v3 全面升级：
-- 1. livery_submissions 支持 base_bundle_version（市场变更草稿自动失效）、draft_backup_json（编辑会话撤销）、draft_expired 状态
-- 2. 唯一部分索引强制：单审核员最多同时认领 1 单；同一涂装同时仅允许 1 个在审更新请求（pending/claimed）
-- 3. livery_feedbacks 支持原创涂装双向流（source/pack_is_original/author_id/author_reply/author_handled_at）与扩展状态
-- 4. 新增统一违规记录表 livery_violation_records 并从历史表幂等回填

-- 1. livery_submissions 扩展
ALTER TABLE livery_submissions ADD COLUMN IF NOT EXISTS base_bundle_version BIGINT;
ALTER TABLE livery_submissions ADD COLUMN IF NOT EXISTS draft_backup_json   JSONB;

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
    CHECK (status IN ('draft', 'draft_expired', 'pending', 'claimed', 'approved', 'rejected_editable', 'deleted_violation', 'withdrawn'));

-- 先释放已过期的认领，并清理可能存在的多余并发认领/重复在审更新以保证唯一索引安全创建
UPDATE livery_submissions
SET status = 'pending', claimed_by = NULL, claim_expires_at = NULL, updated_at = now()
WHERE status = 'claimed' AND (claim_expires_at IS NULL OR claim_expires_at <= now());

WITH ranked_claims AS (
    SELECT id,
           ROW_NUMBER() OVER (PARTITION BY claimed_by ORDER BY updated_at DESC, id DESC) AS rn
    FROM livery_submissions
    WHERE status = 'claimed' AND claimed_by IS NOT NULL
)
UPDATE livery_submissions s
SET status = 'pending', claimed_by = NULL, claim_expires_at = NULL, updated_at = now()
FROM ranked_claims rc
WHERE s.id = rc.id AND rc.rn > 1;

CREATE UNIQUE INDEX IF NOT EXISTS uq_livery_submissions_one_claim_per_mod
    ON livery_submissions (claimed_by)
    WHERE status = 'claimed' AND claimed_by IS NOT NULL;

WITH ranked_pack_updates AS (
    SELECT id,
           ROW_NUMBER() OVER (PARTITION BY target_pack_id ORDER BY created_at ASC, id ASC) AS rn
    FROM livery_submissions
    WHERE target_pack_id IS NOT NULL AND status IN ('pending', 'claimed')
)
UPDATE livery_submissions s
SET status = 'draft', claimed_by = NULL, claim_expires_at = NULL, updated_at = now()
FROM ranked_pack_updates rpu
WHERE s.id = rpu.id AND rpu.rn > 1;

CREATE UNIQUE INDEX IF NOT EXISTS uq_livery_submissions_one_active_update_per_pack
    ON livery_submissions (target_pack_id)
    WHERE target_pack_id IS NOT NULL AND status IN ('pending', 'claimed');

-- 回填未设置 base_bundle_version 的存量更新草稿
UPDATE livery_submissions s
SET base_bundle_version = p.bundle_version
FROM livery_packs p
WHERE s.target_pack_id = p.id
  AND s.base_bundle_version IS NULL
  AND s.status IN ('draft', 'rejected_editable', 'pending', 'claimed');

-- 2. livery_feedbacks 扩展（原创双向流）
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS source            TEXT NOT NULL DEFAULT 'user';
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS pack_is_original  BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS author_id         UUID REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS author_reply      TEXT NOT NULL DEFAULT '';
ALTER TABLE livery_feedbacks ADD COLUMN IF NOT EXISTS author_handled_at TIMESTAMPTZ;

UPDATE livery_feedbacks f
SET pack_is_original = (p.category = 'fictional' AND p.is_original),
    author_id        = p.owner_user_id
FROM livery_packs p
WHERE f.pack_id = p.id
  AND (f.author_id IS NULL OR f.pack_is_original IS DISTINCT FROM (p.category = 'fictional' AND p.is_original));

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
              OR pg_get_constraintdef(oid) LIKE '%source%'
          )
    ) LOOP
        EXECUTE format('ALTER TABLE livery_feedbacks DROP CONSTRAINT IF EXISTS %I', r.conname);
    END LOOP;
END $$;

ALTER TABLE livery_feedbacks
    ADD CONSTRAINT livery_feedbacks_source_check
    CHECK (source IN ('user', 'moderator'));

ALTER TABLE livery_feedbacks
    ADD CONSTRAINT livery_feedbacks_status_check
    CHECK (status IN (
        'pending',
        'resolved',
        'rejected',
        'invalid_punished',
        'forwarded_to_author',
        'author_resolved',
        'author_rejected',
        'author_punished'
    ));

CREATE INDEX IF NOT EXISTS idx_livery_feedbacks_author
    ON livery_feedbacks (author_id, status, updated_at DESC);

-- 3. 统一违规记录表（供审核列表/审核预览/反馈处理展示历史违规记录）
CREATE TABLE IF NOT EXISTS livery_violation_records (
    id           UUID PRIMARY KEY,
    user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_type  TEXT NOT NULL CHECK (source_type IN ('submission', 'feedback_reporter', 'feedback_author', 'pack_ruling', 'admin')),
    source_id    UUID,
    reason       TEXT NOT NULL DEFAULT '',
    penalty_kind TEXT NOT NULL CHECK (penalty_kind IN ('none', 'cooldown', 'livery_ban', 'paddock_ban', 'feedback_cooldown', 'feedback_ban')),
    penalty_days INTEGER NOT NULL DEFAULT 0,
    actor_name   TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_livery_violation_records_user
    ON livery_violation_records (user_id, created_at DESC);

INSERT INTO livery_violation_records (id, user_id, source_type, source_id, reason, penalty_kind, penalty_days, actor_name, created_at)
SELECT s.id, s.submitter_id, 'submission', s.id, s.review_reason, s.penalty_kind, s.penalty_days,
       COALESCE(ru.username, ''), COALESCE(s.reviewed_at, s.updated_at, s.created_at)
FROM livery_submissions s
LEFT JOIN users ru ON ru.id = s.reviewed_by
WHERE s.status = 'deleted_violation'
  AND s.penalty_kind <> 'none'
ON CONFLICT (id) DO NOTHING;

INSERT INTO livery_violation_records (id, user_id, source_type, source_id, reason, penalty_kind, penalty_days, actor_name, created_at)
SELECT f.id, f.reporter_id, 'feedback_reporter', f.id, f.handle_note, f.penalty_kind, f.penalty_days,
       COALESCE(hu.username, ''), COALESCE(f.handled_at, f.updated_at, f.created_at)
FROM livery_feedbacks f
LEFT JOIN users hu ON hu.id = f.handled_by
WHERE f.status = 'invalid_punished'
  AND f.penalty_kind <> 'none'
ON CONFLICT (id) DO NOTHING;
