-- 0027_livery_v5_locks_and_notes.sql
-- 涂装系统 v5 升级：
-- 1. 涂装编辑会话锁表 livery_edit_locks（进入分类/编辑即锁，退出或超时自动释放，审核通过/驳回后释放）
-- 2. livery_submissions.lock_key 及唯一部分索引（全新上传与更新在 pending/claimed/publishing 期间数据库级互斥）
-- 3. livery_packs.last_update_note 记录最近一次更新说明，供「我的下载」及详情页待更新展示

-- 1. 编辑会话实时锁表
CREATE TABLE IF NOT EXISTS livery_edit_locks (
    lock_key       TEXT PRIMARY KEY,
    holder_user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    session_id     UUID NOT NULL,
    submission_id  UUID REFERENCES livery_submissions(id) ON DELETE CASCADE,
    target_pack_id UUID REFERENCES livery_packs(id) ON DELETE CASCADE,
    title_preview  TEXT NOT NULL DEFAULT '',
    acquired_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at     TIMESTAMPTZ NOT NULL DEFAULT (now() + interval '90 seconds')
);

CREATE INDEX IF NOT EXISTS idx_livery_edit_locks_expires
    ON livery_edit_locks (expires_at);

CREATE INDEX IF NOT EXISTS idx_livery_edit_locks_session
    ON livery_edit_locks (session_id);

-- 2. 提交单活跃锁键：覆盖全新上传（real_regular / real_special / fictional 同名）与已有套装更新
ALTER TABLE livery_submissions ADD COLUMN IF NOT EXISTS lock_key TEXT;

UPDATE livery_submissions
SET lock_key = CASE
    WHEN target_pack_id IS NOT NULL THEN 'pack:' || target_pack_id::text
    WHEN meta_json->>'category' = 'real_regular'
         AND COALESCE(meta_json->>'season_year', '') <> ''
         AND COALESCE(meta_json->>'era', '') <> ''
        THEN 'real_regular:' || (meta_json->>'season_year') || ':' || (meta_json->>'era')
    WHEN meta_json->>'category' = 'real_special'
         AND COALESCE(meta_json->>'season_year', '') <> ''
         AND COALESCE(meta_json->>'gp_id', '') <> ''
         AND COALESCE(meta_json->>'era', '') <> ''
        THEN 'real_special:' || (meta_json->>'season_year') || ':' || (meta_json->>'gp_id') || ':' || (meta_json->>'era')
    WHEN meta_json->>'category' = 'fictional'
         AND btrim(COALESCE(meta_json->>'title', '')) <> ''
        THEN 'fictional:' || lower(regexp_replace(btrim(meta_json->>'title'), '\s+', ' ', 'g'))
    ELSE NULL
END
WHERE status IN ('pending', 'claimed', 'publishing')
  AND lock_key IS NULL;

-- 若历史测试库中偶有同名重复待审记录，仅保留最新一条 lock_key 以安全建索引
WITH ranked_dup AS (
    SELECT id,
           ROW_NUMBER() OVER (PARTITION BY lock_key ORDER BY updated_at DESC, created_at DESC) AS rn
    FROM livery_submissions
    WHERE lock_key IS NOT NULL
      AND status IN ('pending', 'claimed', 'publishing')
)
UPDATE livery_submissions s
SET lock_key = NULL
FROM ranked_dup d
WHERE s.id = d.id AND d.rn > 1;

CREATE UNIQUE INDEX IF NOT EXISTS uq_livery_submissions_active_lock_key
    ON livery_submissions (lock_key)
    WHERE lock_key IS NOT NULL AND status IN ('pending', 'claimed', 'publishing');

-- 3. 已上架涂装最近一次更新说明
ALTER TABLE livery_packs ADD COLUMN IF NOT EXISTS last_update_note TEXT NOT NULL DEFAULT '';

UPDATE livery_packs p
SET last_update_note = COALESCE(sub.note, '')
FROM (
    SELECT DISTINCT ON (target_pack_id)
           target_pack_id,
           btrim(COALESCE(meta_json->>'review_note', '')) AS note
    FROM livery_submissions
    WHERE target_pack_id IS NOT NULL
      AND status = 'approved'
      AND action_type <> 'create_pack'
      AND btrim(COALESCE(meta_json->>'review_note', '')) <> ''
    ORDER BY target_pack_id, reviewed_at DESC NULLS LAST, updated_at DESC
) sub
WHERE p.id = sub.target_pack_id
  AND btrim(p.last_update_note) = '';
