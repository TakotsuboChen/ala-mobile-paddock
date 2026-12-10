-- 0028_livery_real_era_suffix.sql
-- 同分类现实涂装若同时存在地面效应（era=0）与主动空力（era=1）两套，视为不同涂装并为双方标题补充（地效）/（空力）后缀

WITH dual_regular AS (
    SELECT season_year
    FROM livery_packs
    WHERE category = 'real_regular' AND season_year IS NOT NULL AND era IN (0, 1)
    GROUP BY season_year
    HAVING COUNT(DISTINCT era) = 2
)
UPDATE livery_packs p
SET title = CASE
        WHEN p.era = 0 AND p.title NOT LIKE '%（地效）' THEN p.title || '（地效）'
        WHEN p.era = 1 AND p.title NOT LIKE '%（空力）' THEN p.title || '（空力）'
        ELSE p.title
    END,
    search_text = CASE
        WHEN p.era = 0 AND p.search_text NOT LIKE '%（地效）%' THEN trim(p.search_text || ' （地效）')
        WHEN p.era = 1 AND p.search_text NOT LIKE '%（空力）%' THEN trim(p.search_text || ' （空力）')
        ELSE p.search_text
    END
FROM dual_regular d
WHERE p.category = 'real_regular'
  AND p.season_year = d.season_year
  AND p.era IN (0, 1);

WITH dual_special AS (
    SELECT season_year, gp_id
    FROM livery_packs
    WHERE category = 'real_special' AND season_year IS NOT NULL AND gp_id IS NOT NULL AND era IN (0, 1)
    GROUP BY season_year, gp_id
    HAVING COUNT(DISTINCT era) = 2
)
UPDATE livery_packs p
SET title = CASE
        WHEN p.era = 0 AND p.title NOT LIKE '%（地效）' THEN p.title || '（地效）'
        WHEN p.era = 1 AND p.title NOT LIKE '%（空力）' THEN p.title || '（空力）'
        ELSE p.title
    END,
    search_text = CASE
        WHEN p.era = 0 AND p.search_text NOT LIKE '%（地效）%' THEN trim(p.search_text || ' （地效）')
        WHEN p.era = 1 AND p.search_text NOT LIKE '%（空力）%' THEN trim(p.search_text || ' （空力）')
        ELSE p.search_text
    END
FROM dual_special d
WHERE p.category = 'real_special'
  AND p.season_year = d.season_year
  AND p.gp_id = d.gp_id
  AND p.era IN (0, 1);
