package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"inventory/internal/models"
)

const (
	SessionCookieName = "inv_session"
	CSRFHeaderName    = "X-CSRF-Token"
	CSRFFormField     = "_csrf"
	sessionExpiry     = 8 * time.Hour
	bcryptCost        = 12
)

// Session holds the state for an authenticated user.
type Session struct {
	UserID        int64
	UserEmail     string
	UserRole      string
	CSRFToken     string
	CreatedAt     time.Time
	ExpiresAt     time.Time

	// PendingTOTPUserID is non-zero when the user has passed password auth
	// but not yet completed TOTP verification.
	PendingTOTPUserID      int64
	PendingTOTPEmail       string
	PendingSetupTOTPSecret string

	// Flash message (read-once)
	FlashMessage string
	FlashType    string // success | error | warning | info
}

// IsAuthenticated returns true if this session has a fully logged-in user.
func (s *Session) IsAuthenticated() bool {
	return s != nil && s.UserID != 0 && time.Now().Before(s.ExpiresAt)
}

// SessionStore is an in-memory store of active sessions.
type SessionStore struct {
	mu       sync.RWMutex
	sessions map[string]*Session
}

// NewSessionStore creates a session store and starts the background expiry cleaner.
func NewSessionStore() *SessionStore {
	ss := &SessionStore{
		sessions: make(map[string]*Session),
	}
	go ss.clean()
	return ss
}

// Create creates and stores a new session, returning the session token.
func (ss *SessionStore) Create(userID int64, email, role string) (string, *Session, error) {
	token, err := randomHex(32)
	if err != nil {
		return "", nil, err
	}
	csrf, err := randomHex(32)
	if err != nil {
		return "", nil, err
	}
	now := time.Now()
	sess := &Session{
		UserID:    userID,
		UserEmail: email,
		UserRole:  role,
		CSRFToken: csrf,
		CreatedAt: now,
		ExpiresAt: now.Add(sessionExpiry),
	}
	ss.mu.Lock()
	ss.sessions[token] = sess
	ss.mu.Unlock()
	return token, sess, nil
}

// CreatePending creates a session for a user who has passed password check but
// still needs TOTP verification.
func (ss *SessionStore) CreatePending(userID int64, email string) (string, error) {
	token, err := randomHex(32)
	if err != nil {
		return "", err
	}
	now := time.Now()
	sess := &Session{
		PendingTOTPUserID: userID,
		PendingTOTPEmail:  email,
		CSRFToken:         "",
		CreatedAt:         now,
		ExpiresAt:         now.Add(10 * time.Minute), // short window for TOTP
	}
	ss.mu.Lock()
	ss.sessions[token] = sess
	ss.mu.Unlock()
	return token, nil
}

// Get retrieves a session by token. Returns nil if not found or expired.
func (ss *SessionStore) Get(token string) *Session {
	ss.mu.RLock()
	sess, ok := ss.sessions[token]
	ss.mu.RUnlock()
	if !ok || time.Now().After(sess.ExpiresAt) {
		return nil
	}
	return sess
}

// Delete removes a session (logout).
func (ss *SessionStore) Delete(token string) {
	ss.mu.Lock()
	delete(ss.sessions, token)
	ss.mu.Unlock()
}

// DeleteUserSessions revokes all active sessions belonging to userID.
func (ss *SessionStore) DeleteUserSessions(userID int64) {
	ss.DeleteUserSessionsExcept(userID, "")
}

// DeleteUserSessionsExcept revokes all sessions for userID except keepToken.
func (ss *SessionStore) DeleteUserSessionsExcept(userID int64, keepToken string) {
	if userID == 0 {
		return
	}
	ss.mu.Lock()
	for token, sess := range ss.sessions {
		if token != keepToken && (sess.UserID == userID || sess.PendingTOTPUserID == userID) {
			delete(ss.sessions, token)
		}
	}
	ss.mu.Unlock()
}

// SetFlash sets a one-time flash message on the session.
func (ss *SessionStore) SetFlash(token, message, flashType string) {
	ss.mu.Lock()
	if sess, ok := ss.sessions[token]; ok {
		sess.FlashMessage = message
		sess.FlashType = flashType
	}
	ss.mu.Unlock()
}

// PopFlash reads and clears the flash message.
func (ss *SessionStore) PopFlash(token string) (string, string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	sess, ok := ss.sessions[token]
	if !ok {
		return "", ""
	}
	msg, typ := sess.FlashMessage, sess.FlashType
	sess.FlashMessage = ""
	sess.FlashType = ""
	return msg, typ
}

// SetPendingSetupTOTPSecret stores the secret generated during 2FA setup on the session.
func (ss *SessionStore) SetPendingSetupTOTPSecret(token, secret string) {
	ss.mu.Lock()
	if sess, ok := ss.sessions[token]; ok {
		sess.PendingSetupTOTPSecret = secret
	}
	ss.mu.Unlock()
}

// GetPendingSetupTOTPSecret returns the session's in-progress 2FA setup secret.
func (ss *SessionStore) GetPendingSetupTOTPSecret(token string) string {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	if sess, ok := ss.sessions[token]; ok {
		return sess.PendingSetupTOTPSecret
	}
	return ""
}

// clean periodically removes expired sessions.
func (ss *SessionStore) clean() {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		now := time.Now()
		ss.mu.Lock()
		for token, sess := range ss.sessions {
			if now.After(sess.ExpiresAt) {
				delete(ss.sessions, token)
			}
		}
		ss.mu.Unlock()
	}
}

// ──────────────────────────────────────────────────────────────────────────────
// Cookie helpers
// ──────────────────────────────────────────────────────────────────────────────

// SetSessionCookie writes the session cookie to the response.
// The Secure flag is set when the request arrived over HTTPS (trust proxy headers).
func SetSessionCookie(w http.ResponseWriter, r *http.Request, token string, trustProxy bool) {
	secure := r.TLS != nil
	if trustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		secure = true
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(sessionExpiry.Seconds()),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
	})
}

// ClearSessionCookie removes the session cookie.
func ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// GetSessionToken reads the session token from the request cookie.
func GetSessionToken(r *http.Request) string {
	c, err := r.Cookie(SessionCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// ──────────────────────────────────────────────────────────────────────────────
// CSRF validation
// ──────────────────────────────────────────────────────────────────────────────

// ValidateCSRF checks the CSRF token in the request against the session's token.
// It accepts the token from either the X-CSRF-Token header or the _csrf form field.
func ValidateCSRF(r *http.Request, sess *Session) bool {
	if sess == nil {
		return false
	}
	token := r.Header.Get(CSRFHeaderName)
	if token == "" {
		token = r.FormValue(CSRFFormField)
	}
	return token != "" && token == sess.CSRFToken
}

// ──────────────────────────────────────────────────────────────────────────────
// Password hashing
// ──────────────────────────────────────────────────────────────────────────────

// HashPassword hashes a plaintext password using bcrypt.
func HashPassword(password string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// CheckPassword verifies a plaintext password against a bcrypt hash.
func CheckPassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// GeneratePassword generates a random plaintext password (for bootstrap).
func GeneratePassword(length int) (string, error) {
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b)[:length], nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Context keys
// ──────────────────────────────────────────────────────────────────────────────

type contextKey string

const (
	ContextKeySession contextKey = "session"
	ContextKeyToken   contextKey = "token"
	ContextKeyUser    contextKey = "user"
)

// SessionFromContext retrieves the Session from the request context.
func SessionFromContext(ctx context.Context) *Session {
	s, _ := ctx.Value(ContextKeySession).(*Session)
	return s
}

// TokenFromContext retrieves the session token from the request context.
func TokenFromContext(ctx context.Context) string {
	t, _ := ctx.Value(ContextKeyToken).(string)
	return t
}

// UserFromContext retrieves the User model from the request context.
func UserFromContext(ctx context.Context) *models.User {
	u, _ := ctx.Value(ContextKeyUser).(*models.User)
	return u
}

// ──────────────────────────────────────────────────────────────────────────────
// Utilities
// ──────────────────────────────────────────────────────────────────────────────

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("crypto/rand: %w", err)
	}
	return hex.EncodeToString(b), nil
}
