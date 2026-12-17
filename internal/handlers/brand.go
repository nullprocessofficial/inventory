package handlers

import (
	"bytes"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	_ "golang.org/x/image/webp"

	"inventory/internal/auth"
	"inventory/internal/models"
)

const maxBrandLogoSize = 2 << 20 // 2 MB

// HandleGetBrandLogo serves the currently configured custom company logo publicly
// (used on the login screen, sidebar, and printable QR labels).
func (a *App) HandleGetBrandLogo(w http.ResponseWriter, r *http.Request) {
	_, logoData, logoMime := a.getBrand(r.Context())
	if len(logoData) == 0 || logoMime == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", logoMime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(logoData)
}

// HandleGetAdminSettings renders the White-Label Company Settings & Demo Controls page.
func (a *App) HandleGetAdminSettings(w http.ResponseWriter, r *http.Request) {
	brand, _, _ := a.getBrand(r.Context())

	type AdminSettingsData struct {
		Brand        models.ResolvedBrand
		ColorPresets []models.ColorPreset
		DemoMode     bool
		DemoCreds    DemoCredentialsInfo
	}

	td := a.newTD(r, "Company Settings", "admin_settings")
	td.Data = AdminSettingsData{
		Brand:        brand,
		ColorPresets: models.BrandColorPresets,
		DemoMode:     a.DemoMode,
		DemoCreds:    a.DemoCreds,
	}
	a.render(w, r, http.StatusOK, "admin_settings", td)
}

// HandlePostAdminSettings updates company name, tagline, app title, accent color,
// asset tag prefix, and login footer note across the entire application immediately.
func (a *App) HandlePostAdminSettings(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	companyName := sanitize(r.FormValue("company_name"))
	subtitle := sanitize(r.FormValue("subtitle"))
	appTitle := sanitize(r.FormValue("app_title"))
	accentRaw := sanitize(r.FormValue("accent_color"))
	tagPrefix := strings.ToUpper(sanitize(r.FormValue("asset_tag_prefix")))
	supportNote := sanitize(r.FormValue("support_note"))

	if companyName == "" {
		a.flash(w, r, "Company name is required.", "error", "/admin/settings")
		return
	}
	if len(companyName) > 80 {
		companyName = companyName[:80]
	}
	if len(subtitle) > 80 {
		subtitle = subtitle[:80]
	}
	if appTitle == "" {
		appTitle = companyName + " Inventory"
	}
	if len(appTitle) > 80 {
		appTitle = appTitle[:80]
	}
	if tagPrefix == "" {
		tagPrefix = models.DefaultAssetTagPrefix
	}
	if len(tagPrefix) > 16 {
		tagPrefix = tagPrefix[:16]
	}

	accentHex, ok := models.NormalizeHexColor(accentRaw)
	if !ok {
		a.flash(w, r, "Accent color must be a valid hex code like #2563EB.", "error", "/admin/settings")
		return
	}

	if err := a.Store.SaveBrandSettings(r.Context(), &models.BrandSettings{
		CompanyName:    companyName,
		Subtitle:       subtitle,
		AppTitle:       appTitle,
		AccentColor:    accentHex,
		AssetTagPrefix: tagPrefix,
		SupportNote:    supportNote,
	}); err != nil {
		log.Printf("[BRAND] save settings error: %v", err)
		a.flash(w, r, "Failed to save company settings.", "error", "/admin/settings")
		return
	}

	a.invalidateBrandCache()
	a.flash(w, r, "Company branding updated across the entire workspace.", "success", "/admin/settings")
}

// HandlePostAdminSettingsLogo validates and stores a custom uploaded company logo.
func (a *App) HandlePostAdminSettingsLogo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBrandLogoSize+64*1024)
	if err := r.ParseMultipartForm(maxBrandLogoSize); err != nil {
		a.flash(w, r, "Logo file too large (maximum 2 MB).", "error", "/admin/settings")
		return
	}

	file, _, err := r.FormFile("logo")
	if err != nil {
		a.flash(w, r, "Please choose a PNG, JPG, WebP, or GIF logo file.", "error", "/admin/settings")
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxBrandLogoSize+1))
	if err != nil {
		a.flash(w, r, "Failed to read uploaded logo.", "error", "/admin/settings")
		return
	}
	if int64(len(data)) > maxBrandLogoSize || len(data) == 0 {
		a.flash(w, r, "Logo must be non-empty and at most 2 MB.", "error", "/admin/settings")
		return
	}

	_, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		a.flash(w, r, "Invalid image file. Upload a valid PNG, JPG, WebP, or GIF logo.", "error", "/admin/settings")
		return
	}

	var mimeType string
	switch format {
	case "png":
		mimeType = "image/png"
	case "jpeg":
		mimeType = "image/jpeg"
	case "webp":
		mimeType = "image/webp"
	case "gif":
		mimeType = "image/gif"
	default:
		a.flash(w, r, "Unsupported logo format. Please upload PNG, JPG, WebP, or GIF.", "error", "/admin/settings")
		return
	}

	if err := a.Store.SaveBrandLogo(r.Context(), data, mimeType); err != nil {
		log.Printf("[BRAND] save logo error: %v", err)
		a.flash(w, r, "Failed to save company logo.", "error", "/admin/settings")
		return
	}

	autoColor := r.FormValue("auto_color") == "1"
	if autoColor {
		if detectedHex, ok := models.ExtractDominantBrandColor(data); ok {
			if err := a.Store.SaveBrandAccentColor(r.Context(), detectedHex); err != nil {
				log.Printf("[BRAND] save auto accent color error: %v", err)
			} else {
				a.invalidateBrandCache()
				a.flash(w, r, "Company logo uploaded and brand color auto-detected ("+detectedHex+")!", "success", "/admin/settings")
				return
			}
		} else {
			a.invalidateBrandCache()
			a.flash(w, r, "Company logo updated! (Monochrome logo detected — kept your current accent color.)", "success", "/admin/settings")
			return
		}
	}

	a.invalidateBrandCache()
	a.flash(w, r, "Company logo updated everywhere!", "success", "/admin/settings")
}

// HandlePostAdminSettingsLogoClear clears the uploaded logo and falls back to the monogram emblem.
func (a *App) HandlePostAdminSettingsLogoClear(w http.ResponseWriter, r *http.Request) {
	if err := a.Store.ClearBrandLogo(r.Context()); err != nil {
		log.Printf("[BRAND] clear logo error: %v", err)
		a.flash(w, r, "Failed to remove logo.", "error", "/admin/settings")
		return
	}
	a.invalidateBrandCache()
	a.flash(w, r, "Custom logo removed; reverted to company monogram icon.", "success", "/admin/settings")
}

// HandlePostAdminSettingsReset clears all DB branding overrides back to .env / built-in defaults.
func (a *App) HandlePostAdminSettingsReset(w http.ResponseWriter, r *http.Request) {
	if err := a.Store.ResetBrandSettings(r.Context()); err != nil {
		log.Printf("[BRAND] reset error: %v", err)
		a.flash(w, r, "Failed to reset branding settings.", "error", "/admin/settings")
		return
	}
	a.invalidateBrandCache()
	a.flash(w, r, "Company branding reset to environment defaults.", "success", "/admin/settings")
}

// HandlePostAdminDemoReset restores the sample demo dataset (only enabled when DemoMode=true).
func (a *App) HandlePostAdminDemoReset(w http.ResponseWriter, r *http.Request) {
	if !a.DemoMode {
		http.Error(w, "Demo reset is disabled in production mode", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	resetBranding := r.FormValue("reset_branding") == "1"
	brand, _, _ := a.getBrand(r.Context())

	seedCfg := a.DemoSeedCfg
	if resetBranding {
		seedCfg.TagPrefix = models.ResolveBrand(a.BrandDefaults, nil).AssetTagPrefix
	} else {
		seedCfg.TagPrefix = brand.AssetTagPrefix
	}

	var preserveUserID int64
	if sess := auth.SessionFromContext(r.Context()); sess != nil {
		preserveUserID = sess.UserID
	}

	if err := a.Store.ResetDemoData(r.Context(), seedCfg, preserveUserID, resetBranding); err != nil {
		log.Printf("[DEMO] reset error: %v", err)
		a.flash(w, r, "Failed to reset demo data.", "error", "/admin/settings")
		return
	}

	// Best-effort cleanup of uploaded demo photos on disk.
	if a.PhotosDir != "" {
		if entries, err := os.ReadDir(a.PhotosDir); err == nil {
			for _, ent := range entries {
				if !ent.IsDir() {
					_ = os.Remove(filepath.Join(a.PhotosDir, ent.Name()))
				}
			}
		}
	}

	if resetBranding {
		a.invalidateBrandCache()
		a.flash(w, r, "Demo inventory and company branding reset to clean defaults.", "success", "/admin/settings")
		return
	}
	a.flash(w, r, "Sample inventory data reset while keeping your custom company branding.", "success", "/admin/settings")
}
