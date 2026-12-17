package handlers

import (
	"context"
	"encoding/json"
	"html/template"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"inventory/internal/auth"
	"inventory/internal/db"
	"inventory/internal/models"
)

// DemoCredentialsInfo holds demo login details displayed on the login page when DemoMode is enabled.
type DemoCredentialsInfo struct {
	AdminEmail     string
	AdminPassword  string
	StaffEmail     string
	StaffPassword  string
	ViewerEmail    string
	ViewerPassword string
}

type resolvedBrandCache struct {
	brand    models.ResolvedBrand
	logoData []byte
	logoMime string
}

// App holds all shared dependencies for HTTP handlers.
type App struct {
	Store         *db.Store
	Sessions      *auth.SessionStore
	RateLimit     *auth.RateLimiter
	AuthMW        *auth.Middleware
	TrustProxy    bool
	PhotosDir     string
	BaseURL       string
	Templates     map[string]*template.Template
	BrandDefaults models.BrandSettings
	DemoMode      bool
	DemoCreds     DemoCredentialsInfo
	DemoSeedCfg   db.DemoSeedConfig

	brandMu    sync.RWMutex
	brandCache *resolvedBrandCache
}

// TemplateData is the top-level data structure passed to every template render.
type TemplateData struct {
	Title        string
	CurrentUser  *models.User
	Session      *auth.Session
	CSRFToken    string
	CSRFField    template.HTML // pre-rendered hidden input
	FlashMessage string
	FlashType    string
	Data         any

	// White-label branding & demo configuration
	Brand     models.ResolvedBrand
	DemoMode  bool
	DemoCreds DemoCredentialsInfo

	// Navigation state
	ActiveNav string

	// Current time (useful in templates)
	Now time.Time
}

// getBrand resolves the active company branding (DB override -> .env defaults -> built-in defaults).
func (a *App) getBrand(ctx context.Context) (models.ResolvedBrand, []byte, string) {
	a.brandMu.RLock()
	cached := a.brandCache
	a.brandMu.RUnlock()
	if cached != nil {
		return cached.brand, cached.logoData, cached.logoMime
	}

	var override *models.BrandSettings
	if a.Store != nil {
		b, err := a.Store.GetBrandSettings(ctx)
		if err != nil {
			log.Printf("load brand settings: %v", err)
		} else {
			override = b
		}
	}

	resolved := models.ResolveBrand(a.BrandDefaults, override)

	var logoData []byte
	var logoMime string
	if resolved.HasLogo {
		if override != nil && len(override.LogoData) > 0 && override.LogoMimeType != "" {
			logoData = override.LogoData
			logoMime = override.LogoMimeType
		} else if override == nil || !override.LogoCleared {
			logoData = a.BrandDefaults.LogoData
			logoMime = a.BrandDefaults.LogoMimeType
		}
	}

	a.brandMu.Lock()
	a.brandCache = &resolvedBrandCache{
		brand:    resolved,
		logoData: logoData,
		logoMime: logoMime,
	}
	a.brandMu.Unlock()

	return resolved, logoData, logoMime
}

// invalidateBrandCache clears the cached branding so the next request picks up changes immediately.
func (a *App) invalidateBrandCache() {
	a.brandMu.Lock()
	a.brandCache = nil
	a.brandMu.Unlock()
}

// newTD constructs a TemplateData with session/flash/branding pre-populated.
func (a *App) newTD(r *http.Request, title, activeNav string) TemplateData {
	sess := auth.SessionFromContext(r.Context())
	token := auth.TokenFromContext(r.Context())
	user := auth.UserFromContext(r.Context())
	brand, _, _ := a.getBrand(r.Context())

	var csrf string
	if sess != nil {
		csrf = sess.CSRFToken
	}

	flash, flashType := "", ""
	if token != "" {
		flash, flashType = a.Sessions.PopFlash(token)
	}

	return TemplateData{
		Title:        brand.PageTitle(title),
		CurrentUser:  user,
		Session:      sess,
		CSRFToken:    csrf,
		CSRFField:    template.HTML(`<input type="hidden" name="_csrf" value="` + csrf + `">`),
		FlashMessage: flash,
		FlashType:    flashType,
		Brand:        brand,
		DemoMode:     a.DemoMode,
		DemoCreds:    a.DemoCreds,
		ActiveNav:    activeNav,
		Now:          time.Now(),
	}
}

// render executes the named template set (base layout wrapping a page).
func (a *App) render(w http.ResponseWriter, r *http.Request, status int, name string, td TemplateData) {
	tmpl, ok := a.Templates[name]
	if !ok {
		log.Printf("template %q not found", name)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	// Use "base" entry point for normal pages; fall back to template name for standalone pages
	entryPoint := "base"
	if tmpl.Lookup("base") == nil {
		entryPoint = name
	}
	if err := tmpl.ExecuteTemplate(w, entryPoint, td); err != nil {
		log.Printf("template %q execution error: %v", name, err)
	}
}

// renderPartial executes a named define block (no base layout), used for htmx swaps.
func (a *App) renderPartial(w http.ResponseWriter, r *http.Request, name string, data any) {
	var tmpl *template.Template
	for _, t := range a.Templates {
		if p := t.Lookup(name); p != nil {
			tmpl = p
			break
		}
	}
	if tmpl == nil {
		log.Printf("partial %q not found", name)
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.Execute(w, data); err != nil {
		log.Printf("partial %q execution error: %v", name, err)
	}
}

// isHTMX returns true if the request was made by htmx.
func isHTMX(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
}

// jsonError writes a JSON error response (used by API-style endpoints like photo upload).
func jsonError(w http.ResponseWriter, msg string, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// jsonOK writes a JSON success response.
func jsonOK(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

// flash sets a flash message on the session, then redirects.
func (a *App) flash(w http.ResponseWriter, r *http.Request, msg, kind, redirectTo string) {
	token := auth.TokenFromContext(r.Context())
	if token != "" {
		a.Sessions.SetFlash(token, msg, kind)
	}
	http.Redirect(w, r, redirectTo, http.StatusSeeOther)
}

// formError re-renders a page with an error flash without a redirect.
func (a *App) formError(w http.ResponseWriter, r *http.Request, name string, td TemplateData, errMsg string) {
	td.FlashMessage = errMsg
	td.FlashType = "error"
	a.render(w, r, http.StatusUnprocessableEntity, name, td)
}

// clientIP returns the request's client IP.
func (a *App) clientIP(r *http.Request) string {
	return auth.GetClientIP(r, a.TrustProxy)
}

// sanitize removes leading/trailing whitespace.
func sanitize(s string) string {
	return strings.TrimSpace(s)
}
