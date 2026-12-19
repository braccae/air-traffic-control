package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// discoveryTTL bounds how long a discovered provider is reused before the
// discovery document is fetched again.
const discoveryTTL = time.Hour

// oidcClient wraps go-oidc/oauth2 with the daemon's HTTP client, clock and a
// small discovery cache. It holds no secret: the client secret is resolved per
// login and passed in.
type oidcClient struct {
	httpClient *http.Client
	now        func() time.Time

	mu             sync.Mutex
	issuer         string
	cachedProvider *oidc.Provider
	fetchedAt      time.Time
}

func newOIDCClient(client *http.Client, now func() time.Time) *oidcClient {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	if now == nil {
		now = time.Now
	}
	return &oidcClient{httpClient: client, now: now}
}

// provider returns a cached OIDC provider for issuer, refreshing after
// discoveryTTL. The returned provider owns a remote key set that fetches and
// caches the JWKS on demand.
func (c *oidcClient) provider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	if issuer == "" {
		return nil, errors.New("OIDC issuer URL is not configured")
	}

	c.mu.Lock()
	if c.cachedProvider != nil && c.issuer == issuer && c.now().Sub(c.fetchedAt) < discoveryTTL {
		p := c.cachedProvider
		c.mu.Unlock()
		return p, nil
	}
	c.mu.Unlock()

	ctx = oidc.ClientContext(ctx, c.httpClient)
	p, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery for %s failed: %w", issuer, err)
	}

	c.mu.Lock()
	c.cachedProvider = p
	c.issuer = issuer
	c.fetchedAt = c.now()
	c.mu.Unlock()
	return p, nil
}

// oauthConfig builds the oauth2 config for a provider.
func (c *oidcClient) oauthConfig(p *oidc.Provider, cfg Config, clientSecret, redirectURL string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: clientSecret,
		Endpoint:     p.Endpoint(),
		RedirectURL:  redirectURL,
		Scopes:       cfg.ScopesList(),
	}
}

// AuthCodeURL builds the authorization request URL with PKCE (S256) and a
// nonce. Both are validated on the callback.
func (c *oidcClient) AuthCodeURL(ctx context.Context, cfg Config, clientSecret, redirectURL, state, nonce, verifier string) (string, error) {
	p, err := c.provider(ctx, cfg.IssuerURL)
	if err != nil {
		return "", err
	}
	oc := c.oauthConfig(p, cfg, clientSecret, redirectURL)
	return oc.AuthCodeURL(state,
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("nonce", nonce)), nil
}

// Exchange trades an authorization code (plus PKCE verifier) for tokens.
func (c *oidcClient) Exchange(ctx context.Context, cfg Config, clientSecret, redirectURL, code, verifier string) (*oauth2.Token, error) {
	p, err := c.provider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, err
	}
	oc := c.oauthConfig(p, cfg, clientSecret, redirectURL)
	ctx = context.WithValue(ctx, oauth2.HTTPClient, c.httpClient)

	tok, err := oc.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, sanitizeTokenError(err)
	}
	if tok == nil || tok.AccessToken == "" && tok.Extra("id_token") == nil {
		return nil, errors.New("OIDC token endpoint returned no tokens")
	}
	return tok, nil
}

// sanitizeTokenError strips the raw response body from oauth2 errors: a token
// response can contain access and ID tokens, which must never reach logs.
func sanitizeTokenError(err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		code := re.ErrorCode
		if code == "" {
			code = strings.TrimSpace(string(re.Body))
			// Never echo an arbitrary body; only a short OAuth error code.
			if len(code) > 64 || strings.ContainsAny(code, "{\"") {
				code = ""
			}
		}
		if code != "" {
			return fmt.Errorf("OIDC token exchange failed (HTTP %d, %s)", re.Response.StatusCode, code)
		}
		return fmt.Errorf("OIDC token exchange failed (HTTP %d)", re.Response.StatusCode)
	}
	return fmt.Errorf("OIDC token exchange failed: %w", err)
}

// VerifiedIDToken is the validated identity of an OIDC login.
type VerifiedIDToken struct {
	Subject string
	Claims  map[string]any
	Expiry  time.Time
}

// VerifyIDToken validates a raw ID token: signature via JWKS, issuer,
// audience, expiry and the expected nonce. It returns no token material.
func (c *oidcClient) VerifyIDToken(ctx context.Context, cfg Config, rawIDToken, expectedNonce string) (*VerifiedIDToken, error) {
	p, err := c.provider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, err
	}
	verifier := p.Verifier(&oidc.Config{
		ClientID:             cfg.ClientID,
		SupportedSigningAlgs: []string{"RS256", "RS384", "RS512", "ES256", "ES384", "EdDSA"},
	})

	ctx = oidc.ClientContext(ctx, c.httpClient)
	tok, err := verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, fmt.Errorf("ID token verification failed: %w", err)
	}

	var claims map[string]any
	if err := tok.Claims(&claims); err != nil {
		return nil, fmt.Errorf("decode ID token claims: %w", err)
	}
	nonce, _ := claims["nonce"].(string)
	if expectedNonce == "" || subtle.ConstantTimeCompare([]byte(nonce), []byte(expectedNonce)) != 1 {
		return nil, errors.New("ID token nonce mismatch")
	}

	sub := tok.Subject
	if sub == "" {
		sub, _ = claims["sub"].(string)
	}
	if strings.TrimSpace(sub) == "" {
		return nil, errors.New("ID token has no subject")
	}
	return &VerifiedIDToken{Subject: sub, Claims: claims, Expiry: tok.Expiry}, nil
}

// IdentityFromClaims builds the session principal from verified ID-token
// claims and the configured role mapping.
func IdentityFromClaims(cfg Config, claims map[string]any) Principal {
	role := RoleViewer
	if values := ClaimValues(claims[cfg.RoleClaim]); len(values) > 0 {
		role = MapRole(values, cfg.Mapping())
	} else {
		role = MapRole(nil, cfg.Mapping())
	}

	username := firstString(claims, "preferred_username", "email", "sub")
	display := firstString(claims, "name", "preferred_username", "email")
	email := firstString(claims, "email")
	subject := firstString(claims, "sub")

	return Principal{
		Username:    username,
		DisplayName: display,
		Email:       email,
		Role:        role,
		Method:      MethodOIDC,
		Subject:     subject,
	}
}

func firstString(claims map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := claims[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
