package auth

import (
	"crypto/rand"
	"encoding/base64"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// pendingAuth is one in-flight OIDC authorization request. It is kept
// server-side so the state parameter is authoritative: a replayed or forged
// state can never be exchanged for a session.
type pendingAuth struct {
	Nonce       string
	Verifier    string
	RedirectURL string
	ReturnTo    string
	ExpiresAt   time.Time
}

const (
	// oidcStateTTL bounds how long a login may sit between redirect and
	// callback.
	oidcStateTTL = 10 * time.Minute
	// maxPendingStates bounds memory held by unfinished logins.
	maxPendingStates = 512
)

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,31}$`)

// SessionUser is the client-facing view of the logged-in principal.
type SessionUser struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName,omitempty"`
	Email       string `json:"email,omitempty"`
	Role        Role   `json:"role"`
	Method      string `json:"method"`
}

// SessionResponse is returned by /api/auth/session and the login endpoints.
type SessionResponse struct {
	Authenticated      bool         `json:"authenticated"`
	AuthRequired       bool         `json:"authRequired"`
	User               *SessionUser `json:"user"`
	OIDCEnabled        bool         `json:"oidcEnabled"`
	LocalLoginEnabled  bool         `json:"localLoginEnabled"`
	BootstrapAvailable bool         `json:"bootstrapAvailable"`
}

func userView(p Principal) *SessionUser {
	return &SessionUser{
		Username:    p.Username,
		DisplayName: p.DisplayName,
		Email:       p.Email,
		Role:        p.Role,
		Method:      string(p.Method),
	}
}

func (a *API) sessionResponse(r *http.Request) SessionResponse {
	cfg := a.Config()
	resp := SessionResponse{
		AuthRequired:      a.AuthRequired(),
		OIDCEnabled:       cfg.OIDCReady(),
		LocalLoginEnabled: a.LocalLoginEnabled(),
	}
	resp.BootstrapAvailable = a.BootstrapAvailable(r.Context(), r)

	if !resp.AuthRequired {
		resp.Authenticated = true
		resp.User = userView(Principal{Username: "local", DisplayName: "Local owner", Role: RoleAdmin, Method: MethodOpen})
		return resp
	}
	if p, ok := PrincipalFromContext(r.Context()); ok {
		resp.Authenticated = true
		resp.User = userView(p)
	}
	return resp
}

// handleConfig implements GET /api/auth/config.
func (a *API) handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	resp := a.sessionResponse(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"authRequired":       resp.AuthRequired,
		"oidcEnabled":        resp.OIDCEnabled,
		"localLoginEnabled":  resp.LocalLoginEnabled,
		"bootstrapAvailable": resp.BootstrapAvailable,
		"user":               resp.User,
	})
}

// handleSession implements GET /api/auth/session.
func (a *API) handleSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, a.sessionResponse(r))
}

// localLoginRequest is the body of the local login and bootstrap endpoints.
type localLoginRequest struct {
	Username    string `json:"username"`
	Password    string `json:"password"`
	DisplayName string `json:"displayName"`
}

// handleLocalLogin implements POST /api/auth/local/login.
func (a *API) handleLocalLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body localLoginRequest
	if err := decodeJSONBody(r, &body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	username := normalizeUsername(body.Username)
	if username == "" || body.Password == "" {
		writeAPIError(w, http.StatusBadRequest, "username and password are required")
		return
	}
	if !a.Config().LocalLoginEnabled {
		writeAPIError(w, http.StatusForbidden, "local login is disabled")
		return
	}

	key := remoteIP(r)
	if ok, retry := a.limiter.allow(key); !ok {
		w.Header().Set("Retry-After", retrySeconds(retry))
		writeAPIError(w, http.StatusTooManyRequests, "too many login attempts; try again later")
		return
	}

	ctx := r.Context()
	user, found, err := a.users.GetUser(ctx, username)
	if err != nil {
		log.Printf("auth: local login lookup failed: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "login failed")
		return
	}
	if !found {
		// Keep timing close to a wrong-password attempt so the response does
		// not disclose which usernames exist.
		a.checkPassword(dummyHash, body.Password)
		a.limiter.fail(key)
		writeAPIError(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	if !a.checkPassword(user.PasswordHash, body.Password) {
		a.limiter.fail(key)
		writeAPIError(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	a.limiter.success(key)

	p := Principal{
		Username:    user.Username,
		DisplayName: user.DisplayName,
		Role:        user.Role,
		Method:      MethodLocal,
		Subject:     "local:" + user.Username,
	}
	token, sess, err := a.createSession(ctx, p)
	if err != nil {
		log.Printf("auth: create session failed: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "login failed")
		return
	}
	a.setSessionCookie(w, r, token, sess.ExpiresAt)

	resp := a.sessionResponse(r)
	resp.Authenticated = true
	resp.User = userView(p)
	writeJSON(w, http.StatusOK, resp)
}

// handleLocalBootstrap implements POST /api/auth/local/bootstrap: create the
// first admin account from loopback only.
func (a *API) handleLocalBootstrap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !isLoopback(r) {
		writeAPIError(w, http.StatusForbidden, "first-run setup is only available over loopback; set ATC_ADMIN_PASSWORD instead")
		return
	}
	if !a.BootstrapAvailable(r.Context(), r) {
		writeAPIError(w, http.StatusConflict, "an account already exists or local login is disabled")
		return
	}
	var body localLoginRequest
	if err := decodeJSONBody(r, &body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	username := normalizeUsername(body.Username)
	if username == "" {
		username = "admin"
	}
	if !usernamePattern.MatchString(username) {
		writeAPIError(w, http.StatusBadRequest, "username must be 2-32 characters: lowercase letters, digits, dot, dash or underscore")
		return
	}
	if err := ValidatePassword(body.Password); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	hash, err := a.hashPassword(body.Password)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "could not create the account")
		return
	}
	now := a.now()
	display := strings.TrimSpace(body.DisplayName)
	if display == "" {
		display = "Local Administrator"
	}
	user := LocalUser{Username: username, PasswordHash: hash, Role: RoleAdmin, DisplayName: display, CreatedAt: now, UpdatedAt: now}
	if err := a.users.UpsertUser(r.Context(), user); err != nil {
		log.Printf("auth: bootstrap user failed: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "could not create the account")
		return
	}

	p := Principal{Username: user.Username, DisplayName: user.DisplayName, Role: RoleAdmin, Method: MethodLocal, Subject: "local:" + user.Username}
	token, sess, err := a.createSession(r.Context(), p)
	if err != nil {
		log.Printf("auth: bootstrap session failed: %v", err)
		writeAPIError(w, http.StatusInternalServerError, "account created; log in again")
		return
	}
	a.setSessionCookie(w, r, token, sess.ExpiresAt)

	resp := a.sessionResponse(r)
	resp.Authenticated = true
	resp.User = userView(p)
	writeJSON(w, http.StatusCreated, resp)
}

// handleLogout implements POST /api/auth/logout.
func (a *API) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if token := sessionToken(r); token != "" {
		_ = a.sessions.DeleteSession(r.Context(), HashToken(token))
	}
	a.clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

// handleOIDCLogin implements GET /api/auth/oidc/login.
func (a *API) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	cfg := a.Config()
	if !cfg.OIDCReady() {
		writeAPIError(w, http.StatusServiceUnavailable, "OIDC login is not configured")
		return
	}

	state, err := randomToken(32)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "could not start the login")
		return
	}
	nonce, err := randomToken(32)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "could not start the login")
		return
	}
	verifier, err := randomToken(32)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "could not start the login")
		return
	}

	redirectURL := a.callbackURL(r)
	if !a.putState(state, pendingAuth{
		Nonce:       nonce,
		Verifier:    verifier,
		RedirectURL: redirectURL,
		ReturnTo:    safeReturnTo(r.URL.Query().Get("redirect")),
		ExpiresAt:   a.now().Add(oidcStateTTL),
	}) {
		writeAPIError(w, http.StatusServiceUnavailable, "too many pending logins; retry in a few minutes")
		return
	}

	secret, err := a.clientSecret(r.Context())
	if err != nil {
		// The error names the vault variable, never its value.
		log.Printf("auth: OIDC login unavailable: %v", err)
		writeAPIError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	authURL, err := a.oidc.AuthCodeURL(r.Context(), cfg, secret, redirectURL, state, nonce, verifier)
	if err != nil {
		log.Printf("auth: OIDC authorization URL failed: %v", err)
		writeAPIError(w, http.StatusBadGateway, "identity provider discovery failed")
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

// handleOIDCCallback implements GET /api/auth/oidc/callback.
func (a *API) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	if e := strings.TrimSpace(q.Get("error")); e != "" {
		desc := strings.TrimSpace(q.Get("error_description"))
		redirectAuthError(w, r, "identity provider returned "+sanitizeProviderError(e, desc))
		return
	}

	pending, ok := a.takeState(q.Get("state"))
	if !ok {
		redirectAuthError(w, r, "login state is missing or expired; try again")
		return
	}
	if a.now().After(pending.ExpiresAt) {
		redirectAuthError(w, r, "login state expired; try again")
		return
	}
	code := strings.TrimSpace(q.Get("code"))
	if code == "" {
		redirectAuthError(w, r, "identity provider returned no authorization code")
		return
	}

	cfg := a.Config()
	if !cfg.OIDCReady() {
		redirectAuthError(w, r, "OIDC login is no longer configured")
		return
	}
	secret, err := a.clientSecret(r.Context())
	if err != nil {
		log.Printf("auth: OIDC callback unavailable: %v", err)
		redirectAuthError(w, r, err.Error())
		return
	}

	tok, err := a.oidc.Exchange(r.Context(), cfg, secret, pending.RedirectURL, code, pending.Verifier)
	if err != nil {
		log.Printf("auth: OIDC token exchange failed: %v", err)
		redirectAuthError(w, r, "token exchange with the identity provider failed")
		return
	}
	rawIDToken, _ := tok.Extra("id_token").(string)
	if strings.TrimSpace(rawIDToken) == "" {
		redirectAuthError(w, r, "identity provider returned no ID token")
		return
	}

	verified, err := a.oidc.VerifyIDToken(r.Context(), cfg, rawIDToken, pending.Nonce)
	if err != nil {
		log.Printf("auth: OIDC ID token rejected: %v", err)
		redirectAuthError(w, r, "ID token validation failed")
		return
	}

	identity := IdentityFromClaims(cfg, verified.Claims)
	if strings.TrimSpace(identity.Username) == "" {
		identity.Username = verified.Subject
	}
	token, sess, err := a.createSession(r.Context(), identity)
	if err != nil {
		log.Printf("auth: OIDC session creation failed: %v", err)
		redirectAuthError(w, r, "could not create a session")
		return
	}
	a.setSessionCookie(w, r, token, sess.ExpiresAt)
	http.Redirect(w, r, pending.ReturnTo, http.StatusFound)
}

// sanitizeProviderError keeps identity-provider error text short and free of
// control characters before it is reflected into a redirect.
func sanitizeProviderError(code, desc string) string {
	msg := code
	if desc != "" {
		msg += ": " + desc
	}
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, msg)
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return msg
}

// redirectAuthError sends the browser back to the app with a short error the
// login screen displays.
func redirectAuthError(w http.ResponseWriter, r *http.Request, msg string) {
	http.Redirect(w, r, "/?authError="+url.QueryEscape(msg), http.StatusFound)
}

// safeReturnTo accepts only same-origin absolute paths.
func safeReturnTo(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") || strings.Contains(v, "\\") {
		return "/"
	}
	return v
}

func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// putState records a pending login, dropping expired entries first. It
// reports false when the in-flight table is full: the caller must refuse the
// login rather than evicting someone else's state.
func (a *API) putState(state string, p pendingAuth) bool {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	now := a.now()
	for k, v := range a.states {
		if now.After(v.ExpiresAt) {
			delete(a.states, k)
		}
	}
	if len(a.states) >= maxPendingStates {
		return false
	}
	a.states[state] = p
	return true
}

// takeState consumes a pending login exactly once.
func (a *API) takeState(state string) (pendingAuth, bool) {
	if state == "" {
		return pendingAuth{}, false
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	p, ok := a.states[state]
	if ok {
		delete(a.states, state)
	}
	return p, ok
}

func retrySeconds(d time.Duration) string {
	if d < time.Second {
		d = time.Second
	}
	return strconv.Itoa(int(d.Round(time.Second) / time.Second))
}
