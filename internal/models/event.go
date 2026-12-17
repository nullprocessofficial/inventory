package models

import "time"

// AssetEvent is an append-only audit trail entry for a serialized asset.
type AssetEvent struct {
	ID             int64
	AssetID        int64
	AssetName      string // joined from assets.current_display_name
	EventType      string // checked_out | checked_in | repaired | retired | reassigned | lost | found | admin_correction | created | note
	Actor          string // email of the person performing the action
	AssignedTo     string // who the asset is assigned to after this event
	ConditionNotes string
	PhotoBeforeID  *int64
	PhotoAfterID   *int64
	Metadata       string // JSON string for extra fields
	Timestamp      time.Time

	// Joined / parsed fields — populated by queries that JOIN photos or parse metadata
	PhotoBefore     *Photo
	PhotosBefore    []*Photo
	PhotoAfter      *Photo
	PhotosAfter     []*Photo
	LinkedAssetID   int64
	LinkedAssetName string
	LinkedLabel     string // e.g. "Replaced with" or "Replaces"
}

// EventTypeLabel returns a human-readable label.
func EventTypeLabel(t string) string {
	switch t {
	case "checked_out":
		return "Checked Out"
	case "checked_in":
		return "Checked In"
	case "repaired":
		return "Repaired"
	case "retired":
		return "Retired"
	case "reassigned":
		return "Reassigned"
	case "lost":
		return "Marked Lost"
	case "found":
		return "Found / Recovered"
	case "admin_correction":
		return "Admin Correction"
	case "created":
		return "Asset Created"
	case "note":
		return "Note Added"
	default:
		return t
	}
}

// EventTypeIcon returns a simple icon character for the event type.
func EventTypeIcon(t string) string {
	switch t {
	case "checked_out":
		return "↗"
	case "checked_in":
		return "↙"
	case "repaired":
		return "🔧"
	case "retired":
		return "🗄"
	case "lost":
		return "⚠"
	case "found":
		return "✓"
	case "admin_correction":
		return "✎"
	case "created":
		return "✦"
	default:
		return "•"
	}
}
