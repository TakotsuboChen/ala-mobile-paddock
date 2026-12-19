-- 涂装槽位支持涂装车队（模型车队分离）与头盔车手元数据（存量允许留空）

ALTER TABLE livery_items ADD COLUMN IF NOT EXISTS display_team_id   TEXT NOT NULL DEFAULT '';
ALTER TABLE livery_items ADD COLUMN IF NOT EXISTS display_team_name TEXT NOT NULL DEFAULT '';
ALTER TABLE livery_items ADD COLUMN IF NOT EXISTS driver_id         TEXT NOT NULL DEFAULT '';
ALTER TABLE livery_items ADD COLUMN IF NOT EXISTS driver_name       TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_livery_items_driver_team
    ON livery_items (pack_id, display_team_name, driver_name);
