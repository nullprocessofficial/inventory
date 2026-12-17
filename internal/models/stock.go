package models

import "time"

// StockItem represents a bulk/consumable tracked-by-quantity item.
type StockItem struct {
	ID             int64
	Name           string
	Subtype        string // e.g. "HP barrel 4.5mm 65W"
	QuantityOnHand int
	TotalQuantity  int
	MinThreshold   int
	Location       string
	Notes          string
	CreatedBy      *int64
	LastUpdated    time.Time
	CreatedAt      time.Time

	// Computed fields
	IsLowStock bool
	CheckedOut int // net units currently with employees (issued - returned)
	WrittenOff int // units marked as damaged or lost
}

// StockMovement is an append-only record of every quantity change.
type StockMovement struct {
	ID           int64
	StockItemID  int64
	ItemName     string // joined from stock_items
	Change       int    // positive = received/returned, negative = issued/damaged/lost
	Reason       string // received | issued | lost | returned | damaged | adjustment
	Notes        string
	Actor        string
	FromEmployee bool
	Timestamp    time.Time
}

// ReasonLabel returns a human-readable label for a movement reason.
func ReasonLabel(r string) string {
	switch r {
	case "received":
		return "Received / Restocked"
	case "issued":
		return "Issued / Deployed"
	case "damaged":
		return "Damaged / Written Off"
	case "lost":
		return "Lost / Missing"
	case "returned":
		return "Returned to Stock"
	case "adjustment":
		return "Manual Adjustment"
	default:
		return r
	}
}
