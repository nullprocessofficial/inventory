package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	_ "golang.org/x/image/webp"

	"inventory/internal/auth"
	appdb "inventory/internal/db"
	"inventory/internal/handlers"
	"inventory/internal/models"
	tmpl "inventory/internal/templates"
	appstatic "inventory/static"
)

func main() {
	// ── Configuration from environment ──────────────────────────────────────
	addr       := getEnv("APP_ADDR", "0.0.0.0:8080")
	dbPath     := getEnv("DB_PATH", "./data/inventory.db")
	photosDir  := getEnv("PHOTOS_DIR", "./photos")
	baseURL    := getEnv("APP_BASE_URL", "http://localhost:8080")
	trustProxy := getEnv("TRUST_PROXY", "true") == "true"
	demoMode   := strings.EqualFold(getEnv("DEMO_MODE", "false"), "true")
	seedSample := strings.EqualFold(getEnv("SEED_SAMPLE_DATA", "false"), "true")

	// Ensure storage directories exist (convenient for local/demo runs).
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0755)
	}
	if photosDir != "" {
		_ = os.MkdirAll(photosDir, 0755)
	}

	// ── White-label defaults from environment ───────────────────────────────
	brandDefaults := loadBrandDefaultsFromEnv()

	// ── Database ─────────────────────────────────────────────────────────────
	store, err := appdb.Open("file:" + dbPath + "?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer store.Close()

	// ── Bootstrap or Demo Seed ──────────────────────────────────────────────
	var demoCreds handlers.DemoCredentialsInfo
	var demoSeedCfg appdb.DemoSeedConfig

	if demoMode {
		demoCreds, demoSeedCfg = buildDemoSeedConfig(brandDefaults)
		seeded, err := store.SeedDemoDataIfEmpty(context.Background(), demoSeedCfg)
		if err != nil {
			log.Fatalf("seed demo data: %v", err)
		}
		if seeded {
			printDemoBanner(demoCreds)
		}
	} else {
		bootstrapAdmin(store)
		if seedSample {
			resolved := models.ResolveBrand(brandDefaults, nil)
			if seeded, err := store.SeedSampleInventoryIfEmpty(context.Background(), resolved.AssetTagPrefix, "admin@localhost"); err != nil {
				log.Fatalf("seed sample inventory: %v", err)
			} else if seeded {
				log.Println("SEED_SAMPLE_DATA=true: sample assets and accessories populated.")
			}
		}
	}

	// ── Templates ────────────────────────────────────────────────────────────
	templates, err := tmpl.Load()
	if err != nil {
		log.Fatalf("load templates: %v", err)
	}

	// ── Auth ─────────────────────────────────────────────────────────────────
	sessions := auth.NewSessionStore()
	rateLimiter := auth.NewRateLimiter(5, 15*time.Minute)
	mw := &auth.Middleware{
		Sessions:   sessions,
		RateLimit:  rateLimiter,
		TrustProxy: trustProxy,
	}

	// ── App ───────────────────────────────────────────────────────────────────
	app := &handlers.App{
		Store:         store,
		Sessions:      sessions,
		RateLimit:     rateLimiter,
		AuthMW:        mw,
		TrustProxy:    trustProxy,
		PhotosDir:     photosDir,
		BaseURL:       baseURL,
		Templates:     templates,
		BrandDefaults: brandDefaults,
		DemoMode:      demoMode,
		DemoCreds:     demoCreds,
		DemoSeedCfg:   demoSeedCfg,
	}

	// ── Router ───────────────────────────────────────────────────────────────
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(securityHeaders)
	r.Use(middleware.Compress(5))
	r.Use(mw.LoadSession)
	r.Use(auth.InjectUser(store.GetUserByID))

	// ── Static files (embedded in binary) ────────────────────────────────────
	fileServer := http.FileServer(http.FS(appstatic.FS))
	r.Handle("/static/*", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Expires", "0")
		fileServer.ServeHTTP(w, r)
	})))

	// ── Public routes ─────────────────────────────────────────────────────────
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
	})
	r.Get("/brand/logo",  app.HandleGetBrandLogo)
	r.Get("/login",       app.HandleGetLogin)
	r.Post("/login",      app.HandlePostLogin)
	r.Get("/login/totp",  app.HandleGetTOTP)
	r.Post("/login/totp", app.HandlePostTOTP)

	// ── Authenticated routes ──────────────────────────────────────────────────
	r.Group(func(r chi.Router) {
		r.Use(mw.RequireAuth)
		r.Use(mw.RequireCSRF)

		r.Post("/logout", app.HandlePostLogout)

		// TOTP setup
		r.Get("/auth/totp/setup",    app.HandleGetTOTPSetup)
		r.Post("/auth/totp/setup",   app.HandlePostTOTPSetup)
		r.Get("/auth/totp/qr.png",   app.HandleGetTOTPQR)
		r.Post("/auth/totp/disable", app.HandlePostTOTPDisable)

		// Dashboard
		r.Get("/dashboard",           app.HandleGetDashboard)
		r.Get("/dashboard/low-stock", app.HandleGetLowStockPartial)

		// Assets
		r.Get("/assets", app.HandleGetAssets)
		r.With(mw.RequireRole("admin", "staff")).Group(func(r chi.Router) {
			r.Get("/assets/new", app.HandleGetNewAsset)
			r.Post("/assets", app.HandlePostAsset)
			r.Post("/assets/{id}/update", app.HandlePostAssetUpdate)
			r.Post("/assets/{id}/rename", app.HandlePostAssetRename)
			r.Post("/assets/{id}/replace", app.HandlePostAssetReplace)
		})
		r.Get("/assets/{id}", app.HandleGetAsset)
		r.Get("/assets/{id}/qr.png", app.HandleGetQR)
		r.Get("/assets/{id}/print", app.HandleGetPrintLabel)

		// Admin-only: serial correction
		r.With(mw.RequireRole("admin")).
			Post("/assets/{id}/admin-correct", app.HandlePostAdminCorrectSerial)

		// Checkout / Check-in (staff + admin)
		r.With(mw.RequireRole("admin", "staff")).Group(func(r chi.Router) {
			r.Get("/checkout",        app.HandleGetCheckout)
			r.Get("/checkout/{id}",   app.HandleGetCheckoutForm)
			r.Post("/checkout/{id}",  app.HandlePostCheckout)
			r.Get("/checkin",         app.HandleGetCheckin)
			r.Get("/checkin/{id}",    app.HandleGetCheckinForm)
			r.Post("/checkin/{id}",   app.HandlePostCheckin)
		})

		// User Profile, Employees Directory & Universal Search
		r.Get("/users/profile", app.HandleGetUserProfile)
		r.With(mw.RequireRole("admin", "staff")).Group(func(r chi.Router) {
			r.Post("/users/profile/assign-asset", app.HandlePostUserAssignAsset)
			r.Post("/users/profile/assign-stock", app.HandlePostUserAssignStock)
		})
		r.Get("/employees", app.HandleGetEmployeesDirectory)
		r.Get("/api/employees", app.HandleGetEmployees)
		r.Get("/api/search", app.HandleUniversalSearch)

		// Stock
		r.Get("/stock", app.HandleGetStock)
		r.Get("/stock/{id}", app.HandleGetStockItem)
		r.With(mw.RequireRole("admin", "staff")).Group(func(r chi.Router) {
			r.Post("/stock", app.HandlePostStock)
			r.Post("/stock/{id}/adjust", app.HandlePostStockAdjust)
			r.Post("/stock/{id}/issue", app.HandlePostStockIssue)
			r.Post("/stock/{id}/return", app.HandlePostStockReturn)
			r.Post("/stock/{id}/replace", app.HandlePostStockReplace)
			r.Post("/stock/{id}/update", app.HandlePostStockUpdate)
		})

		// RFID Cards
		r.Get("/rfid", app.HandleGetRFID)

		// Photos
		r.With(mw.RequireRole("admin", "staff")).Post("/photos/upload", app.HandlePhotoUpload)
		r.Get("/photos/{id}", app.HandleGetPhoto)

		// Password change
		r.Post("/auth/password/change", app.HandlePostChangePassword)

		// Admin
		r.With(mw.RequireRole("admin")).Group(func(r chi.Router) {
			r.Get("/admin/users",                app.HandleGetAdminUsers)
			r.Post("/admin/users",               app.HandlePostAdminCreateUser)
			r.Post("/admin/users/{id}/role",     app.HandlePostAdminUpdateRole)
			r.Post("/admin/users/{id}/password", app.HandlePostAdminResetPassword)
			r.Get("/admin/audit",                app.HandleGetAdminAudit)
			r.Get("/admin/export",               app.HandleGetAdminExport)
			r.Get("/admin/export/csv/{kind}",    app.HandleGetAdminExportCSV)
			r.Get("/admin/export/zip",           app.HandleGetAdminExportZIP)
			r.Get("/admin/export/db",            app.HandleGetAdminExportDB)

			// White-label branding & demo controls
			r.Get("/admin/settings",             app.HandleGetAdminSettings)
			r.Post("/admin/settings",            app.HandlePostAdminSettings)
			r.Post("/admin/settings/logo",       app.HandlePostAdminSettingsLogo)
			r.Post("/admin/settings/logo/clear", app.HandlePostAdminSettingsLogoClear)
			r.Post("/admin/settings/reset",      app.HandlePostAdminSettingsReset)
			r.Post("/admin/demo/reset",          app.HandlePostAdminDemoReset)
		})
	})

	// ── Server ───────────────────────────────────────────────────────────────
	srv := &http.Server{
		Addr:         addr,
		Handler:      r,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		resolved := models.ResolveBrand(brandDefaults, nil)
		log.Printf("%s (%s) starting on %s (demo_mode=%v)", resolved.AppTitle, resolved.CompanyName, addr, demoMode)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server: %v", err)
		}
	}()

	// Graceful shutdown on SIGINT / SIGTERM
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("Shutting down…")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("shutdown error: %v", err)
	}
	log.Println("Server stopped.")
}

func loadBrandDefaultsFromEnv() models.BrandSettings {
	bs := models.BrandSettings{
		CompanyName:    os.Getenv("BRAND_NAME"),
		Subtitle:       os.Getenv("BRAND_SUBTITLE"),
		AppTitle:       os.Getenv("BRAND_APP_TITLE"),
		AccentColor:    os.Getenv("BRAND_COLOR"),
		AssetTagPrefix: os.Getenv("BRAND_TAG_PREFIX"),
		SupportNote:    os.Getenv("BRAND_SUPPORT_NOTE"),
	}

	if logoPath := strings.TrimSpace(os.Getenv("BRAND_LOGO_PATH")); logoPath != "" {
		data, err := os.ReadFile(logoPath)
		if err != nil {
			log.Printf("BRAND_LOGO_PATH %q read skipped: %v", logoPath, err)
		} else if len(data) > 0 && len(data) <= 2<<20 {
			if _, format, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
				switch format {
				case "png":
					bs.LogoMimeType = "image/png"
				case "jpeg":
					bs.LogoMimeType = "image/jpeg"
				case "webp":
					bs.LogoMimeType = "image/webp"
				case "gif":
					bs.LogoMimeType = "image/gif"
				}
				if bs.LogoMimeType != "" {
					bs.LogoData = data
					bs.LogoHash = models.ComputeLogoHash(data)
				}
			}
		}
	}

	return bs
}

func buildDemoSeedConfig(brandDefaults models.BrandSettings) (handlers.DemoCredentialsInfo, appdb.DemoSeedConfig) {
	creds := handlers.DemoCredentialsInfo{
		AdminEmail:     getEnv("DEMO_ADMIN_EMAIL", "admin@demo.local"),
		AdminPassword:  getEnv("DEMO_ADMIN_PASSWORD", "DemoAdmin123!"),
		StaffEmail:     getEnv("DEMO_STAFF_EMAIL", "staff@demo.local"),
		StaffPassword:  getEnv("DEMO_STAFF_PASSWORD", "DemoStaff123!"),
		ViewerEmail:    getEnv("DEMO_VIEWER_EMAIL", "viewer@demo.local"),
		ViewerPassword: getEnv("DEMO_VIEWER_PASSWORD", "DemoViewer123!"),
	}

	adminHash, err := auth.HashPassword(creds.AdminPassword)
	if err != nil {
		log.Fatalf("hash demo admin password: %v", err)
	}
	staffHash, err := auth.HashPassword(creds.StaffPassword)
	if err != nil {
		log.Fatalf("hash demo staff password: %v", err)
	}
	viewerHash, err := auth.HashPassword(creds.ViewerPassword)
	if err != nil {
		log.Fatalf("hash demo viewer password: %v", err)
	}

	resolved := models.ResolveBrand(brandDefaults, nil)
	seedCfg := appdb.DemoSeedConfig{
		AdminEmail:  creds.AdminEmail,
		AdminHash:   adminHash,
		StaffEmail:  creds.StaffEmail,
		StaffHash:   staffHash,
		ViewerEmail: creds.ViewerEmail,
		ViewerHash:  viewerHash,
		TagPrefix:   resolved.AssetTagPrefix,
	}
	return creds, seedCfg
}

func printDemoBanner(c handlers.DemoCredentialsInfo) {
	fmt.Println("╔═══════════════════════════════════════════════════════════╗")
	fmt.Println("║              DEMO MODE — SAMPLE DATA SEEDED               ║")
	fmt.Println("╠═══════════════════════════════════════════════════════════╣")
	fmt.Printf("║  Admin : %-22s  Pass: %-18s ║\n", c.AdminEmail, c.AdminPassword)
	fmt.Printf("║  Staff : %-22s  Pass: %-18s ║\n", c.StaffEmail, c.StaffPassword)
	fmt.Printf("║  Viewer: %-22s  Pass: %-18s ║\n", c.ViewerEmail, c.ViewerPassword)
	fmt.Println("╠═══════════════════════════════════════════════════════════╣")
	fmt.Println("║  Customize branding anytime at /admin/settings            ║")
	fmt.Println("║  Set DEMO_MODE=false in .env before client production.    ║")
	fmt.Println("╚═══════════════════════════════════════════════════════════╝")
}

// bootstrapAdmin creates a default admin account if the users table is empty.
func bootstrapAdmin(store *appdb.Store) {
	ctx := context.Background()
	users, err := store.ListUsers(ctx)
	if err != nil || len(users) > 0 {
		return
	}

	pw, err := auth.GeneratePassword(16)
	if err != nil {
		log.Fatalf("generate password: %v", err)
	}
	hash, err := auth.HashPassword(pw)
	if err != nil {
		log.Fatalf("hash password: %v", err)
	}

	if _, err := store.CreateUser(ctx, &models.User{
		Email:        "admin@localhost",
		PasswordHash: hash,
		Role:         "admin",
	}); err != nil {
		log.Fatalf("create admin: %v", err)
	}

	fmt.Println("╔══════════════════════════════════════════════════════╗")
	fmt.Println("║           FIRST-RUN BOOTSTRAP CREDENTIALS            ║")
	fmt.Println("╠══════════════════════════════════════════════════════╣")
	fmt.Printf("║  Email:    admin@localhost                           ║\n")
	fmt.Printf("║  Password: %-40s ║\n", pw)
	fmt.Println("╠══════════════════════════════════════════════════════╣")
	fmt.Println("║  Log in and change your password immediately!        ║")
	fmt.Println("║  Enable TOTP at /auth/totp/setup for admin accounts. ║")
	fmt.Println("╚══════════════════════════════════════════════════════╝")
}

// getEnv returns an env var value or a default.
func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// securityHeaders attaches baseline HTTP hardening headers to all responses.
func securityHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; script-src 'self' 'unsafe-inline' https://unpkg.com; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src 'self' https://fonts.gstatic.com; img-src 'self' data: blob:; connect-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'self'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(self), microphone=()")
		h.Set("Content-Security-Policy", csp)
		next.ServeHTTP(w, r)
	})
}
