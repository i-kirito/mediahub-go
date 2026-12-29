-- MediaHub core database PT Site Icons additive migration (idempotent)
-- Persists validated raster site icons fetched from MoviePilot for fast local rendering.

CREATE TABLE IF NOT EXISTS pt_site_icons (
    domain TEXT PRIMARY KEY,
    mp_site_id INTEGER NOT NULL DEFAULT 0,
    mime TEXT NOT NULL,
    data BLOB NOT NULL,
    sha256 TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_pt_site_icons_mp_site_id
    ON pt_site_icons (mp_site_id)
    WHERE mp_site_id > 0;
