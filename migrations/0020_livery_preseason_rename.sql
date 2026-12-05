-- 0020_livery_preseason_rename.sql
-- 将赛历中所有赛季的季前场次名称从「季前测试 / 季前发布」统一更名为「季前涂装」。

UPDATE livery_gp_catalog
SET gp_name = '季前涂装'
WHERE gp_slug = 'preseason'
  AND gp_name <> '季前涂装';

UPDATE livery_packs p
SET title = p.season_year::text || ' 季前涂装',
    search_text = replace(p.search_text, '季前测试 / 季前发布', '季前涂装'),
    updated_at = now()
FROM livery_gp_catalog c
WHERE p.gp_id = c.id
  AND c.gp_slug = 'preseason'
  AND p.category = 'real_special'
  AND p.title LIKE '%季前测试%';
