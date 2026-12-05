-- 涂装系统：账号权限/处罚扩展 + 2018-2026 官方赛历字典 + 涂装套装/槽位/审核提交单 + 下载去重表

-- 1. 账号扩展：审核员权限与涂装处罚状态（保留 admins 后台与 users 分离架构）
ALTER TABLE users ADD COLUMN IF NOT EXISTS is_livery_moderator BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN IF NOT EXISTS livery_ban_until    TIMESTAMPTZ;
ALTER TABLE users ADD COLUMN IF NOT EXISTS livery_banned       BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN IF NOT EXISTS paddock_banned      BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN IF NOT EXISTS livery_ban_reason   TEXT NOT NULL DEFAULT '';

-- 2. 官方赛历字典表：预置 2018-2026 年全部 F1 官方大奖赛唯一名称 + 季前测试/发布
CREATE TABLE IF NOT EXISTS livery_gp_catalog (
    id           SERIAL PRIMARY KEY,
    season_year  SMALLINT NOT NULL,
    round_order  SMALLINT NOT NULL,      -- 0 = 季前测试 / 季前发布, 1..N = 分站顺序
    gp_slug      TEXT NOT NULL,
    gp_name      TEXT NOT NULL,          -- 唯一官方标准名称（不含括号注解）
    UNIQUE (season_year, gp_slug)
);

CREATE INDEX IF NOT EXISTS idx_livery_gp_catalog_year_round
    ON livery_gp_catalog (season_year DESC, round_order ASC);

-- 3. 市场主条目（套装 / 全套 / 虚构单品）
CREATE TABLE IF NOT EXISTS livery_packs (
    id               UUID PRIMARY KEY,
    category         TEXT NOT NULL CHECK (category IN ('real_regular', 'real_special', 'fictional')),
    pack_kind        TEXT NOT NULL CHECK (pack_kind IN ('full_set', 'pack', 'single')),
    era              SMALLINT CHECK (era IN (0, 1)),              -- 0=地效 1=空力; 虚构套装跨代可为 NULL
    season_year      SMALLINT,                                    -- 现实涂装必填
    gp_id            INTEGER REFERENCES livery_gp_catalog(id),    -- real_special 必填
    title            TEXT NOT NULL,
    description      TEXT NOT NULL DEFAULT '',
    cover_key        TEXT NOT NULL,                               -- 512x512 预览图对象 Key
    cover_backend    TEXT NOT NULL DEFAULT 'garage' CHECK (cover_backend IN ('oss', 'garage')),
    cover_version    BIGINT NOT NULL DEFAULT 1,
    bundle_version   BIGINT NOT NULL DEFAULT 1,
    download_count   BIGINT NOT NULL DEFAULT 0,
    owner_user_id    UUID NOT NULL REFERENCES users(id),
    search_text      TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 现实涂装唯一聚合约束：
CREATE UNIQUE INDEX IF NOT EXISTS uq_livery_real_regular
    ON livery_packs (season_year, era) WHERE category = 'real_regular';
CREATE UNIQUE INDEX IF NOT EXISTS uq_livery_real_special
    ON livery_packs (season_year, gp_id, era) WHERE category = 'real_special';

CREATE INDEX IF NOT EXISTS idx_livery_packs_updated
    ON livery_packs (updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_livery_packs_downloads
    ON livery_packs (download_count DESC, updated_at DESC);

-- 4. 套装内具体涂装槽位（当前在架权威文件）
CREATE TABLE IF NOT EXISTS livery_items (
    id                UUID PRIMARY KEY,
    pack_id           UUID NOT NULL REFERENCES livery_packs(id) ON DELETE CASCADE,
    era               SMALLINT NOT NULL CHECK (era IN (0, 1)),
    team_id           SMALLINT NOT NULL CHECK (team_id >= 0 AND team_id <= 20),
    slot_type         TEXT NOT NULL CHECK (slot_type IN ('livery', 'suit', 'helmet_1', 'helmet_2')),
    car_or_driver_id  SMALLINT NOT NULL,
    paint_metallic    SMALLINT NOT NULL DEFAULT 0 CHECK (paint_metallic IN (0, 1)),
    finish_matte      SMALLINT NOT NULL DEFAULT 0 CHECK (finish_matte IN (0, 1)),
    canonical_name    TEXT NOT NULL,
    preview_key       TEXT NOT NULL,
    blob_key          TEXT NOT NULL,
    storage_backend   TEXT NOT NULL DEFAULT 'garage' CHECK (storage_backend IN ('oss', 'garage')),
    blob_sha256       TEXT NOT NULL,
    blob_size         INTEGER NOT NULL,
    item_version      BIGINT NOT NULL DEFAULT 1,
    author_user_id    UUID NOT NULL REFERENCES users(id),
    sort_order        INTEGER NOT NULL DEFAULT 0,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (pack_id, era, team_id, slot_type)
);

CREATE INDEX IF NOT EXISTS idx_livery_items_pack_sort
    ON livery_items (pack_id, sort_order ASC, era ASC, team_id ASC, slot_type ASC);

-- 5. 上传 / 合并 / 更新 / 审核提交单
CREATE TABLE IF NOT EXISTS livery_submissions (
    id               UUID PRIMARY KEY,
    submitter_id     UUID NOT NULL REFERENCES users(id),
    action_type      TEXT NOT NULL CHECK (action_type IN ('create_pack', 'merge_pack', 'update_item')),
    target_pack_id   UUID REFERENCES livery_packs(id) ON DELETE SET NULL,
    status           TEXT NOT NULL CHECK (status IN ('draft', 'pending', 'claimed', 'approved', 'rejected_editable', 'deleted_violation')),
    meta_json        JSONB NOT NULL,
    items_json       JSONB NOT NULL,
    claimed_by       UUID REFERENCES users(id),
    claim_expires_at TIMESTAMPTZ,
    reviewed_by      UUID REFERENCES users(id),
    review_reason    TEXT NOT NULL DEFAULT '',
    penalty_kind     TEXT NOT NULL DEFAULT 'none' CHECK (penalty_kind IN ('none', 'cooldown', 'livery_ban', 'paddock_ban')),
    penalty_days     INTEGER NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    reviewed_at      TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_livery_submissions_status_updated
    ON livery_submissions (status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_livery_submissions_submitter
    ON livery_submissions (submitter_id, updated_at DESC);

-- 6. 市场下载去重与版本同步记录
CREATE TABLE IF NOT EXISTS livery_pack_downloads (
    pack_id            UUID NOT NULL REFERENCES livery_packs(id) ON DELETE CASCADE,
    user_id            UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    downloaded_version BIGINT NOT NULL DEFAULT 1,
    first_downloaded_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_downloaded_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (pack_id, user_id)
);

-- 7. 预置 2018–2026 F1 官方赛历（严格使用唯一官方大奖赛名称）
INSERT INTO livery_gp_catalog (season_year, round_order, gp_slug, gp_name) VALUES
-- 2018
(2018, 0,  'preseason',     '季前测试 / 季前发布'),
(2018, 1,  'australia',     '澳大利亚大奖赛'),
(2018, 2,  'bahrain',       '巴林大奖赛'),
(2018, 3,  'china',         '中国大奖赛'),
(2018, 4,  'azerbaijan',    '阿塞拜疆大奖赛'),
(2018, 5,  'spain',         '西班牙大奖赛'),
(2018, 6,  'monaco',        '摩纳哥大奖赛'),
(2018, 7,  'canada',        '加拿大大奖赛'),
(2018, 8,  'france',        '法国大奖赛'),
(2018, 9,  'austria',       '奥地利大奖赛'),
(2018, 10, 'great_britain', '英国大奖赛'),
(2018, 11, 'germany',       '德国大奖赛'),
(2018, 12, 'hungary',       '匈牙利大奖赛'),
(2018, 13, 'belgium',       '比利时大奖赛'),
(2018, 14, 'italy',         '意大利大奖赛'),
(2018, 15, 'singapore',     '新加坡大奖赛'),
(2018, 16, 'russia',        '俄罗斯大奖赛'),
(2018, 17, 'japan',         '日本大奖赛'),
(2018, 18, 'united_states', '美国大奖赛'),
(2018, 19, 'mexico',        '墨西哥大奖赛'),
(2018, 20, 'brazil',        '巴西大奖赛'),
(2018, 21, 'abu_dhabi',     '阿布扎比大奖赛'),
-- 2019
(2019, 0,  'preseason',     '季前测试 / 季前发布'),
(2019, 1,  'australia',     '澳大利亚大奖赛'),
(2019, 2,  'bahrain',       '巴林大奖赛'),
(2019, 3,  'china',         '中国大奖赛'),
(2019, 4,  'azerbaijan',    '阿塞拜疆大奖赛'),
(2019, 5,  'spain',         '西班牙大奖赛'),
(2019, 6,  'monaco',        '摩纳哥大奖赛'),
(2019, 7,  'canada',        '加拿大大奖赛'),
(2019, 8,  'france',        '法国大奖赛'),
(2019, 9,  'austria',       '奥地利大奖赛'),
(2019, 10, 'great_britain', '英国大奖赛'),
(2019, 11, 'germany',       '德国大奖赛'),
(2019, 12, 'hungary',       '匈牙利大奖赛'),
(2019, 13, 'belgium',       '比利时大奖赛'),
(2019, 14, 'italy',         '意大利大奖赛'),
(2019, 15, 'singapore',     '新加坡大奖赛'),
(2019, 16, 'russia',        '俄罗斯大奖赛'),
(2019, 17, 'japan',         '日本大奖赛'),
(2019, 18, 'mexico',        '墨西哥大奖赛'),
(2019, 19, 'united_states', '美国大奖赛'),
(2019, 20, 'brazil',        '巴西大奖赛'),
(2019, 21, 'abu_dhabi',     '阿布扎比大奖赛'),
-- 2020
(2020, 0,  'preseason',       '季前测试 / 季前发布'),
(2020, 1,  'austria',         '奥地利大奖赛'),
(2020, 2,  'styria',          '施蒂利亚大奖赛'),
(2020, 3,  'hungary',         '匈牙利大奖赛'),
(2020, 4,  'great_britain',   '英国大奖赛'),
(2020, 5,  '70th_anniversary','70周年大奖赛'),
(2020, 6,  'spain',           '西班牙大奖赛'),
(2020, 7,  'belgium',         '比利时大奖赛'),
(2020, 8,  'italy',           '意大利大奖赛'),
(2020, 9,  'tuscany',         '托斯卡纳大奖赛'),
(2020, 10, 'russia',          '俄罗斯大奖赛'),
(2020, 11, 'eifel',           '艾菲尔大奖赛'),
(2020, 12, 'portugal',        '葡萄牙大奖赛'),
(2020, 13, 'emilia_romagna',  '艾米利亚-罗马涅大奖赛'),
(2020, 14, 'turkey',          '土耳其大奖赛'),
(2020, 15, 'bahrain',         '巴林大奖赛'),
(2020, 16, 'sakhir',          '萨基尔大奖赛'),
(2020, 17, 'abu_dhabi',       '阿布扎比大奖赛'),
-- 2021
(2021, 0,  'preseason',      '季前测试 / 季前发布'),
(2021, 1,  'bahrain',        '巴林大奖赛'),
(2021, 2,  'emilia_romagna', '艾米利亚-罗马涅大奖赛'),
(2021, 3,  'portugal',       '葡萄牙大奖赛'),
(2021, 4,  'spain',          '西班牙大奖赛'),
(2021, 5,  'monaco',         '摩纳哥大奖赛'),
(2021, 6,  'azerbaijan',     '阿塞拜疆大奖赛'),
(2021, 7,  'france',         '法国大奖赛'),
(2021, 8,  'styria',         '施蒂利亚大奖赛'),
(2021, 9,  'austria',        '奥地利大奖赛'),
(2021, 10, 'great_britain',  '英国大奖赛'),
(2021, 11, 'hungary',        '匈牙利大奖赛'),
(2021, 12, 'belgium',        '比利时大奖赛'),
(2021, 13, 'netherlands',    '荷兰大奖赛'),
(2021, 14, 'italy',          '意大利大奖赛'),
(2021, 15, 'russia',         '俄罗斯大奖赛'),
(2021, 16, 'turkey',         '土耳其大奖赛'),
(2021, 17, 'united_states',  '美国大奖赛'),
(2021, 18, 'mexico_city',    '墨西哥城大奖赛'),
(2021, 19, 'sao_paulo',      '圣保罗大奖赛'),
(2021, 20, 'qatar',          '卡塔尔大奖赛'),
(2021, 21, 'saudi_arabia',   '沙特阿拉伯大奖赛'),
(2021, 22, 'abu_dhabi',      '阿布扎比大奖赛'),
-- 2022
(2022, 0,  'preseason',      '季前测试 / 季前发布'),
(2022, 1,  'bahrain',        '巴林大奖赛'),
(2022, 2,  'saudi_arabia',   '沙特阿拉伯大奖赛'),
(2022, 3,  'australia',      '澳大利亚大奖赛'),
(2022, 4,  'emilia_romagna', '艾米利亚-罗马涅大奖赛'),
(2022, 5,  'miami',          '迈阿密大奖赛'),
(2022, 6,  'spain',          '西班牙大奖赛'),
(2022, 7,  'monaco',         '摩纳哥大奖赛'),
(2022, 8,  'azerbaijan',     '阿塞拜疆大奖赛'),
(2022, 9,  'canada',         '加拿大大奖赛'),
(2022, 10, 'great_britain',  '英国大奖赛'),
(2022, 11, 'austria',        '奥地利大奖赛'),
(2022, 12, 'france',         '法国大奖赛'),
(2022, 13, 'hungary',        '匈牙利大奖赛'),
(2022, 14, 'belgium',        '比利时大奖赛'),
(2022, 15, 'netherlands',    '荷兰大奖赛'),
(2022, 16, 'italy',          '意大利大奖赛'),
(2022, 17, 'singapore',      '新加坡大奖赛'),
(2022, 18, 'japan',          '日本大奖赛'),
(2022, 19, 'united_states',  '美国大奖赛'),
(2022, 20, 'mexico_city',    '墨西哥城大奖赛'),
(2022, 21, 'sao_paulo',      '圣保罗大奖赛'),
(2022, 22, 'abu_dhabi',      '阿布扎比大奖赛'),
-- 2023
(2023, 0,  'preseason',      '季前测试 / 季前发布'),
(2023, 1,  'bahrain',        '巴林大奖赛'),
(2023, 2,  'saudi_arabia',   '沙特阿拉伯大奖赛'),
(2023, 3,  'australia',      '澳大利亚大奖赛'),
(2023, 4,  'azerbaijan',     '阿塞拜疆大奖赛'),
(2023, 5,  'miami',          '迈阿密大奖赛'),
(2023, 6,  'emilia_romagna', '艾米利亚-罗马涅大奖赛'),
(2023, 7,  'monaco',         '摩纳哥大奖赛'),
(2023, 8,  'spain',          '西班牙大奖赛'),
(2023, 9,  'canada',         '加拿大大奖赛'),
(2023, 10, 'austria',        '奥地利大奖赛'),
(2023, 11, 'great_britain',  '英国大奖赛'),
(2023, 12, 'hungary',        '匈牙利大奖赛'),
(2023, 13, 'belgium',        '比利时大奖赛'),
(2023, 14, 'netherlands',    '荷兰大奖赛'),
(2023, 15, 'italy',          '意大利大奖赛'),
(2023, 16, 'singapore',      '新加坡大奖赛'),
(2023, 17, 'japan',          '日本大奖赛'),
(2023, 18, 'qatar',          '卡塔尔大奖赛'),
(2023, 19, 'united_states',  '美国大奖赛'),
(2023, 20, 'mexico_city',    '墨西哥城大奖赛'),
(2023, 21, 'sao_paulo',      '圣保罗大奖赛'),
(2023, 22, 'las_vegas',      '拉斯维加斯大奖赛'),
(2023, 23, 'abu_dhabi',      '阿布扎比大奖赛'),
-- 2024
(2024, 0,  'preseason',      '季前测试 / 季前发布'),
(2024, 1,  'bahrain',        '巴林大奖赛'),
(2024, 2,  'saudi_arabia',   '沙特阿拉伯大奖赛'),
(2024, 3,  'australia',      '澳大利亚大奖赛'),
(2024, 4,  'japan',          '日本大奖赛'),
(2024, 5,  'china',          '中国大奖赛'),
(2024, 6,  'miami',          '迈阿密大奖赛'),
(2024, 7,  'emilia_romagna', '艾米利亚-罗马涅大奖赛'),
(2024, 8,  'monaco',         '摩纳哥大奖赛'),
(2024, 9,  'canada',         '加拿大大奖赛'),
(2024, 10, 'spain',          '西班牙大奖赛'),
(2024, 11, 'austria',        '奥地利大奖赛'),
(2024, 12, 'great_britain',  '英国大奖赛'),
(2024, 13, 'hungary',        '匈牙利大奖赛'),
(2024, 14, 'belgium',        '比利时大奖赛'),
(2024, 15, 'netherlands',    '荷兰大奖赛'),
(2024, 16, 'italy',          '意大利大奖赛'),
(2024, 17, 'azerbaijan',     '阿塞拜疆大奖赛'),
(2024, 18, 'singapore',      '新加坡大奖赛'),
(2024, 19, 'united_states',  '美国大奖赛'),
(2024, 20, 'mexico_city',    '墨西哥城大奖赛'),
(2024, 21, 'sao_paulo',      '圣保罗大奖赛'),
(2024, 22, 'las_vegas',      '拉斯维加斯大奖赛'),
(2024, 23, 'qatar',          '卡塔尔大奖赛'),
(2024, 24, 'abu_dhabi',      '阿布扎比大奖赛'),
-- 2025
(2025, 0,  'preseason',      '季前测试 / 季前发布'),
(2025, 1,  'australia',      '澳大利亚大奖赛'),
(2025, 2,  'china',          '中国大奖赛'),
(2025, 3,  'japan',          '日本大奖赛'),
(2025, 4,  'bahrain',        '巴林大奖赛'),
(2025, 5,  'saudi_arabia',   '沙特阿拉伯大奖赛'),
(2025, 6,  'miami',          '迈阿密大奖赛'),
(2025, 7,  'emilia_romagna', '艾米利亚-罗马涅大奖赛'),
(2025, 8,  'monaco',         '摩纳哥大奖赛'),
(2025, 9,  'spain',          '西班牙大奖赛'),
(2025, 10, 'canada',         '加拿大大奖赛'),
(2025, 11, 'austria',        '奥地利大奖赛'),
(2025, 12, 'great_britain',  '英国大奖赛'),
(2025, 13, 'belgium',        '比利时大奖赛'),
(2025, 14, 'hungary',        '匈牙利大奖赛'),
(2025, 15, 'netherlands',    '荷兰大奖赛'),
(2025, 16, 'italy',          '意大利大奖赛'),
(2025, 17, 'azerbaijan',     '阿塞拜疆大奖赛'),
(2025, 18, 'singapore',      '新加坡大奖赛'),
(2025, 19, 'united_states',  '美国大奖赛'),
(2025, 20, 'mexico_city',    '墨西哥城大奖赛'),
(2025, 21, 'sao_paulo',      '圣保罗大奖赛'),
(2025, 22, 'las_vegas',      '拉斯维加斯大奖赛'),
(2025, 23, 'qatar',          '卡塔尔大奖赛'),
(2025, 24, 'abu_dhabi',      '阿布扎比大奖赛'),
-- 2026
(2026, 0,  'preseason',           '季前测试 / 季前发布'),
(2026, 1,  'australia',           '澳大利亚大奖赛'),
(2026, 2,  'china',               '中国大奖赛'),
(2026, 3,  'japan',               '日本大奖赛'),
(2026, 4,  'miami',               '迈阿密大奖赛'),
(2026, 5,  'canada',              '加拿大大奖赛'),
(2026, 6,  'monaco',              '摩纳哥大奖赛'),
(2026, 7,  'barcelona_catalunya', '巴塞罗那-加泰罗尼亚大奖赛'),
(2026, 8,  'austria',             '奥地利大奖赛'),
(2026, 9,  'great_britain',       '英国大奖赛'),
(2026, 10, 'belgium',             '比利时大奖赛'),
(2026, 11, 'hungary',             '匈牙利大奖赛'),
(2026, 12, 'netherlands',         '荷兰大奖赛'),
(2026, 13, 'italy',               '意大利大奖赛'),
(2026, 14, 'spain',               '西班牙大奖赛'),
(2026, 15, 'azerbaijan',          '阿塞拜疆大奖赛'),
(2026, 16, 'bahrain_malaysia',    '马来西亚巴林大奖赛'),
(2026, 17, 'singapore',           '新加坡大奖赛'),
(2026, 18, 'united_states',       '美国大奖赛'),
(2026, 19, 'mexico_city',         '墨西哥城大奖赛'),
(2026, 20, 'sao_paulo',           '圣保罗大奖赛'),
(2026, 21, 'las_vegas',           '拉斯维加斯大奖赛'),
(2026, 22, 'qatar',               '卡塔尔大奖赛'),
(2026, 23, 'abu_dhabi',           '阿布扎比大奖赛')
ON CONFLICT (season_year, gp_slug) DO NOTHING;
