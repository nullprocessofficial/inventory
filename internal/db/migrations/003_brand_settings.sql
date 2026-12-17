-- Persist white-label company branding settings (logo, company name, tagline, theme accent color).
CREATE TABLE IF NOT EXISTS brand_settings (
    id               INTEGER PRIMARY KEY CHECK (id = 1),
    company_name     TEXT    NOT NULL DEFAULT '',
    subtitle         TEXT    NOT NULL DEFAULT '',
    app_title        TEXT    NOT NULL DEFAULT '',
    accent_color     TEXT    NOT NULL DEFAULT '',
    asset_tag_prefix TEXT    NOT NULL DEFAULT '',
    support_note     TEXT    NOT NULL DEFAULT '',
    logo_data        BLOB,
    logo_mime_type   TEXT    NOT NULL DEFAULT '',
    logo_hash        TEXT    NOT NULL DEFAULT '',
    logo_cleared     INTEGER NOT NULL DEFAULT 0,
    updated_at       DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
