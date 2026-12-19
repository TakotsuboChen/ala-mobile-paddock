-- 群聊新人提醒状态表（仅新加群事件写入，不含存量成员）

CREATE TABLE IF NOT EXISTS bot_new_members (
    platform      TEXT NOT NULL CHECK (platform IN ('qq', 'tg')),
    chat_id       TEXT NOT NULL,
    member_id     TEXT NOT NULL,
    display_name  TEXT NOT NULL DEFAULT '',
    tg_username   TEXT NOT NULL DEFAULT '',
    remaining     SMALLINT NOT NULL DEFAULT 2,
    acked         BOOLEAN NOT NULL DEFAULT FALSE,
    joined_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (platform, chat_id, member_id)
);

CREATE INDEX IF NOT EXISTS idx_bot_new_members_pending
    ON bot_new_members (platform, chat_id)
    WHERE NOT acked;
