package models

import "time"

// Asset represents a serialized (individually tracked) physical item.
type Asset struct {
	ID                 int64
	SerialNumber       string // immutable after creation
	Category           string // laptop | desktop | monitor | rfid_card | other
	Subtype            string // e.g. "Dell Latitude 5420"
	CurrentDisplayName string // mutable; full history in AssetNameHistory
	Status             string // in_stock | deployed | in_repair | retired | lost
	AssignedTo         string
	Location           string
	PurchaseDate       *time.Time
	Vendor             string
	Cost               *float64
	WarrantyExpiry     *time.Time
	QRCodeValue        string // always equals serial_number
	Notes              string
	CreatedBy          *int64
	CreatedAt          time.Time
}

// AssetNameHistory is an append-only record of every rename.
type AssetNameHistory struct {
	ID        int64
	AssetID   int64
	OldName   string
	NewName   string
	ChangedBy string
	ChangedAt time.Time
}

// AssetCategories enumerates valid category values.
var AssetCategories = []string{"laptop", "desktop", "monitor", "rfid_card", "other"}

// AssetStatuses enumerates valid status values.
var AssetStatuses = []string{"in_stock", "deployed", "in_repair", "retired", "lost"}

// StatusLabel returns a human-readable label for a status code.
func StatusLabel(s string) string {
	switch s {
	case "in_stock":
		return "In Stock"
	case "deployed":
		return "Deployed"
	case "in_repair":
		return "In Repair"
	case "retired":
		return "Retired"
	case "lost":
		return "Lost"
	default:
		return s
	}
}

// CategoryLabel returns a human-readable label for a category code.
func CategoryLabel(c string) string {
	switch c {
	case "laptop":
		return "Laptop"
	case "desktop":
		return "Desktop PC"
	case "monitor":
		return "Monitor"
	case "rfid_card":
		return "RFID Card"
	case "other":
		return "Other"
	default:
		return c
	}
}
