-- Allow 'damaged' reason in stock_movements and track whether a movement
-- originated from an employee holding (so damaged/lost returns don't subtract
-- from shelf quantity_on_hand twice).
BEGIN TRANSACTION;

CREATE TABLE stock_movements_new (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    stock_item_id   INTEGER NOT NULL REFERENCES stock_items(id) ON DELETE CASCADE,
    change          INTEGER NOT NULL,
    reason          TEXT    NOT NULL CHECK (reason IN ('received','issued','lost','returned','damaged','adjustment')),
    notes           TEXT    NOT NULL DEFAULT '',
    actor           TEXT    NOT NULL DEFAULT '',
    from_employee   INTEGER NOT NULL DEFAULT 0,
    timestamp       DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

INSERT INTO stock_movements_new (id, stock_item_id, change, reason, notes, actor, from_employee, timestamp)
SELECT id, stock_item_id, change, reason, notes, actor, 0, timestamp
FROM stock_movements;

DROP TABLE stock_movements;
ALTER TABLE stock_movements_new RENAME TO stock_movements;
CREATE INDEX IF NOT EXISTS idx_movements_stock ON stock_movements(stock_item_id, timestamp DESC);

COMMIT;
