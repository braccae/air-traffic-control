package assistant

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
)

// ConfigStore persists the assistant provider configuration. Implementations
// must never persist an API key: the configuration only references a vault
// variable by name.
type ConfigStore interface {
	Load(ctx context.Context) (ProviderConfig, error)
	Save(ctx context.Context, cfg ProviderConfig) error
}

// MemoryConfigStore is an in-process store used by tests and by daemons that
// run without a SQLite file. It is not a mock of host state: it only holds the
// operator's configuration.
type MemoryConfigStore struct {
	mu  sync.Mutex
	cfg ProviderConfig
	set bool
}

// NewMemoryConfigStore returns an empty in-memory configuration store.
func NewMemoryConfigStore() *MemoryConfigStore { return &MemoryConfigStore{} }

// Load returns the stored configuration or the defaults.
func (s *MemoryConfigStore) Load(context.Context) (ProviderConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.set {
		return DefaultProviderConfig(), nil
	}
	return s.cfg, nil
}

// Save replaces the stored configuration.
func (s *MemoryConfigStore) Save(_ context.Context, cfg ProviderConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	s.set = true
	return nil
}

// SQLConfigStore persists the configuration in the shared hosts-cache SQLite
// database. Stored values are provider settings only; API keys are never
// written here (only the vault variable NAME that holds one).
type SQLConfigStore struct {
	db *sql.DB
}

// NewSQLConfigStore wraps an already-open database handle. The caller keeps
// ownership of the handle.
func NewSQLConfigStore(db *sql.DB) *SQLConfigStore { return &SQLConfigStore{db: db} }

const assistantSettingsTable = `CREATE TABLE IF NOT EXISTS assistant_settings (
	field      TEXT PRIMARY KEY,
	value      TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL DEFAULT (datetime('now'))
)`

func (s *SQLConfigStore) migrate() error {
	if _, err := s.db.Exec(assistantSettingsTable); err != nil {
		return fmt.Errorf("assistant settings migrate: %w", err)
	}
	return nil
}

// Load reads the persisted configuration and applies defaults.
func (s *SQLConfigStore) Load(ctx context.Context) (ProviderConfig, error) {
	if s == nil || s.db == nil {
		return ProviderConfig{}, fmt.Errorf("assistant settings store unavailable")
	}
	if err := s.migrate(); err != nil {
		return ProviderConfig{}, err
	}
	cfg := DefaultProviderConfig()
	rows, err := s.db.QueryContext(ctx, `SELECT field, value FROM assistant_settings`)
	if err != nil {
		return ProviderConfig{}, fmt.Errorf("read assistant settings: %w", err)
	}
	defer rows.Close()

	stored := map[string]string{}
	for rows.Next() {
		var field, raw string
		if err := rows.Scan(&field, &raw); err != nil {
			return ProviderConfig{}, fmt.Errorf("scan assistant settings: %w", err)
		}
		stored[field] = raw
	}
	if err := rows.Err(); err != nil {
		return ProviderConfig{}, err
	}

	if v, ok := decodeStored[string](stored, "provider"); ok && v != "" {
		cfg.Provider = v
	}
	if v, ok := decodeStored[string](stored, "model"); ok && v != "" {
		cfg.Model = v
	}
	if v, ok := decodeStored[string](stored, "baseUrl"); ok && v != "" {
		cfg.BaseURL = v
	}
	if v, ok := decodeStored[string](stored, "apiKeyVaultSecretId"); ok {
		cfg.APIKeyVaultSecretID = v
	}
	if v, ok := decodeStored[int](stored, "maxTokens"); ok {
		cfg.MaxTokens = v
	}
	if v, ok := decodeStored[float64](stored, "temperature"); ok {
		cfg.Temperature = v
	}
	if v, ok := decodeStored[string](stored, "systemPrompt"); ok {
		cfg.SystemPrompt = v
	}
	return cfg, nil
}

// decodeStored reads one JSON-encoded field from the settings rows.
func decodeStored[T any](stored map[string]string, field string) (T, bool) {
	var out T
	raw, ok := stored[field]
	if !ok {
		return out, false
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return out, false
	}
	return out, true
}

// Save upserts every persisted field in one transaction.
func (s *SQLConfigStore) Save(ctx context.Context, cfg ProviderConfig) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("assistant settings store unavailable")
	}
	if err := s.migrate(); err != nil {
		return err
	}
	fields, err := configFields(cfg)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin assistant settings tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for field, value := range fields {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO assistant_settings (field, value, updated_at)
			 VALUES (?, ?, datetime('now'))
			 ON CONFLICT(field) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			field, value,
		); err != nil {
			return fmt.Errorf("save assistant setting %s: %w", field, err)
		}
	}
	return tx.Commit()
}

// configFields marshals the config into the persisted field set.
func configFields(cfg ProviderConfig) (map[string]string, error) {
	out := map[string]string{}
	for field, v := range map[string]any{
		"provider":            cfg.Provider,
		"model":               cfg.Model,
		"baseUrl":             cfg.BaseURL,
		"apiKeyVaultSecretId": cfg.APIKeyVaultSecretID,
		"maxTokens":           cfg.MaxTokens,
		"temperature":         cfg.Temperature,
		"systemPrompt":        cfg.SystemPrompt,
	} {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("encode assistant setting %s: %w", field, err)
		}
		out[field] = string(raw)
	}
	return out, nil
}

// SecretResolver resolves a vault variable name to its plaintext value. The
// daemon wires this to the process-wide Ansible Vault resolver.
type SecretResolver interface {
	ResolveSecret(ctx context.Context, name string) (string, error)
}

// SecretResolverFunc adapts a function to SecretResolver.
type SecretResolverFunc func(ctx context.Context, name string) (string, error)

// ResolveSecret implements SecretResolver.
func (f SecretResolverFunc) ResolveSecret(ctx context.Context, name string) (string, error) {
	return f(ctx, name)
}

// ConfigService loads configuration and resolves credentials without ever
// exposing them.
type ConfigService struct {
	store       ConfigStore
	env         func(string) string
	vault       SecretResolver
	validateRef func(string) error
}

// ConfigServiceOptions wires a ConfigService.
type ConfigServiceOptions struct {
	Store       ConfigStore
	Env         func(string) string
	Vault       SecretResolver
	ValidateRef func(string) error
}

// NewConfigService builds the service. Env defaults to os.Getenv.
func NewConfigService(opts ConfigServiceOptions) *ConfigService {
	env := opts.Env
	if env == nil {
		env = os.Getenv
	}
	validate := opts.ValidateRef
	if validate == nil {
		validate = func(string) error { return nil }
	}
	return &ConfigService{store: opts.Store, env: env, vault: opts.Vault, validateRef: validate}
}

// envNamesFor returns the environment variables that may hold a key for the
// provider, most specific last. ATC_ASSISTANT_API_KEY always wins.
func envNamesFor(provider string) []string {
	switch provider {
	case ProviderOpenAI:
		return []string{"ATC_ASSISTANT_API_KEY", "OPENAI_API_KEY"}
	case ProviderAnthropic:
		return []string{"ATC_ASSISTANT_API_KEY", "ANTHROPIC_API_KEY"}
	case ProviderOllama:
		return []string{"ATC_ASSISTANT_API_KEY", "OLLAMA_API_KEY"}
	default:
		return []string{"ATC_ASSISTANT_API_KEY"}
	}
}

// resolveKey returns the key and its source without logging the value.
func (s *ConfigService) resolveKey(ctx context.Context, cfg ProviderConfig) (key, source, hint string, err error) {
	for _, name := range envNamesFor(cfg.Provider) {
		if v := strings.TrimSpace(s.env(name)); v != "" {
			return v, "env", name, nil
		}
	}
	if cfg.APIKeyVaultSecretID != "" {
		if s.vault == nil {
			return "", "", "", fmt.Errorf("assistant API key references vault variable %q but the vault resolver is not configured", cfg.APIKeyVaultSecretID)
		}
		v, err := s.vault.ResolveSecret(ctx, cfg.APIKeyVaultSecretID)
		if err != nil {
			return "", "", "", fmt.Errorf("resolve assistant API key from vault variable %q: %w", cfg.APIKeyVaultSecretID, err)
		}
		if strings.TrimSpace(v) != "" {
			return v, "vault", cfg.APIKeyVaultSecretID, nil
		}
	}
	return "", "none", "", nil
}

// Load returns the raw configuration, normalized with defaults. The
// ATC_ASSISTANT_BASE_URL environment variable overrides the stored base URL so
// a deployment can point at a local gateway without editing SQLite.
func (s *ConfigService) Load(ctx context.Context) (ProviderConfig, error) {
	if s.store == nil {
		return ProviderConfig{}, fmt.Errorf("assistant configuration store is not configured")
	}
	cfg, err := s.store.Load(ctx)
	if err != nil {
		return ProviderConfig{}, err
	}
	if v := strings.TrimSpace(s.env("ATC_ASSISTANT_BASE_URL")); v != "" {
		cfg.BaseURL = v
	}
	return NormalizeProviderConfig(cfg)
}

// View returns the credential-safe configuration for the settings UI.
func (s *ConfigService) View(ctx context.Context) (ProviderView, error) {
	cfg, err := s.Load(ctx)
	if err != nil {
		return ProviderView{}, err
	}
	_, source, hint, err := s.resolveKey(ctx, cfg)
	if err != nil {
		// A referenced vault variable that cannot be resolved is a real
		// misconfiguration: fail loudly instead of pretending no key is set.
		return ProviderView{}, err
	}
	view := ProviderView{
		ProviderConfig:   cfg,
		Providers:        Providers(),
		APIKeyConfigured: source != "none",
		APIKeySource:     source,
	}
	if source != "none" {
		view.APIKeyHint = hint
		if source == "vault" {
			view.APIKeyMasked = "•••••••• (vault: " + hint + ")"
		} else {
			view.APIKeyMasked = "•••••••• (env: " + hint + ")"
		}
	}
	return view, nil
}

// Save validates and persists cfg, then returns the new view.
func (s *ConfigService) Save(ctx context.Context, cfg ProviderConfig) (ProviderView, error) {
	if s.store == nil {
		return ProviderView{}, fmt.Errorf("assistant configuration store is not configured")
	}
	normalized, err := NormalizeProviderConfig(cfg)
	if err != nil {
		return ProviderView{}, err
	}
	if err := s.validateRef(normalized.APIKeyVaultSecretID); err != nil {
		return ProviderView{}, fmt.Errorf("assistant API key vault reference: %w", err)
	}
	if err := s.store.Save(ctx, normalized); err != nil {
		return ProviderView{}, err
	}
	return s.View(ctx)
}

// Resolve returns the runtime configuration with the plaintext key. Callers
// must never log the returned APIKey.
func (s *ConfigService) Resolve(ctx context.Context) (ResolvedProviderConfig, error) {
	cfg, err := s.Load(ctx)
	if err != nil {
		return ResolvedProviderConfig{}, err
	}
	key, source, _, err := s.resolveKey(ctx, cfg)
	if err != nil {
		return ResolvedProviderConfig{}, err
	}
	if key == "" {
		info, _ := ProviderInfoByID(cfg.Provider)
		if info.RequiresKey {
			return ResolvedProviderConfig{}, fmt.Errorf(
				"assistant provider %q has no API key: set %s or reference an Ansible Vault variable in Assistant settings",
				cfg.Provider, envNamesFor(cfg.Provider)[1],
			)
		}
	}
	if source == "" {
		source = "none"
	}
	return ResolvedProviderConfig{ProviderConfig: cfg, APIKey: key, APIKeySource: source}, nil
}
