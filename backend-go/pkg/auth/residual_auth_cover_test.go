package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"testing/synctest"
	"time"
)

// This file closes the residual zero-statement blocks in pkg/auth that the
// earlier coverage PRs left behind, and documents the ones that no input can
// reach.
//
// api.go:213-216 (Start's ticker branch) is covered below with the standard
// library's fake clock (testing/synctest), the only clock seam available for a
// goroutine started around a hardcoded time.NewTicker(time.Hour).
//
// Documented ceilings (each is dead code or needs an injectable seam that the
// package does not have, never a skipped test):
//
//   - http.go:155-156, handlers.go:281-283, 286-288, 291-293 and 433-434 -
//     crypto/rand.Read failure. The package calls the crypto/rand package
//     function directly (no rand seam), and since Go 1.24 crypto/rand.Read
//     never returns an error: it always fills the buffer or aborts the process.
//   - password.go:41-42 - bcrypt.GenerateFromPassword error. Its only failure
//     mode is bcrypt.ErrPasswordTooLong for inputs over 72 bytes, and
//     ValidatePassword (called first) already rejects len(password) > 72
//     (MaxPasswordLength), so the error can never be produced.
//   - oidc.go:113-114 - Exchange's "no tokens" guard. oauth2's Exchange only
//     returns a token it built from a response with a non-empty access_token
//     ("oauth2: server response missing access_token" otherwise) and never
//     returns (nil, nil), so neither half of the guard can be true. Existing
//     TestOIDCExchangeEmptyTokenResponse pins that oauth2 error.
//   - oidc.go:166-167 - tok.Claims decode error. go-oidc only returns a token
//     whose payload already unmarshalled into its idToken struct (a JSON
//     object), and unmarshalling a JSON object into map[string]any cannot fail.

// ---------------------------------------------------------------------------
// users.go
// ---------------------------------------------------------------------------

func TestHandleUsersRequiresAdminReturn(t *testing.T) {
	env := newCoverEnv(t)
	// users.go:60 - the early return after requireAdmin refuses.
	wantStatus(t, env.serve(env.api.handleUsers, http.MethodGet, "/api/auth/users", "", nil), http.StatusForbidden)
	wantStatus(t, env.serve(env.api.handleUsers, http.MethodGet, "/api/auth/users", "", &Principal{Username: "v", Role: RoleViewer}), http.StatusForbidden)
	if rec := env.serve(env.api.handleUsers, http.MethodGet, "/api/auth/users", "", &adminPrincipal); rec.Code != http.StatusOK {
		t.Fatalf("admin GET = %d, want 200", rec.Code)
	}
}

func TestHandleUsersCreateLookupError(t *testing.T) {
	// users.go:98-100 - GetUser fails before the create.
	env := newCoverEnv(t)
	env.store.getErr = errors.New("get boom")
	rec := env.serve(env.api.handleUsers, http.MethodPost, "/api/auth/users",
		`{"username":"bob","password":"a-long-enough-password"}`, &adminPrincipal)
	wantStatus(t, rec, http.StatusInternalServerError)
	if msg := apiError(t, rec); msg != "could not read users" {
		t.Fatalf("error = %q, want the lookup error", msg)
	}
	if _, ok, err := env.mem.GetUser(t.Context(), "bob"); ok || err != nil {
		t.Fatalf("user was created despite the lookup error: ok=%v err=%v", ok, err)
	}
}

func TestHandleUserRoutesPasswordHashError(t *testing.T) {
	// users.go:186-188 - the new password cannot be hashed.
	env := newCoverEnv(t)
	seedUser(t, env.mem, "alice", RoleOperator)
	env.api.hashPassword = func(string) (string, error) { return "", errors.New("hash boom") }
	rec := env.serve(env.api.handleUserRoutes, http.MethodPut, "/api/auth/users/alice",
		`{"password":"a-new-long-password"}`, &adminPrincipal)
	wantStatus(t, rec, http.StatusInternalServerError)
	if msg := apiError(t, rec); msg != "could not update the user" {
		t.Fatalf("error = %q, want the update error", msg)
	}
	if u, _, _ := env.mem.GetUser(t.Context(), "alice"); u.PasswordHash != "hash:pw-alice" {
		t.Fatalf("stored hash = %q, want the unchanged seed hash", u.PasswordHash)
	}
}

func TestHandleUserRoutesPasswordChangeRevokeError(t *testing.T) {
	// users.go:192-193 - revoking sessions fails; it is logged, not fatal.
	env := newCoverEnv(t)
	seedUser(t, env.mem, "alice", RoleOperator)
	seedSession(t, env.api, "alice-token", localPrincipal("alice", RoleOperator), env.api.now().Add(time.Hour))
	env.store.deleteForUserErr = errors.New("revoke boom")
	rec := env.serve(env.api.handleUserRoutes, http.MethodPut, "/api/auth/users/alice",
		`{"password":"a-new-long-password"}`, &adminPrincipal)
	wantStatus(t, rec, http.StatusOK)
	if u, _, _ := env.mem.GetUser(t.Context(), "alice"); u.PasswordHash != "hash:a-new-long-password" {
		t.Fatalf("stored hash = %q, want the new hash despite the revoke error", u.PasswordHash)
	}
	if _, ok, _ := env.mem.GetSession(t.Context(), HashToken("alice-token")); !ok {
		t.Fatal("session was revoked even though DeleteSessionsForUser failed")
	}
}

func TestHandleUserRoutesDeleteRevokeError(t *testing.T) {
	// users.go:216-217 - same logged-only arm on DELETE.
	env := newCoverEnv(t)
	seedUser(t, env.mem, "alice", RoleViewer)
	seedSession(t, env.api, "alice-token", localPrincipal("alice", RoleViewer), env.api.now().Add(time.Hour))
	env.store.deleteForUserErr = errors.New("revoke boom")
	rec := env.serve(env.api.handleUserRoutes, http.MethodDelete, "/api/auth/users/alice", "", &adminPrincipal)
	wantStatus(t, rec, http.StatusOK)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["success"] != true {
		t.Fatalf("body = %s (%v), want a success object", rec.Body.String(), err)
	}
	if _, ok, _ := env.mem.GetUser(t.Context(), "alice"); ok {
		t.Fatal("user survived the DELETE")
	}
	if _, ok, _ := env.mem.GetSession(t.Context(), HashToken("alice-token")); !ok {
		t.Fatal("session was revoked even though DeleteSessionsForUser failed")
	}
}

// ---------------------------------------------------------------------------
// handlers.go
// ---------------------------------------------------------------------------

func TestHandleOIDCCallbackUsernameFallsBackToSubject(t *testing.T) {
	// handlers.go:384-385. IdentityFromClaims reads the username from
	// preferred_username/email/sub as case-sensitive map keys, while go-oidc
	// decodes its Subject from the same payload with a case-insensitive struct
	// match. A provider that emits "SUB" (uppercase) therefore yields a
	// verified subject with no username claim, which is exactly the fallback.
	provider := newFakeOIDC(t, "cover-client", "")
	env := newOIDCCoverEnv(t, provider.issuer())
	const (
		redirect = "http://app.test/api/auth/oidc/callback"
		nonce    = "fallback-nonce"
		verifier = "fallback-verifier"
		code     = "fallback-code"
	)
	seedProviderCode(provider, code, verifier, redirect, nonce)
	provider.setClaims(map[string]any{
		"preferred_username": nil,
		"email":              nil,
		"sub":                nil,
		"SUB":                "subject-123",
	})
	state := seedPendingState(t, env, pendingAuth{
		Nonce: nonce, Verifier: verifier, RedirectURL: redirect, ReturnTo: "/dashboard",
		ExpiresAt: env.api.now().Add(time.Minute),
	})
	rec := callback(t, env, url.Values{"state": {state}, "code": {code}})
	if rec.Code != http.StatusFound {
		t.Fatalf("callback status = %d, want 302 (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/dashboard" {
		t.Fatalf("redirect = %q, want the pending return path (an auth error would be /?authError=...)", loc)
	}
	var token string
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName {
			token = c.Value
		}
	}
	if token == "" {
		t.Fatal("callback set no session cookie")
	}
	sess, ok, err := env.mem.GetSession(t.Context(), HashToken(token))
	if err != nil || !ok {
		t.Fatalf("session lookup = %v, %v", ok, err)
	}
	if sess.Principal.Username != "subject-123" || sess.Principal.Method != MethodOIDC {
		t.Fatalf("principal = %+v, want the verified subject as username", sess.Principal)
	}
}

// ---------------------------------------------------------------------------
// policy.go and roles.go
// ---------------------------------------------------------------------------

func TestRequiredRoleCollectionsReadBranch(t *testing.T) {
	// policy.go:57-58 - the collections read branch is redundant with the
	// default admin return, but both must stay admin.
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		if got := RequiredRole(method, "/api/ansible/collections"); got != RoleAdmin {
			t.Errorf("RequiredRole(%s, /api/ansible/collections) = %q, want admin", method, got)
		}
		if got := RequiredRole(method, "/api/ansible/collections/install"); got != RoleAdmin {
			t.Errorf("RequiredRole(%s, /api/ansible/collections/install) = %q, want admin", method, got)
		}
	}
}

func TestMatchPatternResidual(t *testing.T) {
	// roles.go:93-94 - blank pattern or value.
	if matchPattern("", "atc-admins") || matchPattern("atc-admins", "") || matchPattern("   ", "atc-admins") {
		t.Fatal("a blank pattern or value must not match")
	}
	// Wildcard-free patterns compare case-insensitively and exactly.
	if !matchPattern("Atc-Admins", "atc-admins") {
		t.Fatal("exact pattern did not match case-insensitively")
	}
	if matchPattern("atc-admins", "atc-operators") {
		t.Fatal("wildcard-free pattern matched a different value")
	}
}

// ---------------------------------------------------------------------------
// api.go - Start's ticker branch
// ---------------------------------------------------------------------------

func TestStartCleanupTicker(t *testing.T) {
	// api.go:213-216. The ticker is a real one-hour ticker, so the branch is
	// only reachable under a fake clock. synctest runs the test and the
	// goroutine in a bubble where time is virtual: the time.Sleep below
	// advances the bubble clock an hour instantly instead of sleeping, and
	// synctest.Wait replaces any polling for the goroutine's progress.
	synctest.Test(t, func(t *testing.T) {
		env := newCoverEnv(t)
		fixed := env.api.now()
		if err := env.mem.CreateSession(context.Background(), Session{
			TokenHash:  HashToken("expired-token"),
			Principal:  Principal{Username: "alice", Role: RoleViewer},
			CreatedAt:  fixed.Add(-2 * time.Hour),
			ExpiresAt:  fixed.Add(-time.Hour),
			LastSeenAt: fixed.Add(-2 * time.Hour),
		}); err != nil {
			t.Fatalf("seed expired session: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		env.api.Start(ctx)
		synctest.Wait() // the cleanup goroutine is now blocked on the ticker

		time.Sleep(time.Hour) // virtual hour: fires exactly one tick
		synctest.Wait()       // the tick was fully processed

		if _, ok, err := env.mem.GetSession(context.Background(), HashToken("expired-token")); ok || err != nil {
			t.Fatalf("expired session survived the cleanup tick: ok=%v err=%v", ok, err)
		}

		cancel()
		synctest.Wait() // the goroutine observed ctx.Done and returned
	})
}
