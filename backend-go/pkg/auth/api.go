package auth

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// SecretResolver resolves a named vault variable to plaintext. The returned
// value must never be logged or serialized.
type SecretResolver func(ctx context.Context, name string) (string, error)

// Options configures the auth API.
type Options struct {
	// DB is the shared hosts-cache database. Auth owns its own tables there.
	DB *sql.DB
	// Settings backs configuration reads. Nil uses the process-wide store.
	Settings *settingsframework.StoreAdapter
	// ResolveSecret resolves the OIDC client secret from a vault variable.
	ResolveSecret SecretResolver
	// HTTPClient is used for OIDC discovery, JWKS and token exchange.
	HTTPClient *http.Client
	// Now overrides the clock in tests.
	Now func() time.Time
	// Sessions, Users and Tokens override the stores (tests). When nil they
	// are derived from DB, or an in-memory store when DB is nil.
	Sessions SessionStore
	Users    UserStore
	Tokens   TokenStore
	// HashPassword and CheckPassword override bcrypt in tests.
	HashPassword  func(string) (string, error)
	CheckPassword func(hash, password string) bool
}

// API implements authentication, session management and RBAC.
type API struct {
	sessions      SessionStore
	users         UserStore
	tokens        TokenStore
	settings      *settingsframework.StoreAdapter
	resolveSecret SecretResolver
	oidc          *oidcClient
	now           func() time.Time
	hashPassword  func(string) (string, error)
	checkPassword func(hash, password string) bool
	limiter       *attemptLimiter

	stateMu sync.Mutex
	states  map[string]pendingAuth
}

// New constructs the auth API. It never fails because of a missing database:
// without one it falls back to process-local memory stores (used by tests and
// by read-only/no-store deployments).
func New(opts Options) (*API, error) {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	hash := opts.HashPassword
	if hash == nil {
		hash = HashPassword
	}
	check := opts.CheckPassword
	if check == nil {
		check = CheckPassword
	}

	sessions := opts.Sessions
	users := opts.Users
	tokens := opts.Tokens
	if sessions == nil || users == nil || tokens == nil {
		if opts.DB != nil {
			if err := EnsureSchema(opts.DB); err != nil {
				return nil, err
			}
			if sessions == nil {
				sessions = &SQLSessionStore{DB: opts.DB}
			}
			if users == nil {
				users = &SQLUserStore{DB: opts.DB}
			}
			if tokens == nil {
				tokens = &SQLTokenStore{DB: opts.DB}
			}
		} else {
			mem := NewMemoryStore()
			if sessions == nil {
				sessions = mem
			}
			if users == nil {
				users = mem
			}
			if tokens == nil {
				tokens = NewMemoryTokenStore()
			}
		}
	}

	settings := opts.Settings
	if settings == nil {
		settings = settingsframework.NewStoreAdapter(nil)
	}

	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}

	return &API{
		sessions:      sessions,
		users:         users,
		tokens:        tokens,
		settings:      settings,
		resolveSecret: opts.ResolveSecret,
		oidc:          newOIDCClient(client, now),
		now:           now,
		hashPassword:  hash,
		checkPassword: check,
		limiter:       newAttemptLimiter(8, 5*time.Minute, now),
		states:        make(map[string]pendingAuth),
	}, nil
}

// Config returns the effective configuration.
func (a *API) Config() Config { return LoadConfig(a.settings) }

// AuthRequired reports whether requests must be authenticated. It is false
// only while nothing is configured (historical open mode) or when the
// documented emergency override is set.
func (a *API) AuthRequired() bool {
	if authDisabledByEnv() {
		return false
	}
	cfg := a.Config()
	if cfg.OIDCReady() {
		return true
	}
	if cfg.LocalLoginEnabled {
		n, err := a.users.CountUsers(context.Background())
		if err == nil && n > 0 {
			return true
		}
	}
	return false
}

// LocalLoginEnabled reports whether the local password form should be shown.
func (a *API) LocalLoginEnabled() bool {
	if !a.Config().LocalLoginEnabled {
		return false
	}
	n, err := a.users.CountUsers(context.Background())
	return err == nil && n > 0
}

// BootstrapAvailable reports whether the first-run "create admin" form may be
// used: no local user exists yet and the request comes from loopback.
func (a *API) BootstrapAvailable(ctx context.Context, r *http.Request) bool {
	if !a.Config().LocalLoginEnabled || !isLoopback(r) {
		return false
	}
	n, err := a.users.CountUsers(ctx)
	return err == nil && n == 0
}

// BootstrapFromEnv creates the first local admin from ATC_ADMIN_PASSWORD (or
// ATC_ADMIN_PASSWORD_FILE) when no local user exists. The password is hashed
// and never logged.
func (a *API) BootstrapFromEnv(ctx context.Context) error {
	password := envAdminPassword()
	if password == "" {
		return nil
	}
	n, err := a.users.CountUsers(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if err := ValidatePassword(password); err != nil {
		return fmt.Errorf("ATC_ADMIN_PASSWORD rejected: %w", err)
	}
	hash, err := a.hashPassword(password)
	if err != nil {
		return err
	}
	now := a.now()
	user := LocalUser{
		Username:     "admin",
		PasswordHash: hash,
		Role:         RoleAdmin,
		DisplayName:  "Local Administrator",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := a.users.UpsertUser(ctx, user); err != nil {
		return err
	}
	log.Printf("auth: bootstrapped local admin user %q from environment", user.Username)
	return nil
}

// Start runs session cleanup until ctx is cancelled. Call it once from main.
func (a *API) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if n, err := a.sessions.DeleteExpiredSessions(ctx, a.now()); err == nil && n > 0 {
					log.Printf("auth: removed %d expired session(s)", n)
				}
				if n, err := a.tokens.DeleteExpiredTokens(ctx, a.now()); err == nil && n > 0 {
					log.Printf("auth: removed %d expired API token(s)", n)
				}
				a.limiter.cleanup()
			}
		}
	}()
}

// Register mounts the authentication endpoints on mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/auth/config", a.handleConfig)
	mux.HandleFunc("/api/auth/session", a.handleSession)
	mux.HandleFunc("/api/auth/local/login", a.handleLocalLogin)
	mux.HandleFunc("/api/auth/local/bootstrap", a.handleLocalBootstrap)
	mux.HandleFunc("/api/auth/logout", a.handleLogout)
	mux.HandleFunc("/api/auth/oidc/login", a.handleOIDCLogin)
	mux.HandleFunc("/api/auth/oidc/callback", a.handleOIDCCallback)
	mux.HandleFunc("/api/auth/users", a.handleUsers)
	mux.HandleFunc("/api/auth/users/", a.handleUserRoutes)
	mux.HandleFunc("/api/auth/tokens", a.handleTokens)
	mux.HandleFunc("/api/auth/tokens/", a.handleTokenRoutes)
	mux.HandleFunc("/api/auth/password", a.handleChangePassword)
}

// clientSecret resolves the OIDC client secret: environment first, then the
// configured vault variable. An empty result means a public client using PKCE.
func (a *API) clientSecret(ctx context.Context) (string, error) {
	if v := os.Getenv(EnvOIDCClientSecret); v != "" {
		return v, nil
	}
	cfg := a.Config()
	name := strings.TrimSpace(cfg.ClientSecretVaultVar)
	if name == "" {
		return "", nil
	}
	if a.resolveSecret == nil {
		return "", fmt.Errorf("OIDC client secret vault variable %q is configured but no vault resolver is available", name)
	}
	secret, err := a.resolveSecret(ctx, name)
	if err != nil {
		return "", fmt.Errorf("resolve OIDC client secret from vault variable %q: %w", name, err)
	}
	return secret, nil
}
