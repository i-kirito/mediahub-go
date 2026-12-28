-- MediaHub core database SubX Phase 1B Resource Providers additive migration (idempotent, zero breaking changes)
-- All timestamp columns use UTC RFC3339Nano text format.
-- Safe defaults: ALL 8 resource providers start with enabled = 0 and ZERO embedded credentials.

CREATE TABLE IF NOT EXISTS resource_provider_configs (
    provider_key TEXT PRIMARY KEY,
    display_name TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 0,
    base_url TEXT NOT NULL DEFAULT '',
    mirror_urls_json TEXT NOT NULL DEFAULT '[]',
    proxy_url TEXT NOT NULL DEFAULT '',
    cookie_enc TEXT NOT NULL DEFAULT '',
    username TEXT NOT NULL DEFAULT '',
    password_enc TEXT NOT NULL DEFAULT '',
    api_id_enc TEXT NOT NULL DEFAULT '',
    api_key_enc TEXT NOT NULL DEFAULT '',
    app_token_enc TEXT NOT NULL DEFAULT '',
    priority INTEGER NOT NULL DEFAULT 100,
    max_credit INTEGER NOT NULL DEFAULT 0,
    extra_json TEXT NOT NULL DEFAULT '{}',
    last_checkin_at TEXT NOT NULL DEFAULT '',
    last_checkin_status TEXT NOT NULL DEFAULT '',
    last_status TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_resource_provider_configs_enabled_priority
    ON resource_provider_configs (enabled DESC, priority ASC, provider_key ASC);

INSERT OR IGNORE INTO resource_provider_configs (
    provider_key, display_name, enabled, base_url, mirror_urls_json, priority, max_credit, extra_json
) VALUES
    ('mikan', '蜜柑计划 (Mikan)', 0, 'https://mikanani.me/', '[]', 10, 0, '{}'),
    ('guanying', '观影 (Guanying)', 0, 'https://www.xn--wcv59z.com/', '["https://www.xn--wcv59z.com/","https://www.xn--kivn76b41nnhi.com/","https://www.xn--rhqp87dfoiv9a830g.com/","https://www.xn--74qy8dk4drvg29x.com/","https://www.xn--10vr61a3xc5x3b.com/","https://www.xn--74qz10cqsltibh40akss.com/","https://www.xn--dpqv20e8ug6r8a.com/","https://www.xn--vcsx1ip8b8w4i.com/"]', 20, 0, '{}'),
    ('wn4k', '蜗牛4K (WN4K)', 0, 'https://wn4k.com', '[]', 30, 0, '{}'),
    ('framehdr', '帧影 (FrameHDR)', 0, 'https://framehdr.com/', '[]', 40, 0, '{}'),
    ('quanyibao', '权益宝 (Quanyibao)', 0, 'https://www.quanyibao.com', '[]', 50, 0, '{}'),
    ('juying', '聚影 (Juying)', 0, 'https://www.jying.top/', '[]', 60, 0, '{}'),
    ('sidhub', 'SeedHub / SidHub', 0, 'https://seedog.cc/', '["https://seedog.cc/","https://seeduck.cc/"]', 70, 0, '{}'),
    ('gimy', '剧迷 (Gimy)', 0, 'https://www.gimy115.top/', '[]', 80, 0, '{}');

CREATE TABLE IF NOT EXISTS resource_selection_snapshots (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    subscription_id INTEGER NOT NULL DEFAULT 0,
    trigger_mode TEXT NOT NULL DEFAULT 'manual',
    status TEXT NOT NULL DEFAULT 'ok',
    message TEXT NOT NULL DEFAULT '',
    decisions_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_resource_selection_snapshots_sub_created
    ON resource_selection_snapshots (subscription_id, created_at DESC, id DESC);
