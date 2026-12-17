package auth

import (
	"context"
	"net"
	"net/http"
	"strings"

	"inventory/internal/models"
)

// Middleware is a collection of HTTP middleware functions that share the
// session store and rate limiter.
type Middleware struct {
	Sessions   *SessionStore
	RateLimit  *RateLimiter
	TrustProxy bool
}

// LoadSession populates the request context with the session and user if a
// valid session cookie is present. Does not block unauthenticated requests —
// use RequireAuth for that.
func (m *Middleware) LoadSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := GetSessionToken(r)
		if token != "" {
			if sess := m.Sessions.Get(token); sess != nil {
				ctx := context.WithValue(r.Context(), ContextKeySession, sess)
				ctx = context.WithValue(ctx, ContextKeyToken, token)
				r = r.WithContext(ctx)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAuth blocks unauthenticated requests and redirects to /login.
func (m *Middleware) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := SessionFromContext(r.Context())
		if !sess.IsAuthenticated() {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireRole blocks requests from users who don't have one of the allowed roles.
func (m *Middleware) RequireRole(roles ...string) func(http.Handler) http.Handler {
	allowed := make(map[string]bool, len(roles))
	for _, r := range roles {
		allowed[r] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sess := SessionFromContext(r.Context())
			if sess == nil || !allowed[sess.UserRole] {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireCSRF validates the CSRF token on state-changing requests.
func (m *Middleware) RequireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete {
			sess := SessionFromContext(r.Context())
			if !ValidateCSRF(r, sess) {
				http.Error(w, "CSRF token invalid", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// InjectUser loads the full *models.User from the context's session and adds
// it to the context. This is a convenience middleware for handlers that need
// the full user record.
func InjectUser(getUserFn func(ctx context.Context, id int64) (*models.User, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sess := SessionFromContext(r.Context())
			if sess != nil && sess.UserID != 0 {
				user, err := getUserFn(r.Context(), sess.UserID)
				if err == nil && user != nil {
					ctx := context.WithValue(r.Context(), ContextKeyUser, user)
					r = r.WithContext(ctx)
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// GetClientIP extracts the real client IP from the request, respecting
// proxy headers only when behind a trusted reverse proxy (e.g. Caddy).
func GetClientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		// Prefer X-Real-IP explicitly set by the trusted proxy (e.g. Caddy's {remote_host}).
		if rip := strings.TrimSpace(r.Header.Get("X-Real-IP")); rip != "" {
			if ip := net.ParseIP(rip); ip != nil {
				return ip.String()
			}
		}
		// Fallback to the rightmost IP in X-Forwarded-For (added by the trusted proxy),
		// never the leftmost client-spoofable entry.
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				candidate := strings.TrimSpace(parts[i])
				if ip := net.ParseIP(candidate); ip != nil {
					return ip.String()
				}
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}
