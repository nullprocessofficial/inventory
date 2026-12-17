package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"inventory/internal/models"
)

func sqlOpenOnly(dbPath string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+dbPath+"?_journal_mode=WAL&_busy_timeout=5000&_foreign_keys=ON")
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := Open("file:" + dbPath + "?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("Open test db: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestReplaceAssetLifecycleAndGuards(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	// Create 3 laptops: old deployed, spare in_stock, broken in_repair
	oldID, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-OLD-001",
		Category:           "laptop",
		Subtype:            "HP EliteBook 840",
		CurrentDisplayName: "AST-ALX-1001",
		Status:             "deployed",
		AssignedTo:         "Alex Morgan",
	})
	if err != nil {
		t.Fatalf("CreateAsset old: %v", err)
	}
	spareID, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-NEW-002",
		Category:           "laptop",
		Subtype:            "HP EliteBook 850",
		CurrentDisplayName: "AST-SPARE-02",
		Status:             "in_stock",
	})
	if err != nil {
		t.Fatalf("CreateAsset spare: %v", err)
	}
	repairID, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-REP-003",
		Category:           "laptop",
		Subtype:            "HP EliteBook 840",
		CurrentDisplayName: "AST-REPAIR-03",
		Status:             "in_repair",
	})
	if err != nil {
		t.Fatalf("CreateAsset repair: %v", err)
	}

	// Guard: cannot replace with an in_repair asset
	if _, _, err := s.ReplaceAsset(ctx, oldID, repairID, "in_repair", "Alex Morgan", "bad", "admin@test", nil, nil); err == nil {
		t.Fatal("expected error replacing with in_repair asset, got nil")
	}

	// Guard: cannot replace with self
	if _, _, err := s.ReplaceAsset(ctx, oldID, oldID, "in_repair", "Alex Morgan", "bad", "admin@test", nil, nil); err == nil {
		t.Fatal("expected error replacing asset with itself, got nil")
	}

	// Guard: invalid oldStatus rejected
	if _, _, err := s.ReplaceAsset(ctx, oldID, spareID, "damaged", "Alex Morgan", "bad", "admin@test", nil, nil); err == nil {
		t.Fatal("expected error for invalid oldStatus 'damaged', got nil")
	}

	// Valid replacement: Wi-Fi broken, SSD swapped to spare laptop
	oldRes, newRes, err := s.ReplaceAsset(ctx, oldID, spareID, "in_repair", "Alex Morgan", "Wi-Fi not working; swapped SSD to replacement laptop", "admin@test", nil, nil)
	if err != nil {
		t.Fatalf("ReplaceAsset failed: %v", err)
	}
	if oldRes.Status != "in_repair" || oldRes.AssignedTo != "" {
		t.Fatalf("unexpected old asset state: %+v", oldRes)
	}
	if newRes.Status != "deployed" || newRes.AssignedTo != "Alex Morgan" {
		t.Fatalf("unexpected new asset state: %+v", newRes)
	}

	// Verify cross-linked events on old and new assets
	oldEvents, err := s.GetEventsByAsset(ctx, oldID)
	if err != nil || len(oldEvents) != 1 {
		t.Fatalf("expected 1 event on old asset, got %d (err=%v)", len(oldEvents), err)
	}
	if oldEvents[0].LinkedAssetID != spareID || oldEvents[0].LinkedAssetName != "AST-SPARE-02" || oldEvents[0].LinkedLabel != "Replaced with" {
		t.Fatalf("unexpected old event link: %+v", oldEvents[0])
	}

	newEvents, err := s.GetEventsByAsset(ctx, spareID)
	if err != nil || len(newEvents) != 1 {
		t.Fatalf("expected 1 event on new asset, got %d (err=%v)", len(newEvents), err)
	}
	if newEvents[0].LinkedAssetID != oldID || newEvents[0].LinkedAssetName != "AST-ALX-1001" || newEvents[0].LinkedLabel != "Replaces" {
		t.Fatalf("unexpected new event link: %+v", newEvents[0])
	}

	// Verify AvailableReplacementAssets excludes deployed & in_repair
	avail, err := s.ListAvailableReplacementAssets(ctx)
	if err != nil {
		t.Fatalf("ListAvailableReplacementAssets: %v", err)
	}
	if len(avail) != 0 {
		t.Fatalf("expected 0 available replacement assets, got %d", len(avail))
	}
}

func TestStockReplacementMathAndDamagedMigration(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	chargerID, err := s.CreateStockItem(ctx, &models.StockItem{
		Name:           "Charger",
		QuantityOnHand: 10,
		TotalQuantity:  10,
		MinThreshold:   2,
	})
	if err != nil {
		t.Fatalf("CreateStockItem: %v", err)
	}

	// Issue 1 charger to Alex Morgan -> on_hand=9, checked_out=1, written_off=0
	if err := s.AdjustStock(ctx, chargerID, -1, "issued", "Issued to Alex Morgan", "admin@test"); err != nil {
		t.Fatalf("AdjustStock issue: %v", err)
	}

	// Replace with Damaged/Faulty -> shelf should drop by 1 (9 -> 8), checked_out stays 1, written_off becomes 1!
	if _, _, err := s.ReplaceStock(ctx, chargerID, chargerID, "Damaged/Faulty", "Alex Morgan", "pin bent", "admin@test"); err != nil {
		t.Fatalf("ReplaceStock damaged: %v", err)
	}

	item, err := s.GetStockItemByID(ctx, chargerID)
	if err != nil {
		t.Fatalf("GetStockItemByID: %v", err)
	}
	if item.QuantityOnHand != 8 {
		t.Fatalf("expected QuantityOnHand=8, got %d", item.QuantityOnHand)
	}
	if item.CheckedOut != 1 {
		t.Fatalf("expected CheckedOut=1, got %d", item.CheckedOut)
	}
	if item.WrittenOff != 1 {
		t.Fatalf("expected WrittenOff=1, got %d", item.WrittenOff)
	}

	// Receive +5 stock -> both QuantityOnHand and TotalQuantity should increase
	if err := s.AdjustStock(ctx, chargerID, 5, "received", "Restock", "admin@test"); err != nil {
		t.Fatalf("AdjustStock received: %v", err)
	}
	item, _ = s.GetStockItemByID(ctx, chargerID)
	if item.QuantityOnHand != 13 || item.TotalQuantity != 15 {
		t.Fatalf("expected on_hand=13 total=15, got on_hand=%d total=%d", item.QuantityOnHand, item.TotalQuantity)
	}

	// Guard: cannot adjust below zero
	if err := s.AdjustStock(ctx, chargerID, -20, "lost", "too many", "admin@test"); err == nil {
		t.Fatal("expected insufficient stock error, got nil")
	}
}

func TestUserExactMatchingAndStockNotesIsolation(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	_, _ = s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-SAM-1",
		Category:           "laptop",
		CurrentDisplayName: "AST-SAM",
		Status:             "deployed",
		AssignedTo:         "Sam",
	})
	_, _ = s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-SAM-2",
		Category:           "laptop",
		CurrentDisplayName: "AST-SAM-KV",
		Status:             "deployed",
		AssignedTo:         "Sam Kv",
	})

	samAssets, err := s.ListAssets(ctx, AssetFilter{AssignedToExact: "Sam"})
	if err != nil {
		t.Fatalf("ListAssets exact: %v", err)
	}
	if len(samAssets) != 1 || samAssets[0].CurrentDisplayName != "AST-SAM" {
		t.Fatalf("expected only AST-SAM for exact user 'Sam', got %+v", samAssets)
	}

	mouseID, _ := s.CreateStockItem(ctx, &models.StockItem{Name: "Mouse", QuantityOnHand: 5, TotalQuantity: 5})
	_ = s.AdjustStock(ctx, mouseID, -1, "issued", "Issued to Noah Cruz (the Mouse From Jordan)", "admin@test")

	jordanMovs, err := s.GetStockMovementsForUser(ctx, "Jordan")
	if err != nil {
		t.Fatalf("GetStockMovementsForUser: %v", err)
	}
	if len(jordanMovs) != 0 {
		t.Fatalf("expected 0 movements for Jordan from parenthetical note, got %d", len(jordanMovs))
	}

	noahMovs, err := s.GetStockMovementsForUser(ctx, "Noah Cruz")
	if err != nil || len(noahMovs) != 1 {
		t.Fatalf("expected 1 movement for Noah Cruz, got %d (err=%v)", len(noahMovs), err)
	}
}

func TestMigration002UpgradePreservesExistingMovements(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "upgrade.db")

	// Simulate an existing v1 DB using 001_initial.sql only
	raw, err := migrationsFS.ReadFile("migrations/001_initial.sql")
	if err != nil {
		t.Fatalf("read 001: %v", err)
	}
	s1, err := sqlOpenOnly(dbPath)
	if err != nil {
		t.Fatalf("sqlOpenOnly: %v", err)
	}
	if _, err := s1.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')))`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	if _, err := s1.Exec(string(raw)); err != nil {
		t.Fatalf("exec 001: %v", err)
	}
	if _, err := s1.Exec(`INSERT INTO schema_migrations (version) VALUES (1)`); err != nil {
		t.Fatalf("insert v1: %v", err)
	}
	if _, err := s1.Exec(`INSERT INTO stock_items (id, name, quantity_on_hand, total_quantity) VALUES (78, 'Charger', 5, 50)`); err != nil {
		t.Fatalf("insert stock item: %v", err)
	}
	if _, err := s1.Exec(`INSERT INTO stock_movements (id, stock_item_id, change, reason, notes, actor, timestamp) VALUES (170, 78, -1, 'issued', 'Issued to Elena Park', 'Legacy Import', '2026-11-03 06:36:40')`); err != nil {
		t.Fatalf("insert v1 movement: %v", err)
	}
	_ = s1.Close()

	// Now open with Store (should apply 002 & 003 and preserve row 170!)
	s, err := Open("file:" + dbPath + "?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("Open upgraded db: %v", err)
	}
	defer s.Close()

	movs, err := s.GetStockMovements(ctx, 78)
	if err != nil || len(movs) != 1 || movs[0].ID != 170 || movs[0].Timestamp.IsZero() {
		t.Fatalf("expected preserved movement 170 with parsed legacy timestamp, got %+v (err=%v)", movs, err)
	}

	// Now 'damaged' must be accepted!
	if err := s.AdjustStock(ctx, 78, -1, "damaged", "Broken on shelf", "admin@test"); err != nil {
		t.Fatalf("AdjustStock damaged after 002 upgrade failed: %v", err)
	}
}

func TestAuditFixesStockGuardsCheckinLocationAndSummary(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	// 1. Stock adjustment sign guards & TotalQuantity invariant
	itemID, _ := s.CreateStockItem(ctx, &models.StockItem{Name: "Cable", QuantityOnHand: 5, TotalQuantity: 5})
	if err := s.AdjustStock(ctx, itemID, 2, "damaged", "bad positive", "admin@test"); err == nil {
		t.Fatal("expected error for positive damaged adjustment")
	}
	if err := s.AdjustStock(ctx, itemID, -2, "received", "bad negative", "admin@test"); err == nil {
		t.Fatal("expected error for negative received adjustment")
	}
	if err := s.AdjustStock(ctx, itemID, 3, "adjustment", "found 3 extra", "admin@test"); err != nil {
		t.Fatalf("positive adjustment failed: %v", err)
	}
	it, _ := s.GetStockItemByID(ctx, itemID)
	if it.QuantityOnHand != 8 || it.TotalQuantity != 8 {
		t.Fatalf("expected on_hand=8 total=8 after positive adjustment, got %d/%d", it.QuantityOnHand, it.TotalQuantity)
	}

	// 2. Employee held-quantity guard blocks over-return / duplicate return
	if err := s.IssueStockBatch(ctx, "Sam Wilson", []StockIssueLine{{ItemID: itemID, Quantity: 1}}, "kit", "admin@test"); err != nil {
		t.Fatalf("IssueStockBatch: %v", err)
	}
	if _, err := s.ReturnStockFromEmployee(ctx, itemID, 2, "Good/Returned", "Sam Wilson", "", "admin@test"); err == nil {
		t.Fatal("expected error returning 2 units when employee holds 1")
	}
	if _, err := s.ReturnStockFromEmployee(ctx, itemID, 1, "Good/Returned", "Sam Wilson", "", "admin@test"); err != nil {
		t.Fatalf("valid return failed: %v", err)
	}
	if _, _, err := s.ReplaceStock(ctx, itemID, itemID, "Damaged/Faulty", "Sam Wilson", "", "admin@test"); err == nil {
		t.Fatal("expected error replacing when employee holds 0 units")
	}

	// 3. Location search + pagination + CheckinAsset status guard
	a1, _ := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-LOC-1",
		Category:           "laptop",
		CurrentDisplayName: "AST-LOC-1",
		Status:             "in_stock",
		Location:           "North Wing Floor 2",
	})
	_, _ = s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-LOC-2",
		Category:           "laptop",
		CurrentDisplayName: "AST-LOC-2",
		Status:             "in_stock",
		Location:           "Branch Office West",
	})

	byLoc, err := s.ListAssets(ctx, AssetFilter{Search: "North Wing"})
	if err != nil || len(byLoc) != 1 || byLoc[0].ID != a1 {
		t.Fatalf("expected location search to match North Wing asset, got %+v (err=%v)", byLoc, err)
	}
	cnt, _ := s.CountAssets(ctx, AssetFilter{})
	paged, _ := s.ListAssets(ctx, AssetFilter{Limit: 1, Offset: 1})
	if cnt != 2 || len(paged) != 1 {
		t.Fatalf("expected CountAssets=2 and Limit=1 Offset=1 len=1, got cnt=%d len=%d", cnt, len(paged))
	}
	if _, err := s.CheckinAsset(ctx, a1, "in_stock", "invalid", nil, nil, "admin@test"); err == nil {
		t.Fatal("expected CheckinAsset to reject in_stock asset")
	}

	// 4. Bulk GetEmployeesSummary preserves zero/active counts accurately
	if _, err := s.CheckoutAsset(ctx, a1, "sam wilson", "", "init", nil, "admin@test"); err != nil {
		t.Fatalf("CheckoutAsset: %v", err)
	}
	summary, err := s.GetEmployeesSummary(ctx)
	if err != nil || len(summary) != 1 || summary[0].Name != "Sam Wilson" || summary[0].AssetCount != 1 || summary[0].StockCount != 0 {
		t.Fatalf("unexpected GetEmployeesSummary: %+v (err=%v)", summary, err)
	}
}

func TestExportQueriesAndSQLiteSnapshot(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	assetID, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-EXP-01",
		Category:           "laptop",
		Subtype:            "HP EliteBook 840",
		CurrentDisplayName: "AST-OLD-EXP",
		Status:             "in_stock",
	})
	if err != nil {
		t.Fatalf("CreateAsset: %v", err)
	}
	if _, err := s.CheckoutAsset(ctx, assetID, "priya patel", "AST-PRI-1147", "issued for test", nil, "admin@test"); err != nil {
		t.Fatalf("CheckoutAsset: %v", err)
	}
	stkID, err := s.CreateStockItem(ctx, &models.StockItem{
		Name:           "Charger",
		Subtype:        "USB-C 65W",
		QuantityOnHand: 5,
		MinThreshold:   2,
	})
	if err != nil {
		t.Fatalf("CreateStockItem: %v", err)
	}
	if err := s.IssueStockBatch(ctx, "Priya Patel", []StockIssueLine{{ItemID: stkID, Quantity: 2}}, "pin charger", "admin@test"); err != nil {
		t.Fatalf("IssueStockBatch: %v", err)
	}
	_ = s.InsertLoginAudit(ctx, &models.LoginAuditEntry{Email: "admin@test", IP: "127.0.0.1", Success: true})

	counts, err := s.GetExportSummaryCounts(ctx)
	if err != nil {
		t.Fatalf("GetExportSummaryCounts: %v", err)
	}
	if counts.Assets != 1 || counts.Employees != 1 || counts.StockItems != 1 || counts.StockMovements != 1 || counts.NameChanges != 1 || counts.LoginAudit != 1 {
		t.Fatalf("unexpected counts: %+v", counts)
	}

	emps, err := s.ListEmployeeExports(ctx)
	if err != nil || len(emps) != 1 {
		t.Fatalf("ListEmployeeExports: %+v (err=%v)", emps, err)
	}
	if emps[0].Name != "Priya Patel" || emps[0].AssetCount != 1 || emps[0].AccessoryCount != 2 {
		t.Fatalf("unexpected employee export row: %+v", emps[0])
	}
	if len(emps[0].HeldAccessories) != 1 || emps[0].HeldAccessories[0] != "Charger x2" {
		t.Fatalf("expected Charger x2, got %+v", emps[0].HeldAccessories)
	}

	movs, err := s.ListAllStockMovementsForExport(ctx)
	if err != nil || len(movs) != 1 || movs[0].Employee != "Priya Patel" || movs[0].Change != -2 {
		t.Fatalf("unexpected stock movements export: %+v (err=%v)", movs, err)
	}

	renames, err := s.ListAllNameHistoryForExport(ctx)
	if err != nil || len(renames) != 1 || renames[0].OldName != "AST-OLD-EXP" || renames[0].NewName != "AST-PRI-1147" {
		t.Fatalf("unexpected rename history export: %+v (err=%v)", renames, err)
	}

	// Verify WAL-safe standalone snapshot contains the newly committed rows.
	snapPath := filepath.Join(t.TempDir(), "snapshot.db")
	if err := s.ExportSQLiteSnapshot(ctx, snapPath); err != nil {
		t.Fatalf("ExportSQLiteSnapshot: %v", err)
	}
	snapDB, err := sqlOpenOnly(snapPath)
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer snapDB.Close()
	var gotSerial string
	if err := snapDB.QueryRow(`SELECT serial_number FROM assets WHERE id = ?`, assetID).Scan(&gotSerial); err != nil || gotSerial != "SN-EXP-01" {
		t.Fatalf("snapshot missing committed asset: serial=%q err=%v", gotSerial, err)
	}
}

func TestBrandSettingsPersistenceAndDemoSeeder(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	// 1. Save brand text settings + logo independently without overwriting each other.
	if err := s.SaveBrandSettings(ctx, &models.BrandSettings{
		CompanyName:    "Acme Robotics",
		Subtitle:       "AUTOMATION IT",
		AppTitle:       "Acme Asset Hub",
		AccentColor:    "#10B981",
		AssetTagPrefix: "ACM",
		SupportNote:    "Contact it@acme.example",
	}); err != nil {
		t.Fatalf("SaveBrandSettings: %v", err)
	}
	logoBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	if err := s.SaveBrandLogo(ctx, logoBytes, "image/png"); err != nil {
		t.Fatalf("SaveBrandLogo: %v", err)
	}
	// Saving text again must preserve stored logo.
	if err := s.SaveBrandSettings(ctx, &models.BrandSettings{
		CompanyName:    "Acme Corp",
		Subtitle:       "CORP IT",
		AppTitle:       "Acme Portal",
		AccentColor:    "#2563EB",
		AssetTagPrefix: "AC",
		SupportNote:    "Helpdesk ext 100",
	}); err != nil {
		t.Fatalf("SaveBrandSettings second save: %v", err)
	}

	got, err := s.GetBrandSettings(ctx)
	if err != nil || got == nil {
		t.Fatalf("GetBrandSettings: %v", err)
	}
	if got.CompanyName != "Acme Corp" || len(got.LogoData) != len(logoBytes) || got.LogoCleared {
		t.Fatalf("unexpected persisted brand settings: %+v", got)
	}

	resolved := models.ResolveBrand(models.BrandSettings{CompanyName: "Env Fallback"}, got)
	if resolved.CompanyName != "Acme Corp" || !resolved.HasLogo || resolved.AccentRGB != "37, 99, 235" {
		t.Fatalf("unexpected resolved brand: %+v", resolved)
	}

	// Clearing logo sets LogoCleared=true so env fallback logo does not leak through.
	if err := s.ClearBrandLogo(ctx); err != nil {
		t.Fatalf("ClearBrandLogo: %v", err)
	}
	got2, _ := s.GetBrandSettings(ctx)
	envWithLogo := models.BrandSettings{CompanyName: "Env", LogoData: logoBytes, LogoMimeType: "image/png"}
	resolvedCleared := models.ResolveBrand(envWithLogo, got2)
	if resolvedCleared.HasLogo {
		t.Fatal("expected ClearBrandLogo to suppress env fallback logo")
	}

	// ResetBrandSettings deletes row so env defaults take over again.
	if err := s.ResetBrandSettings(ctx); err != nil {
		t.Fatalf("ResetBrandSettings: %v", err)
	}
	if g3, err := s.GetBrandSettings(ctx); err != nil || g3 != nil {
		t.Fatalf("expected nil after ResetBrandSettings, got %+v err=%v", g3, err)
	}

	// 2. Demo Seeder populates non-empty sample data idempotently and resets cleanly.
	seedCfg := DemoSeedConfig{
		AdminEmail:  "admin@demo.local",
		AdminHash:   "hash-admin",
		StaffEmail:  "staff@demo.local",
		StaffHash:   "hash-staff",
		ViewerEmail: "viewer@demo.local",
		ViewerHash:  "hash-viewer",
		TagPrefix:   "AC",
	}
	seeded, err := s.SeedDemoDataIfEmpty(ctx, seedCfg)
	if err != nil || !seeded {
		t.Fatalf("SeedDemoDataIfEmpty: seeded=%v err=%v", seeded, err)
	}
	// Second run must be a no-op.
	seeded2, err := s.SeedDemoDataIfEmpty(ctx, seedCfg)
	if err != nil || seeded2 {
		t.Fatalf("expected second SeedDemoDataIfEmpty to be no-op, got seeded=%v err=%v", seeded2, err)
	}

	counts, err := s.GetExportSummaryCounts(ctx)
	if err != nil {
		t.Fatalf("GetExportSummaryCounts: %v", err)
	}
	if counts.Assets < 10 || counts.StockItems < 5 || counts.Employees < 5 || counts.AssetEvents < 10 {
		t.Fatalf("expected rich demo dataset, got %+v", counts)
	}
	lowStockCount, err := s.CountLowStockItems(ctx)
	if err != nil || lowStockCount < 2 {
		t.Fatalf("expected low stock items in demo seed, got %d (err=%v)", lowStockCount, err)
	}

	// ResetDemoData preserves branding when resetBranding=false.
	_ = s.SaveBrandSettings(ctx, &models.BrandSettings{CompanyName: "Prospect Co", AccentColor: "#8B5CF6", AssetTagPrefix: "PRO"})
	seedCfg.TagPrefix = "PRO"
	if err := s.ResetDemoData(ctx, seedCfg, 1, false); err != nil {
		t.Fatalf("ResetDemoData: %v", err)
	}
	brandAfterReset, _ := s.GetBrandSettings(ctx)
	if brandAfterReset == nil || brandAfterReset.CompanyName != "Prospect Co" {
		t.Fatalf("expected branding preserved across demo reset, got %+v", brandAfterReset)
	}
	assetsAfterReset, _ := s.ListAssets(ctx, AssetFilter{})
	if len(assetsAfterReset) == 0 || assetsAfterReset[0].CurrentDisplayName[:3] != "PRO" {
		t.Fatalf("expected demo reset assets to use custom prefix PRO, got %+v", assetsAfterReset[0].CurrentDisplayName)
	}

	// 3. SeedSampleInventoryIfEmpty works cleanly on an admin-only DB without adding demo users.
	s3 := openTestStore(t)
	_, _ = s3.CreateUser(ctx, &models.User{Email: "admin@localhost", PasswordHash: "h", Role: "admin"})
	okSample, err := s3.SeedSampleInventoryIfEmpty(ctx, "NP", "admin@localhost")
	if err != nil || !okSample {
		t.Fatalf("SeedSampleInventoryIfEmpty: ok=%v err=%v", okSample, err)
	}
	usersOnly, _ := s3.ListUsers(ctx)
	if len(usersOnly) != 1 || usersOnly[0].Email != "admin@localhost" {
		t.Fatalf("expected only private bootstrap user, got %+v", usersOnly)
	}
	if okSample2, _ := s3.SeedSampleInventoryIfEmpty(ctx, "NP", "admin@localhost"); okSample2 {
		t.Fatal("expected second SeedSampleInventoryIfEmpty call to be a no-op")
	}
}
