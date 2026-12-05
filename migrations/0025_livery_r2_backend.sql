-- 0025_livery_r2_backend.sql
-- 涂装存储后端枚举扩展：允许 Cloudflare R2 ('r2') 与既有 'oss' / 'garage' 混合并存。

DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN (
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'livery_packs'::regclass
          AND contype = 'c'
          AND pg_get_constraintdef(oid) LIKE '%cover_backend%'
    ) LOOP
        EXECUTE format('ALTER TABLE livery_packs DROP CONSTRAINT IF EXISTS %I', r.conname);
    END LOOP;
END $$;

ALTER TABLE livery_packs
    ADD CONSTRAINT livery_packs_cover_backend_check
    CHECK (cover_backend IN ('oss', 'garage', 'r2'));

DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN (
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'livery_items'::regclass
          AND contype = 'c'
          AND pg_get_constraintdef(oid) LIKE '%storage_backend%'
    ) LOOP
        EXECUTE format('ALTER TABLE livery_items DROP CONSTRAINT IF EXISTS %I', r.conname);
    END LOOP;
END $$;

ALTER TABLE livery_items
    ADD CONSTRAINT livery_items_storage_backend_check
    CHECK (storage_backend IN ('oss', 'garage', 'r2'));
