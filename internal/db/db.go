package db

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // register pure-Go sqlite driver

	"inventory/internal/models"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store wraps a *sql.DB and provides typed query methods.
type Store struct {
	db *sql.DB
}

// Open initialises the SQLite database, applies PRAGMAs, runs migrations,
// and returns a Store ready to use.
func Open(dsn string) (*Store, error) {
	// Use the pure-Go driver ("sqlite" not "sqlite3")
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("db open: %w", err)
	}

	// Single writer to avoid SQLITE_BUSY under concurrent requests.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	// Apply session-level PRAGMAs.
	pragmas := []string{
		`PRAGMA journal_mode = WAL`,
		`PRAGMA busy_timeout = 5000`,
		`PRAGMA foreign_keys = ON`,
		`PRAGMA synchronous = NORMAL`,
		`PRAGMA cache_size = -8000`, // 8 MB page cache
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			return nil, fmt.Errorf("pragma %q: %w", p, err)
		}
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}

	return s, nil
}

// Close closes the underlying database.
func (s *Store) Close() error { return s.db.Close() }

// DB returns the raw *sql.DB for use in transactions.
func (s *Store) DB() *sql.DB { return s.db }

// migrate runs all embedded SQL migration files idempotently.
func (s *Store) migrate() error {
	// Ensure the schema_migrations table exists first.
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		applied_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
	)`); err != nil {
		return err
	}

	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return err
	}

	for i, entry := range entries {
		version := i + 1
		var exists int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&exists)
		if exists > 0 {
			continue
		}

		data, err := migrationsFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return fmt.Errorf("read migration %s: %w", entry.Name(), err)
		}

		if _, err := s.db.Exec(string(data)); err != nil {
			return fmt.Errorf("apply migration %s: %w", entry.Name(), err)
		}

		if _, err := s.db.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, version); err != nil {
			return err
		}
		log.Printf("Applied migration %s", entry.Name())
	}
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// User queries
// ──────────────────────────────────────────────────────────────────────────────

func (s *Store) GetUserByEmail(ctx context.Context, email string) (*models.User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, email, password_hash, totp_secret, totp_enabled, role, last_login_at, created_at
		 FROM users WHERE email = ? COLLATE NOCASE`, email)
	return scanUser(row)
}

func (s *Store) GetUserByID(ctx context.Context, id int64) (*models.User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, email, password_hash, totp_secret, totp_enabled, role, last_login_at, created_at
		 FROM users WHERE id = ?`, id)
	return scanUser(row)
}

func (s *Store) ListUsers(ctx context.Context) ([]*models.User, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, email, password_hash, totp_secret, totp_enabled, role, last_login_at, created_at
		 FROM users ORDER BY email`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) CreateUser(ctx context.Context, u *models.User) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (email, password_hash, role) VALUES (?, ?, ?)`,
		u.Email, u.PasswordHash, u.Role)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateUserPassword(ctx context.Context, id int64, hash string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	return err
}

func (s *Store) UpdateUserRole(ctx context.Context, id int64, role string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ?`, role, id)
	return err
}

func (s *Store) UpdateUserTOTP(ctx context.Context, id int64, secret string, enabled bool) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET totp_secret = ?, totp_enabled = ? WHERE id = ?`,
		secret, boolInt(enabled), id)
	return err
}

func (s *Store) UpdateUserLastLogin(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET last_login_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, id)
	return err
}

func (s *Store) InsertLoginAudit(ctx context.Context, entry *models.LoginAuditEntry) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO login_audit_log (user_id, email, ip, user_agent, success) VALUES (?,?,?,?,?)`,
		entry.UserID, entry.Email, entry.IP, entry.UserAgent, boolInt(entry.Success))
	return err
}

func (s *Store) ListLoginAudit(ctx context.Context, limit int) ([]*models.LoginAuditEntry, error) {
	query := `SELECT id, user_id, email, ip, user_agent, success, timestamp
		 FROM login_audit_log ORDER BY timestamp DESC, id DESC`
	var args []any
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.LoginAuditEntry
	for rows.Next() {
		e := &models.LoginAuditEntry{}
		var uid sql.NullInt64
		var successInt int
		var ts string
		if err := rows.Scan(&e.ID, &uid, &e.Email, &e.IP, &e.UserAgent, &successInt, &ts); err != nil {
			return nil, err
		}
		if uid.Valid {
			e.UserID = &uid.Int64
		}
		e.Success = successInt != 0
		e.Timestamp = parseDBTime(ts)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ──────────────────────────────────────────────────────────────────────────────
// Asset queries
// ──────────────────────────────────────────────────────────────────────────────

func (s *Store) CreateAsset(ctx context.Context, a *models.Asset) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO assets
		  (serial_number, category, subtype, current_display_name, status,
		   assigned_to, location, purchase_date, vendor, cost, warranty_expiry,
		   qr_code_value, notes, created_by)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.SerialNumber, a.Category, a.Subtype, a.CurrentDisplayName, a.Status,
		a.AssignedTo, a.Location, nullTime(a.PurchaseDate), a.Vendor,
		a.Cost, nullTime(a.WarrantyExpiry), a.SerialNumber, a.Notes, a.CreatedBy)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) GetAssetByID(ctx context.Context, id int64) (*models.Asset, error) {
	row := s.db.QueryRowContext(ctx, assetSelectSQL+` WHERE a.id = ?`, id)
	return scanAsset(row)
}

func (s *Store) GetAssetBySerial(ctx context.Context, serial string) (*models.Asset, error) {
	row := s.db.QueryRowContext(ctx, assetSelectSQL+` WHERE a.serial_number = ?`, serial)
	return scanAsset(row)
}

func buildAssetFilterWhere(filter AssetFilter) (string, []any) {
	args := []any{}
	conditions := []string{}

	if filter.Category != "" {
		conditions = append(conditions, "a.category = ?")
		args = append(args, filter.Category)
	}
	if filter.Status != "" {
		conditions = append(conditions, "a.status = ?")
		args = append(args, filter.Status)
	}
	if filter.AssignedTo != "" {
		conditions = append(conditions, "a.assigned_to LIKE ?")
		args = append(args, "%"+filter.AssignedTo+"%")
	}
	if filter.AssignedToExact != "" {
		conditions = append(conditions, "LOWER(TRIM(a.assigned_to)) = LOWER(TRIM(?))")
		args = append(args, filter.AssignedToExact)
	}
	if filter.Location != "" {
		conditions = append(conditions, "a.location LIKE ?")
		args = append(args, "%"+filter.Location+"%")
	}
	if filter.Search != "" {
		conditions = append(conditions, `(
			a.serial_number LIKE ? OR
			a.current_display_name LIKE ? OR
			a.subtype LIKE ? OR
			a.assigned_to LIKE ? OR
			a.location LIKE ?
		)`)
		pct := "%" + filter.Search + "%"
		args = append(args, pct, pct, pct, pct, pct)
	}

	if len(conditions) == 0 {
		return "", args
	}
	return " WHERE " + joinAnd(conditions), args
}

func (s *Store) CountAssets(ctx context.Context, filter AssetFilter) (int, error) {
	where, args := buildAssetFilterWhere(filter)
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM assets a"+where, args...).Scan(&n)
	return n, err
}

func (s *Store) ListAssets(ctx context.Context, filter AssetFilter) ([]*models.Asset, error) {
	where, args := buildAssetFilterWhere(filter)
	q := assetSelectSQL + where + " ORDER BY a.created_at DESC, a.id DESC"
	if filter.Limit > 0 {
		q += " LIMIT ? OFFSET ?"
		args = append(args, filter.Limit, filter.Offset)
	}

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.Asset
	for rows.Next() {
		a, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// UpdateAsset updates all mutable fields EXCEPT serial_number.
func (s *Store) UpdateAsset(ctx context.Context, a *models.Asset) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE assets SET
		  category = ?, subtype = ?, status = ?,
		  assigned_to = ?, location = ?,
		  purchase_date = ?, vendor = ?, cost = ?, warranty_expiry = ?,
		  notes = ?
		WHERE id = ?`,
		a.Category, a.Subtype, a.Status,
		a.AssignedTo, a.Location,
		nullTime(a.PurchaseDate), a.Vendor, a.Cost, nullTime(a.WarrantyExpiry),
		a.Notes, a.ID)
	return err
}

// CheckoutAsset atomically checks out an in-stock asset to an employee, optionally renaming it.
func (s *Store) CheckoutAsset(ctx context.Context, assetID int64, assignedTo, newName, notes string, photoBeforeIDs []int64, actor string) (*models.Asset, error) {
	emp := NormalizeEmployeeName(assignedTo)
	if emp == "" {
		return nil, errors.New("employee name is required for checkout")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	asset, err := scanAsset(tx.QueryRowContext(ctx, assetSelectSQL+` WHERE a.id = ?`, assetID))
	if err != nil {
		return nil, fmt.Errorf("asset not found: %w", err)
	}
	if asset.Status != "in_stock" {
		return nil, fmt.Errorf("asset %q is already %s and cannot be checked out", asset.CurrentDisplayName, models.StatusLabel(asset.Status))
	}

	if newName != "" && newName != asset.CurrentDisplayName {
		if _, err := tx.ExecContext(ctx,
			`UPDATE assets SET current_display_name = ? WHERE id = ?`, newName, assetID); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO asset_name_history (asset_id, old_name, new_name, changed_by) VALUES (?,?,?,?)`,
			assetID, asset.CurrentDisplayName, newName, actor); err != nil {
			return nil, err
		}
		asset.CurrentDisplayName = newName
	}

	pbID, metaJSON := buildPhotoMetaAndPrimary(nil, "photo_before_ids", photoBeforeIDs)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO asset_events (asset_id, event_type, actor, assigned_to, condition_notes, photo_before_id, metadata)
		VALUES (?, 'checked_out', ?, ?, ?, ?, ?)`,
		assetID, actor, emp, notes, pbID, metaJSON); err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE assets SET status = 'deployed', assigned_to = ? WHERE id = ?`, emp, assetID); err != nil {
		return nil, err
	}
	asset.Status = "deployed"
	asset.AssignedTo = emp

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return asset, nil
}

// CheckinAsset atomically checks in or updates status of a deployed, in_repair, or lost asset.
func (s *Store) CheckinAsset(ctx context.Context, assetID int64, outcome, notes string, photoAfterID *int64, photoAfterIDs []int64, actor string) (*models.Asset, error) {
	switch outcome {
	case "in_stock", "in_repair", "retired", "lost":
	default:
		outcome = "in_stock"
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	asset, err := scanAsset(tx.QueryRowContext(ctx, assetSelectSQL+` WHERE a.id = ?`, assetID))
	if err != nil {
		return nil, fmt.Errorf("asset not found: %w", err)
	}
	switch asset.Status {
	case "deployed", "in_repair", "lost":
	default:
		return nil, fmt.Errorf("asset %q is %s and cannot be checked in", asset.CurrentDisplayName, models.StatusLabel(asset.Status))
	}

	wasStatus := asset.Status
	oldAssignee := asset.AssignedTo

	eventType := "checked_in"
	switch {
	case outcome == "retired":
		eventType = "retired"
	case outcome == "lost":
		eventType = "lost"
	case outcome == "in_repair":
		eventType = "repaired"
		if notes == "" {
			notes = "Sent to repair"
		}
	case wasStatus == "in_repair" && outcome == "in_stock":
		eventType = "repaired"
		if notes == "" {
			notes = "Repair completed — returned to stock"
		}
	case wasStatus == "lost" && outcome == "in_stock":
		eventType = "found"
		if notes == "" {
			notes = "Recovered — returned to stock"
		}
	}

	metaJSON := "{}"
	if len(photoAfterIDs) > 1 {
		if b, err := json.Marshal(map[string]any{"photo_after_ids": photoAfterIDs}); err == nil {
			metaJSON = string(b)
		}
	}
	var paID sql.NullInt64
	if photoAfterID != nil {
		paID = sql.NullInt64{Int64: *photoAfterID, Valid: true}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO asset_events (asset_id, event_type, actor, assigned_to, condition_notes, photo_after_id, metadata)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		assetID, eventType, actor, oldAssignee, notes, paID, metaJSON); err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE assets SET status = ?, assigned_to = '' WHERE id = ?`, outcome, assetID); err != nil {
		return nil, err
	}
	asset.Status = outcome
	asset.AssignedTo = ""

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return asset, nil
}

// ListAvailableReplacementAssets returns unassigned assets currently in stock.
func (s *Store) ListAvailableReplacementAssets(ctx context.Context) ([]*models.Asset, error) {
	all, err := s.ListAssets(ctx, AssetFilter{Status: "in_stock"})
	if err != nil {
		return nil, err
	}
	var out []*models.Asset
	for _, a := range all {
		if strings.TrimSpace(a.AssignedTo) == "" {
			out = append(out, a)
		}
	}
	return out, nil
}

// ReplaceAsset atomically checks in oldAssetID with oldStatus and checks out newAssetID to employeeName,
// optionally attaching after/damage photos to the old asset's event and before photos to the new asset's checkout.
func (s *Store) ReplaceAsset(ctx context.Context, oldAssetID, newAssetID int64, oldStatus, employeeName, notes, actor string, oldAfterIDs, newBeforeIDs []int64) (*models.Asset, *models.Asset, error) {
	if oldAssetID == newAssetID {
		return nil, nil, errors.New("cannot replace an asset with itself")
	}
	if oldStatus == "" {
		oldStatus = "in_repair"
	}
	switch oldStatus {
	case "in_repair", "in_stock", "retired", "lost":
	default:
		return nil, nil, fmt.Errorf("invalid old asset status %q", oldStatus)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()

	oldAsset, err := scanAsset(tx.QueryRowContext(ctx, assetSelectSQL+` WHERE a.id = ?`, oldAssetID))
	if err != nil {
		return nil, nil, fmt.Errorf("old asset not found: %w", err)
	}
	if oldAsset.Status != "deployed" {
		return nil, nil, fmt.Errorf("asset %q is %s and cannot be replaced", oldAsset.CurrentDisplayName, models.StatusLabel(oldAsset.Status))
	}

	newAsset, err := scanAsset(tx.QueryRowContext(ctx, assetSelectSQL+` WHERE a.id = ?`, newAssetID))
	if err != nil {
		return nil, nil, fmt.Errorf("replacement asset not found: %w", err)
	}
	if newAsset.Status != "in_stock" || strings.TrimSpace(newAsset.AssignedTo) != "" {
		return nil, nil, fmt.Errorf("replacement asset %q is not available in stock (status: %s)", newAsset.CurrentDisplayName, models.StatusLabel(newAsset.Status))
	}

	emp := strings.TrimSpace(employeeName)
	if emp == "" {
		emp = strings.TrimSpace(oldAsset.AssignedTo)
	}
	if emp == "" {
		return nil, nil, errors.New("employee name is required for replacement")
	}
	emp = NormalizeEmployeeName(emp)

	// 1. Update old asset status & clear assignment
	if _, err := tx.ExecContext(ctx, `UPDATE assets SET status = ?, assigned_to = '' WHERE id = ?`, oldStatus, oldAsset.ID); err != nil {
		return nil, nil, err
	}
	oldAsset.Status = oldStatus
	oldAsset.AssignedTo = ""

	oldEventType := "checked_in"
	if oldStatus == "retired" {
		oldEventType = "retired"
	} else if oldStatus == "lost" {
		oldEventType = "lost"
	}
	checkinNotes := fmt.Sprintf("Replaced with %s (%s) for %s", newAsset.CurrentDisplayName, models.StatusLabel(oldStatus), emp)
	if notes != "" {
		checkinNotes += ": " + notes
	}
	oldPaID, oldMeta := buildPhotoMetaAndPrimary(map[string]any{
		"replaced_by_id":   newAsset.ID,
		"replaced_by_name": newAsset.CurrentDisplayName,
	}, "photo_after_ids", oldAfterIDs)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO asset_events (asset_id, event_type, actor, assigned_to, condition_notes, photo_after_id, metadata)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		oldAsset.ID, oldEventType, actor, emp, checkinNotes, oldPaID, oldMeta); err != nil {
		return nil, nil, err
	}

	// 2. Check out replacement asset to employee
	if _, err := tx.ExecContext(ctx, `UPDATE assets SET status = 'deployed', assigned_to = ? WHERE id = ?`, emp, newAsset.ID); err != nil {
		return nil, nil, err
	}
	newAsset.Status = "deployed"
	newAsset.AssignedTo = emp

	checkoutNotes := fmt.Sprintf("Issued as replacement for %s", oldAsset.CurrentDisplayName)
	if notes != "" {
		checkoutNotes += ": " + notes
	}
	newPbID, newMeta := buildPhotoMetaAndPrimary(map[string]any{
		"replaces_id":   oldAsset.ID,
		"replaces_name": oldAsset.CurrentDisplayName,
	}, "photo_before_ids", newBeforeIDs)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO asset_events (asset_id, event_type, actor, assigned_to, condition_notes, photo_before_id, metadata)
		VALUES (?, 'checked_out', ?, ?, ?, ?, ?)`,
		newAsset.ID, actor, emp, checkoutNotes, newPbID, newMeta); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return oldAsset, newAsset, nil
}

// RenameAsset updates current_display_name and inserts a history row in one transaction.
func (s *Store) RenameAsset(ctx context.Context, assetID int64, oldName, newName, changedBy string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`UPDATE assets SET current_display_name = ? WHERE id = ?`, newName, assetID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO asset_name_history (asset_id, old_name, new_name, changed_by) VALUES (?,?,?,?)`,
		assetID, oldName, newName, changedBy); err != nil {
		return err
	}
	return tx.Commit()
}

// AdminCorrectSerial performs the only allowed path to change a serial number.
// It logs an admin_correction event and is never a silent field edit.
func (s *Store) AdminCorrectSerial(ctx context.Context, assetID int64, oldSerial, newSerial, actor, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`UPDATE assets SET serial_number = ?, qr_code_value = ? WHERE id = ?`,
		newSerial, newSerial, assetID); err != nil {
		return err
	}
	metadata := fmt.Sprintf(`{"old_serial":%q,"new_serial":%q,"reason":%q}`, oldSerial, newSerial, reason)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO asset_events (asset_id, event_type, actor, condition_notes, metadata)
		VALUES (?, 'admin_correction', ?, ?, ?)`,
		assetID, actor, "Serial number corrected: "+oldSerial+" → "+newSerial, metadata); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) GetAssetNameHistory(ctx context.Context, assetID int64) ([]*models.AssetNameHistory, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, asset_id, old_name, new_name, changed_by, changed_at
		 FROM asset_name_history WHERE asset_id = ? ORDER BY changed_at DESC`, assetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.AssetNameHistory
	for rows.Next() {
		h := &models.AssetNameHistory{}
		var ts string
		if err := rows.Scan(&h.ID, &h.AssetID, &h.OldName, &h.NewName, &h.ChangedBy, &ts); err != nil {
			return nil, err
		}
		h.ChangedAt = parseDBTime(ts)
		out = append(out, h)
	}
	return out, rows.Err()
}

// ──────────────────────────────────────────────────────────────────────────────
// Asset Events
// ──────────────────────────────────────────────────────────────────────────────

func (s *Store) InsertEvent(ctx context.Context, e *models.AssetEvent) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO asset_events
		  (asset_id, event_type, actor, assigned_to, condition_notes,
		   photo_before_id, photo_after_id, metadata)
		VALUES (?,?,?,?,?,?,?,?)`,
		e.AssetID, e.EventType, e.Actor, e.AssignedTo, e.ConditionNotes,
		e.PhotoBeforeID, e.PhotoAfterID, e.Metadata)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) GetEventsByAsset(ctx context.Context, assetID int64) ([]*models.AssetEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
		  e.id, e.asset_id, e.event_type, e.actor, e.assigned_to,
		  e.condition_notes, e.photo_before_id, e.photo_after_id,
		  e.metadata, e.timestamp,
		  pb.id, pb.storage_path, pb.original_size_bytes, pb.compressed_size_bytes,
		  pa.id, pa.storage_path, pa.original_size_bytes, pa.compressed_size_bytes
		FROM asset_events e
		LEFT JOIN photos pb ON pb.id = e.photo_before_id
		LEFT JOIN photos pa ON pa.id = e.photo_after_id
		WHERE e.asset_id = ?
		ORDER BY e.timestamp DESC, e.id DESC`, assetID)
	if err != nil {
		return nil, err
	}
	events, err := scanEvents(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}

	// Enrich metadata links and multi-photo arrays after closing rows (MaxOpenConns=1).
	for _, e := range events {
		if e.Metadata != "" && e.Metadata != "{}" {
			var meta struct {
				ReplacedByID   int64   `json:"replaced_by_id"`
				ReplacedByName string  `json:"replaced_by_name"`
				ReplacesID     int64   `json:"replaces_id"`
				ReplacesName   string  `json:"replaces_name"`
				PhotoBeforeIDs []int64 `json:"photo_before_ids"`
				PhotoAfterIDs  []int64 `json:"photo_after_ids"`
			}
			if err := json.Unmarshal([]byte(e.Metadata), &meta); err == nil {
				if meta.ReplacedByID > 0 {
					e.LinkedAssetID = meta.ReplacedByID
					e.LinkedAssetName = meta.ReplacedByName
					e.LinkedLabel = "Replaced with"
				} else if meta.ReplacesID > 0 {
					e.LinkedAssetID = meta.ReplacesID
					e.LinkedAssetName = meta.ReplacesName
					e.LinkedLabel = "Replaces"
				}
				e.PhotosBefore = s.hydrateEventPhotos(ctx, e.PhotoBefore, meta.PhotoBeforeIDs)
				e.PhotosAfter = s.hydrateEventPhotos(ctx, e.PhotoAfter, meta.PhotoAfterIDs)
			}
		}
		if len(e.PhotosBefore) == 0 && e.PhotoBefore != nil {
			e.PhotosBefore = []*models.Photo{e.PhotoBefore}
		}
		if len(e.PhotosAfter) == 0 && e.PhotoAfter != nil {
			e.PhotosAfter = []*models.Photo{e.PhotoAfter}
		}
	}
	return events, nil
}

func buildPhotoMetaAndPrimary(base map[string]any, arrayKey string, ids []int64) (sql.NullInt64, string) {
	var primary sql.NullInt64
	if len(ids) > 0 {
		primary = sql.NullInt64{Int64: ids[0], Valid: true}
	}
	if len(base) == 0 && len(ids) <= 1 {
		return primary, "{}"
	}
	m := make(map[string]any, len(base)+1)
	for k, v := range base {
		m[k] = v
	}
	if len(ids) > 1 {
		m[arrayKey] = ids
	}
	b, err := json.Marshal(m)
	if err != nil {
		return primary, "{}"
	}
	return primary, string(b)
}

func (s *Store) hydrateEventPhotos(ctx context.Context, primary *models.Photo, ids []int64) []*models.Photo {
	if len(ids) == 0 {
		return nil
	}
	out := make([]*models.Photo, 0, len(ids))
	for _, pid := range ids {
		if primary != nil && primary.ID == pid {
			out = append(out, primary)
			continue
		}
		if p, err := s.GetPhoto(ctx, pid); err == nil && p != nil {
			out = append(out, p)
		}
	}
	return out
}

func (s *Store) GetRecentEvents(ctx context.Context, limit int) ([]*models.AssetEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
		  e.id, e.asset_id, COALESCE(a.current_display_name, ''),
		  e.event_type, e.actor, e.assigned_to,
		  e.condition_notes, e.timestamp
		FROM asset_events e
		LEFT JOIN assets a ON a.id = e.asset_id
		ORDER BY e.timestamp DESC, e.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.AssetEvent
	for rows.Next() {
		e := &models.AssetEvent{}
		var ts string
		if err := rows.Scan(
			&e.ID, &e.AssetID, &e.AssetName,
			&e.EventType, &e.Actor, &e.AssignedTo,
			&e.ConditionNotes, &ts,
		); err != nil {
			return nil, err
		}
		e.Timestamp = parseDBTime(ts)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) GetEventsByAssignee(ctx context.Context, assignee string, limit int) ([]*models.AssetEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
		  e.id, e.asset_id, COALESCE(a.current_display_name, ''),
		  e.event_type, e.actor, e.assigned_to,
		  e.condition_notes, e.timestamp
		FROM asset_events e
		LEFT JOIN assets a ON a.id = e.asset_id
		WHERE LOWER(TRIM(e.assigned_to)) = LOWER(TRIM(?))
		ORDER BY e.timestamp DESC, e.id DESC LIMIT ?`, assignee, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.AssetEvent
	for rows.Next() {
		e := &models.AssetEvent{}
		var ts string
		if err := rows.Scan(
			&e.ID, &e.AssetID, &e.AssetName,
			&e.EventType, &e.Actor, &e.AssignedTo,
			&e.ConditionNotes, &ts,
		); err != nil {
			return nil, err
		}
		e.Timestamp = parseDBTime(ts)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ExtractStockMovementEmployee extracts the target employee name from structured movement notes.
func ExtractStockMovementEmployee(notes string) string {
	var body string
	switch {
	case strings.HasPrefix(notes, "Issued to "):
		body = notes[len("Issued to "):]
	case strings.HasPrefix(notes, "Issued as Replacement to "):
		body = notes[len("Issued as Replacement to "):]
	case strings.HasPrefix(notes, "Returned from "):
		body = notes[len("Returned from "):]
	case strings.HasPrefix(notes, "Replaced ("):
		idx := strings.Index(notes, ") from ")
		if idx == -1 {
			return ""
		}
		body = notes[idx+len(") from "):]
	default:
		return ""
	}
	cut := len(body)
	for _, sep := range []string{":", "("} {
		if idx := strings.Index(body, sep); idx != -1 && idx < cut {
			cut = idx
		}
	}
	return NormalizeEmployeeName(strings.TrimSpace(body[:cut]))
}

func (s *Store) GetStockMovementsForUser(ctx context.Context, userName string) ([]*models.StockMovement, error) {
	target := NormalizeEmployeeName(userName)
	if target == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.stock_item_id, COALESCE(i.name, ''), m.change, m.reason, m.notes, m.actor, m.from_employee, m.timestamp
		FROM stock_movements m
		LEFT JOIN stock_items i ON m.stock_item_id = i.id
		WHERE LOWER(m.notes) LIKE LOWER(?)
		ORDER BY m.timestamp DESC, m.id DESC`, "%"+target+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []*models.StockMovement
	for rows.Next() {
		sm := &models.StockMovement{}
		var ts string
		var fromEmp int
		if err := rows.Scan(&sm.ID, &sm.StockItemID, &sm.ItemName, &sm.Change, &sm.Reason, &sm.Notes, &sm.Actor, &fromEmp, &ts); err != nil {
			return nil, err
		}
		sm.FromEmployee = fromEmp != 0
		sm.Timestamp = parseDBTime(ts)
		if sm.Reason != "adjustment" {
			extracted := ExtractStockMovementEmployee(sm.Notes)
			if !strings.EqualFold(extracted, target) {
				continue
			}
		}
		list = append(list, sm)
	}
	return list, rows.Err()
}

// NormalizeEmployeeName normalizes names to consistent Title Case with uppercase suffixes (e.g. 'alex morgan' -> 'Alex Morgan', 'sam cj' -> 'Sam CJ').
func NormalizeEmployeeName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	words := strings.Fields(s)
	acronyms := map[string]bool{
		"CJ": true, "MS": true, "MT": true, "DK": true, "MJ": true,
		"PD": true, "KS": true, "PM": true, "MA": true, "ER": true, "PS": true,
	}
	for i, w := range words {
		if len(w) == 0 {
			continue
		}
		upperW := strings.ToUpper(w)
		if acronyms[upperW] {
			words[i] = upperW
			continue
		}
		runes := []rune(strings.ToLower(w))
		runes[0] = []rune(strings.ToUpper(string(runes[0])))[0]
		words[i] = string(runes)
	}
	return strings.Join(words, " ")
}

func (s *Store) ListEmployees(ctx context.Context) ([]string, error) {
	query := `
		SELECT DISTINCT TRIM(name) FROM (
			-- Currently assigned
			SELECT assigned_to AS name FROM assets WHERE assigned_to IS NOT NULL AND TRIM(assigned_to) != ''
			UNION
			-- Historical checkout events (captures employees whose assets were all returned)
			SELECT assigned_to AS name FROM asset_events WHERE assigned_to IS NOT NULL AND TRIM(assigned_to) != ''
			UNION
			-- Employees who received stock items
			SELECT CASE 
				WHEN notes LIKE 'Issued to %' THEN 
					TRIM(SUBSTR(notes, 11,
						CASE
							WHEN INSTR(SUBSTR(notes, 11), ':') > 0 AND INSTR(SUBSTR(notes, 11), '(') > 0
								THEN MIN(INSTR(SUBSTR(notes, 11), ':'), INSTR(SUBSTR(notes, 11), '(')) - 1
							WHEN INSTR(SUBSTR(notes, 11), ':') > 0
								THEN INSTR(SUBSTR(notes, 11), ':') - 1
							WHEN INSTR(SUBSTR(notes, 11), '(') > 0
								THEN INSTR(SUBSTR(notes, 11), '(') - 1
							ELSE LENGTH(SUBSTR(notes, 11))
						END
					))
				WHEN notes LIKE 'Issued as Replacement to %' THEN
					TRIM(SUBSTR(notes, 26,
						CASE
							WHEN INSTR(SUBSTR(notes, 26), ':') > 0 AND INSTR(SUBSTR(notes, 26), '(') > 0
								THEN MIN(INSTR(SUBSTR(notes, 26), ':'), INSTR(SUBSTR(notes, 26), '(')) - 1
							WHEN INSTR(SUBSTR(notes, 26), ':') > 0
								THEN INSTR(SUBSTR(notes, 26), ':') - 1
							WHEN INSTR(SUBSTR(notes, 26), '(') > 0
								THEN INSTR(SUBSTR(notes, 26), '(') - 1
							ELSE LENGTH(SUBSTR(notes, 26))
						END
					))
				ELSE ''
			END AS name FROM stock_movements WHERE reason = 'issued'
		) WHERE name != '' ORDER BY name ASC
	`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	seen := make(map[string]string)
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil && n != "" {
			norm := NormalizeEmployeeName(n)
			if norm != "" {
				key := strings.ToLower(norm)
				if _, exists := seen[key]; !exists {
					seen[key] = norm
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(seen))
	for _, name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func (s *Store) GetEmployeesSummary(ctx context.Context) ([]*models.EmployeeSummary, error) {
	names, err := s.ListEmployees(ctx)
	if err != nil {
		return nil, err
	}

	assetsByUser := make(map[string][]string)
	assetRows, err := s.db.QueryContext(ctx, `
		SELECT current_display_name, assigned_to
		FROM assets
		WHERE assigned_to IS NOT NULL AND TRIM(assigned_to) != ''
		ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	for assetRows.Next() {
		var disp, assigned string
		if err := assetRows.Scan(&disp, &assigned); err != nil {
			assetRows.Close()
			return nil, err
		}
		key := strings.ToLower(NormalizeEmployeeName(assigned))
		if key != "" {
			assetsByUser[key] = append(assetsByUser[key], disp)
		}
	}
	if err := assetRows.Err(); err != nil {
		assetRows.Close()
		return nil, err
	}
	assetRows.Close()

	stockByUser := make(map[string]int)
	movRows, err := s.db.QueryContext(ctx, `
		SELECT reason, change, notes
		FROM stock_movements
		WHERE reason IN ('issued', 'returned', 'damaged', 'lost')`)
	if err != nil {
		return nil, err
	}
	for movRows.Next() {
		var reason, notes string
		var ch int
		if err := movRows.Scan(&reason, &ch, &notes); err != nil {
			movRows.Close()
			return nil, err
		}
		emp := ExtractStockMovementEmployee(notes)
		if emp == "" {
			continue
		}
		if ch < 0 {
			ch = -ch
		}
		key := strings.ToLower(emp)
		if reason == "issued" {
			stockByUser[key] += ch
		} else {
			stockByUser[key] -= ch
		}
	}
	if err := movRows.Err(); err != nil {
		movRows.Close()
		return nil, err
	}
	movRows.Close()

	list := make([]*models.EmployeeSummary, 0, len(names))
	for _, rawName := range names {
		displayName := NormalizeEmployeeName(rawName)
		key := strings.ToLower(displayName)
		userAssets := assetsByUser[key]
		netStock := stockByUser[key]
		if netStock < 0 {
			netStock = 0
		}
		isActive := len(userAssets) > 0 || netStock > 0
		list = append(list, &models.EmployeeSummary{
			Name:       displayName,
			AssetCount: len(userAssets),
			StockCount: netStock,
			Assets:     userAssets,
			IsActive:   isActive,
		})
	}
	return list, nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Photos
// ──────────────────────────────────────────────────────────────────────────────

func (s *Store) InsertPhoto(ctx context.Context, p *models.Photo) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO photos (storage_path, original_size_bytes, compressed_size_bytes, mime_type, uploaded_by)
		VALUES (?,?,?,?,?)`,
		p.StoragePath, p.OriginalSizeBytes, p.CompressedSizeBytes, p.MimeType, p.UploadedBy)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) GetPhoto(ctx context.Context, id int64) (*models.Photo, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, storage_path, original_size_bytes, compressed_size_bytes, mime_type, uploaded_by, created_at
		 FROM photos WHERE id = ?`, id)
	p := &models.Photo{}
	var uid sql.NullInt64
	var ts string
	err := row.Scan(&p.ID, &p.StoragePath, &p.OriginalSizeBytes, &p.CompressedSizeBytes,
		&p.MimeType, &uid, &ts)
	if err != nil {
		return nil, err
	}
	if uid.Valid {
		p.UploadedBy = &uid.Int64
	}
	p.CreatedAt = parseDBTime(ts)
	return p, nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Stock
// ──────────────────────────────────────────────────────────────────────────────

func (s *Store) CreateStockItem(ctx context.Context, item *models.StockItem) (int64, error) {
	if item.TotalQuantity <= 0 {
		item.TotalQuantity = item.QuantityOnHand
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO stock_items (name, subtype, quantity_on_hand, total_quantity, min_threshold, location, notes, created_by)
		VALUES (?,?,?,?,?,?,?,?)`,
		item.Name, item.Subtype, item.QuantityOnHand, item.TotalQuantity, item.MinThreshold,
		item.Location, item.Notes, item.CreatedBy)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

const stockSelectSQL = `SELECT id, name, subtype, quantity_on_hand, total_quantity, min_threshold, location, notes, created_by, last_updated, created_at,
	      MAX(0, COALESCE((SELECT SUM(CASE WHEN reason='issued' THEN ABS(change) ELSE 0 END) -
	                              SUM(CASE WHEN reason='returned' THEN change ELSE 0 END) -
	                              SUM(CASE WHEN reason IN ('damaged','lost') AND from_employee=1 THEN ABS(change) ELSE 0 END)
	                       FROM stock_movements WHERE stock_item_id=stock_items.id), 0)) AS checked_out,
	      COALESCE((SELECT SUM(ABS(change)) FROM stock_movements
	                WHERE stock_item_id=stock_items.id AND reason IN ('damaged','lost')), 0) AS written_off
	      FROM stock_items`

func (s *Store) GetStockItemByID(ctx context.Context, id int64) (*models.StockItem, error) {
	row := s.db.QueryRowContext(ctx, stockSelectSQL+` WHERE id = ?`, id)
	return scanStockItem(row)
}

func (s *Store) ListStockItems(ctx context.Context, search string) ([]*models.StockItem, error) {
	q := stockSelectSQL
	args := []any{}
	if search != "" {
		q += ` WHERE name LIKE ? OR subtype LIKE ? OR location LIKE ?`
		pct := "%" + search + "%"
		args = append(args, pct, pct, pct)
	}
	q += ` ORDER BY name`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.StockItem
	for rows.Next() {
		item, err := scanStockItem(rows)
		if err != nil {
			return nil, err
		}
		item.IsLowStock = item.QuantityOnHand <= item.MinThreshold
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) AdjustStock(ctx context.Context, itemID int64, change int, reason, notes, actor string) error {
	if change == 0 {
		return errors.New("quantity change must be non-zero")
	}
	switch reason {
	case "received", "returned":
		if change <= 0 {
			return fmt.Errorf("quantity change for %s must be positive (e.g. +%d)", models.ReasonLabel(reason), -change)
		}
	case "issued", "damaged", "lost":
		if change >= 0 {
			return fmt.Errorf("quantity change for %s must be negative (e.g. -%d)", models.ReasonLabel(reason), change)
		}
	case "adjustment":
	default:
		return fmt.Errorf("invalid stock adjustment reason %q", reason)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var curQty, totalQty int
	if err := tx.QueryRowContext(ctx, `SELECT quantity_on_hand, total_quantity FROM stock_items WHERE id = ?`, itemID).Scan(&curQty, &totalQty); err != nil {
		return err
	}
	newQty := curQty + change
	if newQty < 0 {
		return fmt.Errorf("insufficient stock: only %d unit(s) available", curQty)
	}

	newTotal := totalQty
	if reason == "received" && change > 0 {
		newTotal = totalQty + change
	} else if reason == "adjustment" && newQty > totalQty {
		newTotal = newQty
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE stock_items
		SET quantity_on_hand = ?,
		    total_quantity = ?,
		    last_updated = strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE id = ?`, newQty, newTotal, itemID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO stock_movements (stock_item_id, change, reason, notes, actor, from_employee)
		VALUES (?,?,?,?,?,0)`, itemID, change, reason, notes, actor); err != nil {
		return err
	}
	return tx.Commit()
}

// StockIssueLine represents an accessory item and quantity to issue to an employee.
type StockIssueLine struct {
	ItemID   int64
	Quantity int
}

// IssueStockBatch atomically issues one or more accessories to an employee.
func (s *Store) IssueStockBatch(ctx context.Context, employeeName string, lines []StockIssueLine, notes, actor string) error {
	emp := NormalizeEmployeeName(employeeName)
	if emp == "" {
		return errors.New("employee name is required")
	}

	// Merge duplicate item IDs while preserving submission order.
	var orderedIDs []int64
	merged := make(map[int64]int)
	for _, l := range lines {
		if l.ItemID <= 0 || l.Quantity <= 0 {
			continue
		}
		if _, exists := merged[l.ItemID]; !exists {
			orderedIDs = append(orderedIDs, l.ItemID)
		}
		merged[l.ItemID] += l.Quantity
	}
	if len(orderedIDs) == 0 {
		return errors.New("select at least one accessory item")
	}

	fullNotes := fmt.Sprintf("Issued to %s", emp)
	if notes != "" {
		fullNotes = fmt.Sprintf("Issued to %s: %s", emp, notes)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, itemID := range orderedIDs {
		qty := merged[itemID]
		var itemName string
		var curQty int
		if err := tx.QueryRowContext(ctx,
			`SELECT name, quantity_on_hand FROM stock_items WHERE id = ?`, itemID).Scan(&itemName, &curQty); err != nil {
			return fmt.Errorf("accessory item not found: %w", err)
		}
		if curQty < qty {
			return fmt.Errorf("insufficient stock for %s: only %d unit(s) available", itemName, curQty)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE stock_items
			SET quantity_on_hand = quantity_on_hand - ?,
			    last_updated = strftime('%Y-%m-%dT%H:%M:%SZ','now')
			WHERE id = ?`, qty, itemID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO stock_movements (stock_item_id, change, reason, notes, actor, from_employee)
			VALUES (?, ?, 'issued', ?, ?, 0)`, itemID, -qty, fullNotes, actor); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// applyEmployeeStockOutcomeTx records an employee accessory return, damage write-off, or loss inside tx.
func applyEmployeeStockOutcomeTx(ctx context.Context, tx *sql.Tx, itemID int64, qty int, condition, fullNotes, actor string, fromEmployee int) error {
	switch condition {
	case "Good/Returned":
		if _, err := tx.ExecContext(ctx, `
			UPDATE stock_items SET quantity_on_hand = quantity_on_hand + ?,
			last_updated = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, qty, itemID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO stock_movements (stock_item_id, change, reason, notes, actor, from_employee)
			VALUES (?, ?, 'returned', ?, ?, ?)`, itemID, qty, fullNotes, actor, fromEmployee)
		return err
	case "Lost/Missing":
		// Already held by employee, so shelf quantity_on_hand does not drop again.
		if _, err := tx.ExecContext(ctx, `
			UPDATE stock_items SET last_updated = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, itemID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO stock_movements (stock_item_id, change, reason, notes, actor, from_employee)
			VALUES (?, ?, 'lost', ?, ?, ?)`, itemID, -qty, fullNotes, actor, fromEmployee)
		return err
	default: // "Damaged/Faulty"
		// Broken item was with employee (not on shelf), so shelf quantity_on_hand stays unchanged.
		if _, err := tx.ExecContext(ctx, `
			UPDATE stock_items SET last_updated = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, itemID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO stock_movements (stock_item_id, change, reason, notes, actor, from_employee)
			VALUES (?, ?, 'damaged', ?, ?, ?)`, itemID, -qty, fullNotes, actor, fromEmployee)
		return err
	}
}

// employeeHeldStockQtyTx computes the net quantity of itemID currently held by emp inside tx.
func employeeHeldStockQtyTx(ctx context.Context, tx *sql.Tx, itemID int64, emp string) (int, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT reason, change, notes
		FROM stock_movements
		WHERE stock_item_id = ?
		  AND reason IN ('issued', 'returned', 'damaged', 'lost')
		  AND LOWER(notes) LIKE LOWER(?)`, itemID, "%"+emp+"%")
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	held := 0
	for rows.Next() {
		var reason, notes string
		var ch int
		if err := rows.Scan(&reason, &ch, &notes); err != nil {
			return 0, err
		}
		if !strings.EqualFold(ExtractStockMovementEmployee(notes), emp) {
			continue
		}
		if ch < 0 {
			ch = -ch
		}
		if reason == "issued" {
			held += ch
		} else {
			held -= ch
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return held, nil
}

// ReturnStockFromEmployee records an employee returning, damaging, or losing an accessory.
func (s *Store) ReturnStockFromEmployee(ctx context.Context, itemID int64, qty int, condition, employeeName, notes, actor string) (string, error) {
	if qty <= 0 {
		qty = 1
	}
	if condition == "" {
		condition = "Good/Returned"
	}
	switch condition {
	case "Good/Returned", "Damaged/Faulty", "Lost/Missing":
	default:
		return "", fmt.Errorf("invalid return condition %q", condition)
	}

	emp := NormalizeEmployeeName(employeeName)
	var fullNotes string
	fromEmp := 0
	if emp != "" {
		fromEmp = 1
		if condition == "Good/Returned" {
			fullNotes = fmt.Sprintf("Returned from %s", emp)
		} else {
			fullNotes = fmt.Sprintf("Returned from %s (%s)", emp, condition)
		}
	} else {
		if condition == "Good/Returned" {
			fullNotes = "Manual return"
		} else {
			fullNotes = fmt.Sprintf("Written off (%s)", condition)
		}
	}
	if notes != "" {
		fullNotes += ": " + notes
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	var itemName string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM stock_items WHERE id = ?`, itemID).Scan(&itemName); err != nil {
		return "", fmt.Errorf("stock item not found: %w", err)
	}

	if emp != "" {
		held, err := employeeHeldStockQtyTx(ctx, tx, itemID, emp)
		if err != nil {
			return "", err
		}
		if held < qty {
			if held < 0 {
				held = 0
			}
			return "", fmt.Errorf("%s only holds %d unit(s) of %s", emp, held, itemName)
		}
	}

	if err := applyEmployeeStockOutcomeTx(ctx, tx, itemID, qty, condition, fullNotes, actor, fromEmp); err != nil {
		return "", err
	}

	if err := tx.Commit(); err != nil {
		return "", err
	}
	return itemName, nil
}

// ReplaceStock atomically processes an employee's returned/damaged/lost accessory and issues a replacement.
func (s *Store) ReplaceStock(ctx context.Context, oldItemID, replacementItemID int64, condition, employeeName, notes, actor string) (string, string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()

	var oldName string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM stock_items WHERE id = ?`, oldItemID).Scan(&oldName); err != nil {
		return "", "", fmt.Errorf("original stock item not found: %w", err)
	}

	var replName string
	var replQty int
	if err := tx.QueryRowContext(ctx, `SELECT name, quantity_on_hand FROM stock_items WHERE id = ?`, replacementItemID).Scan(&replName, &replQty); err != nil {
		return "", "", fmt.Errorf("replacement stock item not found: %w", err)
	}
	if replQty < 1 {
		return "", "", fmt.Errorf("replacement item %q is out of stock", replName)
	}

	emp := NormalizeEmployeeName(employeeName)
	if emp == "" {
		return "", "", errors.New("employee name is required for replacement")
	}
	held, err := employeeHeldStockQtyTx(ctx, tx, oldItemID, emp)
	if err != nil {
		return "", "", err
	}
	if held < 1 {
		return "", "", fmt.Errorf("%s does not currently hold any %s to replace", emp, oldName)
	}

	returnNotes := fmt.Sprintf("Replaced (%s) from %s", condition, emp)
	if notes != "" {
		returnNotes += ": " + notes
	}

	// 1. Handle old item returned/written off by employee
	if err := applyEmployeeStockOutcomeTx(ctx, tx, oldItemID, 1, condition, returnNotes, actor, 1); err != nil {
		return "", "", err
	}

	// 2. Issue 1 unit of replacement item from shelf
	issueNotes := fmt.Sprintf("Issued as Replacement to %s (Replaced %s)", emp, oldName)
	if notes != "" {
		issueNotes += ": " + notes
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE stock_items SET quantity_on_hand = quantity_on_hand - 1,
		last_updated = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, replacementItemID); err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO stock_movements (stock_item_id, change, reason, notes, actor, from_employee)
		VALUES (?, -1, 'issued', ?, ?, 0)`, replacementItemID, issueNotes, actor); err != nil {
		return "", "", err
	}

	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return oldName, replName, nil
}

func (s *Store) UpdateStockItem(ctx context.Context, item *models.StockItem) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE stock_items SET name=?, subtype=?, min_threshold=?, location=?, notes=?,
		last_updated=strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE id=?`,
		item.Name, item.Subtype, item.MinThreshold, item.Location, item.Notes, item.ID)
	return err
}

func (s *Store) GetStockMovements(ctx context.Context, itemID int64) ([]*models.StockMovement, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, stock_item_id, change, reason, notes, actor, from_employee, timestamp
		FROM stock_movements WHERE stock_item_id = ? ORDER BY timestamp DESC, id DESC`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.StockMovement
	for rows.Next() {
		m := &models.StockMovement{}
		var ts string
		var fromEmp int
		if err := rows.Scan(&m.ID, &m.StockItemID, &m.Change, &m.Reason, &m.Notes, &m.Actor, &fromEmp, &ts); err != nil {
			return nil, err
		}
		m.FromEmployee = fromEmp != 0
		m.Timestamp = parseDBTime(ts)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) CountLowStockItems(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM stock_items WHERE quantity_on_hand <= min_threshold`).Scan(&n)
	return n, err
}

// ──────────────────────────────────────────────────────────────────────────────
// Dashboard aggregates
// ──────────────────────────────────────────────────────────────────────────────

type AssetCount struct {
	Category string
	Status   string
	Count    int
}

func (s *Store) AssetCountsByStatus(ctx context.Context) ([]AssetCount, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT category, status, COUNT(*) FROM assets GROUP BY category, status ORDER BY category, status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AssetCount
	for rows.Next() {
		var ac AssetCount
		if err := rows.Scan(&ac.Category, &ac.Status, &ac.Count); err != nil {
			return nil, err
		}
		out = append(out, ac)
	}
	return out, rows.Err()
}

// AssetFilter holds search/filter criteria for listing assets.
type AssetFilter struct {
	Category        string
	Status          string
	AssignedTo      string
	AssignedToExact string
	Location        string
	Search          string
	Limit           int
	Offset          int
}

// ──────────────────────────────────────────────────────────────────────────────
// Helpers
// ──────────────────────────────────────────────────────────────────────────────

const assetSelectSQL = `
	SELECT a.id, a.serial_number, a.category, a.subtype, a.current_display_name,
	       a.status, a.assigned_to, a.location, a.purchase_date, a.vendor, a.cost,
	       a.warranty_expiry, a.qr_code_value, a.notes, a.created_by, a.created_at
	FROM assets a`

type scanner interface {
	Scan(dest ...any) error
}

func scanAsset(row scanner) (*models.Asset, error) {
	a := &models.Asset{}
	var pd, we, cat sql.NullString
	var cost sql.NullFloat64
	var createdBy sql.NullInt64
	var createdAt string
	err := row.Scan(
		&a.ID, &a.SerialNumber, &a.Category, &a.Subtype, &a.CurrentDisplayName,
		&a.Status, &a.AssignedTo, &a.Location, &pd, &a.Vendor, &cost,
		&we, &a.QRCodeValue, &a.Notes, &createdBy, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	_ = cat
	if pd.Valid {
		t, _ := time.Parse("2006-01-02", pd.String)
		a.PurchaseDate = &t
	}
	if we.Valid {
		t, _ := time.Parse("2006-01-02", we.String)
		a.WarrantyExpiry = &t
	}
	if cost.Valid {
		a.Cost = &cost.Float64
	}
	if createdBy.Valid {
		a.CreatedBy = &createdBy.Int64
	}
	a.CreatedAt = parseDBTime(createdAt)
	return a, nil
}

func scanUser(row scanner) (*models.User, error) {
	u := &models.User{}
	var la sql.NullString
	var totpEnabled int
	var createdAt string
	err := row.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.TOTPSecret, &totpEnabled, &u.Role, &la, &createdAt)
	if err != nil {
		return nil, err
	}
	u.TOTPEnabled = totpEnabled != 0
	if la.Valid {
		t := parseDBTime(la.String)
		u.LastLoginAt = &t
	}
	u.CreatedAt = parseDBTime(createdAt)
	return u, nil
}

func scanEvents(rows *sql.Rows) ([]*models.AssetEvent, error) {
	var out []*models.AssetEvent
	for rows.Next() {
		e := &models.AssetEvent{}
		// Columns: id, asset_id, event_type, actor, assigned_to,
		//          condition_notes, photo_before_id(fk), photo_after_id(fk), metadata, timestamp,
		//          pb.id, pb.storage_path, pb.orig_size, pb.comp_size,
		//          pa.id, pa.storage_path, pa.orig_size, pa.comp_size
		var eventPbID, eventPaID sql.NullInt64 // raw FK columns
		var pbID, paID sql.NullInt64            // joined photo id columns
		var pbPath, paPath sql.NullString
		var pbOrig, pbComp, paOrig, paComp sql.NullInt64
		var ts string
		if err := rows.Scan(
			&e.ID, &e.AssetID, &e.EventType, &e.Actor, &e.AssignedTo,
			&e.ConditionNotes, &eventPbID, &eventPaID, &e.Metadata, &ts,
			&pbID, &pbPath, &pbOrig, &pbComp,
			&paID, &paPath, &paOrig, &paComp,
		); err != nil {
			return nil, err
		}
		e.Timestamp = parseDBTime(ts)
		if eventPbID.Valid {
			e.PhotoBeforeID = &eventPbID.Int64
		}
		if eventPaID.Valid {
			e.PhotoAfterID = &eventPaID.Int64
		}
		if pbID.Valid {
			e.PhotoBefore = &models.Photo{
				ID:                  pbID.Int64,
				StoragePath:         pbPath.String,
				OriginalSizeBytes:   pbOrig.Int64,
				CompressedSizeBytes: pbComp.Int64,
			}
		}
		if paID.Valid {
			e.PhotoAfter = &models.Photo{
				ID:                  paID.Int64,
				StoragePath:         paPath.String,
				OriginalSizeBytes:   paOrig.Int64,
				CompressedSizeBytes: paComp.Int64,
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}


func scanStockItem(row scanner) (*models.StockItem, error) {
	item := &models.StockItem{}
	var createdBy sql.NullInt64
	var lu, ca string
	err := row.Scan(&item.ID, &item.Name, &item.Subtype, &item.QuantityOnHand, &item.TotalQuantity,
		&item.MinThreshold, &item.Location, &item.Notes, &createdBy, &lu, &ca, &item.CheckedOut, &item.WrittenOff)
	if err != nil {
		return nil, err
	}
	if createdBy.Valid {
		item.CreatedBy = &createdBy.Int64
	}
	if item.TotalQuantity <= 0 {
		item.TotalQuantity = item.QuantityOnHand + item.CheckedOut + item.WrittenOff
	}
	item.LastUpdated = parseDBTime(lu)
	item.CreatedAt = parseDBTime(ca)
	item.IsLowStock = item.QuantityOnHand <= item.MinThreshold
	return item, nil
}

func parseDBTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05Z",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullTime(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: t.Format("2006-01-02"), Valid: true}
}

func joinAnd(parts []string) string {
	result := ""
	for i, p := range parts {
		if i > 0 {
			result += " AND "
		}
		result += p
	}
	return result
}
