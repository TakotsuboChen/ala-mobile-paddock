-- 0016: 文档非纯文本资产（图片、附件等）元数据索引表，二进制对象实体统一存放在 S3 / OSS。

CREATE TABLE IF NOT EXISTS paddock_doc_assets (
    id              UUID PRIMARY KEY,
    object_key      TEXT NOT NULL UNIQUE,
    filename        TEXT NOT NULL,
    content_type    TEXT NOT NULL,
    size_bytes      BIGINT NOT NULL,
    sha256          TEXT NOT NULL DEFAULT '',
    storage_backend TEXT NOT NULL,
    public_url      TEXT NOT NULL,
    uploaded_by     TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_paddock_doc_assets_created
    ON paddock_doc_assets(created_at DESC);
