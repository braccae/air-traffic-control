package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// principalKey is the request-context key carrying the authenticated
// Principal. The websocket layer receives it through the /ws handler.
type principalKey struct{}

// WithPrincipal stores p in ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFromContext returns the authenticated principal, if any.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// Middleware authenticates and authorizes /api and /ws requests. Static assets
// pass through untouched so the SPA (including the login screen) always loads;
// every piece of data behind it is protected.
//
// When authentication is not configured the daemon keeps its historical open
// behaviour and requests run as a full local admin principal.
func (a *API) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleanPath := cleanAPIPath(r.URL.Path)
		isAPI := cleanPath == "/api" || strings.HasPrefix(cleanPath, "/api/")
		isWS := cleanPath == "/ws" || cleanPath == "/ws/bmc/sol"
		if !isAPI && !isWS {
			next.ServeHTTP(w, r)
			return
		}

		if !a.AuthRequired() {
			p := Principal{
				Username:    "local",
				DisplayName: "Local owner",
				Role:        RoleAdmin,
				Method:      MethodOpen,
			}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
			return
		}

		sess, hasSession := a.loadSession(r)

		// Reject cross-site mutations even on the public login routes. Clients
		// that send no Origin header (curl, CLI, tests) are unaffected.
		if !isReadMethod(r.Method) && !a.sameOrigin(r) {
			writeAPIError(w, http.StatusForbidden, "cross-origin request rejected")
			return
		}

		if IsPublicRoute(r.Method, cleanPath) {
			if hasSession {
				r = r.WithContext(WithPrincipal(r.Context(), sess.Principal))
			}
			next.ServeHTTP(w, r)
			return
		}

		principal := sess.Principal
		if !hasSession {
			// Fall back to an API token. It is read only from the
			// Authorization header, never from the session cookie.
			p, ok := a.loadAPIToken(r)
			if !ok {
				if isWS {
					http.Error(w, "authentication required", http.StatusUnauthorized)
					return
				}
				writeAPIError(w, http.StatusUnauthorized, "authentication required")
				return
			}
			principal = p
		}

		minRole := RequiredRole(r.Method, cleanPath)
		if isWS {
			minRole = RequiredWebSocketRole()
			if cleanPath == "/ws/bmc/sol" {
				minRole = RoleAdmin
			}
		}
		if !principal.Role.AtLeast(minRole) {
			if isWS {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			writeAPIError(w, http.StatusForbidden, "forbidden: "+string(minRole)+" role required")
			return
		}

		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
	})
}

func isReadMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// sessionToken extracts the raw session token from the cookie or an
// Authorization Bearer header.
func sessionToken(r *http.Request) string {
	if c, err := r.Cookie(SessionCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	return ""
}

// loadSession resolves and validates the request's session. Expired sessions
// are deleted rather than honoured.
func (a *API) loadSession(r *http.Request) (Session, bool) {
	token := sessionToken(r)
	if token == "" {
		return Session{}, false
	}
	hash := HashToken(token)
	sess, ok, err := a.sessions.GetSession(r.Context(), hash)
	if err != nil {
		log.Printf("auth: session lookup failed: %v", err)
		return Session{}, false
	}
	if !ok {
		return Session{}, false
	}
	now := a.now()
	if sess.Expired(now) {
		_ = a.sessions.DeleteSession(r.Context(), hash)
		return Session{}, false
	}
	if now.Sub(sess.LastSeenAt) >= time.Minute {
		_ = a.sessions.TouchSession(r.Context(), hash, now)
	}
	return sess, true
}

// createSession persists a new session and returns its raw token (only ever
// sent to the client in the HttpOnly cookie).
func (a *API) createSession(ctx context.Context, p Principal) (string, Session, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", Session{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	now := a.now()
	sess := Session{
		TokenHash:  HashToken(token),
		Principal:  p,
		CreatedAt:  now,
		ExpiresAt:  now.Add(a.Config().EffectiveTTL()),
		LastSeenAt: now,
	}
	if err := a.sessions.CreateSession(ctx, sess); err != nil {
		return "", Session{}, err
	}
	return token, sess, nil
}

func (a *API) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	ttl := expires.Sub(a.now())
	if ttl < 0 {
		ttl = 0
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   a.secureCookie(r),
		SameSite: http.SameSiteLaxMode,
		Expires:  expires,
		MaxAge:   int(ttl.Seconds()),
	})
}

func (a *API) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   a.secureCookie(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
	})
}

func (a *API) secureCookie(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if trustProxy() && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	return false
}

// trustProxy reports whether forwarded headers may be believed. Reverse
// proxies must set ATC_TRUST_PROXY=1; otherwise an attacker could spoof them.
func trustProxy() bool {
	v := strings.TrimSpace(os.Getenv("ATC_TRUST_PROXY"))
	if v == "" {
		return false
	}
	b, err := strconv.ParseBool(v)
	return err == nil && b
}

// requestHostname returns the effective hostname of the request.
func requestHostname(r *http.Request) string {
	host := r.Host
	if trustProxy() {
		if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
			host = fh
		}
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

func isLoopbackName(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// sameOrigin enforces that a browser mutation comes from the daemon's own
// origin. Port differences are tolerated because the Vite dev proxy forwards
// between :5173 and :18090.
func (a *API) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	reqHost := requestHostname(r)
	originHost := strings.ToLower(u.Hostname())
	if originHost == reqHost {
		return true
	}
	return isLoopbackName(originHost) && isLoopbackName(reqHost)
}

// isLoopback reports whether the request arrived over the loopback interface.
func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// callbackURL builds the OIDC redirect URI. An explicitly configured value
// always wins; otherwise the request host is used.
func (a *API) callbackURL(r *http.Request) string {
	if v := strings.TrimSpace(a.Config().RedirectURL); v != "" {
		return v
	}
	scheme := "http"
	if a.secureCookie(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/api/auth/oidc/callback"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeAPIError returns the JSON error envelope the rest of the API uses.
func writeAPIError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"success": false, "error": msg})
}

// decodeJSONBody decodes an optional JSON object body.
func decodeJSONBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

// remoteIP is the rate-limiting key for a request.
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return strings.Trim(host, "[]")
}
