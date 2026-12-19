-- 下调每月免费基础下载流量至 120MB，并一次性清零所有用户当前已使用流量。
-- 保留已有赞助提额账本 (user_livery_sponsor_grants) 与过审贡献记录 (livery_submissions)，
-- 每次贡献 / 每赞助 1 元 +20MB/月 机制维持不变。
INSERT INTO configs (key, value) VALUES
    ('livery_monthly_base_quota_mb', '120')
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;

UPDATE user_livery_quota_usage
SET used_bytes = 0,
    updated_at = now()
WHERE used_bytes <> 0;
