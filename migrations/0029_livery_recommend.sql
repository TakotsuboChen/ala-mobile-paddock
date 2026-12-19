-- 涂装市场个性化推荐：浏览聚合计数与每用户每涂装浏览记录表

ALTER TABLE livery_packs ADD COLUMN IF NOT EXISTS view_count BIGINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS livery_pack_views (
    pack_id         UUID NOT NULL REFERENCES livery_packs(id) ON DELETE CASCADE,
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    view_count      INTEGER NOT NULL DEFAULT 1,
    first_viewed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_viewed_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (pack_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_livery_pack_views_user_recent
    ON livery_pack_views (user_id, last_viewed_at DESC);

CREATE INDEX IF NOT EXISTS idx_livery_packs_cat_year_era
    ON livery_packs (category, season_year, era);
