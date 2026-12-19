package assistant_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/assistant"

	_ "modernc.org/sqlite"
)

func TestNormalizeProviderConfigDefaults(t *testing.T) {
	cfg, err := assistant.NormalizeProviderConfig(assistant.ProviderConfig{})
	if err != nil {
		t.Fatalf("normalize empty config: %v", err)
	}
	if cfg.Provider != assistant.ProviderOllama {
		t.Errorf("provider = %q, want ollama", cfg.Provider)
	}
	if cfg.Model == "" || cfg.BaseURL == "" {
		t.Errorf("expected provider defaults, got %+v", cfg)
	}
	if cfg.MaxTokens != 2048 {
		t.Errorf("maxTokens = %d, want 2048", cfg.MaxTokens)
	}
}

func TestNormalizeProviderConfigRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		cfg  assistant.ProviderConfig
		want string
	}{
		{"unknown provider", assistant.ProviderConfig{Provider: "gemini"}, "unknown assistant provider"},
		{"bad url", assistant.ProviderConfig{Provider: "openai", BaseURL: "ftp://example.com"}, "http(s)"},
		{"relative url", assistant.ProviderConfig{Provider: "openai", BaseURL: "localhost:11434"}, "http(s)"},
		{"tokens too small", assistant.ProviderConfig{Provider: "ollama", MaxTokens: 4}, "maxTokens"},
		{"tokens too big", assistant.ProviderConfig{Provider: "ollama", MaxTokens: 99999}, "maxTokens"},
		{"temperature", assistant.ProviderConfig{Provider: "ollama", Temperature: 3}, "temperature"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := assistant.NormalizeProviderConfig(tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestSQLConfigStoreRoundTrip(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	store := assistant.NewSQLConfigStore(db)
	ctx := context.Background()

	loaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	if loaded.Provider != assistant.ProviderOllama {
		t.Errorf("default provider = %q", loaded.Provider)
	}

	cfg := assistant.ProviderConfig{
		Provider:            assistant.ProviderAnthropic,
		Model:               "claude-test",
		BaseURL:             "https://example.invalid",
		APIKeyVaultSecretID: "assistant_api_key",
		MaxTokens:           512,
		Temperature:         0.5,
		SystemPrompt:        "Prefer short answers.",
	}
	if err := store.Save(ctx, cfg); err != nil {
		t.Fatalf("save: %v", err)
	}
	reloaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.Provider != cfg.Provider || reloaded.Model != cfg.Model ||
		reloaded.BaseURL != cfg.BaseURL || reloaded.APIKeyVaultSecretID != cfg.APIKeyVaultSecretID ||
		reloaded.MaxTokens != cfg.MaxTokens || reloaded.Temperature != cfg.Temperature ||
		reloaded.SystemPrompt != cfg.SystemPrompt {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", reloaded, cfg)
	}

	// A key value must never be persisted: the only key-related column is the
	// vault variable reference.
	rows, err := db.Query(`SELECT field, value FROM assistant_settings`)
	if err != nil {
		t.Fatalf("query settings: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var field, value string
		if err := rows.Scan(&field, &value); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if strings.Contains(strings.ToLower(field), "apikey") && field != "apiKeyVaultSecretId" {
			t.Errorf("unexpected API key column persisted: %s", field)
		}
		if strings.Contains(value, "sk-") {
			t.Errorf("field %s persisted what looks like a raw API key", field)
		}
	}
}

func TestConfigViewMasksEnvironmentKey(t *testing.T) {
	const secret = "sk-super-secret-value"
	svc := assistant.NewConfigService(assistant.ConfigServiceOptions{
		Store: assistant.NewMemoryConfigStore(),
		Env: func(name string) string {
			if name == "OPENAI_API_KEY" {
				return secret
			}
			return ""
		},
	})

	cfg := assistant.ProviderConfig{Provider: assistant.ProviderOpenAI}
	if _, err := svc.Save(context.Background(), cfg); err != nil {
		t.Fatalf("save: %v", err)
	}
	view, err := svc.View(context.Background())
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	if !view.APIKeyConfigured || view.APIKeySource != "env" {
		t.Fatalf("expected env key, got configured=%v source=%q", view.APIKeyConfigured, view.APIKeySource)
	}
	if strings.Contains(view.APIKeyMasked, secret) || strings.Contains(view.APIKeyHint, secret) {
		t.Fatalf("view leaked the key: %+v", view)
	}
	if !strings.Contains(view.APIKeyMasked, "OPENAI_API_KEY") {
		t.Errorf("mask should name the env var, got %q", view.APIKeyMasked)
	}
}

func TestConfigViewMasksVaultKey(t *testing.T) {
	resolver := assistant.SecretResolverFunc(func(_ context.Context, name string) (string, error) {
		if name != "assistant_key" {
			return "", errors.New("missing")
		}
		return "vault-secret", nil
	})
	svc := assistant.NewConfigService(assistant.ConfigServiceOptions{
		Store: assistant.NewMemoryConfigStore(),
		Env:   func(string) string { return "" },
		Vault: resolver,
	})
	if _, err := svc.Save(context.Background(), assistant.ProviderConfig{
		Provider:            assistant.ProviderAnthropic,
		APIKeyVaultSecretID: "assistant_key",
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	view, err := svc.View(context.Background())
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	if view.APIKeySource != "vault" || !strings.Contains(view.APIKeyMasked, "vault: assistant_key") {
		t.Fatalf("expected vault mask, got %+v", view)
	}
	if strings.Contains(view.APIKeyMasked, "vault-secret") {
		t.Fatal("view leaked the vault key")
	}
}

func TestConfigBaseURLFromEnvironment(t *testing.T) {
	svc := assistant.NewConfigService(assistant.ConfigServiceOptions{
		Store: assistant.NewMemoryConfigStore(),
		Env: func(name string) string {
			if name == "ATC_ASSISTANT_BASE_URL" {
				return "http://gateway.internal:8080/v1"
			}
			return ""
		},
	})
	cfg, err := svc.Load(context.Background())
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.BaseURL != "http://gateway.internal:8080/v1" {
		t.Fatalf("base URL = %q", cfg.BaseURL)
	}
}

func TestConfigResolveRequiresKeyForHostedProviders(t *testing.T) {
	svc := assistant.NewConfigService(assistant.ConfigServiceOptions{
		Store: assistant.NewMemoryConfigStore(),
		Env:   func(string) string { return "" },
	})
	if _, err := svc.Save(context.Background(), assistant.ProviderConfig{Provider: assistant.ProviderOpenAI}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := svc.Resolve(context.Background()); err == nil || !strings.Contains(err.Error(), "no API key") {
		t.Fatalf("expected missing-key error, got %v", err)
	}

	// Ollama needs no key for a local server.
	if _, err := svc.Save(context.Background(), assistant.ProviderConfig{Provider: assistant.ProviderOllama}); err != nil {
		t.Fatalf("save ollama: %v", err)
	}
	resolved, err := svc.Resolve(context.Background())
	if err != nil {
		t.Fatalf("resolve ollama: %v", err)
	}
	if resolved.APIKey != "" || resolved.APIKeySource != "none" {
		t.Errorf("ollama resolved with key source %q", resolved.APIKeySource)
	}
}
