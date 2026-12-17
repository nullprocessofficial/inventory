package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"inventory/internal/auth"
	"inventory/internal/db"
	"inventory/internal/models"
)

// ─── Auth / Login handlers ────────────────────────────────────────────────────

func (a *App) HandleGetLogin(w http.ResponseWriter, r *http.Request) {
	// If already logged in, redirect to dashboard
	if sess := auth.SessionFromContext(r.Context()); sess.IsAuthenticated() {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}
	td := a.newTD(r, "Login", "")
	a.render(w, r, http.StatusOK, "login", td)
}

func (a *App) HandlePostLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	email := sanitize(r.FormValue("email"))
	password := r.FormValue("password")
	ip := a.clientIP(r)

	// Rate limit before any DB query
	rlKey := ip + ":" + strings.ToLower(email)
	if !a.RateLimit.Allow(rlKey) {
		wait := a.RateLimit.RemainingWait(rlKey)
		td := a.newTD(r, "Login", "")
		a.formError(w, r, "login", td,
			fmt.Sprintf("Too many login attempts. Please wait %d seconds.", int(wait.Seconds())))
		return
	}

	user, err := a.Store.GetUserByEmail(r.Context(), email)
	auditEntry := &models.LoginAuditEntry{
		Email:     email,
		IP:        ip,
		UserAgent: r.UserAgent(),
	}

	if err != nil || !auth.CheckPassword(user.PasswordHash, password) {
		auditEntry.Success = false
		_ = a.Store.InsertLoginAudit(r.Context(), auditEntry)
		td := a.newTD(r, "Login", "")
		a.formError(w, r, "login", td, "Invalid email or password.")
		return
	}

	// Password correct — record success and reset rate limit
	a.RateLimit.Reset(rlKey)
	auditEntry.UserID = &user.ID
	auditEntry.Success = true
	_ = a.Store.InsertLoginAudit(r.Context(), auditEntry)

	if user.TOTPEnabled {
		// Create a pending session and redirect to TOTP step
		pendingToken, err := a.Sessions.CreatePending(user.ID, user.Email)
		if err != nil {
			http.Error(w, "session error", http.StatusInternalServerError)
			return
		}
		auth.SetSessionCookie(w, r, pendingToken, a.TrustProxy)
		http.Redirect(w, r, "/login/totp", http.StatusSeeOther)
		return
	}

	// No TOTP — create full session
	token, _, err := a.Sessions.Create(user.ID, user.Email, user.Role)
	if err != nil {
		http.Error(w, "session error", http.StatusInternalServerError)
		return
	}
	_ = a.Store.UpdateUserLastLogin(r.Context(), user.ID)
	auth.SetSessionCookie(w, r, token, a.TrustProxy)
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (a *App) HandleGetTOTP(w http.ResponseWriter, r *http.Request) {
	sess := auth.SessionFromContext(r.Context())
	if sess == nil || sess.PendingTOTPUserID == 0 {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	td := a.newTD(r, "Two-Factor Auth", "")
	a.render(w, r, http.StatusOK, "totp_verify", td)
}

func (a *App) HandlePostTOTP(w http.ResponseWriter, r *http.Request) {
	sess := auth.SessionFromContext(r.Context())
	token := auth.TokenFromContext(r.Context())
	if sess == nil || sess.PendingTOTPUserID == 0 {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	ip := a.clientIP(r)
	ipKey := "totp:" + ip + ":" + strings.ToLower(sess.PendingTOTPEmail)
	uidKey := "totp_uid:" + strconv.FormatInt(sess.PendingTOTPUserID, 10)
	if a.RateLimit != nil {
		if !a.RateLimit.Allow(ipKey) || !a.RateLimit.Allow(uidKey) {
			a.Sessions.Delete(token)
			auth.ClearSessionCookie(w)
			wait := a.RateLimit.RemainingWait(uidKey)
			td := a.newTD(r, "Login", "")
			a.formError(w, r, "login", td,
				fmt.Sprintf("Too many 2FA attempts. Please wait %d seconds and sign in again.", int(wait.Seconds())+1))
			return
		}
	}

	code := sanitize(r.FormValue("code"))

	user, err := a.Store.GetUserByID(r.Context(), sess.PendingTOTPUserID)
	if err != nil || !auth.ValidateTOTP(user.TOTPSecret, code) {
		td := a.newTD(r, "Two-Factor Auth", "")
		a.formError(w, r, "totp_verify", td, "Invalid TOTP code. Please try again.")
		return
	}

	if a.RateLimit != nil {
		a.RateLimit.Reset(ipKey)
		a.RateLimit.Reset(uidKey)
	}

	// TOTP passed — delete pending session, create full session
	a.Sessions.Delete(token)
	newToken, _, err := a.Sessions.Create(user.ID, user.Email, user.Role)
	if err != nil {
		http.Error(w, "session error", http.StatusInternalServerError)
		return
	}
	_ = a.Store.UpdateUserLastLogin(r.Context(), user.ID)
	auth.SetSessionCookie(w, r, newToken, a.TrustProxy)
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (a *App) HandlePostLogout(w http.ResponseWriter, r *http.Request) {
	token := auth.TokenFromContext(r.Context())
	if token != "" {
		a.Sessions.Delete(token)
	}
	auth.ClearSessionCookie(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// ─── TOTP Setup ───────────────────────────────────────────────────────────────

func (a *App) HandleGetTOTPSetup(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	brand, _, _ := a.getBrand(r.Context())
	secret, otpauthURL, err := auth.GenerateTOTPSecretWithIssuer(brand.TOTPIssuer(), user.Email)
	if err != nil {
		http.Error(w, "failed to generate TOTP setup", http.StatusInternalServerError)
		return
	}
	a.Sessions.SetPendingSetupTOTPSecret(auth.TokenFromContext(r.Context()), secret)
	setup := &auth.TOTPSetupData{
		Secret:     secret,
		OtpauthURL: otpauthURL,
	}
	td := a.newTD(r, "Setup 2FA", "settings")
	td.Data = setup
	a.render(w, r, http.StatusOK, "totp_setup", td)
}

// HandleGetTOTPQR serves the TOTP QR code as a PNG image using the setup secret bound to the session.
func (a *App) HandleGetTOTPQR(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	secret := a.Sessions.GetPendingSetupTOTPSecret(auth.TokenFromContext(r.Context()))
	if secret == "" {
		http.Error(w, "no active TOTP setup session", http.StatusBadRequest)
		return
	}
	brand, _, _ := a.getBrand(r.Context())
	issuer := brand.TOTPIssuer()
	otpauthURL := "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(user.Email) + "?secret=" + url.QueryEscape(secret) + "&issuer=" + url.QueryEscape(issuer) + "&algorithm=SHA1&digits=6&period=30"
	png, err := auth.GenerateQRPNG(otpauthURL, 256)
	if err != nil {
		http.Error(w, "qr error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	w.Write(png) //nolint:errcheck
}

func (a *App) HandlePostTOTPSetup(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	token := auth.TokenFromContext(r.Context())
	sessionSecret := a.Sessions.GetPendingSetupTOTPSecret(token)
	formSecret := strings.TrimSpace(r.FormValue("secret"))
	if sessionSecret == "" || (formSecret != "" && formSecret != sessionSecret) {
		a.flash(w, r, "2FA setup session expired. Please scan the new QR code.", "error", "/auth/totp/setup")
		return
	}
	code := sanitize(r.FormValue("code"))

	if !auth.ValidateTOTP(sessionSecret, code) {
		setup := &auth.TOTPSetupData{Secret: sessionSecret}
		td := a.newTD(r, "Setup 2FA", "settings")
		td.Data = setup
		a.formError(w, r, "totp_setup", td, "Code did not match. Please scan the QR code again and retry.")
		return
	}

	if err := a.Store.UpdateUserTOTP(r.Context(), user.ID, sessionSecret, true); err != nil {
		http.Error(w, "failed to enable TOTP", http.StatusInternalServerError)
		return
	}
	a.Sessions.SetPendingSetupTOTPSecret(token, "")
	a.flash(w, r, "Two-factor authentication enabled.", "success", "/dashboard")
}

// HandlePostTOTPDisable disables TOTP for the currently logged-in user after password verification.
func (a *App) HandlePostTOTPDisable(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	currentPw := r.FormValue("current_password")
	redirectTo := safeLocalRedirect(r.Header.Get("Referer"), r.Host, "/dashboard")
	if currentPw == "" || !auth.CheckPassword(user.PasswordHash, currentPw) {
		a.flash(w, r, "Current password is incorrect. 2FA was not disabled.", "error", redirectTo)
		return
	}
	if err := a.Store.UpdateUserTOTP(r.Context(), user.ID, "", false); err != nil {
		http.Error(w, "failed to disable TOTP", http.StatusInternalServerError)
		return
	}
	a.flash(w, r, "Two-factor authentication has been disabled.", "warning", redirectTo)
}

// ─── Dashboard ────────────────────────────────────────────────────────────────

func (a *App) HandleGetDashboard(w http.ResponseWriter, r *http.Request) {
	counts, err := a.Store.AssetCountsByStatus(r.Context())
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	recentEvents, err := a.Store.GetRecentEvents(r.Context(), 20)
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	lowStockItems, err := a.Store.ListStockItems(r.Context(), "")
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}

	// Filter just low-stock items for the widget
	var lowStock []*models.StockItem
	for _, item := range lowStockItems {
		if item.IsLowStock {
			lowStock = append(lowStock, item)
		}
	}

	type DashboardData struct {
		AssetCounts   []db.AssetCount
		RecentEvents  []*models.AssetEvent
		LowStockItems []*models.StockItem
		TotalAssets   int
		TotalStock    int
		LowStockCount int
	}

	total := 0
	for _, c := range counts {
		total += c.Count
	}

	td := a.newTD(r, "Dashboard", "dashboard")
	td.Data = DashboardData{
		AssetCounts:   counts,
		RecentEvents:  recentEvents,
		LowStockItems: lowStock,
		TotalAssets:   total,
		TotalStock:    len(lowStockItems),
		LowStockCount: len(lowStock),
	}
	a.render(w, r, http.StatusOK, "dashboard", td)
}

// HandleGetLowStockPartial serves just the low-stock alert widget for htmx refresh.
func (a *App) HandleGetLowStockPartial(w http.ResponseWriter, r *http.Request) {
	items, _ := a.Store.ListStockItems(r.Context(), "")
	var lowStock []*models.StockItem
	for _, item := range items {
		if item.IsLowStock {
			lowStock = append(lowStock, item)
		}
	}
	a.renderPartial(w, r, "partial_low_stock_alerts", lowStock)
}

// ─── Assets ───────────────────────────────────────────────────────────────────

func (a *App) HandleGetAssets(w http.ResponseWriter, r *http.Request) {
	const perPage = 100
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	filter := db.AssetFilter{
		Category:   r.URL.Query().Get("category"),
		Status:     r.URL.Query().Get("status"),
		AssignedTo: r.URL.Query().Get("assigned_to"),
		Location:   r.URL.Query().Get("location"),
		Search:     r.URL.Query().Get("q"),
		Limit:      perPage,
		Offset:     (page - 1) * perPage,
	}
	totalCount, err := a.Store.CountAssets(r.Context(), filter)
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	totalPages := (totalCount + perPage - 1) / perPage
	if totalPages < 1 {
		totalPages = 1
	}
	if page > totalPages {
		page = totalPages
		filter.Offset = (page - 1) * perPage
	}

	assets, err := a.Store.ListAssets(r.Context(), filter)
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}

	type AssetListData struct {
		Assets     []*models.Asset
		Filter     db.AssetFilter
		Categories []string
		Statuses   []string
		TotalCount int
		Page       int
		TotalPages int
		PrevPage   int
		NextPage   int
	}

	td := a.newTD(r, "Assets", "assets")
	td.Data = AssetListData{
		Assets:     assets,
		Filter:     filter,
		Categories: models.AssetCategories,
		Statuses:   models.AssetStatuses,
		TotalCount: totalCount,
		Page:       page,
		TotalPages: totalPages,
		PrevPage:   page - 1,
		NextPage:   page + 1,
	}

	if isHTMX(r) {
		a.renderPartial(w, r, "partial_asset_list", td.Data)
		return
	}
	a.render(w, r, http.StatusOK, "assets_list", td)
}

func (a *App) HandleGetNewAsset(w http.ResponseWriter, r *http.Request) {
	td := a.newTD(r, "New Asset", "assets")
	td.Data = map[string]any{
		"Categories": models.AssetCategories,
		"Statuses":   models.AssetStatuses,
		"Mode":       r.URL.Query().Get("mode"), // "serial" or "stock"
	}
	a.render(w, r, http.StatusOK, "asset_new", td)
}

func (a *App) HandlePostAsset(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	serial := sanitize(r.FormValue("serial_number"))
	if serial == "" {
		td := a.newTD(r, "New Asset", "assets")
		td.Data = map[string]any{"Categories": models.AssetCategories, "Statuses": models.AssetStatuses}
		a.formError(w, r, "asset_new", td, "Serial number is required.")
		return
	}

	// Check duplicate
	if existing, _ := a.Store.GetAssetBySerial(r.Context(), serial); existing != nil {
		td := a.newTD(r, "New Asset", "assets")
		td.Data = map[string]any{"Categories": models.AssetCategories, "Statuses": models.AssetStatuses}
		a.formError(w, r, "asset_new", td,
			fmt.Sprintf("Serial number %q already exists.", serial))
		return
	}

	sess := auth.SessionFromContext(r.Context())
	actor := ""
	var createdBy *int64
	if sess != nil {
		actor = sess.UserEmail
		userID := sess.UserID
		createdBy = &userID
	}

	cat := sanitize(r.FormValue("category"))
	if cat == "" {
		cat = "other"
	}
	validCat := false
	for _, c := range models.AssetCategories {
		if cat == c {
			validCat = true
			break
		}
	}
	if !validCat {
		td := a.newTD(r, "New Asset", "assets")
		td.Data = map[string]any{"Categories": models.AssetCategories, "Statuses": models.AssetStatuses}
		a.formError(w, r, "asset_new", td, "Invalid asset category.")
		return
	}

	asset := &models.Asset{
		SerialNumber:       serial,
		Category:           cat,
		Subtype:            sanitize(r.FormValue("subtype")),
		CurrentDisplayName: sanitize(r.FormValue("display_name")),
		Status:             "in_stock",
		Location:           sanitize(r.FormValue("location")),
		Vendor:             sanitize(r.FormValue("vendor")),
		Notes:              sanitize(r.FormValue("notes")),
		CreatedBy:          createdBy,
	}
	if asset.CurrentDisplayName == "" {
		asset.CurrentDisplayName = serial
	}

	if cost := sanitize(r.FormValue("cost")); cost != "" {
		c, err := strconv.ParseFloat(cost, 64)
		if err != nil || c < 0 {
			td := a.newTD(r, "New Asset", "assets")
			td.Data = map[string]any{"Categories": models.AssetCategories, "Statuses": models.AssetStatuses}
			a.formError(w, r, "asset_new", td, "Cost must be a valid non-negative number.")
			return
		}
		asset.Cost = &c
	}
	if pd := sanitize(r.FormValue("purchase_date")); pd != "" {
		t, err := time.Parse("2006-01-02", pd)
		if err != nil {
			td := a.newTD(r, "New Asset", "assets")
			td.Data = map[string]any{"Categories": models.AssetCategories, "Statuses": models.AssetStatuses}
			a.formError(w, r, "asset_new", td, "Purchase date must be in YYYY-MM-DD format.")
			return
		}
		asset.PurchaseDate = &t
	}
	if we := sanitize(r.FormValue("warranty_expiry")); we != "" {
		t, err := time.Parse("2006-01-02", we)
		if err != nil {
			td := a.newTD(r, "New Asset", "assets")
			td.Data = map[string]any{"Categories": models.AssetCategories, "Statuses": models.AssetStatuses}
			a.formError(w, r, "asset_new", td, "Warranty expiry must be in YYYY-MM-DD format.")
			return
		}
		asset.WarrantyExpiry = &t
	}

	assetID, err := a.Store.CreateAsset(r.Context(), asset)
	if err != nil {
		http.Error(w, "failed to create asset: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Log creation event
	_, _ = a.Store.InsertEvent(r.Context(), &models.AssetEvent{
		AssetID:        assetID,
		EventType:      "created",
		Actor:          actor,
		ConditionNotes: "Asset added to inventory.",
		Metadata:       "{}",
	})

	a.flash(w, r, fmt.Sprintf("Asset %q created successfully.", serial), "success",
		fmt.Sprintf("/assets/%d", assetID))
}

func (a *App) HandleGetAsset(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	asset, err := a.Store.GetAssetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	events, err := a.Store.GetEventsByAsset(r.Context(), id)
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	history, err := a.Store.GetAssetNameHistory(r.Context(), id)
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}

	var availableAssets []*models.Asset
	if asset.Status == "deployed" {
		availableAssets, _ = a.Store.ListAvailableReplacementAssets(r.Context())
	}

	type AssetDetailData struct {
		Asset           *models.Asset
		Events          []*models.AssetEvent
		NameHistory     []*models.AssetNameHistory
		Categories      []string
		Statuses        []string
		AvailableAssets []*models.Asset
	}

	td := a.newTD(r, asset.CurrentDisplayName, "assets")
	td.Data = AssetDetailData{
		Asset:           asset,
		Events:          events,
		NameHistory:     history,
		Categories:      models.AssetCategories,
		Statuses:        models.AssetStatuses,
		AvailableAssets: availableAssets,
	}
	a.render(w, r, http.StatusOK, "asset_detail", td)
}

func (a *App) HandlePostAssetUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	asset, err := a.Store.GetAssetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	// Update only mutable fields — serial_number is explicitly NOT here
	if cat := sanitize(r.FormValue("category")); cat != "" {
		asset.Category = cat
	}
	asset.Subtype = sanitize(r.FormValue("subtype"))
	asset.Location = sanitize(r.FormValue("location"))
	asset.Vendor = sanitize(r.FormValue("vendor"))
	asset.Notes = sanitize(r.FormValue("notes"))

	if cost := sanitize(r.FormValue("cost")); cost != "" {
		if c, err := strconv.ParseFloat(cost, 64); err == nil {
			asset.Cost = &c
		}
	} else {
		asset.Cost = nil
	}
	if pd := sanitize(r.FormValue("purchase_date")); pd != "" {
		if t, err := time.Parse("2006-01-02", pd); err == nil {
			asset.PurchaseDate = &t
		}
	} else {
		asset.PurchaseDate = nil
	}
	if we := sanitize(r.FormValue("warranty_expiry")); we != "" {
		if t, err := time.Parse("2006-01-02", we); err == nil {
			asset.WarrantyExpiry = &t
		}
	} else {
		asset.WarrantyExpiry = nil
	}

	if err := a.Store.UpdateAsset(r.Context(), asset); err != nil {
		http.Error(w, "update failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	a.flash(w, r, "Asset updated.", "success", fmt.Sprintf("/assets/%d", id))
}

func (a *App) HandlePostAssetRename(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	asset, err := a.Store.GetAssetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	newName := sanitize(r.FormValue("new_name"))
	if newName == "" {
		a.flash(w, r, "New name cannot be empty.", "error", fmt.Sprintf("/assets/%d", id))
		return
	}

	sess := auth.SessionFromContext(r.Context())
	actor := ""
	if sess != nil {
		actor = sess.UserEmail
	}

	if err := a.Store.RenameAsset(r.Context(), id, asset.CurrentDisplayName, newName, actor); err != nil {
		http.Error(w, "rename failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Log the rename as an event too
	_, _ = a.Store.InsertEvent(r.Context(), &models.AssetEvent{
		AssetID:        id,
		EventType:      "note",
		Actor:          actor,
		ConditionNotes: fmt.Sprintf("Renamed: %q → %q", asset.CurrentDisplayName, newName),
		Metadata:       "{}",
	})

	a.flash(w, r, fmt.Sprintf("Asset renamed to %q.", newName), "success",
		fmt.Sprintf("/assets/%d", id))
}

func (a *App) HandlePostAdminCorrectSerial(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	asset, err := a.Store.GetAssetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	newSerial := sanitize(r.FormValue("new_serial"))
	reason := sanitize(r.FormValue("reason"))
	if newSerial == "" || reason == "" {
		a.flash(w, r, "New serial and reason are required.", "error",
			fmt.Sprintf("/assets/%d", id))
		return
	}

	sess := auth.SessionFromContext(r.Context())
	actor := ""
	if sess != nil {
		actor = sess.UserEmail
	}

	if err := a.Store.AdminCorrectSerial(r.Context(), id, asset.SerialNumber, newSerial, actor, reason); err != nil {
		http.Error(w, "correction failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	a.flash(w, r, "Serial number corrected. Event logged.", "success",
		fmt.Sprintf("/assets/%d", id))
}

// ─── Stock ────────────────────────────────────────────────────────────────────

func (a *App) HandleGetStock(w http.ResponseWriter, r *http.Request) {
	search := r.URL.Query().Get("q")
	items, err := a.Store.ListStockItems(r.Context(), search)
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}

	type StockListData struct {
		Items  []*models.StockItem
		Search string
	}

	td := a.newTD(r, "Accessories", "stock")
	td.Data = StockListData{Items: items, Search: search}

	if isHTMX(r) {
		a.renderPartial(w, r, "partial_stock_list", td.Data)
		return
	}
	a.render(w, r, http.StatusOK, "stock", td)
}

func (a *App) HandlePostStock(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	name := sanitize(r.FormValue("name"))
	if name == "" {
		a.flash(w, r, "Item name is required.", "error", "/stock")
		return
	}

	sess := auth.SessionFromContext(r.Context())
	var createdBy *int64
	if sess != nil {
		id := sess.UserID
		createdBy = &id
	}

	qty, _ := strconv.Atoi(r.FormValue("quantity_on_hand"))
	threshold, _ := strconv.Atoi(r.FormValue("min_threshold"))
	if threshold < 1 {
		threshold = 1
	}

	item := &models.StockItem{
		Name:           name,
		Subtype:        sanitize(r.FormValue("subtype")),
		QuantityOnHand: qty,
		MinThreshold:   threshold,
		Location:       sanitize(r.FormValue("location")),
		Notes:          sanitize(r.FormValue("notes")),
		CreatedBy:      createdBy,
	}
	if _, err := a.Store.CreateStockItem(r.Context(), item); err != nil {
		http.Error(w, "create failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	a.flash(w, r, fmt.Sprintf("Accessory item %q created.", name), "success", "/stock")
}

func (a *App) HandleGetStockItem(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	item, err := a.Store.GetStockItemByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	movements, err := a.Store.GetStockMovements(r.Context(), id)
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}

	type StockDetailData struct {
		Item      *models.StockItem
		Movements []*models.StockMovement
	}
	td := a.newTD(r, item.Name, "stock")
	td.Data = StockDetailData{Item: item, Movements: movements}
	a.render(w, r, http.StatusOK, "stock_detail", td)
}

func (a *App) HandlePostStockAdjust(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	change, err := strconv.Atoi(r.FormValue("change"))
	if err != nil || change == 0 {
		a.flash(w, r, "Quantity change must be a non-zero integer.", "error",
			fmt.Sprintf("/stock/%d", id))
		return
	}
	reason := sanitize(r.FormValue("reason"))
	notes := sanitize(r.FormValue("notes"))
	actor := currentActor(r)

	if err := a.Store.AdjustStock(r.Context(), id, change, reason, notes, actor); err != nil {
		a.flash(w, r, "Stock adjustment failed: "+err.Error(), "error", fmt.Sprintf("/stock/%d", id))
		return
	}
	a.flash(w, r, "Accessory stock adjusted.", "success", fmt.Sprintf("/stock/%d", id))
}

func (a *App) HandlePostStockUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	item, err := a.Store.GetStockItemByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	name := sanitize(r.FormValue("name"))
	if name == "" {
		a.flash(w, r, "Accessory item name cannot be empty.", "error", fmt.Sprintf("/stock/%d", id))
		return
	}
	item.Name = name
	item.Subtype = sanitize(r.FormValue("subtype"))
	threshold, _ := strconv.Atoi(r.FormValue("min_threshold"))
	if threshold < 1 {
		threshold = 1
	}
	item.MinThreshold = threshold
	item.Location = sanitize(r.FormValue("location"))
	if _, hasNotes := r.PostForm["notes"]; hasNotes {
		item.Notes = sanitize(r.FormValue("notes"))
	}

	if err := a.Store.UpdateStockItem(r.Context(), item); err != nil {
		http.Error(w, "update failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	a.flash(w, r, "Accessory item updated.", "success", fmt.Sprintf("/stock/%d", id))
}

// ─── Checkout / Check-in ─────────────────────────────────────────────────────

func (a *App) HandleGetCheckout(w http.ResponseWriter, r *http.Request) {
	tab := r.URL.Query().Get("tab")
	if tab != "accessories" {
		tab = "assets"
	}
	search := r.URL.Query().Get("q")

	type CheckoutData struct {
		Tab        string
		Search     string
		Assets     []*models.Asset
		StockItems []*models.StockItem
	}
	data := CheckoutData{Tab: tab, Search: search}
	if tab == "accessories" {
		data.StockItems, _ = a.Store.ListStockItems(r.Context(), search)
	} else {
		data.Assets, _ = a.Store.ListAssets(r.Context(), db.AssetFilter{
			Search: search,
			Status: "in_stock",
		})
	}
	if isHTMX(r) {
		a.renderPartial(w, r, "checkout_results", data)
		return
	}
	td := a.newTD(r, "Checkout", "checkout")
	td.Data = data
	a.render(w, r, http.StatusOK, "checkout_search", td)
}

func (a *App) HandleGetCheckoutForm(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	asset, err := a.Store.GetAssetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if asset.Status != "in_stock" {
		a.flash(w, r, fmt.Sprintf("Asset %q is already %s and cannot be checked out.", asset.CurrentDisplayName, asset.Status), "error", "/checkout")
		return
	}
	td := a.newTD(r, "Checkout: "+asset.CurrentDisplayName, "checkout")
	td.Data = asset
	a.render(w, r, http.StatusOK, "checkout_form", td)
}

func (a *App) HandlePostCheckout(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	asset, err := a.Store.GetAssetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if asset.Status != "in_stock" {
		a.flash(w, r, fmt.Sprintf("Asset %q is already %s and cannot be checked out.", asset.CurrentDisplayName, asset.Status), "error", fmt.Sprintf("/assets/%d", id))
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	actor := currentActor(r)
	assignedTo := toTitleCase(sanitize(r.FormValue("assigned_to")))
	if assignedTo == "" {
		a.flash(w, r, "Please specify who the asset is being checked out to.", "error", fmt.Sprintf("/checkout/%d", id))
		return
	}
	notes := sanitize(r.FormValue("condition_notes"))
	newName := sanitize(r.FormValue("new_name"))
	photoBeforeIDs := parsePhotoIDs(r.FormValue("photo_before_id"))

	checkedOut, err := a.Store.CheckoutAsset(r.Context(), id, assignedTo, newName, notes, photoBeforeIDs, actor)
	if err != nil {
		a.flash(w, r, "Checkout failed: "+err.Error(), "error", fmt.Sprintf("/assets/%d", id))
		return
	}

	a.flash(w, r, fmt.Sprintf("Checked out to %s.", checkedOut.AssignedTo), "success",
		fmt.Sprintf("/assets/%d", id))
}

func (a *App) HandleGetCheckin(w http.ResponseWriter, r *http.Request) {
	search := r.URL.Query().Get("q")
	assets, _ := a.Store.ListAssets(r.Context(), db.AssetFilter{
		Search: search,
		Status: "deployed",
	})
	type CheckinData struct {
		Search string
		Assets []*models.Asset
	}
	data := CheckinData{Search: search, Assets: assets}
	if isHTMX(r) {
		a.renderPartial(w, r, "checkin_results", data)
		return
	}
	td := a.newTD(r, "Check In", "checkin")
	td.Data = data
	a.render(w, r, http.StatusOK, "checkin_search", td)
}

func (a *App) HandleGetCheckinForm(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	asset, err := a.Store.GetAssetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch asset.Status {
	case "deployed", "in_repair", "lost":
	default:
		a.flash(w, r, fmt.Sprintf("Asset %q is %s and cannot be checked in.", asset.CurrentDisplayName, models.StatusLabel(asset.Status)), "error", fmt.Sprintf("/assets/%d", id))
		return
	}
	td := a.newTD(r, "Check In: "+asset.CurrentDisplayName, "checkin")
	td.Data = asset
	a.render(w, r, http.StatusOK, "checkin_form", td)
}

func (a *App) HandlePostCheckin(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	outcome := sanitize(r.FormValue("outcome")) // in_stock | in_repair | retired | lost
	notes := sanitize(r.FormValue("condition_notes"))
	photoIDs := parsePhotoIDs(r.FormValue("photo_after_id"))
	var photoAfterID *int64
	if len(photoIDs) > 0 {
		photoAfterID = &photoIDs[0]
	}

	if _, err := a.Store.CheckinAsset(r.Context(), id, outcome, notes, photoAfterID, photoIDs, currentActor(r)); err != nil {
		a.flash(w, r, "Check-in failed: "+err.Error(), "error", fmt.Sprintf("/assets/%d", id))
		return
	}

	a.flash(w, r, "Check-in / status update recorded.", "success", fmt.Sprintf("/assets/%d", id))
}

// ─── RFID Cards ──────────────────────────────────────────────────────────────

func (a *App) HandleGetRFID(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/stock", http.StatusSeeOther)
}

// ─── User Profile / Assigned Assets ─────────────────────────────────────────

func (a *App) HandleGetUserProfile(w http.ResponseWriter, r *http.Request) {
	name := toTitleCase(sanitize(r.URL.Query().Get("name")))
	if name == "" {
		http.Redirect(w, r, "/assets", http.StatusSeeOther)
		return
	}

	assets, err := a.Store.ListAssets(r.Context(), db.AssetFilter{AssignedToExact: name})
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}

	movements, _ := a.Store.GetStockMovementsForUser(r.Context(), name)
	events, _ := a.Store.GetEventsByAssignee(r.Context(), name, 200)

	type PastAsset struct {
		AssetID            int64
		CurrentDisplayName string
		HistoricalName     string
		SerialNumber       string
		Subtype            string
		Category           string
		CurrentStatus      string
		CurrentHolder      string
		LastEventType      string
		LastEventAt        time.Time
		LastNotes          string
	}

	currentAssetIDs := make(map[int64]bool, len(assets))
	for _, aItem := range assets {
		currentAssetIDs[aItem.ID] = true
	}
	seenPast := make(map[int64]bool)
	var pastAssets []*PastAsset
	for _, ev := range events {
		if currentAssetIDs[ev.AssetID] || seenPast[ev.AssetID] {
			continue
		}
		seenPast[ev.AssetID] = true
		ast, err := a.Store.GetAssetByID(r.Context(), ev.AssetID)
		if err != nil {
			continue
		}
		histName := ast.CurrentDisplayName
		if nameHist, err := a.Store.GetAssetNameHistory(r.Context(), ast.ID); err == nil {
			for _, nh := range nameHist {
				if !ev.Timestamp.IsZero() && nh.ChangedAt.After(ev.Timestamp) && nh.OldName != "" {
					histName = nh.OldName
				}
			}
		}
		pastAssets = append(pastAssets, &PastAsset{
			AssetID:            ast.ID,
			CurrentDisplayName: ast.CurrentDisplayName,
			HistoricalName:     histName,
			SerialNumber:       ast.SerialNumber,
			Subtype:            ast.Subtype,
			Category:           ast.Category,
			CurrentStatus:      ast.Status,
			CurrentHolder:      ast.AssignedTo,
			LastEventType:      ev.EventType,
			LastEventAt:        ev.Timestamp,
			LastNotes:          ev.ConditionNotes,
		})
	}

	type HeldStockItem struct {
		ItemID   int64
		ItemName string
		Quantity int
	}

	heldMap := make(map[int64]*HeldStockItem)
	netStock := 0
	for _, m := range movements {
		item, exists := heldMap[m.StockItemID]
		if !exists {
			item = &HeldStockItem{ItemID: m.StockItemID, ItemName: m.ItemName, Quantity: 0}
			heldMap[m.StockItemID] = item
		}
		ch := m.Change
		if ch < 0 {
			ch = -ch
		}
		if m.Reason == "issued" {
			netStock += ch
			item.Quantity += ch
		} else if m.Reason == "returned" || m.Reason == "damaged" || m.Reason == "lost" {
			netStock -= ch
			item.Quantity -= ch
		}
	}
	if netStock < 0 {
		netStock = 0
	}

	var heldStock []*HeldStockItem
	for _, item := range heldMap {
		if item.Quantity > 0 {
			heldStock = append(heldStock, item)
		}
	}

	availableAssets, _ := a.Store.ListAvailableReplacementAssets(r.Context())

	allStock, _ := a.Store.ListStockItems(r.Context(), "")
	var availableStock []*models.StockItem
	for _, stk := range allStock {
		if stk.QuantityOnHand > 0 {
			availableStock = append(availableStock, stk)
		}
	}

	type UserProfileData struct {
		UserName        string
		Assets          []*models.Asset
		PastAssets      []*PastAsset
		StockMovements  []*models.StockMovement
		Events          []*models.AssetEvent
		TotalAssets     int
		TotalStock      int
		HeldStock       []*HeldStockItem
		AvailableAssets []*models.Asset
		AvailableStock  []*models.StockItem
	}

	td := a.newTD(r, "User Profile: "+name, "admin")
	td.Data = UserProfileData{
		UserName:        name,
		Assets:          assets,
		PastAssets:      pastAssets,
		StockMovements:  movements,
		Events:          events,
		TotalAssets:     len(assets),
		TotalStock:      netStock,
		HeldStock:       heldStock,
		AvailableAssets: availableAssets,
		AvailableStock:  availableStock,
	}
	a.render(w, r, http.StatusOK, "user_profile", td)
}

func (a *App) HandleGetEmployeesDirectory(w http.ResponseWriter, r *http.Request) {
	list, err := a.Store.GetEmployeesSummary(r.Context())
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	td := a.newTD(r, "Employees Directory", "employees")
	td.Data = list
	a.render(w, r, http.StatusOK, "employees", td)
}

func (a *App) HandleUniversalSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"assets": nil, "stock": nil, "employees": nil})
		return
	}

	assets, _ := a.Store.ListAssets(r.Context(), db.AssetFilter{Search: q})
	if len(assets) > 5 {
		assets = assets[:5]
	}

	stockItems, _ := a.Store.ListStockItems(r.Context(), q)
	if len(stockItems) > 5 {
		stockItems = stockItems[:5]
	}

	allEmps, _ := a.Store.GetEmployeesSummary(r.Context())
	var matchingEmps []*models.EmployeeSummary
	for _, emp := range allEmps {
		if strings.Contains(strings.ToLower(emp.Name), strings.ToLower(q)) {
			matchingEmps = append(matchingEmps, emp)
			if len(matchingEmps) >= 5 {
				break
			}
		}
	}

	res := map[string]any{
		"assets":    assets,
		"stock":     stockItems,
		"employees": matchingEmps,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

// ─── Stock Item Issuance ────────────────────────────────────────────────────

func (a *App) HandlePostUserAssignAsset(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	assignedTo := toTitleCase(sanitize(r.FormValue("assigned_to")))
	redirectURL := "/employees"
	if assignedTo != "" {
		redirectURL = fmt.Sprintf("/users/profile?name=%s", url.QueryEscape(assignedTo))
	}
	if assignedTo == "" {
		a.flash(w, r, "Employee name is required.", "error", redirectURL)
		return
	}

	assetID, err := strconv.ParseInt(r.FormValue("asset_id"), 10, 64)
	if err != nil || assetID <= 0 {
		a.flash(w, r, "Please select an in-stock hardware asset.", "error", redirectURL)
		return
	}

	notes := sanitize(r.FormValue("condition_notes"))
	photoBeforeIDs := parsePhotoIDs(r.FormValue("photo_before_id"))
	asset, err := a.Store.CheckoutAsset(r.Context(), assetID, assignedTo, "", notes, photoBeforeIDs, currentActor(r))
	if err != nil {
		a.flash(w, r, "Could not assign hardware: "+err.Error(), "error", redirectURL)
		return
	}

	a.flash(w, r, fmt.Sprintf("Assigned %s to %s.", asset.CurrentDisplayName, asset.AssignedTo), "success", redirectURL)
}

func (a *App) HandlePostUserAssignStock(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	employeeName := toTitleCase(sanitize(r.FormValue("employee_name")))
	redirectURL := "/employees"
	if employeeName != "" {
		redirectURL = fmt.Sprintf("/users/profile?name=%s", url.QueryEscape(employeeName))
	}
	if employeeName == "" {
		a.flash(w, r, "Employee name is required.", "error", redirectURL)
		return
	}

	var lines []db.StockIssueLine
	for _, rawID := range r.Form["stock_item_id"] {
		itemID, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
		if err != nil || itemID <= 0 {
			continue
		}
		qty := 1
		if rawQty := strings.TrimSpace(r.FormValue(fmt.Sprintf("qty_%d", itemID))); rawQty != "" {
			parsed, err := strconv.Atoi(rawQty)
			if err != nil || parsed <= 0 {
				a.flash(w, r, "Quantities must be positive whole numbers.", "error", redirectURL)
				return
			}
			qty = parsed
		}
		lines = append(lines, db.StockIssueLine{ItemID: itemID, Quantity: qty})
	}

	if len(lines) == 0 {
		a.flash(w, r, "Please select at least one accessory to assign.", "error", redirectURL)
		return
	}

	notes := sanitize(r.FormValue("notes"))
	if err := a.Store.IssueStockBatch(r.Context(), employeeName, lines, notes, currentActor(r)); err != nil {
		a.flash(w, r, "Could not assign accessories: "+err.Error(), "error", redirectURL)
		return
	}

	a.flash(w, r, fmt.Sprintf("Assigned %d accessory item(s) to %s.", len(lines), employeeName), "success", redirectURL)
}

func (a *App) HandlePostStockIssue(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	item, err := a.Store.GetStockItemByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	assignedTo := toTitleCase(sanitize(r.FormValue("assigned_to")))
	qtyStr := r.FormValue("quantity")
	qty, err := strconv.Atoi(qtyStr)
	if err != nil || qty <= 0 {
		qty = 1
	}

	errRedirect := fmt.Sprintf("/stock/%d", id)
	if sanitize(r.FormValue("return_to")) == "checkout" {
		errRedirect = "/checkout?tab=accessories"
	}

	if assignedTo == "" {
		a.flash(w, r, "Please specify an employee name to issue stock.", "error", errRedirect)
		return
	}

	notes := sanitize(r.FormValue("notes"))
	actor := currentActor(r)
	lines := []db.StockIssueLine{{ItemID: id, Quantity: qty}}

	if err := a.Store.IssueStockBatch(r.Context(), assignedTo, lines, notes, actor); err != nil {
		a.flash(w, r, "Stock issue failed: "+err.Error(), "error", errRedirect)
		return
	}

	successRedirect := fmt.Sprintf("/users/profile?name=%s", url.QueryEscape(assignedTo))
	if sanitize(r.FormValue("return_to")) == "checkout" {
		successRedirect = "/checkout?tab=accessories"
	}
	a.flash(w, r, fmt.Sprintf("Issued %d unit(s) of %s to %s.", qty, item.Name, assignedTo), "success", successRedirect)
}

func (a *App) HandlePostStockReturn(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	employeeName := toTitleCase(sanitize(r.FormValue("employee_name")))
	qtyStr := r.FormValue("quantity")
	qty, err := strconv.Atoi(qtyStr)
	if err != nil || qty <= 0 {
		qty = 1
	}

	condition := sanitize(r.FormValue("condition"))
	if condition == "" {
		condition = "Good/Returned"
	}
	notes := sanitize(r.FormValue("notes"))
	actor := currentActor(r)

	redirectURL := fmt.Sprintf("/stock/%d", id)
	if employeeName != "" {
		redirectURL = fmt.Sprintf("/users/profile?name=%s", url.QueryEscape(employeeName))
	}

	itemName, err := a.Store.ReturnStockFromEmployee(r.Context(), id, qty, condition, employeeName, notes, actor)
	if err != nil {
		a.flash(w, r, "Stock return failed: "+err.Error(), "error", redirectURL)
		return
	}

	msg := fmt.Sprintf("Returned %d unit(s) of %s back to inventory stock.", qty, itemName)
	switch condition {
	case "Damaged/Faulty":
		msg = fmt.Sprintf("Recorded %d unit(s) of %s as damaged / written off.", qty, itemName)
	case "Lost/Missing":
		msg = fmt.Sprintf("Recorded %d unit(s) of %s as lost / missing.", qty, itemName)
	}
	a.flash(w, r, msg, "success", redirectURL)
}

func (a *App) HandlePostStockReplace(w http.ResponseWriter, r *http.Request) {
	oldItemID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	employeeName := toTitleCase(sanitize(r.FormValue("employee_name")))
	replacementItemID, _ := strconv.ParseInt(r.FormValue("replacement_item_id"), 10, 64)
	condition := sanitize(r.FormValue("condition"))
	if condition == "" {
		condition = "Damaged/Faulty"
	}
	notes := sanitize(r.FormValue("notes"))
	actor := currentActor(r)

	redirectURL := fmt.Sprintf("/stock/%d", oldItemID)
	if employeeName != "" {
		redirectURL = fmt.Sprintf("/users/profile?name=%s", url.QueryEscape(employeeName))
	}

	oldName, replName, err := a.Store.ReplaceStock(r.Context(), oldItemID, replacementItemID, condition, employeeName, notes, actor)
	if err != nil {
		a.flash(w, r, err.Error(), "error", redirectURL)
		return
	}

	a.flash(w, r, fmt.Sprintf("Successfully replaced %s with %s for %s.", oldName, replName, employeeName), "success", redirectURL)
}

func (a *App) HandlePostAssetReplace(w http.ResponseWriter, r *http.Request) {
	oldAssetID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	employeeName := toTitleCase(sanitize(r.FormValue("employee_name")))
	replacementAssetID, _ := strconv.ParseInt(r.FormValue("replacement_asset_id"), 10, 64)
	oldStatus := sanitize(r.FormValue("old_status"))
	if oldStatus == "" {
		oldStatus = sanitize(r.FormValue("old_asset_status"))
	}
	if oldStatus == "" {
		oldStatus = "in_repair"
	}
	notes := sanitize(r.FormValue("notes"))
	returnTo := sanitize(r.FormValue("return_to"))
	actor := currentActor(r)
	oldAfterIDs := parsePhotoIDs(r.FormValue("photo_after_id"))
	newBeforeIDs := parsePhotoIDs(r.FormValue("photo_before_id"))

	errRedirect := fmt.Sprintf("/assets/%d", oldAssetID)
	if returnTo != "asset" && employeeName != "" {
		errRedirect = fmt.Sprintf("/users/profile?name=%s", url.QueryEscape(employeeName))
	}

	oldAsset, newAsset, err := a.Store.ReplaceAsset(r.Context(), oldAssetID, replacementAssetID, oldStatus, employeeName, notes, actor, oldAfterIDs, newBeforeIDs)
	if err != nil {
		a.flash(w, r, err.Error(), "error", errRedirect)
		return
	}

	successRedirect := fmt.Sprintf("/assets/%d", newAsset.ID)
	if returnTo != "asset" && newAsset.AssignedTo != "" {
		successRedirect = fmt.Sprintf("/users/profile?name=%s", url.QueryEscape(newAsset.AssignedTo))
	}

	a.flash(w, r, fmt.Sprintf("Replaced %s with %s for %s.", oldAsset.CurrentDisplayName, newAsset.CurrentDisplayName, newAsset.AssignedTo), "success", successRedirect)
}

func currentActor(r *http.Request) string {
	if sess := auth.SessionFromContext(r.Context()); sess != nil {
		return sess.UserEmail
	}
	return ""
}

func parsePhotoIDs(raw string) []int64 {
	var ids []int64
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if id, err := strconv.ParseInt(part, 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

func (a *App) HandleGetEmployees(w http.ResponseWriter, r *http.Request) {
	names, err := a.Store.ListEmployees(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(names)
}

func toTitleCase(s string) string {
	return db.NormalizeEmployeeName(s)
}

// ─── Admin ────────────────────────────────────────────────────────────────────

func (a *App) HandleGetAdminUsers(w http.ResponseWriter, r *http.Request) {
	users, err := a.Store.ListUsers(r.Context())
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	td := a.newTD(r, "User Management", "admin")
	td.Data = users
	a.render(w, r, http.StatusOK, "admin_users", td)
}

func (a *App) HandlePostAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	email := sanitize(r.FormValue("email"))
	role := sanitize(r.FormValue("role"))
	password := r.FormValue("password")

	if email == "" || role == "" || password == "" {
		a.flash(w, r, "Email, role, and password are required.", "error", "/admin/users")
		return
	}
	switch role {
	case "admin", "staff", "viewer":
	default:
		a.flash(w, r, "Invalid role selected.", "error", "/admin/users")
		return
	}
	if len(password) < 8 {
		a.flash(w, r, "Initial password must be at least 8 characters.", "error", "/admin/users")
		return
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		http.Error(w, "hash error", http.StatusInternalServerError)
		return
	}

	user := &models.User{Email: email, PasswordHash: hash, Role: role}
	if _, err := a.Store.CreateUser(r.Context(), user); err != nil {
		a.flash(w, r, "Failed to create user: "+err.Error(), "error", "/admin/users")
		return
	}
	a.flash(w, r, fmt.Sprintf("User %q created with role %q.", email, role), "success", "/admin/users")
}

func (a *App) HandlePostAdminUpdateRole(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	role := sanitize(r.FormValue("role"))
	switch role {
	case "admin", "staff", "viewer":
	default:
		a.flash(w, r, "Invalid role selected.", "error", "/admin/users")
		return
	}
	if err := a.Store.UpdateUserRole(r.Context(), id, role); err != nil {
		a.flash(w, r, "Failed to update role: "+err.Error(), "error", "/admin/users")
		return
	}
	a.Sessions.DeleteUserSessions(id)
	a.flash(w, r, "Role updated (user sessions revoked).", "success", "/admin/users")
}

func (a *App) HandlePostChangePassword(w http.ResponseWriter, r *http.Request) {
	sess := auth.SessionFromContext(r.Context())
	if sess == nil || sess.UserID == 0 {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	currentPw := r.FormValue("current_password")
	newPw := r.FormValue("new_password")
	confirmPw := r.FormValue("confirm_password")

	referer := safeLocalRedirect(r.Header.Get("Referer"), r.Host, "/dashboard")

	if newPw == "" || len(newPw) < 6 {
		a.flash(w, r, "New password must be at least 6 characters.", "error", referer)
		return
	}
	if newPw != confirmPw {
		a.flash(w, r, "New password and confirmation do not match.", "error", referer)
		return
	}

	user, err := a.Store.GetUserByID(r.Context(), sess.UserID)
	if err != nil || !auth.CheckPassword(user.PasswordHash, currentPw) {
		a.flash(w, r, "Current password is incorrect.", "error", referer)
		return
	}

	if auth.CheckPassword(user.PasswordHash, newPw) {
		a.flash(w, r, "New password cannot be the same as your current password.", "error", referer)
		return
	}

	hash, err := auth.HashPassword(newPw)
	if err != nil {
		a.flash(w, r, "Failed to hash password.", "error", referer)
		return
	}

	if err := a.Store.UpdateUserPassword(r.Context(), user.ID, hash); err != nil {
		a.flash(w, r, "Failed to update password: "+err.Error(), "error", referer)
		return
	}
	a.Sessions.DeleteUserSessionsExcept(user.ID, auth.TokenFromContext(r.Context()))
	a.flash(w, r, "Password updated successfully.", "success", referer)
}

func (a *App) HandlePostAdminResetPassword(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	newPw := r.FormValue("new_password")
	if newPw == "" || len(newPw) < 6 {
		a.flash(w, r, "Password must be at least 6 characters.", "error", "/admin/users")
		return
	}

	user, err := a.Store.GetUserByID(r.Context(), id)
	if err == nil && auth.CheckPassword(user.PasswordHash, newPw) {
		a.flash(w, r, "New password cannot be the same as the user's current password.", "error", "/admin/users")
		return
	}

	hash, err := auth.HashPassword(newPw)
	if err != nil {
		a.flash(w, r, "Failed to hash password.", "error", "/admin/users")
		return
	}

	if err := a.Store.UpdateUserPassword(r.Context(), id, hash); err != nil {
		a.flash(w, r, "Failed to reset password: "+err.Error(), "error", "/admin/users")
		return
	}
	a.Sessions.DeleteUserSessions(id)
	a.flash(w, r, "User password reset successfully.", "success", "/admin/users")
}

// safeLocalRedirect validates that rawURL targets the same host as expectedHost (or is relative),
// preventing open-redirect attacks via crafted Referer headers.
func safeLocalRedirect(rawURL, expectedHost, fallback string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return fallback
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fallback
	}
	if u.Host != "" && !strings.EqualFold(u.Host, expectedHost) {
		return fallback
	}
	if u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https" {
		return fallback
	}
	target := u.RequestURI()
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") {
		return fallback
	}
	return target
}

func (a *App) HandleGetAdminAudit(w http.ResponseWriter, r *http.Request) {
	loginEntries, _ := a.Store.ListLoginAudit(r.Context(), 100)
	assetEvents, _ := a.Store.GetRecentEvents(r.Context(), 100)

	type AuditLogData struct {
		LoginAudit  []*models.LoginAuditEntry
		AssetEvents []*models.AssetEvent
	}

	td := a.newTD(r, "Action & Audit Logs", "admin")
	td.Data = AuditLogData{
		LoginAudit:  loginEntries,
		AssetEvents: assetEvents,
	}
	a.render(w, r, http.StatusOK, "admin_audit", td)
}

// ─── Photos ───────────────────────────────────────────────────────────────────

func (a *App) HandleGetPhoto(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	photo, err := a.Store.GetPhoto(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, a.PhotosDir+"/"+photo.StoragePath)
}

// ─── QR Code ─────────────────────────────────────────────────────────────────

func (a *App) HandleGetQR(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	asset, err := a.Store.GetAssetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	content := a.BaseURL + "/assets/" + strconv.FormatInt(id, 10)
	if asset.QRCodeValue != "" {
		content = asset.QRCodeValue
	}

	qrPNG, err := auth.GenerateQRPNG(content, 300)
	if err != nil {
		http.Error(w, "qr error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Write(qrPNG)
}

func (a *App) HandleGetPrintLabel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	asset, err := a.Store.GetAssetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	td := a.newTD(r, "Label: "+asset.SerialNumber, "")
	td.Data = asset
	a.render(w, r, http.StatusOK, "print_label", td)
}
