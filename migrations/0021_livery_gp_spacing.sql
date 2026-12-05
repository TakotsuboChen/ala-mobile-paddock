-- 0021_livery_gp_spacing.sql
-- 统一大奖赛名称及已归档/暂存涂装标题中的中英文与数字空格间隔（如「70 周年大奖赛」「印第安纳波利斯 500」）。

UPDATE livery_gp_catalog
SET gp_name = '70 周年大奖赛'
WHERE gp_slug = '70th_anniversary'
  AND gp_name <> '70 周年大奖赛';

UPDATE livery_gp_catalog
SET gp_name = '印第安纳波利斯 500'
WHERE gp_slug = 'indianapolis_500'
  AND gp_name <> '印第安纳波利斯 500';

UPDATE livery_packs
SET title = replace(
        replace(
            replace(title, '印第安纳波利斯500', '印第安纳波利斯 500'),
            '500特殊涂装',
            '500 特殊涂装'
        ),
        '70周年大奖赛',
        '70 周年大奖赛'
    ),
    search_text = replace(
        replace(
            replace(search_text, '印第安纳波利斯500', '印第安纳波利斯 500'),
            '500特殊涂装',
            '500 特殊涂装'
        ),
        '70周年大奖赛',
        '70 周年大奖赛'
    ),
    updated_at = now()
WHERE title LIKE '%印第安纳波利斯500%'
   OR search_text LIKE '%印第安纳波利斯500%'
   OR title LIKE '%500特殊涂装%'
   OR search_text LIKE '%500特殊涂装%'
   OR title LIKE '%70周年大奖赛%'
   OR search_text LIKE '%70周年大奖赛%';

UPDATE livery_submissions
SET meta_json = replace(
        replace(
            replace(meta_json::text, '印第安纳波利斯500', '印第安纳波利斯 500'),
            '500特殊涂装',
            '500 特殊涂装'
        ),
        '70周年大奖赛',
        '70 周年大奖赛'
    )::jsonb,
    updated_at = now()
WHERE meta_json::text LIKE '%印第安纳波利斯500%'
   OR meta_json::text LIKE '%500特殊涂装%'
   OR meta_json::text LIKE '%70周年大奖赛%';
