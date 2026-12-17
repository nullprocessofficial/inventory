package models

import "time"

// Photo represents a stored compressed image file.
// Rows are NEVER deleted — they are evidence of asset condition at handoff/return.
type Photo struct {
	ID                  int64
	StoragePath         string // relative path under the photos volume
	OriginalSizeBytes   int64
	CompressedSizeBytes int64
	MimeType            string
	UploadedBy          *int64
	CreatedAt           time.Time
}

// SavingsPercent returns the compression saving as a percentage string.
func (p *Photo) SavingsPercent() int {
	if p.OriginalSizeBytes == 0 {
		return 0
	}
	saved := p.OriginalSizeBytes - p.CompressedSizeBytes
	return int(float64(saved) / float64(p.OriginalSizeBytes) * 100)
}

// OriginalSizeKB returns original size in kilobytes.
func (p *Photo) OriginalSizeKB() float64 {
	return float64(p.OriginalSizeBytes) / 1024
}

// CompressedSizeKB returns compressed size in kilobytes.
func (p *Photo) CompressedSizeKB() float64 {
	return float64(p.CompressedSizeBytes) / 1024
}
