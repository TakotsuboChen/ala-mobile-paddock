-- 0017: 文档层级目录（parent_id、node_type = doc|folder、级联 full_path 路由与防误删约束）

ALTER TABLE paddock_docs
    DROP CONSTRAINT IF EXISTS paddock_docs_slug_key;

ALTER TABLE paddock_docs
    ADD COLUMN IF NOT EXISTS parent_id UUID NULL REFERENCES paddock_docs(id) ON DELETE RESTRICT,
    ADD COLUMN IF NOT EXISTS node_type TEXT NOT NULL DEFAULT 'doc',
    ADD COLUMN IF NOT EXISTS full_path TEXT NOT NULL DEFAULT '';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conname = 'paddock_docs_node_type_check'
    ) THEN
        ALTER TABLE paddock_docs
            ADD CONSTRAINT paddock_docs_node_type_check CHECK (node_type IN ('doc', 'folder'));
    END IF;
END $$;

UPDATE paddock_docs
SET full_path = slug
WHERE full_path = '';

CREATE UNIQUE INDEX IF NOT EXISTS idx_paddock_docs_full_path
    ON paddock_docs(full_path);

CREATE INDEX IF NOT EXISTS idx_paddock_docs_parent_order
    ON paddock_docs(parent_id, sort_order ASC, created_at ASC);
