package auth

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

func TestBootstrapFromEnv(t *testing.T) {
	clearAdminEnv := func(t *testing.T) {
		t.Helper()
		t.Setenv(EnvAdminPassword, "")
		t.Setenv(EnvAdminPasswordFile, "")
	}
	const valid = "a-long-enough-password"

	t.Run("nothing configured", func(t *testing.T) {
		clearAdminEnv(t)
		env := newCoverEnv(t, func(o *Options) { o.Settings = nil })
		if err := env.api.BootstrapFromEnv(t.Context()); err != nil {
			t.Fatalf("BootstrapFromEnv: %v", err)
		}
		if n, _ := env.mem.CountUsers(t.Context()); n != 0 {
			t.Fatalf("users = %d, want 0", n)
		}
	})
	t.Run("existing user untouched", func(t *testing.T) {
		clearAdminEnv(t)
		t.Setenv(EnvAdminPassword, valid)
		env := newCoverEnv(t)
		seedUser(t, env.mem, "root", RoleAdmin)
		if err := env.api.BootstrapFromEnv(t.Context()); err != nil {
			t.Fatalf("BootstrapFromEnv: %v", err)
		}
		if u, _, _ := env.mem.GetUser(t.Context(), "root"); u.PasswordHash != "hash:pw-root" {
			t.Fatalf("existing user was overwritten: %+v", u)
		}
	})
	cases := []struct {
		name     string
		password string
		setup    func(*coverEnv)
	}{
		{"short password", "short", nil},
		{"hash error", valid, func(e *coverEnv) {
			e.api.hashPassword = func(string) (string, error) { return "", errors.New("hash boom") }
		}},
		{"upsert error", valid, func(e *coverEnv) { e.store.upsertErr = errors.New("upsert boom") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearAdminEnv(t)
			t.Setenv(EnvAdminPassword, tc.password)
			env := newCoverEnv(t)
			if tc.setup != nil {
				tc.setup(env)
			}
			err := env.api.BootstrapFromEnv(t.Context())
			if err == nil {
				t.Fatal("BootstrapFromEnv succeeded, want an error")
			}
			if tc.name == "short password" && !strings.Contains(err.Error(), EnvAdminPassword) {
				t.Fatalf("error = %v, want it to name %s", err, EnvAdminPassword)
			}
			if n, _ := env.mem.CountUsers(t.Context()); n != 0 {
				t.Fatalf("users = %d after a failed bootstrap", n)
			}
		})
	}
	t.Run("creates the admin with a hash", func(t *testing.T) {
		clearAdminEnv(t)
		t.Setenv(EnvAdminPassword, valid)
		env := newCoverEnv(t)
		if err := env.api.BootstrapFromEnv(t.Context()); err != nil {
			t.Fatalf("BootstrapFromEnv: %v", err)
		}
		u, ok, _ := env.mem.GetUser(t.Context(), "admin")
		if !ok || u.Role != RoleAdmin || u.DisplayName != "Local Administrator" || !u.CreatedAt.Equal(env.api.now()) || !u.UpdatedAt.Equal(env.api.now()) {
			t.Fatalf("user = %+v, ok=%v", u, ok)
		}
		if u.PasswordHash == valid || u.PasswordHash != "hash:"+valid {
			t.Fatalf("password hash = %q", u.PasswordHash)
		}
	})
}

func TestClientSecret(t *testing.T) {
	resolver := func(secret string, err error) SecretResolver {
		return func(context.Context, string) (string, error) { return secret, err }
	}
	cases := []struct {
		name    string
		env     string
		vault   string
		resolve SecretResolver
		want    string
		wantErr string
	}{
		{"environment wins", "from-env", "oidc/secret", resolver("from-vault", nil), "from-env", ""},
		{"empty vault variable", "", "", nil, "", ""},
		{"configured without resolver", "", "oidc/secret", nil, "", "oidc/secret"},
		{"resolver error is wrapped", "", "oidc/secret", resolver("", errors.New("vault sealed")), "", "vault sealed"},
		{"resolver success", "", " oidc/secret ", resolver("vault-secret", nil), "vault-secret", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvOIDCClientSecret, tc.env)
			env := newCoverEnv(t, func(o *Options) {
				mem := settingsframework.NewMemoryStore()
				// The memory store never fails; a wrong saved value fails the assertion.
				_ = mem.Save(SettingsPageID, map[string]any{"clientSecretVaultVar": tc.vault})
				o.Settings = settingsframework.NewStoreAdapter(mem)
				o.ResolveSecret = tc.resolve
			})
			got, err := env.api.clientSecret(t.Context())
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("clientSecret = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// TestStartReturnsOnCancel asserts the cleanup goroutine exits when the
// context is cancelled. The ticker branch is a documented ceiling: it fires
// after a real hour and the ticker is not injectable.
func TestStartReturnsOnCancel(t *testing.T) {
	env := newCoverEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	env.api.Start(ctx)
	waitForStartGoroutine(t, true)
	cancel()
	waitForStartGoroutine(t, false)
}

func waitForStartGoroutine(t *testing.T, present bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for startGoroutineRunning() != present {
		if time.Now().After(deadline) {
			t.Fatalf("auth Start goroutine present = %v, want %v", !present, present)
		}
		time.Sleep(time.Millisecond)
	}
}

func startGoroutineRunning() bool {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return bytes.Contains(buf[:n], []byte("(*API).Start.func1"))
}

func TestAuthRequiredEmergencyOverride(t *testing.T) {
	t.Setenv(EnvAuthDisabled, "true")
	env := newCoverEnv(t)
	if env.api.AuthRequired() {
		t.Fatal("ATC_AUTH_DISABLED must disable authentication")
	}
}
