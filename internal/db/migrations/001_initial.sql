-- ── Connection PRAGMAs (applied at runtime by db.go, not here) ──────────────
-- PRAGMA journal_mode = WAL;
-- PRAGMA busy_timeout = 5000;
-- PRAGMA foreign_keys = ON;
-- PRAGMA synchronous = NORMAL;

-- ── Schema version tracking ───────────────────────────────────────────────
CREATE TABLE IF NOT EXISTS schema_migrations (
    version     INTEGER PRIMARY KEY,
    applied_at  DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- ── Users ────────────────────────────────────────────────────────────────────
CREATE TABLE IF NOT EXISTS users (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    email           TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    password_hash   TEXT    NOT NULL,
    totp_secret     TEXT    NOT NULL DEFAULT '',
    totp_enabled    INTEGER NOT NULL DEFAULT 0,  -- 0=false 1=true
    role            TEXT    NOT NULL DEFAULT 'staff' CHECK (role IN ('admin','staff','viewer')),
    last_login_at   DATETIME,
    created_at      DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- ── Login audit ──────────────────────────────────────────────────────────────
CREATE TABLE IF NOT EXISTS login_audit_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id     INTEGER REFERENCES users(id) ON DELETE SET NULL,
    email       TEXT    NOT NULL,   -- stored separately so we keep failed-attempt email even with no user row
    ip          TEXT    NOT NULL,
    user_agent  TEXT    NOT NULL DEFAULT '',
    success     INTEGER NOT NULL DEFAULT 0,
    timestamp   DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_login_audit_timestamp ON login_audit_log(timestamp DESC);
CREATE INDEX IF NOT EXISTS idx_login_audit_user ON login_audit_log(user_id);

-- ── Photos (never deleted) ────────────────────────────────────────────────────
CREATE TABLE IF NOT EXISTS photos (
    id                      INTEGER PRIMARY KEY AUTOINCREMENT,
    storage_path            TEXT    NOT NULL UNIQUE,
    original_size_bytes     INTEGER NOT NULL DEFAULT 0,
    compressed_size_bytes   INTEGER NOT NULL DEFAULT 0,
    mime_type               TEXT    NOT NULL DEFAULT 'image/webp',
    uploaded_by             INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_at              DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- ── Serialized assets ────────────────────────────────────────────────────────
CREATE TABLE IF NOT EXISTS assets (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    serial_number        TEXT    NOT NULL UNIQUE,           -- immutable
    category             TEXT    NOT NULL DEFAULT 'other'
                             CHECK (category IN ('laptop','desktop','monitor','rfid_card','other')),
    subtype              TEXT    NOT NULL DEFAULT '',       -- e.g. "Dell Latitude 5420"
    current_display_name TEXT    NOT NULL DEFAULT '',       -- mutable, see asset_name_history
    status               TEXT    NOT NULL DEFAULT 'in_stock'
                             CHECK (status IN ('in_stock','deployed','in_repair','retired','lost')),
    assigned_to          TEXT    NOT NULL DEFAULT '',
    location             TEXT    NOT NULL DEFAULT '',
    purchase_date        DATE,
    vendor               TEXT    NOT NULL DEFAULT '',
    cost                 REAL,
    warranty_expiry      DATE,
    qr_code_value        TEXT    NOT NULL DEFAULT '',       -- populated = serial_number on create
    notes                TEXT    NOT NULL DEFAULT '',
    created_by           INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_at           DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_assets_status   ON assets(status);
CREATE INDEX IF NOT EXISTS idx_assets_category ON assets(category);
CREATE INDEX IF NOT EXISTS idx_assets_assigned ON assets(assigned_to);
CREATE INDEX IF NOT EXISTS idx_assets_serial   ON assets(serial_number);

-- ── Asset rename history (append-only) ───────────────────────────────────────
CREATE TABLE IF NOT EXISTS asset_name_history (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    asset_id    INTEGER NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    old_name    TEXT    NOT NULL DEFAULT '',
    new_name    TEXT    NOT NULL,
    changed_by  TEXT    NOT NULL DEFAULT '',
    changed_at  DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_name_history_asset ON asset_name_history(asset_id, changed_at DESC);

-- ── Asset events (append-only audit trail) ───────────────────────────────────
CREATE TABLE IF NOT EXISTS asset_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    asset_id        INTEGER NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    event_type      TEXT    NOT NULL
                        CHECK (event_type IN (
                            'checked_out','checked_in','repaired','retired',
                            'reassigned','lost','found','admin_correction','created','note'
                        )),
    actor           TEXT    NOT NULL DEFAULT '',            -- email of the person performing the action
    assigned_to     TEXT    NOT NULL DEFAULT '',            -- who asset is assigned to after this event
    condition_notes TEXT    NOT NULL DEFAULT '',
    photo_before_id INTEGER REFERENCES photos(id) ON DELETE SET NULL,
    photo_after_id  INTEGER REFERENCES photos(id) ON DELETE SET NULL,
    metadata        TEXT    NOT NULL DEFAULT '{}',          -- JSON for extra fields (e.g. admin correction details)
    timestamp       DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_events_asset     ON asset_events(asset_id, timestamp DESC);
CREATE INDEX IF NOT EXISTS idx_events_timestamp ON asset_events(timestamp DESC);
CREATE INDEX IF NOT EXISTS idx_events_actor     ON asset_events(actor);

-- ── Bulk / consumable stock ───────────────────────────────────────────────────
CREATE TABLE IF NOT EXISTS stock_items (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    name            TEXT    NOT NULL,
    subtype         TEXT    NOT NULL DEFAULT '',    -- e.g. "HP barrel 4.5mm 65W"
    quantity_on_hand INTEGER NOT NULL DEFAULT 0,
    total_quantity  INTEGER NOT NULL DEFAULT 0,
    min_threshold   INTEGER NOT NULL DEFAULT 1,
    location        TEXT    NOT NULL DEFAULT '',
    notes           TEXT    NOT NULL DEFAULT '',
    created_by      INTEGER REFERENCES users(id) ON DELETE SET NULL,
    last_updated    DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    created_at      DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- ── Stock movements (append-only) ────────────────────────────────────────────
CREATE TABLE IF NOT EXISTS stock_movements (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    stock_item_id   INTEGER NOT NULL REFERENCES stock_items(id) ON DELETE CASCADE,
    change          INTEGER NOT NULL,   -- positive = received, negative = issued/lost/returned
    reason          TEXT    NOT NULL CHECK (reason IN ('received','issued','lost','returned','adjustment')),
    notes           TEXT    NOT NULL DEFAULT '',
    actor           TEXT    NOT NULL DEFAULT '',
    timestamp       DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_movements_stock ON stock_movements(stock_item_id, timestamp DESC);
