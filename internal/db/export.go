package db

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ExportSummaryCounts holds live row counts shown on the Admin Export page.
type ExportSummaryCounts struct {
	Assets         int
	Employees      int
	StockItems     int
	StockMovements int
	AssetEvents    int
	NameChanges    int
	LoginAudit     int
}

// ExportEmployeeRow holds an employee's hardware and accessory summary for CSV export.
type ExportEmployeeRow struct {
	Name             string
	IsActive         bool
	AssetCount       int
	AssignedHardware []string
	AccessoryCount   int
	HeldAccessories  []string
}

// ExportAssetEvent holds a complete asset lifecycle event row for CSV export.
type ExportAssetEvent struct {
	ID             int64
	Timestamp      time.Time
	AssetID        int64
	AssetName      string
	SerialNumber   string
	EventType      string
	Actor          string
	AssignedTo     string
	ConditionNotes string
	Metadata       string
}

// ExportStockMovement holds an accessory stock movement row for CSV export.
type ExportStockMovement struct {
	ID           int64
	Timestamp    time.Time
	StockItemID  int64
	ItemName     string
	Reason       string
	Change       int
	Employee     string
	Actor        string
	FromEmployee bool
	Notes        string
}

// ExportNameChange holds an asset rename audit row for CSV export.
type ExportNameChange struct {
	ID           int64
	ChangedAt    time.Time
	AssetID      int64
	CurrentName  string
	SerialNumber string
	OldName      string
	NewName      string
	ChangedBy    string
}

// GetExportSummaryCounts returns row counts for all exportable datasets.
func (s *Store) GetExportSummaryCounts(ctx context.Context) (ExportSummaryCounts, error) {
	var c ExportSummaryCounts
	err := s.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM assets),
			(SELECT COUNT(*) FROM stock_items),
			(SELECT COUNT(*) FROM stock_movements),
			(SELECT COUNT(*) FROM asset_events),
			(SELECT COUNT(*) FROM asset_name_history),
			(SELECT COUNT(*) FROM login_audit_log)
	`).Scan(&c.Assets, &c.StockItems, &c.StockMovements, &c.AssetEvents, &c.NameChanges, &c.LoginAudit)
	if err != nil {
		return c, err
	}
	emps, err := s.ListEmployees(ctx)
	if err != nil {
		return c, err
	}
	c.Employees = len(emps)
	return c, nil
}

// ListEmployeeExports aggregates current hardware and per-item accessories for every employee.
func (s *Store) ListEmployeeExports(ctx context.Context) ([]ExportEmployeeRow, error) {
	names, err := s.ListEmployees(ctx)
	if err != nil {
		return nil, err
	}

	assetsByUser := make(map[string][]string)
	assetRows, err := s.db.QueryContext(ctx, `
		SELECT current_display_name, serial_number, assigned_to
		FROM assets
		WHERE assigned_to IS NOT NULL AND TRIM(assigned_to) != ''
		ORDER BY current_display_name ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	for assetRows.Next() {
		var disp, serial, assigned string
		if err := assetRows.Scan(&disp, &serial, &assigned); err != nil {
			assetRows.Close()
			return nil, err
		}
		key := strings.ToLower(NormalizeEmployeeName(assigned))
		if key == "" {
			continue
		}
		label := disp
		if serial != "" && serial != disp {
			label = fmt.Sprintf("%s (%s)", disp, serial)
		}
		assetsByUser[key] = append(assetsByUser[key], label)
	}
	if err := assetRows.Err(); err != nil {
		assetRows.Close()
		return nil, err
	}
	assetRows.Close()

	stockByUserItem := make(map[string]map[string]int)
	stockTotals := make(map[string]int)
	movRows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(i.name, 'Accessory'), m.reason, m.change, m.notes
		FROM stock_movements m
		LEFT JOIN stock_items i ON i.id = m.stock_item_id
		WHERE m.reason IN ('issued', 'returned', 'damaged', 'lost')`)
	if err != nil {
		return nil, err
	}
	for movRows.Next() {
		var itemName, reason, notes string
		var ch int
		if err := movRows.Scan(&itemName, &reason, &ch, &notes); err != nil {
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
		if stockByUserItem[key] == nil {
			stockByUserItem[key] = make(map[string]int)
		}
		if reason == "issued" {
			stockByUserItem[key][itemName] += ch
			stockTotals[key] += ch
		} else {
			stockByUserItem[key][itemName] -= ch
			stockTotals[key] -= ch
		}
	}
	if err := movRows.Err(); err != nil {
		movRows.Close()
		return nil, err
	}
	movRows.Close()

	out := make([]ExportEmployeeRow, 0, len(names))
	for _, rawName := range names {
		displayName := NormalizeEmployeeName(rawName)
		key := strings.ToLower(displayName)
		hw := assetsByUser[key]
		netAcc := stockTotals[key]
		if netAcc < 0 {
			netAcc = 0
		}

		var held []string
		if itemMap := stockByUserItem[key]; len(itemMap) > 0 {
			itemNames := make([]string, 0, len(itemMap))
			for name, qty := range itemMap {
				if qty > 0 {
					itemNames = append(itemNames, name)
				}
			}
			sort.Strings(itemNames)
			for _, name := range itemNames {
				held = append(held, fmt.Sprintf("%s x%d", name, itemMap[name]))
			}
		}

		out = append(out, ExportEmployeeRow{
			Name:             displayName,
			IsActive:         len(hw) > 0 || netAcc > 0,
			AssetCount:       len(hw),
			AssignedHardware: hw,
			AccessoryCount:   netAcc,
			HeldAccessories:  held,
		})
	}
	return out, nil
}

// ListAllAssetEventsForExport returns every asset event joined with asset metadata.
func (s *Store) ListAllAssetEventsForExport(ctx context.Context) ([]ExportAssetEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			e.id, e.timestamp, e.asset_id,
			COALESCE(a.current_display_name, ''), COALESCE(a.serial_number, ''),
			e.event_type, e.actor, e.assigned_to, e.condition_notes, e.metadata
		FROM asset_events e
		LEFT JOIN assets a ON a.id = e.asset_id
		ORDER BY e.timestamp DESC, e.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ExportAssetEvent
	for rows.Next() {
		var r ExportAssetEvent
		var ts string
		if err := rows.Scan(
			&r.ID, &ts, &r.AssetID,
			&r.AssetName, &r.SerialNumber,
			&r.EventType, &r.Actor, &r.AssignedTo, &r.ConditionNotes, &r.Metadata,
		); err != nil {
			return nil, err
		}
		r.Timestamp = parseDBTime(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListAllStockMovementsForExport returns every stock movement joined with item name and resolved employee.
func (s *Store) ListAllStockMovementsForExport(ctx context.Context) ([]ExportStockMovement, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			m.id, m.timestamp, m.stock_item_id, COALESCE(i.name, ''),
			m.reason, m.change, m.actor, m.from_employee, m.notes
		FROM stock_movements m
		LEFT JOIN stock_items i ON i.id = m.stock_item_id
		ORDER BY m.timestamp DESC, m.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ExportStockMovement
	for rows.Next() {
		var r ExportStockMovement
		var ts string
		var fromEmp int
		if err := rows.Scan(
			&r.ID, &ts, &r.StockItemID, &r.ItemName,
			&r.Reason, &r.Change, &r.Actor, &fromEmp, &r.Notes,
		); err != nil {
			return nil, err
		}
		r.FromEmployee = fromEmp != 0
		r.Timestamp = parseDBTime(ts)
		if r.Reason != "adjustment" {
			r.Employee = ExtractStockMovementEmployee(r.Notes)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListAllNameHistoryForExport returns every asset rename entry joined with asset details.
func (s *Store) ListAllNameHistoryForExport(ctx context.Context) ([]ExportNameChange, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			h.id, h.changed_at, h.asset_id,
			COALESCE(a.current_display_name, ''), COALESCE(a.serial_number, ''),
			h.old_name, h.new_name, h.changed_by
		FROM asset_name_history h
		LEFT JOIN assets a ON a.id = h.asset_id
		ORDER BY h.changed_at DESC, h.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ExportNameChange
	for rows.Next() {
		var r ExportNameChange
		var ts string
		if err := rows.Scan(
			&r.ID, &ts, &r.AssetID,
			&r.CurrentName, &r.SerialNumber,
			&r.OldName, &r.NewName, &r.ChangedBy,
		); err != nil {
			return nil, err
		}
		r.ChangedAt = parseDBTime(ts)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ExportSQLiteSnapshot writes a consistent, standalone SQLite database backup
// (safe under WAL mode) to destPath, which must not yet exist.
func (s *Store) ExportSQLiteSnapshot(ctx context.Context, destPath string) error {
	if strings.TrimSpace(destPath) == "" {
		return errors.New("destination path is required")
	}
	_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, destPath)
	return err
}
