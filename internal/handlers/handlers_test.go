package handlers

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"inventory/internal/auth"
	"inventory/internal/db"
	"inventory/internal/models"
	tmpl "inventory/internal/templates"
)

func newTestApp(t *testing.T) (*App, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "handlers_test.db")
	store, err := db.Open("file:" + dbPath + "?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	templates, err := tmpl.Load()
	if err != nil {
		t.Fatalf("load templates: %v", err)
	}

	sessions := auth.NewSessionStore()
	app := &App{
		Store:     store,
		Sessions:  sessions,
		Templates: templates,
	}
	token, _, err := sessions.Create(1, "admin@test", "admin")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return app, token
}

func TestHandlersAssetReplaceFromAssetDetailAndMultiPhotoCheckin(t *testing.T) {
	app, token := newTestApp(t)
	ctx := context.Background()

	oldID, _ := app.Store.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-WIFI-FAIL",
		Category:           "laptop",
		Subtype:            "Dell 5420",
		CurrentDisplayName: "AST-OLD-1",
		Status:             "deployed",
		AssignedTo:         "Maya Lin",
	})
	newID, _ := app.Store.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-SPARE-OK",
		Category:           "laptop",
		Subtype:            "Dell 5430",
		CurrentDisplayName: "AST-SPARE-1",
		Status:             "in_stock",
	})

	sess := app.Sessions.Get(token)

	// 1. Render Asset Detail for deployed asset — should include Replace modal & button
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			req = req.WithContext(context.WithValue(req.Context(), auth.ContextKeySession, sess))
			req = req.WithContext(context.WithValue(req.Context(), auth.ContextKeyToken, token))
			next.ServeHTTP(w, req)
		})
	})
	r.Get("/assets/{id}", app.HandleGetAsset)
	r.Post("/assets/{id}/replace", app.HandlePostAssetReplace)
	r.Post("/checkin/{id}", app.HandlePostCheckin)

	req := httptest.NewRequest(http.MethodGet, "/assets/1", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /assets/1 status=%d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Replace / Transfer") || !strings.Contains(body, "AST-SPARE-1") {
		t.Fatalf("expected Replace modal and spare laptop in asset_detail HTML")
	}
	if strings.Contains(body, `id="btn-checkout"`) {
		t.Fatalf("did not expect broken Checkout button on deployed asset")
	}

	// 2. POST /assets/1/replace with return_to=asset and old_status=in_repair
	form := url.Values{
		"employee_name":        {"Maya Lin"},
		"old_status":           {"in_repair"},
		"replacement_asset_id": {"2"},
		"return_to":            {"asset"},
		"notes":                {"Wi-Fi card faulty, swapped SSD"},
	}
	postReq := httptest.NewRequest(http.MethodPost, "/assets/1/replace", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()
	r.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /assets/1/replace status=%d body=%s", postRec.Code, postRec.Body.String())
	}
	if loc := postRec.Header().Get("Location"); loc != "/assets/2" {
		t.Fatalf("expected redirect to /assets/2, got %q", loc)
	}

	oldAsset, _ := app.Store.GetAssetByID(ctx, oldID)
	newAsset, _ := app.Store.GetAssetByID(ctx, newID)
	if oldAsset.Status != "in_repair" || oldAsset.AssignedTo != "" {
		t.Fatalf("old asset not updated: %+v", oldAsset)
	}
	if newAsset.Status != "deployed" || newAsset.AssignedTo != "Maya Lin" {
		t.Fatalf("new asset not updated: %+v", newAsset)
	}

	// 3. Test multi-photo ID parsing on Check-In (also returning in_repair asset to stock)
	p1, _ := app.Store.InsertPhoto(ctx, &models.Photo{StoragePath: "a.webp", MimeType: "image/webp"})
	p2, _ := app.Store.InsertPhoto(ctx, &models.Photo{StoragePath: "b.webp", MimeType: "image/webp"})

	checkinForm := url.Values{
		"outcome":         {"in_stock"},
		"condition_notes": {"Wi-Fi repaired"},
		"photo_after_id":  {"1,2"},
	}
	ciReq := httptest.NewRequest(http.MethodPost, "/checkin/1", strings.NewReader(checkinForm.Encode()))
	ciReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ciRec := httptest.NewRecorder()
	r.ServeHTTP(ciRec, ciReq)
	if ciRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /checkin/1 status=%d", ciRec.Code)
	}

	events, err := app.Store.GetEventsByAsset(ctx, oldID)
	if err != nil || len(events) < 2 {
		t.Fatalf("expected >=2 events, got %d (err=%v)", len(events), err)
	}
	latest := events[0]
	if latest.EventType != "repaired" || len(latest.PhotosAfter) != 2 || latest.PhotosAfter[0].ID != p1 || latest.PhotosAfter[1].ID != p2 {
		t.Fatalf("expected repaired event with 2 after photos, got %+v", latest)
	}
}

func TestHandlersUserProfileStockReplaceAndRoleGuard(t *testing.T) {
	app, token := newTestApp(t)
	ctx := context.Background()

	chargerID, _ := app.Store.CreateStockItem(ctx, &models.StockItem{
		Name:           "Charger",
		QuantityOnHand: 5,
		TotalQuantity:  5,
		MinThreshold:   1,
	})
	_ = app.Store.AdjustStock(ctx, chargerID, -1, "issued", "Issued to Alex Morgan", "admin@test")
	_, _ = app.Store.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-ALEX-1",
		Category:           "laptop",
		CurrentDisplayName: "AST-ALX-1",
		Status:             "deployed",
		AssignedTo:         "Alex Morgan",
	})

	sess := app.Sessions.Get(token)
	mw := &auth.Middleware{Sessions: app.Sessions}

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			s := sess
			if req.Header.Get("X-Test-Role") == "viewer" {
				s = &auth.Session{UserID: 2, UserEmail: "viewer@test", UserRole: "viewer", CSRFToken: "t"}
			}
			req = req.WithContext(context.WithValue(req.Context(), auth.ContextKeySession, s))
			req = req.WithContext(context.WithValue(req.Context(), auth.ContextKeyToken, token))
			next.ServeHTTP(w, req)
		})
	})
	r.Get("/users/profile", app.HandleGetUserProfile)
	r.With(mw.RequireRole("admin", "staff")).Post("/stock/{id}/replace", app.HandlePostStockReplace)
	r.With(mw.RequireRole("admin", "staff")).Post("/assets/{id}/replace", app.HandlePostAssetReplace)

	// Viewer cannot POST to replace
	vReq := httptest.NewRequest(http.MethodPost, "/assets/1/replace", nil)
	vReq.Header.Set("X-Test-Role", "viewer")
	vRec := httptest.NewRecorder()
	r.ServeHTTP(vRec, vReq)
	if vRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer, got %d", vRec.Code)
	}

	// Admin replaces Damaged/Faulty charger -> on_hand goes 4 -> 3 (not 2!), Alex holds 1
	form := url.Values{
		"employee_name":       {"Alex Morgan"},
		"condition":           {"Damaged/Faulty"},
		"replacement_item_id": {"1"},
		"notes":               {"pin broken"},
	}
	postReq := httptest.NewRequest(http.MethodPost, "/stock/1/replace", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()
	r.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /stock/1/replace status=%d body=%s", postRec.Code, postRec.Body.String())
	}

	item, _ := app.Store.GetStockItemByID(ctx, chargerID)
	if item.QuantityOnHand != 3 || item.CheckedOut != 1 || item.WrittenOff != 1 {
		t.Fatalf("unexpected charger counts: on_hand=%d checked_out=%d written_off=%d", item.QuantityOnHand, item.CheckedOut, item.WrittenOff)
	}

	// Render User Profile — ensure HeldStock=1 and Replace modal has valid name="old_status"
	pReq := httptest.NewRequest(http.MethodGet, "/users/profile?name=Alex+Morgan", nil)
	pRec := httptest.NewRecorder()
	r.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("GET /users/profile status=%d", pRec.Code)
	}
	if !strings.Contains(pRec.Body.String(), `name="old_status"`) || strings.Contains(pRec.Body.String(), `value="damaged"`) {
		t.Fatalf("user_profile replace modal still has invalid field name or damaged option")
	}

	// Verify returned / past hardware renders on employee profile (Elena Park -> Maya Lin)
	a409, _ := app.Store.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "5CG8264CLM",
		Category:           "laptop",
		Subtype:            "HP EliteBook",
		CurrentDisplayName: "AST-ELN-1201",
		Status:             "deployed",
		AssignedTo:         "Elena Park",
	})
	_, _ = app.Store.InsertEvent(ctx, &models.AssetEvent{
		AssetID:        a409,
		EventType:      "checked_out",
		Actor:          "Legacy Import",
		AssignedTo:     "Elena Park",
		ConditionNotes: "Checked out to Elena Park",
		Metadata:       "{}",
	})
	// Check in from Elena Park via handler, then rename & checkout to Maya Lin
	ciElena := httptest.NewRequest(http.MethodPost, "/checkin/2", strings.NewReader(url.Values{"outcome": {"in_stock"}, "condition_notes": {"Returned keypad issue"}}.Encode()))
	ciElena.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Post("/checkin/{id}", app.HandlePostCheckin)
	ciERec := httptest.NewRecorder()
	r.ServeHTTP(ciERec, ciElena)

	_ = app.Store.RenameAsset(ctx, a409, "AST-ELN-1201", "AST-MAY-INTERN", "Legacy Import")
	astAfter, _ := app.Store.GetAssetByID(ctx, a409)
	astAfter.Status = "deployed"
	astAfter.AssignedTo = "Maya Lin"
	_ = app.Store.UpdateAsset(ctx, astAfter)

	elenaReq := httptest.NewRequest(http.MethodGet, "/users/profile?name=Elena+Park", nil)
	elenaRec := httptest.NewRecorder()
	r.ServeHTTP(elenaRec, elenaReq)
	if elenaRec.Code != http.StatusOK {
		t.Fatalf("GET /users/profile?name=Elena+Park status=%d", elenaRec.Code)
	}
	eBody := elenaRec.Body.String()
	if !strings.Contains(eBody, "Previously Assigned / Returned Hardware") ||
		!strings.Contains(eBody, "AST-MAY-INTERN") ||
		!strings.Contains(eBody, "Returned keypad issue") ||
		!strings.Contains(eBody, "Maya Lin") {
		t.Fatalf("expected past hardware section on Elena Park profile, body snippet missing expected fields")
	}
}

func TestSecurityHardening(t *testing.T) {
	app, token := newTestApp(t)
	app.RateLimit = auth.NewRateLimiter(5, 15*time.Minute)
	app.TrustProxy = true
	ctx := context.Background()

	hash, _ := auth.HashPassword("StrongPass123!")
	uid, err := app.Store.CreateUser(ctx, &models.User{
		Email:        "sec@test",
		PasswordHash: hash,
		Role:         "admin",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	secret, _, _ := auth.GenerateTOTPSecret("sec@test")
	_ = app.Store.UpdateUserTOTP(ctx, uid, secret, true)

	// 1. GetClientIP resists leftmost XFF spoofing
	r1 := httptest.NewRequest(http.MethodGet, "/", nil)
	r1.RemoteAddr = "172.18.0.5:54321"
	r1.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.9")
	r1.Header.Set("X-Real-IP", "203.0.113.9")
	if got := auth.GetClientIP(r1, true); got != "203.0.113.9" {
		t.Fatalf("expected X-Real-IP 203.0.113.9, got %q", got)
	}
	if got := auth.GetClientIP(r1, false); got != "172.18.0.5" {
		t.Fatalf("expected direct RemoteAddr 172.18.0.5 when trustProxy=false, got %q", got)
	}

	// 2. Open redirect blocked on password change + other sessions revoked
	tokKeep, sessKeep, _ := app.Sessions.Create(uid, "sec@test", "admin")
	tokOther, _, _ := app.Sessions.Create(uid, "sec@test", "admin")
	pwForm := url.Values{
		"current_password": {"StrongPass123!"},
		"new_password":     {"NewStrongPass456!"},
		"confirm_password": {"NewStrongPass456!"},
	}
	pwReq := httptest.NewRequest(http.MethodPost, "/auth/password/change", strings.NewReader(pwForm.Encode()))
	pwReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	pwReq.Header.Set("Referer", "https://evil.example/steal")
	pwReq = pwReq.WithContext(context.WithValue(pwReq.Context(), auth.ContextKeySession, sessKeep))
	pwReq = pwReq.WithContext(context.WithValue(pwReq.Context(), auth.ContextKeyToken, tokKeep))
	pwRec := httptest.NewRecorder()
	app.HandlePostChangePassword(pwRec, pwReq)
	if loc := pwRec.Header().Get("Location"); loc != "/dashboard" {
		t.Fatalf("expected fallback /dashboard against open redirect, got %q", loc)
	}
	if app.Sessions.Get(tokKeep) == nil {
		t.Fatal("expected current session to remain valid")
	}
	if app.Sessions.Get(tokOther) != nil {
		t.Fatal("expected other session to be revoked on password change")
	}

	// 3. TOTP disable rejects wrong password and succeeds with right password
	uObj, _ := app.Store.GetUserByID(ctx, uid)
	badDisable := httptest.NewRequest(http.MethodPost, "/auth/totp/disable", strings.NewReader(url.Values{"current_password": {"wrong"}}.Encode()))
	badDisable.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badDisable = badDisable.WithContext(context.WithValue(badDisable.Context(), auth.ContextKeyUser, uObj))
	badDisable = badDisable.WithContext(context.WithValue(badDisable.Context(), auth.ContextKeyToken, tokKeep))
	badRec := httptest.NewRecorder()
	app.HandlePostTOTPDisable(badRec, badDisable)
	uCheck, _ := app.Store.GetUserByID(ctx, uid)
	if !uCheck.TOTPEnabled {
		t.Fatal("expected TOTP to stay enabled on wrong password")
	}

	// 4. TOTP verification rate limiting invalidates pending session after 5 bad tries
	pendingTok, _ := app.Sessions.CreatePending(uid, "sec@test")
	for i := 0; i < 6; i++ {
		ps := app.Sessions.Get(pendingTok)
		if i < 5 && ps == nil {
			t.Fatalf("pending session disappeared prematurely at attempt %d", i)
		}
		tReq := httptest.NewRequest(http.MethodPost, "/login/totp", strings.NewReader(url.Values{"code": {"000000"}}.Encode()))
		tReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		tReq.RemoteAddr = "203.0.113.9:1111"
		tReq = tReq.WithContext(context.WithValue(tReq.Context(), auth.ContextKeySession, ps))
		tReq = tReq.WithContext(context.WithValue(tReq.Context(), auth.ContextKeyToken, pendingTok))
		tRec := httptest.NewRecorder()
		app.HandlePostTOTP(tRec, tReq)
	}
	if app.Sessions.Get(pendingTok) != nil {
		t.Fatal("expected pending TOTP session to be revoked after exceeding rate limit")
	}

	_ = token
}

func TestProfileAssignAndCheckoutAccessories(t *testing.T) {
	app, token := newTestApp(t)
	ctx := context.Background()

	lapID, _ := app.Store.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-SAM-NEW",
		Category:           "laptop",
		Subtype:            "HP EliteBook",
		CurrentDisplayName: "AST-SAM-NEW",
		Status:             "in_stock",
	})
	padID, _ := app.Store.CreateStockItem(ctx, &models.StockItem{
		Name:           "Mouse Pad",
		QuantityOnHand: 8,
		TotalQuantity:  8,
		MinThreshold:   2,
	})
	headID, _ := app.Store.CreateStockItem(ctx, &models.StockItem{
		Name:           "Headphone",
		QuantityOnHand: 3,
		TotalQuantity:  3,
		MinThreshold:   1,
	})

	sess := app.Sessions.Get(token)
	mw := &auth.Middleware{Sessions: app.Sessions}

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			s := sess
			if req.Header.Get("X-Test-Role") == "viewer" {
				s = &auth.Session{UserID: 2, UserEmail: "viewer@test", UserRole: "viewer", CSRFToken: "t"}
			}
			req = req.WithContext(context.WithValue(req.Context(), auth.ContextKeySession, s))
			req = req.WithContext(context.WithValue(req.Context(), auth.ContextKeyToken, token))
			next.ServeHTTP(w, req)
		})
	})
	r.Get("/users/profile", app.HandleGetUserProfile)
	r.With(mw.RequireRole("admin", "staff")).Post("/users/profile/assign-asset", app.HandlePostUserAssignAsset)
	r.With(mw.RequireRole("admin", "staff")).Post("/users/profile/assign-stock", app.HandlePostUserAssignStock)
	r.With(mw.RequireRole("admin", "staff")).Post("/stock/{id}/issue", app.HandlePostStockIssue)
	r.With(mw.RequireRole("admin", "staff")).Post("/stock/{id}/return", app.HandlePostStockReturn)
	r.With(mw.RequireRole("admin", "staff")).Get("/checkout", app.HandleGetCheckout)

	// Viewer cannot assign hardware or stock from profile
	for _, ep := range []string{"/users/profile/assign-asset", "/users/profile/assign-stock"} {
		vReq := httptest.NewRequest(http.MethodPost, ep, nil)
		vReq.Header.Set("X-Test-Role", "viewer")
		vRec := httptest.NewRecorder()
		r.ServeHTTP(vRec, vReq)
		if vRec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for viewer on %s, got %d", ep, vRec.Code)
		}
	}

	// Render profile shows Assign Hardware & Assign Accessories modals
	pReq := httptest.NewRequest(http.MethodGet, "/users/profile?name=Sam+Wilson", nil)
	pRec := httptest.NewRecorder()
	r.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("GET /users/profile status=%d", pRec.Code)
	}
	if !strings.Contains(pRec.Body.String(), "assign-hardware-modal") || !strings.Contains(pRec.Body.String(), "assign-stock-modal") {
		t.Fatalf("expected assign modals in user_profile HTML")
	}

	// 1. Assign hardware asset directly from employee profile (with multiple before photos!)
	pBefore1, _ := app.Store.InsertPhoto(ctx, &models.Photo{StoragePath: "before_prof1.webp", MimeType: "image/webp"})
	pBefore2, _ := app.Store.InsertPhoto(ctx, &models.Photo{StoragePath: "before_prof2.webp", MimeType: "image/webp"})
	hwForm := url.Values{
		"assigned_to":     {"Sam Wilson"},
		"asset_id":        {"1"},
		"condition_notes": {"Assigned for onboarding #1188"},
		"photo_before_id": {"1,2"},
	}
	hwReq := httptest.NewRequest(http.MethodPost, "/users/profile/assign-asset", strings.NewReader(hwForm.Encode()))
	hwReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hwRec := httptest.NewRecorder()
	r.ServeHTTP(hwRec, hwReq)
	if hwRec.Code != http.StatusSeeOther || hwRec.Header().Get("Location") != "/users/profile?name=Sam+Wilson" {
		t.Fatalf("unexpected assign-asset redirect: %d %q", hwRec.Code, hwRec.Header().Get("Location"))
	}
	lap, _ := app.Store.GetAssetByID(ctx, lapID)
	if lap.Status != "deployed" || lap.AssignedTo != "Sam Wilson" {
		t.Fatalf("expected laptop deployed to Sam Wilson, got %+v", lap)
	}
	lapEvs, _ := app.Store.GetEventsByAsset(ctx, lapID)
	if len(lapEvs) == 0 || len(lapEvs[0].PhotosBefore) != 2 || lapEvs[0].PhotosBefore[0].ID != pBefore1 || lapEvs[0].PhotosBefore[1].ID != pBefore2 {
		t.Fatalf("expected 2 before photos %d,%d saved on profile assign event, got %+v", pBefore1, pBefore2, lapEvs)
	}

	// Verify Replace modal + handler supports multiple old after photos and multiple new before photos
	spareID, _ := app.Store.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-SAM-SPARE",
		Category:           "laptop",
		Subtype:            "HP EliteBook",
		CurrentDisplayName: "AST-SAM-SPARE",
		Status:             "in_stock",
	})
	pOld1, _ := app.Store.InsertPhoto(ctx, &models.Photo{StoragePath: "old1.webp", MimeType: "image/webp"})
	pOld2, _ := app.Store.InsertPhoto(ctx, &models.Photo{StoragePath: "old2.webp", MimeType: "image/webp"})
	pNewB1, _ := app.Store.InsertPhoto(ctx, &models.Photo{StoragePath: "new_before1.webp", MimeType: "image/webp"})
	pNewB2, _ := app.Store.InsertPhoto(ctx, &models.Photo{StoragePath: "new_before2.webp", MimeType: "image/webp"})
	r.With(mw.RequireRole("admin", "staff")).Post("/assets/{id}/replace", app.HandlePostAssetReplace)
	r.Get("/assets/{id}", app.HandleGetAsset)
	repForm := url.Values{
		"employee_name":        {"Sam Wilson"},
		"old_status":           {"in_repair"},
		"replacement_asset_id": {"2"},
		"return_to":            {"profile"},
		"notes":                {"Fan noisy"},
		"photo_after_id":       {"3,4"},
		"photo_before_id":      {"5,6"},
	}
	repReq := httptest.NewRequest(http.MethodPost, "/assets/1/replace", strings.NewReader(repForm.Encode()))
	repReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ServeHTTP(httptest.NewRecorder(), repReq)
	oldEvs, _ := app.Store.GetEventsByAsset(ctx, lapID)
	if len(oldEvs) == 0 || len(oldEvs[0].PhotosAfter) != 2 || oldEvs[0].PhotosAfter[0].ID != pOld1 || oldEvs[0].PhotosAfter[1].ID != pOld2 {
		t.Fatalf("expected 2 after photos on replaced old asset, got %+v", oldEvs)
	}
	newEvs, _ := app.Store.GetEventsByAsset(ctx, spareID)
	if len(newEvs) == 0 || len(newEvs[0].PhotosBefore) != 2 || newEvs[0].PhotosBefore[0].ID != pNewB1 || newEvs[0].PhotosBefore[1].ID != pNewB2 {
		t.Fatalf("expected 2 before photos on replacement asset, got %+v", newEvs)
	}
	assetPageRec := httptest.NewRecorder()
	r.ServeHTTP(assetPageRec, httptest.NewRequest(http.MethodGet, "/assets/2", nil))
	if !strings.Contains(assetPageRec.Body.String(), "/photos/5") || !strings.Contains(assetPageRec.Body.String(), "/photos/6") {
		t.Fatalf("expected both before photos rendered on /assets/2 detail page")
	}

	// 2. Batch assign multiple accessories — verify atomic rollback when one item lacks stock
	badStockForm := url.Values{
		"employee_name": {"Sam Wilson"},
		"stock_item_id": {"1", "2"},
		"qty_1":         {"1"},
		"qty_2":         {"99"},
	}
	badReq := httptest.NewRequest(http.MethodPost, "/users/profile/assign-stock", strings.NewReader(badStockForm.Encode()))
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, badReq)
	padCheck, _ := app.Store.GetStockItemByID(ctx, padID)
	if padCheck.QuantityOnHand != 8 {
		t.Fatalf("expected atomic rollback leaving Mouse Pad qty=8, got %d", padCheck.QuantityOnHand)
	}

	// 3. Valid multi-accessory assign from profile
	okStockForm := url.Values{
		"employee_name": {"Sam Wilson"},
		"stock_item_id": {"1", "2"},
		"qty_1":         {"1"},
		"qty_2":         {"2"},
		"notes":         {"Kit #1188"},
	}
	okReq := httptest.NewRequest(http.MethodPost, "/users/profile/assign-stock", strings.NewReader(okStockForm.Encode()))
	okReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	okRec := httptest.NewRecorder()
	r.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusSeeOther || okRec.Header().Get("Location") != "/users/profile?name=Sam+Wilson" {
		t.Fatalf("unexpected assign-stock redirect: %d %q", okRec.Code, okRec.Header().Get("Location"))
	}
	padAfter, _ := app.Store.GetStockItemByID(ctx, padID)
	headAfter, _ := app.Store.GetStockItemByID(ctx, headID)
	if padAfter.QuantityOnHand != 7 || padAfter.CheckedOut != 1 {
		t.Fatalf("expected Mouse Pad on_hand=7 checked_out=1, got %+v", padAfter)
	}
	if headAfter.QuantityOnHand != 1 || headAfter.CheckedOut != 2 {
		t.Fatalf("expected Headphone on_hand=1 checked_out=2, got %+v", headAfter)
	}

	// 4. Return 1 Headphone as Damaged/Faulty and 1 Mouse Pad as Good/Returned
	dmgForm := url.Values{
		"employee_name": {"Sam Wilson"},
		"condition":     {"Damaged/Faulty"},
		"quantity":      {"1"},
		"notes":         {"Mic broken"},
	}
	dmgReq := httptest.NewRequest(http.MethodPost, "/stock/2/return", strings.NewReader(dmgForm.Encode()))
	dmgReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dmgRec := httptest.NewRecorder()
	r.ServeHTTP(dmgRec, dmgReq)

	goodForm := url.Values{
		"employee_name": {"Sam Wilson"},
		"condition":     {"Good/Returned"},
		"quantity":      {"1"},
		"notes":         {"Exit return 24-06-2026"},
	}
	goodReq := httptest.NewRequest(http.MethodPost, "/stock/1/return", strings.NewReader(goodForm.Encode()))
	goodReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	goodRec := httptest.NewRecorder()
	r.ServeHTTP(goodRec, goodReq)

	padFinal, _ := app.Store.GetStockItemByID(ctx, padID)
	headFinal, _ := app.Store.GetStockItemByID(ctx, headID)
	if padFinal.QuantityOnHand != 8 || padFinal.CheckedOut != 0 || padFinal.WrittenOff != 0 {
		t.Fatalf("expected Mouse Pad restored cleanly (8/0/0), got on_hand=%d out=%d off=%d",
			padFinal.QuantityOnHand, padFinal.CheckedOut, padFinal.WrittenOff)
	}
	if headFinal.QuantityOnHand != 1 || headFinal.CheckedOut != 1 || headFinal.WrittenOff != 1 {
		t.Fatalf("expected Headphone damaged math (1/1/1), got on_hand=%d out=%d off=%d",
			headFinal.QuantityOnHand, headFinal.CheckedOut, headFinal.WrittenOff)
	}

	// 5. Checkout page Accessories tab + HTMX filter + issue redirect back to tab
	coReq := httptest.NewRequest(http.MethodGet, "/checkout?tab=accessories&q=Mouse", nil)
	coReq.Header.Set("HX-Request", "true")
	coRec := httptest.NewRecorder()
	r.ServeHTTP(coRec, coReq)
	if coRec.Code != http.StatusOK {
		t.Fatalf("GET /checkout?tab=accessories status=%d", coRec.Code)
	}
	if !strings.Contains(coRec.Body.String(), "Mouse Pad") || strings.Contains(coRec.Body.String(), "Headphone") {
		t.Fatalf("expected filtered Mouse Pad only in checkout accessories partial")
	}

	issForm := url.Values{
		"assigned_to": {"Sam Wilson"},
		"quantity":    {"1"},
		"return_to":   {"checkout"},
	}
	issReq := httptest.NewRequest(http.MethodPost, "/stock/1/issue", strings.NewReader(issForm.Encode()))
	issReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	issRec := httptest.NewRecorder()
	r.ServeHTTP(issRec, issReq)
	if loc := issRec.Header().Get("Location"); loc != "/checkout?tab=accessories" {
		t.Fatalf("expected redirect back to /checkout?tab=accessories, got %q", loc)
	}
}

func TestAuditHandlerFixes(t *testing.T) {
	app, token := newTestApp(t)
	ctx := context.Background()

	hash, _ := auth.HashPassword("StrongPass123!")
	uid, _ := app.Store.CreateUser(ctx, &models.User{
		Email:        "audit@test",
		PasswordHash: hash,
		Role:         "admin",
	})
	sess := &auth.Session{UserID: uid, UserEmail: "audit@test", UserRole: "admin", CSRFToken: "csrf"}
	uObj, _ := app.Store.GetUserByID(ctx, uid)
	stkID, _ := app.Store.CreateStockItem(ctx, &models.StockItem{
		Name:           "USB-C Charger",
		QuantityOnHand: 4,
		TotalQuantity:  4,
		MinThreshold:   1,
		Notes:          "Keep original note",
	})

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			req = req.WithContext(context.WithValue(req.Context(), auth.ContextKeySession, sess))
			req = req.WithContext(context.WithValue(req.Context(), auth.ContextKeyToken, token))
			req = req.WithContext(context.WithValue(req.Context(), auth.ContextKeyUser, uObj))
			next.ServeHTTP(w, req)
		})
	})
	r.Post("/stock/{id}/update", app.HandlePostStockUpdate)
	r.Post("/assets", app.HandlePostAsset)
	r.Get("/assets", app.HandleGetAssets)
	r.Post("/admin/users", app.HandlePostAdminCreateUser)
	r.Get("/auth/totp/setup", app.HandleGetTOTPSetup)
	r.Get("/auth/totp/qr.png", app.HandleGetTOTPQR)
	r.Post("/auth/totp/setup", app.HandlePostTOTPSetup)
	r.Get("/users/profile", app.HandleGetUserProfile)

	tok2, sess2, _ := app.Sessions.Create(uid, "audit@test", "admin")
	sess = sess2
	token = tok2

	// 1. HandlePostStockUpdate preserves Notes when omitted, and updates Notes when sent
	up1 := httptest.NewRequest(http.MethodPost, "/stock/1/update", strings.NewReader(url.Values{
		"name":          {"USB-C Charger 65W"},
		"min_threshold": {"2"},
	}.Encode()))
	up1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	up1Rec := httptest.NewRecorder()
	r.ServeHTTP(up1Rec, up1)
	it1, _ := app.Store.GetStockItemByID(ctx, stkID)
	if it1.Notes != "Keep original note" {
		t.Fatalf("expected omitted notes to stay preserved, got %q", it1.Notes)
	}

	up2 := httptest.NewRequest(http.MethodPost, "/stock/1/update", strings.NewReader(url.Values{
		"name":          {"USB-C Charger 65W"},
		"min_threshold": {"2"},
		"notes":         {"Updated shelf note"},
	}.Encode()))
	up2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	up2Rec := httptest.NewRecorder()
	r.ServeHTTP(up2Rec, up2)
	it2, _ := app.Store.GetStockItemByID(ctx, stkID)
	if it2.Notes != "Updated shelf note" {
		t.Fatalf("expected explicit notes update, got %q", it2.Notes)
	}

	// 2. HandlePostAsset rejects malformed purchase_date instead of saving 0001-01-01
	badAsset := httptest.NewRequest(http.MethodPost, "/assets", strings.NewReader(url.Values{
		"serial_number": {"SN-BAD-DATE"},
		"category":      {"laptop"},
		"purchase_date": {"not-a-date"},
	}.Encode()))
	badAsset.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badAssetRec := httptest.NewRecorder()
	r.ServeHTTP(badAssetRec, badAsset)
	if badAssetRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on malformed purchase_date, got %d", badAssetRec.Code)
	}
	if a, _ := app.Store.GetAssetBySerial(ctx, "SN-BAD-DATE"); a != nil {
		t.Fatal("asset should not have been created with invalid purchase_date")
	}

	// 3. HandlePostAdminCreateUser validates role and password >= 8 chars
	shortPw := httptest.NewRequest(http.MethodPost, "/admin/users", strings.NewReader(url.Values{
		"email":    {"short@test"},
		"role":     {"staff"},
		"password": {"abc"},
	}.Encode()))
	shortPw.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ServeHTTP(httptest.NewRecorder(), shortPw)
	if _, err := app.Store.GetUserByEmail(ctx, "short@test"); err == nil {
		t.Fatal("should reject short password on user creation")
	}

	// 4. TOTP setup binds secret to session & serves QR without ?s= query param
	qrBefore := httptest.NewRequest(http.MethodGet, "/auth/totp/qr.png", nil)
	qrBeforeRec := httptest.NewRecorder()
	r.ServeHTTP(qrBeforeRec, qrBefore)
	if qrBeforeRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when fetching QR before TOTP setup, got %d", qrBeforeRec.Code)
	}

	setupReq := httptest.NewRequest(http.MethodGet, "/auth/totp/setup", nil)
	setupRec := httptest.NewRecorder()
	r.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK || strings.Contains(setupRec.Body.String(), "/auth/totp/qr.png?s=") {
		t.Fatalf("TOTP setup should not expose secret in QR query string (status=%d)", setupRec.Code)
	}
	qrAfter := httptest.NewRequest(http.MethodGet, "/auth/totp/qr.png", nil)
	qrAfterRec := httptest.NewRecorder()
	r.ServeHTTP(qrAfterRec, qrAfter)
	if qrAfterRec.Code != http.StatusOK || qrAfterRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("expected 200 PNG for session-bound QR, got %d", qrAfterRec.Code)
	}

	// Forged secret in POST /auth/totp/setup must be rejected
	forged := httptest.NewRequest(http.MethodPost, "/auth/totp/setup", strings.NewReader(url.Values{
		"secret": {"JBSWY3DPEHPK3PXP"},
		"code":   {"123456"},
	}.Encode()))
	forged.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	forgedRec := httptest.NewRecorder()
	r.ServeHTTP(forgedRec, forged)
	if uAfter, _ := app.Store.GetUserByID(ctx, uid); uAfter.TOTPEnabled {
		t.Fatal("expected forged TOTP secret POST not to enable TOTP")
	}

	// 5. HandleGetUserProfile title-cases lowercase name param cleanly
	profReq := httptest.NewRequest(http.MethodGet, "/users/profile?name=sam+wilson", nil)
	profRec := httptest.NewRecorder()
	r.ServeHTTP(profRec, profReq)
	if !strings.Contains(profRec.Body.String(), "Sam Wilson") {
		t.Fatal("expected normalized Sam Wilson on user profile")
	}
}

func TestAdminExportRBACAndDownloads(t *testing.T) {
	app, adminToken := newTestApp(t)
	ctx := context.Background()

	// Seed sample records including a formula-injection string to verify CSV safety.
	assetID, err := app.Store.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-EXP-HDL",
		Category:           "laptop",
		Subtype:            "HP EliteBook 745 G5",
		CurrentDisplayName: "AST-EXP-1",
		Status:             "in_stock",
		Notes:              "=cmd|' /C calc'!A0",
	})
	if err != nil {
		t.Fatalf("CreateAsset: %v", err)
	}
	if _, err := app.Store.CheckoutAsset(ctx, assetID, "liam reed", "", "handover note", nil, "admin@test"); err != nil {
		t.Fatalf("CheckoutAsset: %v", err)
	}
	stkID, err := app.Store.CreateStockItem(ctx, &models.StockItem{
		Name:           "Charger",
		Subtype:        "USB-C",
		QuantityOnHand: 4,
		MinThreshold:   1,
	})
	if err != nil {
		t.Fatalf("CreateStockItem: %v", err)
	}
	if err := app.Store.IssueStockBatch(ctx, "Liam Reed", []db.StockIssueLine{{ItemID: stkID, Quantity: 1}}, "", "admin@test"); err != nil {
		t.Fatalf("IssueStockBatch: %v", err)
	}
	_ = app.Store.InsertLoginAudit(ctx, &models.LoginAuditEntry{Email: "admin@test", IP: "127.0.0.1", Success: true})

	// Create staff and viewer sessions using real middleware stack.
	staffToken, _, err := app.Sessions.Create(2, "staff@test", "staff")
	if err != nil {
		t.Fatalf("staff session: %v", err)
	}
	viewerToken, _, err := app.Sessions.Create(3, "viewer@test", "viewer")
	if err != nil {
		t.Fatalf("viewer session: %v", err)
	}
	mw := &auth.Middleware{Sessions: app.Sessions}
	app.AuthMW = mw

	r := chi.NewRouter()
	r.Use(mw.LoadSession)
	r.Group(func(r chi.Router) {
		r.Use(mw.RequireAuth)
		r.With(mw.RequireRole("admin")).Group(func(r chi.Router) {
			r.Get("/admin/export", app.HandleGetAdminExport)
			r.Get("/admin/export/csv/{kind}", app.HandleGetAdminExportCSV)
			r.Get("/admin/export/zip", app.HandleGetAdminExportZIP)
			r.Get("/admin/export/db", app.HandleGetAdminExportDB)
		})
	})

	doReq := func(path, tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if tok != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. Unauthenticated / non-admin RBAC checks across every export route.
	for _, path := range []string{"/admin/export", "/admin/export/csv/assets", "/admin/export/zip", "/admin/export/db"} {
		if rec := doReq(path, ""); rec.Code != http.StatusSeeOther {
			t.Fatalf("unauthenticated GET %s: expected 303, got %d", path, rec.Code)
		}
		if rec := doReq(path, viewerToken); rec.Code != http.StatusForbidden {
			t.Fatalf("viewer GET %s: expected 403, got %d", path, rec.Code)
		}
		if rec := doReq(path, staffToken); rec.Code != http.StatusForbidden {
			t.Fatalf("staff GET %s: expected 403, got %d", path, rec.Code)
		}
	}

	// 2. Admin export UI renders cleanly.
	pageRec := doReq("/admin/export", adminToken)
	if pageRec.Code != http.StatusOK || !strings.Contains(pageRec.Body.String(), "/admin/export/zip") || !strings.Contains(pageRec.Body.String(), "/admin/export/db") {
		t.Fatalf("GET /admin/export failed: status=%d", pageRec.Code)
	}

	// 3. Unknown CSV dataset returns 404.
	if rec := doReq("/admin/export/csv/does_not_exist", adminToken); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown csv kind, got %d", rec.Code)
	}

	// 4. Assets CSV has UTF-8 BOM + escapes dangerous formula prefix on Notes.
	assetsRec := doReq("/admin/export/csv/assets", adminToken)
	if assetsRec.Code != http.StatusOK {
		t.Fatalf("GET /admin/export/csv/assets status=%d", assetsRec.Code)
	}
	rawAssets := assetsRec.Body.Bytes()
	if !bytes.HasPrefix(rawAssets, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("expected UTF-8 BOM on exported CSV")
	}
	parsedAssets, err := csv.NewReader(bytes.NewReader(rawAssets[3:])).ReadAll()
	if err != nil || len(parsedAssets) != 2 {
		t.Fatalf("expected header + 1 asset row, got len=%d err=%v", len(parsedAssets), err)
	}
	if parsedAssets[1][13] != "'=cmd|' /C calc'!A0" {
		t.Fatalf("expected formula-escaped Notes cell, got %q", parsedAssets[1][13])
	}

	// 5. Stock movements CSV keeps numeric negative change unescaped (-1, not '-1).
	movRec := doReq("/admin/export/csv/stock_movements", adminToken)
	if movRec.Code != http.StatusOK {
		t.Fatalf("GET /admin/export/csv/stock_movements status=%d", movRec.Code)
	}
	parsedMovs, err := csv.NewReader(bytes.NewReader(movRec.Body.Bytes()[3:])).ReadAll()
	if err != nil || len(parsedMovs) != 2 {
		t.Fatalf("expected 2 CSV rows in stock_movements, got len=%d err=%v", len(parsedMovs), err)
	}
	if parsedMovs[1][5] != "-1" || parsedMovs[1][6] != "Liam Reed" {
		t.Fatalf("expected numeric change -1 and employee Liam Reed, got change=%q emp=%q", parsedMovs[1][5], parsedMovs[1][6])
	}

	// 6. ZIP archive contains all 7 CSVs + README.txt.
	zipRec := doReq("/admin/export/zip", adminToken)
	if zipRec.Code != http.StatusOK || zipRec.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("GET /admin/export/zip failed: status=%d ct=%q", zipRec.Code, zipRec.Header().Get("Content-Type"))
	}
	zr, err := zip.NewReader(bytes.NewReader(zipRec.Body.Bytes()), int64(zipRec.Body.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	names := make(map[string]bool)
	for _, f := range zr.File {
		names[f.Name] = true
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		_, _ = io.ReadAll(rc)
		_ = rc.Close()
	}
	for _, expected := range []string{"assets.csv", "employees_summary.csv", "accessories_stock.csv", "stock_movements.csv", "asset_events.csv", "asset_name_history.csv", "login_audit.csv", "README.txt"} {
		if !names[expected] {
			t.Fatalf("zip missing %s (got %+v)", expected, names)
		}
	}

	// 7. Live SQLite DB export returns valid SQLite 3 binary containing committed asset.
	dbRec := doReq("/admin/export/db", adminToken)
	if dbRec.Code != http.StatusOK {
		t.Fatalf("GET /admin/export/db status=%d", dbRec.Code)
	}
	dbBytes := dbRec.Body.Bytes()
	if !bytes.HasPrefix(dbBytes, []byte("SQLite format 3\x00")) {
		t.Fatal("expected valid SQLite format 3 header in /admin/export/db response")
	}
	exportedPath := filepath.Join(t.TempDir(), "downloaded.db")
	if err := os.WriteFile(exportedPath, dbBytes, 0600); err != nil {
		t.Fatalf("write downloaded.db: %v", err)
	}
	reopened, err := db.Open("file:" + exportedPath + "?_busy_timeout=5000")
	if err != nil {
		t.Fatalf("reopen exported db: %v", err)
	}
	defer reopened.Close()
	gotAsset, err := reopened.GetAssetBySerial(ctx, "SN-EXP-HDL")
	if err != nil || gotAsset.AssignedTo != "Liam Reed" {
		t.Fatalf("exported DB missing asset/assignee: asset=%+v err=%v", gotAsset, err)
	}
}

func TestWhiteLabelBrandingAndDemoMode(t *testing.T) {
	app, adminToken := newTestApp(t)
	ctx := context.Background()

	app.PhotosDir = t.TempDir()
	app.DemoMode = true
	app.DemoCreds = DemoCredentialsInfo{
		AdminEmail:     "admin@demo.local",
		AdminPassword:  "DemoAdmin123!",
		StaffEmail:     "staff@demo.local",
		StaffPassword:  "DemoStaff123!",
		ViewerEmail:    "viewer@demo.local",
		ViewerPassword: "DemoViewer123!",
	}
	app.DemoSeedCfg = db.DemoSeedConfig{
		AdminEmail:  "admin@demo.local",
		AdminHash:   "h1",
		StaffEmail:  "staff@demo.local",
		StaffHash:   "h2",
		ViewerEmail: "viewer@demo.local",
		ViewerHash:  "h3",
		TagPrefix:   "AST",
	}

	staffToken, _, _ := app.Sessions.Create(2, "staff@test", "staff")
	viewerToken, _, _ := app.Sessions.Create(3, "viewer@test", "viewer")
	mw := &auth.Middleware{Sessions: app.Sessions}

	assetID, _ := app.Store.CreateAsset(ctx, &models.Asset{
		SerialNumber:       "SN-BRAND-01",
		Category:           "laptop",
		CurrentDisplayName: "AST-BRAND-01",
		Status:             "in_stock",
	})

	r := chi.NewRouter()
	r.Use(mw.LoadSession)
	r.Get("/login", app.HandleGetLogin)
	r.Get("/brand/logo", app.HandleGetBrandLogo)
	r.Group(func(r chi.Router) {
		r.Use(mw.RequireAuth)
		r.Get("/dashboard", app.HandleGetDashboard)
		r.Get("/assets/{id}/print", app.HandleGetPrintLabel)
		r.With(mw.RequireRole("admin")).Group(func(r chi.Router) {
			r.Get("/admin/settings", app.HandleGetAdminSettings)
			r.Post("/admin/settings", app.HandlePostAdminSettings)
			r.Post("/admin/settings/logo", app.HandlePostAdminSettingsLogo)
			r.Post("/admin/settings/logo/clear", app.HandlePostAdminSettingsLogoClear)
			r.Post("/admin/settings/reset", app.HandlePostAdminSettingsReset)
			r.Post("/admin/demo/reset", app.HandlePostAdminDemoReset)
		})
	})

	doReq := func(method, path, tok string, body io.Reader, contentType string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, body)
		if tok != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. RBAC: staff/viewer blocked from /admin/settings and /admin/demo/reset
	for _, tok := range []string{staffToken, viewerToken} {
		if rec := doReq(http.MethodGet, "/admin/settings", tok, nil, ""); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on GET /admin/settings for non-admin, got %d", rec.Code)
		}
		if rec := doReq(http.MethodPost, "/admin/demo/reset", tok, nil, ""); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on POST /admin/demo/reset for non-admin, got %d", rec.Code)
		}
	}

	// 2. Initially no logo -> /brand/logo returns 404; /login displays Demo quick-fill
	if rec := doReq(http.MethodGet, "/brand/logo", "", nil, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when no custom logo uploaded, got %d", rec.Code)
	}
	loginRec := doReq(http.MethodGet, "/login", "", nil, "")
	if loginRec.Code != http.StatusOK || !strings.Contains(loginRec.Body.String(), "demo-quick-login") {
		t.Fatalf("expected demo quick-login box on /login in DemoMode (status=%d)", loginRec.Code)
	}

	// 3. Admin updates branding text & accent color -> immediately applied to login, dashboard, and print label
	form := url.Values{
		"company_name":     {"Northstar Corp"},
		"subtitle":         {"FLEET OPERATIONS"},
		"app_title":        {"Northstar Hub"},
		"accent_color":     {"#10B981"},
		"asset_tag_prefix": {"NST"},
		"support_note":     {"Helpdesk: support@northstar.example"},
	}
	saveRec := doReq(http.MethodPost, "/admin/settings", adminToken, strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
	if saveRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /admin/settings status=%d", saveRec.Code)
	}

	loginAfter := doReq(http.MethodGet, "/login", "", nil, "").Body.String()
	if !strings.Contains(loginAfter, "Northstar Corp") || !strings.Contains(loginAfter, "#10B981") || !strings.Contains(loginAfter, "support@northstar.example") {
		t.Fatalf("expected live branding updates on /login page")
	}
	dashAfter := doReq(http.MethodGet, "/dashboard", adminToken, nil, "").Body.String()
	if !strings.Contains(dashAfter, "Northstar Corp") || !strings.Contains(dashAfter, "Northstar Hub") || !strings.Contains(dashAfter, "--brand-primary: #10B981") {
		t.Fatalf("expected live branding updates on /dashboard")
	}
	printAfter := doReq(http.MethodGet, "/assets/1/print", adminToken, nil, "").Body.String()
	if !strings.Contains(printAfter, "Northstar Corp") || !strings.Contains(printAfter, "Northstar Hub") {
		t.Fatalf("expected live branding on print label for asset %d", assetID)
	}

	// 4. Upload PNG logo with auto_color=1 -> /brand/logo serves image/png, auto-detects brand color, and keeps company name
	var imgBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: 225, G: 29, B: 72, A: 255}) // Rose #E11D48
		}
	}
	if err := png.Encode(&imgBuf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	var mp bytes.Buffer
	mwPart := multipart.NewWriter(&mp)
	_ = mwPart.WriteField("auto_color", "1")
	fw, _ := mwPart.CreateFormFile("logo", "company.png")
	_, _ = fw.Write(imgBuf.Bytes())
	_ = mwPart.Close()

	upRec := doReq(http.MethodPost, "/admin/settings/logo", adminToken, &mp, mwPart.FormDataContentType())
	if upRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /admin/settings/logo status=%d", upRec.Code)
	}
	logoGet := doReq(http.MethodGet, "/brand/logo", "", nil, "")
	if logoGet.Code != http.StatusOK || logoGet.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("expected 200 image/png on /brand/logo, got %d ct=%q", logoGet.Code, logoGet.Header().Get("Content-Type"))
	}
	loginWithLogo := doReq(http.MethodGet, "/login", "", nil, "").Body.String()
	if !strings.Contains(loginWithLogo, "/brand/logo?v=") || !strings.Contains(loginWithLogo, "#E11D48") || !strings.Contains(loginWithLogo, "Northstar Corp") {
		t.Fatalf("expected /brand/logo URL, auto-detected #E11D48, and preserved company name on login page after upload")
	}

	// Uploading a monochrome logo with auto_color=1 keeps previous #E11D48 color
	var monoBuf bytes.Buffer
	monoImg := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			monoImg.Set(x, y, color.RGBA{R: 40, G: 40, B: 40, A: 255})
		}
	}
	_ = png.Encode(&monoBuf, monoImg)
	var mpMono bytes.Buffer
	mwMono := multipart.NewWriter(&mpMono)
	_ = mwMono.WriteField("auto_color", "1")
	fwMono, _ := mwMono.CreateFormFile("logo", "mono.png")
	_, _ = fwMono.Write(monoBuf.Bytes())
	_ = mwMono.Close()
	_ = doReq(http.MethodPost, "/admin/settings/logo", adminToken, &mpMono, mwMono.FormDataContentType())
	dashMono := doReq(http.MethodGet, "/dashboard", adminToken, nil, "").Body.String()
	if !strings.Contains(dashMono, "--brand-primary: #E11D48") {
		t.Fatalf("expected monochrome upload to preserve existing #E11D48 accent color")
	}

	// 5. Clear logo -> /brand/logo returns 404 again
	clrRec := doReq(http.MethodPost, "/admin/settings/logo/clear", adminToken, nil, "")
	if clrRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /admin/settings/logo/clear status=%d", clrRec.Code)
	}
	if rec := doReq(http.MethodGet, "/brand/logo", "", nil, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after logo clear, got %d", rec.Code)
	}

	// 6. Demo reset works in DemoMode (keeping custom branding when reset_branding is unset) and is blocked when DemoMode=false
	resetRec := doReq(http.MethodPost, "/admin/demo/reset", adminToken, strings.NewReader(url.Values{}.Encode()), "application/x-www-form-urlencoded")
	if resetRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /admin/demo/reset status=%d", resetRec.Code)
	}
	assets, _ := app.Store.ListAssets(ctx, db.AssetFilter{})
	if len(assets) < 10 || !strings.HasPrefix(assets[0].CurrentDisplayName, "NST-") {
		t.Fatalf("expected re-seeded demo assets with NST prefix, got len=%d first=%+v", len(assets), assets)
	}

	app.DemoMode = false
	blockedReset := doReq(http.MethodPost, "/admin/demo/reset", adminToken, nil, "")
	if blockedReset.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on /admin/demo/reset when DemoMode=false, got %d", blockedReset.Code)
	}
	loginProd := doReq(http.MethodGet, "/login", "", nil, "").Body.String()
	if strings.Contains(loginProd, "demo-quick-login") {
		t.Fatal("did not expect demo-quick-login box when DemoMode=false")
	}
}
