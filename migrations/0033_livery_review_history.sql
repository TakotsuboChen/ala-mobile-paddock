-- Immutable moderation review events so rejected_editable (and re-editable mod_removed)
-- decisions remain permanently visible in moderator history even after submitter withdrawal,
-- edit+resubmission, or draft expiration.

CREATE TABLE IF NOT EXISTS livery_submission_review_events (
    id                UUID PRIMARY KEY,
    submission_id     UUID REFERENCES livery_submissions(id) ON DELETE SET NULL,
    submitter_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    action_type       TEXT NOT NULL CHECK (action_type IN ('create_pack', 'merge_pack', 'update_item')),
    target_pack_id    UUID REFERENCES livery_packs(id) ON DELETE SET NULL,
    status            TEXT NOT NULL CHECK (status IN ('rejected_editable', 'mod_removed')),
    meta_json         JSONB NOT NULL DEFAULT '{}'::jsonb,
    items_json        JSONB NOT NULL DEFAULT '[]'::jsonb,
    proof_images_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    retained_keys     TEXT[] NOT NULL DEFAULT '{}'::text[],
    reviewed_by       UUID REFERENCES users(id) ON DELETE SET NULL,
    review_reason     TEXT NOT NULL DEFAULT '',
    penalty_kind      TEXT NOT NULL DEFAULT 'none' CHECK (penalty_kind IN ('none', 'cooldown', 'livery_ban', 'paddock_ban')),
    penalty_days      INTEGER NOT NULL DEFAULT 0,
    submitted_at      TIMESTAMPTZ NOT NULL,
    reviewed_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_livery_review_events_reviewed_at
    ON livery_submission_review_events (reviewed_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_livery_review_events_submission
    ON livery_submission_review_events (submission_id, reviewed_at DESC);
CREATE INDEX IF NOT EXISTS idx_livery_review_events_retained_keys
    ON livery_submission_review_events USING GIN (retained_keys);

-- 1) Backfill historical reject_livery decisions recorded in app_logs whose submission still exists.
INSERT INTO livery_submission_review_events (
    id, submission_id, submitter_id, action_type, target_pack_id, status,
    meta_json, items_json, proof_images_json, retained_keys,
    reviewed_by, review_reason, penalty_kind, penalty_days, submitted_at, reviewed_at
)
SELECT
    gen_random_uuid(),
    s.id,
    s.submitter_id,
    s.action_type,
    s.target_pack_id,
    'rejected_editable',
    s.meta_json,
    CASE
        WHEN s.status = 'rejected_editable' THEN COALESCE(
            (SELECT jsonb_agg(item - 'blob_key') FROM jsonb_array_elements(s.items_json) AS item),
            '[]'::jsonb
        )
        ELSE '[]'::jsonb
    END,
    CASE
        WHEN s.status = 'rejected_editable' THEN s.proof_images_json
        ELSE '[]'::jsonb
    END,
    CASE
        WHEN s.status = 'rejected_editable' THEN ARRAY(
            SELECT DISTINCT k FROM (
                SELECT item->>'preview_key' AS k FROM jsonb_array_elements(s.items_json) AS item
                UNION ALL
                SELECT pr->>'full_key' AS k FROM jsonb_array_elements(s.proof_images_json) AS pr
                UNION ALL
                SELECT pr->>'thumb_key' AS k FROM jsonb_array_elements(s.proof_images_json) AS pr
            ) t
            WHERE k IS NOT NULL AND k <> ''
        )
        ELSE '{}'::text[]
    END,
    CASE
        WHEN s.reviewed_at IS NOT NULL
         AND ABS(EXTRACT(EPOCH FROM (s.reviewed_at - l.created_at))) < 10
         AND s.review_reason <> ''
        THEN COALESCE(s.reviewed_by, u.id)
        ELSE u.id
    END,
    CASE
        WHEN s.reviewed_at IS NOT NULL
         AND ABS(EXTRACT(EPOCH FROM (s.reviewed_at - l.created_at))) < 10
         AND s.review_reason <> ''
        THEN s.review_reason
        ELSE COALESCE(NULLIF(substring(l.message FROM '（([^（）]*)）$'), ''), l.message)
    END,
    'none',
    0,
    s.created_at,
    CASE
        WHEN s.reviewed_at IS NOT NULL
         AND ABS(EXTRACT(EPOCH FROM (s.reviewed_at - l.created_at))) < 10
         AND s.review_reason <> ''
        THEN s.reviewed_at
        ELSE l.created_at
    END
FROM app_logs l
JOIN livery_submissions s
  ON (l.detail->>'submission_id') ~ '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'
 AND s.id = (l.detail->>'submission_id')::uuid
LEFT JOIN users u ON u.username = l.actor
WHERE l.category = 'livery'
  AND l.event = 'reject_livery'
  AND NOT EXISTS (
      SELECT 1 FROM livery_submission_review_events e
      WHERE e.submission_id = s.id
        AND e.status = 'rejected_editable'
        AND ABS(EXTRACT(EPOCH FROM (e.reviewed_at - l.created_at))) < 10
  );

-- 2) Fallback backfill for any rejected / withdrawn-after-reject submissions without matching app_logs.
INSERT INTO livery_submission_review_events (
    id, submission_id, submitter_id, action_type, target_pack_id, status,
    meta_json, items_json, proof_images_json, retained_keys,
    reviewed_by, review_reason, penalty_kind, penalty_days, submitted_at, reviewed_at
)
SELECT
    gen_random_uuid(),
    s.id,
    s.submitter_id,
    s.action_type,
    s.target_pack_id,
    'rejected_editable',
    s.meta_json,
    CASE
        WHEN s.status = 'rejected_editable' THEN COALESCE(
            (SELECT jsonb_agg(item - 'blob_key') FROM jsonb_array_elements(s.items_json) AS item),
            '[]'::jsonb
        )
        ELSE '[]'::jsonb
    END,
    CASE
        WHEN s.status = 'rejected_editable' THEN s.proof_images_json
        ELSE '[]'::jsonb
    END,
    CASE
        WHEN s.status = 'rejected_editable' THEN ARRAY(
            SELECT DISTINCT k FROM (
                SELECT item->>'preview_key' AS k FROM jsonb_array_elements(s.items_json) AS item
                UNION ALL
                SELECT pr->>'full_key' AS k FROM jsonb_array_elements(s.proof_images_json) AS pr
                UNION ALL
                SELECT pr->>'thumb_key' AS k FROM jsonb_array_elements(s.proof_images_json) AS pr
            ) t
            WHERE k IS NOT NULL AND k <> ''
        )
        ELSE '{}'::text[]
    END,
    s.reviewed_by,
    s.review_reason,
    'none',
    0,
    s.created_at,
    COALESCE(s.reviewed_at, s.updated_at)
FROM livery_submissions s
WHERE (
        s.status = 'rejected_editable'
        OR (s.status IN ('withdrawn', 'draft_expired') AND s.reviewed_at IS NOT NULL)
      )
  AND NOT EXISTS (
      SELECT 1 FROM livery_submission_review_events e
      WHERE e.submission_id = s.id
        AND e.status = 'rejected_editable'
        AND ABS(EXTRACT(EPOCH FROM (e.reviewed_at - COALESCE(s.reviewed_at, s.updated_at)))) < 10
  );
