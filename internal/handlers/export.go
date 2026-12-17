package handlers

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"inventory/internal/auth"
	"inventory/internal/db"
	"inventory/internal/models"
)

type exportDataset struct {
	Key         string
	Filename    string
	Title       string
	Description string
	Headers     []string
	BuildRows   func(ctx context.Context, store *db.Store) ([][]string, error)
}

var exportDatasets = []exportDataset{
	{
		Key:         "assets",
		Filename:    "assets.csv",
		Title:       "Hardware Assets",
		Description: "All tracked hardware (laptops, desktops, monitors, smartphones, tablets, RFID cards) with serials, statuses, assignees, and specs.",
		Headers: []string{
			"ID", "Display Name", "Serial Number", "Category", "Model / Subtype",
			"Status", "Assigned To", "Location", "QR Value", "Vendor",
			"Cost", "Purchase Date", "Warranty Expiry", "Notes / Specs", "Created At",
		},
		BuildRows: func(ctx context.Context, store *db.Store) ([][]string, error) {
			items, err := store.ListAssets(ctx, db.AssetFilter{})
			if err != nil {
				return nil, err
			}
			rows := make([][]string, 0, len(items))
			for _, it := range items {
				costStr := ""
				if it.Cost != nil {
					costStr = strconv.FormatFloat(*it.Cost, 'f', 2, 64)
				}
				rows = append(rows, []string{
					strconv.FormatInt(it.ID, 10),
					csvText(it.CurrentDisplayName),
					csvText(it.SerialNumber),
					csvText(models.CategoryLabel(it.Category)),
					csvText(it.Subtype),
					csvText(models.StatusLabel(it.Status)),
					csvText(it.AssignedTo),
					csvText(it.Location),
					csvText(it.QRCodeValue),
					csvText(it.Vendor),
					costStr,
					formatCSVDate(it.PurchaseDate),
					formatCSVDate(it.WarrantyExpiry),
					csvText(it.Notes),
					formatCSVTime(it.CreatedAt),
				})
			}
			return rows, nil
		},
	},
	{
		Key:         "employees",
		Filename:    "employees_summary.csv",
		Title:       "Employees Summary",
		Description: "Per-employee roll-up of active status, assigned hardware (name + serial), and currently held accessories breakdown.",
		Headers: []string{
			"Employee Name", "Status", "Hardware Count", "Assigned Hardware",
			"Accessories Count", "Held Accessories",
		},
		BuildRows: func(ctx context.Context, store *db.Store) ([][]string, error) {
			emps, err := store.ListEmployeeExports(ctx)
			if err != nil {
				return nil, err
			}
			rows := make([][]string, 0, len(emps))
			for _, emp := range emps {
				status := "Inactive"
				if emp.IsActive {
					status = "Active"
				}
				rows = append(rows, []string{
					csvText(emp.Name),
					status,
					strconv.Itoa(emp.AssetCount),
					csvText(strings.Join(emp.AssignedHardware, "; ")),
					strconv.Itoa(emp.AccessoryCount),
					csvText(strings.Join(emp.HeldAccessories, "; ")),
				})
			}
			return rows, nil
		},
	},
	{
		Key:         "stock",
		Filename:    "accessories_stock.csv",
		Title:       "Accessories Stock",
		Description: "Bulk accessories inventory with available on-hand, checked-out to employees, damaged/lost write-offs, and total counts.",
		Headers: []string{
			"ID", "Name", "Subtype", "On Hand", "With Employees", "Damaged / Lost",
			"Total", "Min Threshold", "Low Stock", "Location", "Notes", "Last Updated", "Created At",
		},
		BuildRows: func(ctx context.Context, store *db.Store) ([][]string, error) {
			items, err := store.ListStockItems(ctx, "")
			if err != nil {
				return nil, err
			}
			rows := make([][]string, 0, len(items))
			for _, it := range items {
				low := "No"
				if it.IsLowStock {
					low = "Yes"
				}
				rows = append(rows, []string{
					strconv.FormatInt(it.ID, 10),
					csvText(it.Name),
					csvText(it.Subtype),
					strconv.Itoa(it.QuantityOnHand),
					strconv.Itoa(it.CheckedOut),
					strconv.Itoa(it.WrittenOff),
					strconv.Itoa(it.TotalQuantity),
					strconv.Itoa(it.MinThreshold),
					low,
					csvText(it.Location),
					csvText(it.Notes),
					formatCSVTime(it.LastUpdated),
					formatCSVTime(it.CreatedAt),
				})
			}
			return rows, nil
		},
	},
	{
		Key:         "stock_movements",
		Filename:    "stock_movements.csv",
		Title:       "Accessory Movements",
		Description: "Full append-only log of every accessory issue, return, damaged/lost write-off, restock, and adjustment.",
		Headers: []string{
			"ID", "Timestamp", "Stock Item ID", "Accessory Name", "Reason",
			"Quantity Change", "Employee", "Performed By", "From Employee", "Notes",
		},
		BuildRows: func(ctx context.Context, store *db.Store) ([][]string, error) {
			movs, err := store.ListAllStockMovementsForExport(ctx)
			if err != nil {
				return nil, err
			}
			rows := make([][]string, 0, len(movs))
			for _, m := range movs {
				fromEmp := "No"
				if m.FromEmployee {
					fromEmp = "Yes"
				}
				rows = append(rows, []string{
					strconv.FormatInt(m.ID, 10),
					formatCSVTime(m.Timestamp),
					strconv.FormatInt(m.StockItemID, 10),
					csvText(m.ItemName),
					csvText(models.ReasonLabel(m.Reason)),
					strconv.Itoa(m.Change),
					csvText(m.Employee),
					csvText(m.Actor),
					fromEmp,
					csvText(m.Notes),
				})
			}
			return rows, nil
		},
	},
	{
		Key:         "asset_events",
		Filename:    "asset_events.csv",
		Title:       "Asset Event History",
		Description: "Complete hardware lifecycle trail across all assets (created, checked out, checked in, repaired, retired, notes).",
		Headers: []string{
			"ID", "Timestamp", "Asset ID", "Asset Name", "Serial Number",
			"Event Type", "Performed By", "Assignee", "Condition / Notes", "Metadata JSON",
		},
		BuildRows: func(ctx context.Context, store *db.Store) ([][]string, error) {
			events, err := store.ListAllAssetEventsForExport(ctx)
			if err != nil {
				return nil, err
			}
			rows := make([][]string, 0, len(events))
			for _, e := range events {
				rows = append(rows, []string{
					strconv.FormatInt(e.ID, 10),
					formatCSVTime(e.Timestamp),
					strconv.FormatInt(e.AssetID, 10),
					csvText(e.AssetName),
					csvText(e.SerialNumber),
					csvText(models.EventTypeLabel(e.EventType)),
					csvText(e.Actor),
					csvText(e.AssignedTo),
					csvText(e.ConditionNotes),
					csvText(e.Metadata),
				})
			}
			return rows, nil
		},
	},
	{
		Key:         "asset_renames",
		Filename:    "asset_name_history.csv",
		Title:       "Asset Rename History",
		Description: "Full history of asset tag / display name changes.",
		Headers: []string{
			"ID", "Changed At", "Asset ID", "Current Display Name",
			"Serial Number", "Old Name", "New Name", "Changed By",
		},
		BuildRows: func(ctx context.Context, store *db.Store) ([][]string, error) {
			renames, err := store.ListAllNameHistoryForExport(ctx)
			if err != nil {
				return nil, err
			}
			rows := make([][]string, 0, len(renames))
			for _, h := range renames {
				rows = append(rows, []string{
					strconv.FormatInt(h.ID, 10),
					formatCSVTime(h.ChangedAt),
					strconv.FormatInt(h.AssetID, 10),
					csvText(h.CurrentName),
					csvText(h.SerialNumber),
					csvText(h.OldName),
					csvText(h.NewName),
					csvText(h.ChangedBy),
				})
			}
			return rows, nil
		},
	},
	{
		Key:         "login_audit",
		Filename:    "login_audit.csv",
		Title:       "Login Security Audit",
		Description: "Full authentication audit log of successful and failed login attempts.",
		Headers: []string{
			"ID", "Timestamp", "Email", "User ID", "Success", "IP Address", "User Agent",
		},
		BuildRows: func(ctx context.Context, store *db.Store) ([][]string, error) {
			entries, err := store.ListLoginAudit(ctx, 0)
			if err != nil {
				return nil, err
			}
			rows := make([][]string, 0, len(entries))
			for _, l := range entries {
				uidStr := ""
				if l.UserID != nil {
					uidStr = strconv.FormatInt(*l.UserID, 10)
				}
				successStr := "Failed"
				if l.Success {
					successStr = "Success"
				}
				rows = append(rows, []string{
					strconv.FormatInt(l.ID, 10),
					formatCSVTime(l.Timestamp),
					csvText(l.Email),
					uidStr,
					successStr,
					csvText(l.IP),
					csvText(l.UserAgent),
				})
			}
			return rows, nil
		},
	},
}

func findExportDataset(key string) (exportDataset, bool) {
	for _, ds := range exportDatasets {
		if ds.Key == key {
			return ds, true
		}
	}
	return exportDataset{}, false
}

// HandleGetAdminExport renders the Admin-only Data Export & Backup page.
func (a *App) HandleGetAdminExport(w http.ResponseWriter, r *http.Request) {
	counts, err := a.Store.GetExportSummaryCounts(r.Context())
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}

	type ExportCardRow struct {
		Key         string
		Filename    string
		Title       string
		Description string
		Count       int
	}

	countMap := map[string]int{
		"assets":          counts.Assets,
		"employees":       counts.Employees,
		"stock":           counts.StockItems,
		"stock_movements": counts.StockMovements,
		"asset_events":    counts.AssetEvents,
		"asset_renames":   counts.NameChanges,
		"login_audit":     counts.LoginAudit,
	}

	items := make([]ExportCardRow, 0, len(exportDatasets))
	for _, ds := range exportDatasets {
		items = append(items, ExportCardRow{
			Key:         ds.Key,
			Filename:    ds.Filename,
			Title:       ds.Title,
			Description: ds.Description,
			Count:       countMap[ds.Key],
		})
	}

	td := a.newTD(r, "Export Data", "admin_export")
	td.Data = struct {
		Counts   db.ExportSummaryCounts
		Datasets []ExportCardRow
	}{
		Counts:   counts,
		Datasets: items,
	}
	a.render(w, r, http.StatusOK, "admin_export", td)
}

// HandleGetAdminExportCSV exports a single Excel-ready CSV file for Admins.
func (a *App) HandleGetAdminExportCSV(w http.ResponseWriter, r *http.Request) {
	kind := chi.URLParam(r, "kind")
	ds, ok := findExportDataset(kind)
	if !ok {
		http.NotFound(w, r)
		return
	}

	buf, err := buildCSVBuffer(r.Context(), a.Store, ds)
	if err != nil {
		log.Printf("[EXPORT] csv error kind=%s: %v", kind, err)
		http.Error(w, "export error", http.StatusInternalServerError)
		return
	}

	logExportAudit(r, a, "csv:"+kind)
	stamp := time.Now().UTC().Format("20060102-150405Z")
	baseName := strings.TrimSuffix(ds.Filename, ".csv")
	setDownloadHeaders(w, "text/csv; charset=utf-8", fmt.Sprintf("inventory-%s-%s.csv", baseName, stamp))
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	_, _ = w.Write(buf.Bytes())
}

// HandleGetAdminExportZIP bundles all CSV datasets into a single ZIP download.
func (a *App) HandleGetAdminExportZIP(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC()
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)

	for _, ds := range exportDatasets {
		csvBuf, err := buildCSVBuffer(r.Context(), a.Store, ds)
		if err != nil {
			_ = zw.Close()
			log.Printf("[EXPORT] zip build error on %s: %v", ds.Key, err)
			http.Error(w, "export error", http.StatusInternalServerError)
			return
		}
		fw, err := zw.Create(ds.Filename)
		if err != nil {
			_ = zw.Close()
			http.Error(w, "zip error", http.StatusInternalServerError)
			return
		}
		if _, err := fw.Write(csvBuf.Bytes()); err != nil {
			_ = zw.Close()
			http.Error(w, "zip write error", http.StatusInternalServerError)
			return
		}
	}

	readmeFW, err := zw.Create("README.txt")
	if err == nil {
		actor := currentExportActor(r)
		brand, _, _ := a.getBrand(r.Context())
		_, _ = fmt.Fprintf(readmeFW,
			"%s — %s CSV Export\nExported At (UTC): %s\nExported By: %s\nFiles: %d CSV reports (UTF-8 with BOM for Excel)\n",
			brand.CompanyName, brand.AppTitle, now.Format(time.RFC3339), actor, len(exportDatasets),
		)
	}

	if err := zw.Close(); err != nil {
		log.Printf("[EXPORT] zip close error: %v", err)
		http.Error(w, "zip close error", http.StatusInternalServerError)
		return
	}

	logExportAudit(r, a, "zip")
	stamp := now.Format("20060102-150405Z")
	setDownloadHeaders(w, "application/zip", fmt.Sprintf("inventory-csv-export-%s.zip", stamp))
	w.Header().Set("Content-Length", strconv.Itoa(zipBuf.Len()))
	_, _ = w.Write(zipBuf.Bytes())
}

// HandleGetAdminExportDB streams a consistent, compacted live SQLite .db backup.
func (a *App) HandleGetAdminExportDB(w http.ResponseWriter, r *http.Request) {
	tmpDir, err := os.MkdirTemp("", "inventory-db-export-*")
	if err != nil {
		log.Printf("[EXPORT] mktemp error: %v", err)
		http.Error(w, "temp dir error", http.StatusInternalServerError)
		return
	}
	defer os.RemoveAll(tmpDir)

	snapshotPath := filepath.Join(tmpDir, "inventory.db")
	if err := a.Store.ExportSQLiteSnapshot(r.Context(), snapshotPath); err != nil {
		log.Printf("[EXPORT] sqlite snapshot error: %v", err)
		http.Error(w, "database snapshot error", http.StatusInternalServerError)
		return
	}

	f, err := os.Open(snapshotPath)
	if err != nil {
		log.Printf("[EXPORT] open snapshot error: %v", err)
		http.Error(w, "open snapshot error", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		http.Error(w, "stat snapshot error", http.StatusInternalServerError)
		return
	}

	logExportAudit(r, a, "sqlite_db")
	stamp := time.Now().UTC().Format("20060102-150405Z")
	setDownloadHeaders(w, "application/vnd.sqlite3", fmt.Sprintf("inventory-backup-%s.db", stamp))
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	_, _ = io.Copy(w, f)
}

func buildCSVBuffer(ctx context.Context, store *db.Store, ds exportDataset) (*bytes.Buffer, error) {
	rows, err := ds.BuildRows(ctx, store)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	// Write UTF-8 BOM so Microsoft Excel detects UTF-8 encoding automatically.
	buf.Write([]byte{0xEF, 0xBB, 0xBF})

	cw := csv.NewWriter(&buf)
	if err := cw.Write(ds.Headers); err != nil {
		return nil, err
	}
	for _, row := range rows {
		if err := cw.Write(row); err != nil {
			return nil, err
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return nil, err
	}
	return &buf, nil
}

// csvText neutralizes spreadsheet formula injection (OWASP CSV Injection)
// on text fields while leaving numeric columns untouched.
func csvText(s string) string {
	if s == "" {
		return ""
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

func formatCSVTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04:05")
}

func formatCSVDate(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02")
}

func setDownloadHeaders(w http.ResponseWriter, contentType, filename string) {
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	h.Set("Cache-Control", "no-store, no-cache, must-revalidate")
	h.Set("Pragma", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
}

func currentExportActor(r *http.Request) string {
	if sess := auth.SessionFromContext(r.Context()); sess != nil && sess.UserEmail != "" {
		return sess.UserEmail
	}
	return "admin"
}

func logExportAudit(r *http.Request, a *App, kind string) {
	ip := ""
	if a != nil && a.AuthMW != nil {
		ip = a.clientIP(r)
	}
	log.Printf("[EXPORT] admin=%s kind=%s ip=%s", currentExportActor(r), kind, ip)
}
