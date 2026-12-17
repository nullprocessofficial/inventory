package models

import "time"

// User represents a system login account.
type User struct {
	ID           int64
	Email        string
	PasswordHash string
	TOTPSecret   string
	TOTPEnabled  bool
	Role         string // admin | staff | viewer
	LastLoginAt  *time.Time
	CreatedAt    time.Time
}

// LoginAuditEntry records every login attempt (success and failure).
type LoginAuditEntry struct {
	ID        int64
	UserID    *int64
	Email     string
	IP        string
	UserAgent string
	Success   bool
	Timestamp time.Time
}

// EmployeeSummary represents an employee assigned hardware and stock items.
type EmployeeSummary struct {
	Name       string   `json:"name"`
	AssetCount int      `json:"asset_count"`
	StockCount int      `json:"stock_count"`
	Assets     []string `json:"assets"`
	IsActive   bool     `json:"is_active"` // true if currently holding any asset or stock
}
