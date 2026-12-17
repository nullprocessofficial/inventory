package db

import (
	"context"
	"database/sql"
	"errors"

	"inventory/internal/models"
)

// GetBrandSettings returns the persisted white-label brand settings row, or nil if none exists yet.
func (s *Store) GetBrandSettings(ctx context.Context) (*models.BrandSettings, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT company_name, subtitle, app_title, accent_color, asset_tag_prefix, support_note,
		       logo_data, logo_mime_type, logo_hash, logo_cleared, updated_at
		FROM brand_settings WHERE id = 1`)

	b := &models.BrandSettings{}
	var logoCleared int
	var updatedAt string
	err := row.Scan(
		&b.CompanyName,
		&b.Subtitle,
		&b.AppTitle,
		&b.AccentColor,
		&b.AssetTagPrefix,
		&b.SupportNote,
		&b.LogoData,
		&b.LogoMimeType,
		&b.LogoHash,
		&logoCleared,
		&updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b.LogoCleared = logoCleared == 1
	b.UpdatedAt = parseDBTime(updatedAt)
	return b, nil
}

// SaveBrandSettings saves text/color branding fields without modifying the stored logo.
func (s *Store) SaveBrandSettings(ctx context.Context, b *models.BrandSettings) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO brand_settings (id, company_name, subtitle, app_title, accent_color, asset_tag_prefix, support_note, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%SZ','now'))
		ON CONFLICT(id) DO UPDATE SET
			company_name     = excluded.company_name,
			subtitle         = excluded.subtitle,
			app_title        = excluded.app_title,
			accent_color     = excluded.accent_color,
			asset_tag_prefix = excluded.asset_tag_prefix,
			support_note     = excluded.support_note,
			updated_at       = strftime('%Y-%m-%dT%H:%M:%SZ','now')`,
		b.CompanyName, b.Subtitle, b.AppTitle, b.AccentColor, b.AssetTagPrefix, b.SupportNote,
	)
	return err
}

// SaveBrandAccentColor updates only the accent color in brand_settings without modifying other fields.
func (s *Store) SaveBrandAccentColor(ctx context.Context, accentHex string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO brand_settings (id, accent_color, updated_at)
		VALUES (1, ?, strftime('%Y-%m-%dT%H:%M:%SZ','now'))
		ON CONFLICT(id) DO UPDATE SET
			accent_color = excluded.accent_color,
			updated_at   = strftime('%Y-%m-%dT%H:%M:%SZ','now')`,
		accentHex,
	)
	return err
}

// SaveBrandLogo stores a validated logo image in the brand_settings singleton row.
func (s *Store) SaveBrandLogo(ctx context.Context, data []byte, mimeType string) error {
	hash := models.ComputeLogoHash(data)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO brand_settings (id, logo_data, logo_mime_type, logo_hash, logo_cleared, updated_at)
		VALUES (1, ?, ?, ?, 0, strftime('%Y-%m-%dT%H:%M:%SZ','now'))
		ON CONFLICT(id) DO UPDATE SET
			logo_data      = excluded.logo_data,
			logo_mime_type = excluded.logo_mime_type,
			logo_hash      = excluded.logo_hash,
			logo_cleared   = 0,
			updated_at     = strftime('%Y-%m-%dT%H:%M:%SZ','now')`,
		data, mimeType, hash,
	)
	return err
}

// ClearBrandLogo removes the custom uploaded logo and marks it cleared so env fallback stays hidden.
func (s *Store) ClearBrandLogo(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO brand_settings (id, logo_data, logo_mime_type, logo_hash, logo_cleared, updated_at)
		VALUES (1, NULL, '', '', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'))
		ON CONFLICT(id) DO UPDATE SET
			logo_data      = NULL,
			logo_mime_type = '',
			logo_hash      = '',
			logo_cleared   = 1,
			updated_at     = strftime('%Y-%m-%dT%H:%M:%SZ','now')`,
	)
	return err
}

// ResetBrandSettings deletes custom DB branding overrides, restoring .env / built-in defaults.
func (s *Store) ResetBrandSettings(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM brand_settings WHERE id = 1`)
	return err
}
