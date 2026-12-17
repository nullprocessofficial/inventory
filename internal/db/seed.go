package db

import (
	"context"
	"fmt"
	"strings"
	"time"

	"inventory/internal/models"
)

// DemoSeedConfig holds the standard demo user accounts and pre-hashed passwords.
type DemoSeedConfig struct {
	AdminEmail string
	AdminHash  string
	StaffEmail string
	StaffHash  string
	ViewerEmail string
	ViewerHash string
	TagPrefix  string
}

// SeedDemoDataIfEmpty populates realistic sample inventory data when the database has no records yet.
// Returns true if seeding ran.
func (s *Store) SeedDemoDataIfEmpty(ctx context.Context, cfg DemoSeedConfig) (bool, error) {
	var usersCount, assetsCount, stockCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&usersCount); err != nil {
		return false, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM assets`).Scan(&assetsCount); err != nil {
		return false, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM stock_items`).Scan(&stockCount); err != nil {
		return false, err
	}
	if usersCount > 0 || assetsCount > 0 || stockCount > 0 {
		return false, nil
	}

	if err := s.ensureDemoUsers(ctx, cfg); err != nil {
		return false, err
	}
	if err := s.seedSampleInventory(ctx, cfg.TagPrefix, cfg.AdminEmail); err != nil {
		return false, err
	}
	return true, nil
}

// SeedSampleInventoryIfEmpty populates sample hardware, accessories, and history
// when the assets and stock_items tables are empty, without creating demo users.
func (s *Store) SeedSampleInventoryIfEmpty(ctx context.Context, tagPrefix, actor string) (bool, error) {
	var assetsCount, stockCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM assets`).Scan(&assetsCount); err != nil {
		return false, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM stock_items`).Scan(&stockCount); err != nil {
		return false, err
	}
	if assetsCount > 0 || stockCount > 0 {
		return false, nil
	}
	if err := s.seedSampleInventory(ctx, tagPrefix, actor); err != nil {
		return false, err
	}
	return true, nil
}

// ResetDemoData wipes operational demo data (assets, accessories, events, photos, audit logs)
// and re-seeds clean sample records while preserving the active admin session user.
func (s *Store) ResetDemoData(ctx context.Context, cfg DemoSeedConfig, preserveUserID int64, resetBranding bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmts := []string{
		`DELETE FROM asset_events`,
		`DELETE FROM asset_name_history`,
		`DELETE FROM assets`,
		`DELETE FROM stock_movements`,
		`DELETE FROM stock_items`,
		`DELETE FROM photos`,
		`DELETE FROM login_audit_log`,
		`DELETE FROM sqlite_sequence WHERE name IN ('assets','asset_events','asset_name_history','stock_items','stock_movements','photos','login_audit_log')`,
	}
	if resetBranding {
		stmts = append(stmts, `DELETE FROM brand_settings`)
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("reset table (%s): %w", stmt, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	// Keep the currently authenticated admin account intact; ensure demo accounts exist.
	if err := s.ensureDemoUsers(ctx, cfg); err != nil {
		return err
	}
	_ = preserveUserID
	return s.seedSampleInventory(ctx, cfg.TagPrefix, cfg.AdminEmail)
}

func (s *Store) ensureDemoUsers(ctx context.Context, cfg DemoSeedConfig) error {
	demoAccounts := []struct {
		email string
		hash  string
		role  string
	}{
		{cfg.AdminEmail, cfg.AdminHash, "admin"},
		{cfg.StaffEmail, cfg.StaffHash, "staff"},
		{cfg.ViewerEmail, cfg.ViewerHash, "viewer"},
	}
	for _, acct := range demoAccounts {
		if acct.email == "" || acct.hash == "" {
			continue
		}
		if _, err := s.GetUserByEmail(ctx, acct.email); err == nil {
			continue
		}
		if _, err := s.CreateUser(ctx, &models.User{
			Email:        acct.email,
			PasswordHash: acct.hash,
			Role:         acct.role,
		}); err != nil {
			return fmt.Errorf("seed demo user %s: %w", acct.email, err)
		}
	}
	return nil
}

func (s *Store) seedSampleInventory(ctx context.Context, rawPrefix, actor string) error {
	prefix := strings.ToUpper(strings.TrimSpace(rawPrefix))
	if prefix == "" {
		prefix = models.DefaultAssetTagPrefix
	}
	if actor == "" {
		actor = "admin@demo.local"
	}

	now := time.Now().UTC()
	ptrTime := func(daysAgo int) *time.Time {
		t := now.AddDate(0, 0, -daysAgo)
		return &t
	}
	ptrFuture := func(daysAhead int) *time.Time {
		t := now.AddDate(0, 0, daysAhead)
		return &t
	}
	ptrCost := func(v float64) *float64 { return &v }

	// 1. Create hardware assets (initial in_stock, then realistic lifecycle actions)
	a1, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-DL5440-8841",
		Category:           "laptop",
		Subtype:            "Dell Latitude 5440",
		CurrentDisplayName: prefix + "-LT-101",
		Status:             "in_stock",
		Location:           "HQ Floor 2",
		Vendor:             "Dell Enterprise",
		PurchaseDate:       ptrTime(240),
		WarrantyExpiry:     ptrFuture(490),
		Cost:               ptrCost(1290.00),
		Notes:              "16GB RAM / 512GB NVMe SSD / Windows 11 Pro",
	})
	if err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, a1, "Alex Morgan", prefix+"-LT-101", "Assigned during engineering onboarding", nil, actor); err != nil {
		return err
	}

	a2, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-MBP14-3910",
		Category:           "laptop",
		Subtype:            "Apple MacBook Pro 14 M3",
		CurrentDisplayName: prefix + "-LT-102",
		Status:             "in_stock",
		Location:           "Design Studio",
		Vendor:             "Apple Business",
		PurchaseDate:       ptrTime(180),
		WarrantyExpiry:     ptrFuture(550),
		Cost:               ptrCost(1999.00),
		Notes:              "18GB Unified Memory / 512GB SSD",
	})
	if err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, a2, "Priya Patel", prefix+"-LT-102", "Primary design workstation", nil, actor); err != nil {
		return err
	}

	// Laptop checked out -> failed Wi-Fi -> replaced cleanly with spare unit
	a3Old, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-T14G4-5102",
		Category:           "laptop",
		Subtype:            "Lenovo ThinkPad T14 Gen 4",
		CurrentDisplayName: prefix + "-LT-103",
		Status:             "in_stock",
		Location:           "IT Repair Bench",
		Vendor:             "Lenovo Direct",
		PurchaseDate:       ptrTime(320),
		WarrantyExpiry:     ptrFuture(410),
		Cost:               ptrCost(1350.00),
		Notes:              "Intel Core i7 / 16GB / 512GB SSD",
	})
	if err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, a3Old, "Sam Wilson", prefix+"-LT-103", "Issued for operations team", nil, actor); err != nil {
		return err
	}
	a3New, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-T14G4-5199",
		Category:           "laptop",
		Subtype:            "Lenovo ThinkPad T14 Gen 4",
		CurrentDisplayName: prefix + "-LT-104",
		Status:             "in_stock",
		Location:           "HQ Floor 1",
		Vendor:             "Lenovo Direct",
		PurchaseDate:       ptrTime(120),
		WarrantyExpiry:     ptrFuture(610),
		Cost:               ptrCost(1380.00),
		Notes:              "Hot-spare swapped with Sam Wilson",
	})
	if err != nil {
		return err
	}
	if _, _, err := s.ReplaceAsset(ctx, a3Old, a3New, "in_repair", "Sam Wilson", "Intermittent Wi-Fi module; swapped unit and queued vendor RMA", actor, nil, nil); err != nil {
		return err
	}

	// Past employee return + rename lifecycle demo
	a4, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-HP840-7712",
		Category:           "laptop",
		Subtype:            "HP EliteBook 840 G10",
		CurrentDisplayName: prefix + "-LT-105-TEMP",
		Status:             "in_stock",
		Location:           "Remote - Austin",
		Vendor:             "HP Commercial",
		PurchaseDate:       ptrTime(290),
		WarrantyExpiry:     ptrFuture(440),
		Cost:               ptrCost(1240.00),
		Notes:              "16GB RAM / 512GB SSD",
	})
	if err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, a4, "Marcus Chen", prefix+"-LT-105", "Project contractor issuance", nil, actor); err != nil {
		return err
	}
	if _, err := s.CheckinAsset(ctx, a4, "in_stock", "Returned in clean condition after project completion", nil, nil, actor); err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, a4, "Elena Rostova", prefix+"-LT-105", "Reissued to new QA lead", nil, actor); err != nil {
		return err
	}

	// In-stock spares ready for checkout demos
	for _, spare := range []models.Asset{
		{
			SerialNumber:       "SN-DL5440-9004",
			Category:           "laptop",
			Subtype:            "Dell Latitude 5440",
			CurrentDisplayName: prefix + "-LT-106",
			Status:             "in_stock",
			Location:           "IT Storage Vault",
			Vendor:             "Dell Enterprise",
			PurchaseDate:       ptrTime(45),
			WarrantyExpiry:     ptrFuture(685),
			Cost:               ptrCost(1290.00),
			Notes:              "Ready for new hire onboarding",
		},
		{
			SerialNumber:       "SN-MBA13-2201",
			Category:           "laptop",
			Subtype:            "Apple MacBook Air 13 M3",
			CurrentDisplayName: prefix + "-LT-107",
			Status:             "in_stock",
			Location:           "IT Storage Vault",
			Vendor:             "Apple Business",
			PurchaseDate:       ptrTime(30),
			WarrantyExpiry:     ptrFuture(700),
			Cost:               ptrCost(1199.00),
			Notes:              "Freshly imaged spare unit",
		},
	} {
		sp := spare
		if _, err := s.CreateAsset(ctx, &sp); err != nil {
			return err
		}
	}

	// Retired older laptop
	aRet, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-DL5400-1102",
		Category:           "laptop",
		Subtype:            "Dell Latitude 5400",
		CurrentDisplayName: prefix + "-LT-090",
		Status:             "in_stock",
		Location:           "Decommission Shelf",
		Vendor:             "Dell Enterprise",
		PurchaseDate:       ptrTime(1400),
		Cost:               ptrCost(1050.00),
		Notes:              "End-of-life battery swelling — wiped for recycling",
	})
	if err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, aRet, "Sofia Alvarez", prefix+"-LT-090", "Legacy unit", nil, actor); err != nil {
		return err
	}
	if _, err := s.CheckinAsset(ctx, aRet, "retired", "Wiped and decommissioned after 4-year lifecycle", nil, nil, actor); err != nil {
		return err
	}

	// Desktops
	d1, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-OPT7010-4401",
		Category:           "desktop",
		Subtype:            "Dell OptiPlex 7010 Tower",
		CurrentDisplayName: prefix + "-DT-201",
		Status:             "in_stock",
		Location:           "Finance Suite",
		Vendor:             "CDW",
		PurchaseDate:       ptrTime(210),
		WarrantyExpiry:     ptrFuture(520),
		Cost:               ptrCost(980.00),
		Notes:              "32GB RAM / Dual DisplayPort workstation",
	})
	if err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, d1, "Liam O'Connor", prefix+"-DT-201", "Assigned to finance workstation", nil, actor); err != nil {
		return err
	}
	if _, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-OPT7010-4402",
		Category:           "desktop",
		Subtype:            "Dell OptiPlex 7010 Tower",
		CurrentDisplayName: prefix + "-DT-202",
		Status:             "in_stock",
		Location:           "IT Storage Vault",
		Vendor:             "CDW",
		PurchaseDate:       ptrTime(90),
		WarrantyExpiry:     ptrFuture(640),
		Cost:               ptrCost(980.00),
		Notes:              "Spare desktop tower",
	}); err != nil {
		return err
	}

	// Monitors
	m1, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-U2723QE-6101",
		Category:           "monitor",
		Subtype:            "Dell UltraSharp 27 4K (U2723QE)",
		CurrentDisplayName: prefix + "-MN-301",
		Status:             "in_stock",
		Location:           "HQ Floor 2",
		Vendor:             "Dell Enterprise",
		PurchaseDate:       ptrTime(200),
		WarrantyExpiry:     ptrFuture(530),
		Cost:               ptrCost(579.00),
		Notes:              "USB-C hub display",
	})
	if err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, m1, "Alex Morgan", prefix+"-MN-301", "Desk docking monitor", nil, actor); err != nil {
		return err
	}

	m2, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-U2723QE-6102",
		Category:           "monitor",
		Subtype:            "Dell UltraSharp 27 4K (U2723QE)",
		CurrentDisplayName: prefix + "-MN-302",
		Status:             "in_stock",
		Location:           "Design Studio",
		Vendor:             "Dell Enterprise",
		PurchaseDate:       ptrTime(180),
		WarrantyExpiry:     ptrFuture(550),
		Cost:               ptrCost(579.00),
		Notes:              "Calibrated studio display",
	})
	if err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, m2, "Priya Patel", prefix+"-MN-302", "Color-calibrated monitor", nil, actor); err != nil {
		return err
	}

	if _, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-LG27UK-6103",
		Category:           "monitor",
		Subtype:            "LG 27UP850-W 4K Monitor",
		CurrentDisplayName: prefix + "-MN-303",
		Status:             "in_stock",
		Location:           "IT Storage Vault",
		Vendor:             "CDW",
		PurchaseDate:       ptrTime(60),
		WarrantyExpiry:     ptrFuture(670),
		Cost:               ptrCost(429.00),
		Notes:              "Available spare monitor",
	}); err != nil {
		return err
	}

	// RFID Access Cards & Network Gear
	rfid1, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "HID-0094812",
		Category:           "rfid_card",
		Subtype:            "HID iCLASS SE Badge",
		CurrentDisplayName: prefix + "-RF-401",
		Status:             "in_stock",
		Location:           "Branch Office West",
		Vendor:             "HID Global",
		PurchaseDate:       ptrTime(150),
		Cost:               ptrCost(12.50),
		Notes:              "Building + Server Room access profile",
	})
	if err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, rfid1, "Hannah Kim", prefix+"-RF-401", "Office access badge issued", nil, actor); err != nil {
		return err
	}

	rfidLost, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "HID-0094877",
		Category:           "rfid_card",
		Subtype:            "HID iCLASS SE Badge",
		CurrentDisplayName: prefix + "-RF-402",
		Status:             "in_stock",
		Location:           "HQ Floor 1",
		Vendor:             "HID Global",
		PurchaseDate:       ptrTime(300),
		Cost:               ptrCost(12.50),
		Notes:              "Deactivated in door controller",
	})
	if err != nil {
		return err
	}
	if _, err := s.CheckoutAsset(ctx, rfidLost, "Marcus Chen", prefix+"-RF-402", "Temporary contractor badge", nil, actor); err != nil {
		return err
	}
	if _, err := s.CheckinAsset(ctx, rfidLost, "lost", "Reported misplaced; badge credentials revoked", nil, nil, actor); err != nil {
		return err
	}

	if _, err := s.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "UI-USW24-7731",
		Category:           "other",
		Subtype:            "Ubiquiti UniFi Pro 24 PoE Switch",
		CurrentDisplayName: prefix + "-NET-501",
		Status:             "in_stock",
		Location:           "Server Rack B",
		Vendor:             "Ubiquiti Direct",
		PurchaseDate:       ptrTime(75),
		WarrantyExpiry:     ptrFuture(655),
		Cost:               ptrCost(699.00),
		Notes:              "Cold-spare core switch for branch deployment",
	}); err != nil {
		return err
	}

	// 2. Create bulk stock / accessories (including 2 items at/below threshold to showcase Low Stock Alerts)
	usbCharger, err := s.CreateStockItem(ctx, &models.StockItem{
		Name:           "USB-C 65W Laptop Charger",
		Subtype:        "GaN PD Adapter + 2m Cable",
		QuantityOnHand: 16,
		TotalQuantity:  16,
		MinThreshold:   4,
		Location:       "IT Storage Shelf A1",
		Notes:          "Compatible with Dell, Lenovo, HP, and MacBook Air",
	})
	if err != nil {
		return err
	}
	mouseID, err := s.CreateStockItem(ctx, &models.StockItem{
		Name:           "Wireless Ergonomic Mouse",
		Subtype:        "Bluetooth + 2.4GHz USB-C",
		QuantityOnHand: 10,
		TotalQuantity:  10,
		MinThreshold:   3,
		Location:       "IT Storage Shelf A2",
		Notes:          "Silent click office standard",
	})
	if err != nil {
		return err
	}
	keyboardID, err := s.CreateStockItem(ctx, &models.StockItem{
		Name:           "Mechanical Keyboard (TKL)",
		Subtype:        "Wireless Low-Profile Switches",
		QuantityOnHand: 4,
		TotalQuantity:  4,
		MinThreshold:   3,
		Location:       "IT Storage Shelf A3",
		Notes:          "Reorder when shelf drops to 3 or fewer",
	})
	if err != nil {
		return err
	}
	hdmiID, err := s.CreateStockItem(ctx, &models.StockItem{
		Name:           "USB-C to HDMI 4K Adapter",
		Subtype:        "4K@60Hz Aluminum Dongle",
		QuantityOnHand: 3,
		TotalQuantity:  3,
		MinThreshold:   4,
		Location:       "IT Storage Drawer B1",
		Notes:          "Popular for conference room setups",
	})
	if err != nil {
		return err
	}
	if _, err := s.CreateStockItem(ctx, &models.StockItem{
		Name:           "CAT6 Patch Cable (2m)",
		Subtype:        "Snagless Shielded Blue",
		QuantityOnHand: 28,
		TotalQuantity:  28,
		MinThreshold:   6,
		Location:       "Network Cabinet",
		Notes:          "Standard desk patch cords",
	}); err != nil {
		return err
	}
	sleeveID, err := s.CreateStockItem(ctx, &models.StockItem{
		Name:           "14-inch Protective Laptop Sleeve",
		Subtype:        "Water-Resistant Neoprene",
		QuantityOnHand: 9,
		TotalQuantity:  9,
		MinThreshold:   3,
		Location:       "IT Storage Shelf B2",
		Notes:          "Issued with travel laptops",
	})
	if err != nil {
		return err
	}

	// Issue & return stock items so employee profiles & low-stock alerts are populated
	if err := s.IssueStockBatch(ctx, "Alex Morgan", []StockIssueLine{
		{ItemID: usbCharger, Quantity: 1},
		{ItemID: mouseID, Quantity: 1},
		{ItemID: keyboardID, Quantity: 1},
	}, "Desk onboarding kit", actor); err != nil {
		return err
	}
	if err := s.IssueStockBatch(ctx, "Priya Patel", []StockIssueLine{
		{ItemID: usbCharger, Quantity: 1},
		{ItemID: hdmiID, Quantity: 1},
		{ItemID: sleeveID, Quantity: 1},
	}, "Creative workstation bundle", actor); err != nil {
		return err
	}
	if err := s.IssueStockBatch(ctx, "Sam Wilson", []StockIssueLine{
		{ItemID: mouseID, Quantity: 1},
		{ItemID: keyboardID, Quantity: 1}, // Drops keyboard to 2 (<= threshold 3 -> Low Stock Alert!)
	}, "Ops kit", actor); err != nil {
		return err
	}
	if err := s.IssueStockBatch(ctx, "Hannah Kim", []StockIssueLine{
		{ItemID: usbCharger, Quantity: 1},
		{ItemID: hdmiID, Quantity: 1}, // Drops HDMI adapter to 1 (<= threshold 4 -> Low Stock Alert!)
	}, "Presentation setup", actor); err != nil {
		return err
	}
	if err := s.IssueStockBatch(ctx, "Marcus Chen", []StockIssueLine{
		{ItemID: sleeveID, Quantity: 1},
	}, "Contractor travel kit", actor); err != nil {
		return err
	}
	if _, err := s.ReturnStockFromEmployee(ctx, sleeveID, 1, "Good/Returned", "Marcus Chen", "Returned clean at project end", actor); err != nil {
		return err
	}
	if err := s.AdjustStock(ctx, usbCharger, -1, "damaged", "Frayed USB-C connector discarded during inspection", actor); err != nil {
		return err
	}

	// 3. Seed sample login audit log entries
	_ = s.InsertLoginAudit(ctx, &models.LoginAuditEntry{
		Email:     cfgOrDefault(actor, "admin@demo.local"),
		IP:        "192.0.2.10",
		UserAgent: "Mozilla/5.0 (Demo Browser)",
		Success:   true,
	})
	_ = s.InsertLoginAudit(ctx, &models.LoginAuditEntry{
		Email:     "staff@demo.local",
		IP:        "192.0.2.24",
		UserAgent: "Mozilla/5.0 (iPhone; Mobile Safari)",
		Success:   true,
	})
	_ = s.InsertLoginAudit(ctx, &models.LoginAuditEntry{
		Email:     "contractor@external.invalid",
		IP:        "198.51.100.42",
		UserAgent: "curl/8.5.0",
		Success:   false,
	})

	return nil
}

func cfgOrDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
