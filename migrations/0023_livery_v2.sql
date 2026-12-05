-- 0023_livery_v2.sql
-- 涂装系统 v2 增强：
-- 1. 反馈处罚与涂装上传处罚隔离（users 新增 feedback_ban_until / feedback_banned / feedback_ban_reason）
-- 2. 原创虚构涂装标识（livery_packs.is_original）与提交单证明图/上架对应版本号快照
-- 3. 提交单支持 withdrawn（用户主动撤回保留记录）；反馈支持 rejected（不予受理）及 feedback_cooldown / feedback_ban 处罚

-- 1. users 独立反馈处罚字段
ALTER TABLE users ADD COLUMN IF NOT EXISTS feedback_ban_until  TIMESTAMPTZ;
ALTER TABLE users ADD COLUMN IF NOT EXISTS feedback_banned     BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN IF NOT EXISTS feedback_ban_reason TEXT NOT NULL DEFAULT '';

-- 2. livery_packs 原创标记
ALTER TABLE livery_packs ADD COLUMN IF NOT EXISTS is_original BOOLEAN NOT NULL DEFAULT FALSE;

-- 3. livery_submissions 扩展列与状态约束
ALTER TABLE livery_submissions ADD COLUMN IF NOT EXISTS approved_bundle_version BIGINT;
ALTER TABLE livery_submissions ADD COLUMN IF NOT EXISTS proof_images_json       JSONB NOT NULL DEFAULT '[]'::jsonb;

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
    CHECK (status IN ('draft', 'pending', 'claimed', 'approved', 'rejected_editable', 'deleted_violation', 'withdrawn'));

WITH latest_approved AS (
    SELECT DISTINCT ON (target_pack_id) id
    FROM livery_submissions
    WHERE status = 'approved' AND target_pack_id IS NOT NULL
    ORDER BY target_pack_id, COALESCE(reviewed_at, updated_at) DESC, id DESC
)
UPDATE livery_submissions s
SET approved_bundle_version = p.bundle_version
FROM livery_packs p, latest_approved la
WHERE s.id = la.id
  AND p.id = s.target_pack_id
  AND s.approved_bundle_version IS NULL;

-- 4. livery_feedbacks 状态与处罚约束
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
              OR pg_get_constraintdef(oid) LIKE '%penalty_kind%'
          )
    ) LOOP
        EXECUTE format('ALTER TABLE livery_feedbacks DROP CONSTRAINT IF EXISTS %I', r.conname);
    END LOOP;
END $$;

ALTER TABLE livery_feedbacks
    ADD CONSTRAINT livery_feedbacks_status_check
    CHECK (status IN ('pending', 'resolved', 'rejected', 'invalid_punished'));

ALTER TABLE livery_feedbacks
    ADD CONSTRAINT livery_feedbacks_penalty_kind_check
    CHECK (penalty_kind IN ('none', 'cooldown', 'livery_ban', 'paddock_ban', 'feedback_cooldown', 'feedback_ban'));
