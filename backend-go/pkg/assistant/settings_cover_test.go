package assistant

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	_ "modernc.org/sqlite"
)

// openSettingsDB returns a private in-memory SQLite handle. The pool is pinned
// to one connection so every statement sees the same database.
func openSettingsDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// failingConfigStore is a ConfigStore whose Load and Save can fail on demand.
type failingConfigStore struct {
	cfg     ProviderConfig
	loadErr error
	saveErr error
}

func (s failingConfigStore) Load(context.Context) (ProviderConfig, error) {
	if s.loadErr != nil {
		return ProviderConfig{}, s.loadErr
	}
	return s.cfg, nil
}

func (s failingConfigStore) Save(context.Context, ProviderConfig) error { return s.saveErr }

func TestSQLConfigStoreNilHandles(t *testing.T) {
	ctx := context.Background()

	var nilStore *SQLConfigStore
	if _, err := nilStore.Load(ctx); err == nil || !strings.Contains(err.Error(), "store unavailable") {
		t.Errorf("nil store Load error = %v, want store unavailable", err)
	}
	if err := nilStore.Save(ctx, DefaultProviderConfig()); err == nil || !strings.Contains(err.Error(), "store unavailable") {
		t.Errorf("nil store Save error = %v, want store unavailable", err)
	}

	nilDB := NewSQLConfigStore(nil)
	if _, err := nilDB.Load(ctx); err == nil || !strings.Contains(err.Error(), "store unavailable") {
		t.Errorf("nil db Load error = %v, want store unavailable", err)
	}
	if err := nilDB.Save(ctx, DefaultProviderConfig()); err == nil || !strings.Contains(err.Error(), "store unavailable") {
		t.Errorf("nil db Save error = %v, want store unavailable", err)
	}
}

func TestSQLConfigStoreClosedDatabase(t *testing.T) {
	ctx := context.Background()
	db := openSettingsDB(t)
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	store := NewSQLConfigStore(db)

	if _, err := store.Load(ctx); err == nil || !strings.Contains(err.Error(), "assistant settings migrate") {
		t.Errorf("Load on closed db = %v, want migrate error", err)
	}
	if err := store.Save(ctx, DefaultProviderConfig()); err == nil || !strings.Contains(err.Error(), "assistant settings migrate") {
		t.Errorf("Save on closed db = %v, want migrate error", err)
	}
}

func TestSQLConfigStoreLoadSkipsUndecodableFields(t *testing.T) {
	db := openSettingsDB(t)
	if _, err := db.Exec(`CREATE TABLE assistant_settings (
		field TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL DEFAULT (datetime('now')))`); err != nil {
		t.Fatalf("create settings table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO assistant_settings (field, value)
		VALUES ('provider', 'not-json'), ('model', '"stored-model"')`); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	cfg, err := NewSQLConfigStore(db).Load(context.Background())
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Provider != ProviderOllama {
		t.Errorf("undecodable provider overrode the default: %q", cfg.Provider)
	}
	if cfg.Model != "stored-model" {
		t.Errorf("decodable model = %q, want stored-model", cfg.Model)
	}
}

func TestSQLConfigStoreLoadScanError(t *testing.T) {
	db := openSettingsDB(t)
	// A nullable value column lets the test store a NULL, which cannot scan
	// into the *string the loader reads.
	if _, err := db.Exec(`CREATE TABLE assistant_settings (field TEXT PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatalf("create settings table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO assistant_settings (field, value) VALUES ('provider', NULL)`); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	if _, err := NewSQLConfigStore(db).Load(context.Background()); err == nil || !strings.Contains(err.Error(), "scan assistant settings") {
		t.Errorf("Load scan error = %v, want scan assistant settings", err)
	}
}

func TestSQLConfigStoreSaveExecError(t *testing.T) {
	db := openSettingsDB(t)
	// The pre-existing table makes migrate a no-op while its CHECK constraint
	// rejects every upsert.
	if _, err := db.Exec(`CREATE TABLE assistant_settings (
		field TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '' CHECK (value = 'never'),
		updated_at TEXT NOT NULL DEFAULT (datetime('now')))`); err != nil {
		t.Fatalf("create settings table: %v", err)
	}

	err := NewSQLConfigStore(db).Save(context.Background(), DefaultProviderConfig())
	if err == nil || !strings.Contains(err.Error(), "save assistant setting") {
		t.Errorf("Save exec error = %v, want save assistant setting", err)
	}
}

func TestSQLConfigStoreSaveRejectsNaN(t *testing.T) {
	// json.Marshal rejects NaN, so configFields fails before the transaction.
	err := NewSQLConfigStore(openSettingsDB(t)).Save(context.Background(), ProviderConfig{Temperature: math.NaN()})
	if err == nil || !strings.Contains(err.Error(), "encode assistant setting") {
		t.Errorf("Save NaN error = %v, want encode assistant setting", err)
	}
}

// scriptedSettingsDriver forces database/sql seam failures that SQLite cannot
// produce deterministically: a refused query, an error mid-rows and a refused
// transaction begin.
type scriptedSettingsDriver struct {
	queryErr error
	beginErr error
	rowErr   error
}

func (d *scriptedSettingsDriver) Open(string) (driver.Conn, error) {
	return &scriptedSettingsConn{d: d}, nil
}

type scriptedSettingsConn struct{ d *scriptedSettingsDriver }

func (c *scriptedSettingsConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("scripted settings driver: Prepare is not supported")
}
func (c *scriptedSettingsConn) Close() error { return nil }
func (c *scriptedSettingsConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *scriptedSettingsConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	if c.d.beginErr != nil {
		return nil, c.d.beginErr
	}
	return scriptedSettingsTx{}, nil
}
func (c *scriptedSettingsConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}
func (c *scriptedSettingsConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	if c.d.queryErr != nil {
		return nil, c.d.queryErr
	}
	return &scriptedSettingsRows{d: c.d}, nil
}

type scriptedSettingsTx struct{}

func (scriptedSettingsTx) Commit() error   { return nil }
func (scriptedSettingsTx) Rollback() error { return nil }

type scriptedSettingsRows struct {
	d    *scriptedSettingsDriver
	sent bool
}

func (r *scriptedSettingsRows) Columns() []string { return []string{"field", "value"} }
func (r *scriptedSettingsRows) Close() error      { return nil }
func (r *scriptedSettingsRows) Next(dest []driver.Value) error {
	if !r.sent {
		r.sent = true
		dest[0], dest[1] = "provider", `"openai"`
		return nil
	}
	if r.d.rowErr != nil {
		return r.d.rowErr
	}
	return io.EOF
}

// scriptedSettingsDriverSeq numbers each registration so reruns of the package
// (-count>1) never panic with a duplicate driver name, while every scripted
// driver instance stays isolated.
var scriptedSettingsDriverSeq atomic.Uint64

func openScriptedSettingsDB(t *testing.T, d *scriptedSettingsDriver) *sql.DB {
	t.Helper()
	name := "scripted-settings-" + strconv.FormatUint(scriptedSettingsDriverSeq.Add(1), 10)
	sql.Register(name, d)
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("open scripted driver: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestSQLConfigStoreSeamErrors(t *testing.T) {
	ctx := context.Background()
	t.Run("query", func(t *testing.T) {
		store := NewSQLConfigStore(openScriptedSettingsDB(t, &scriptedSettingsDriver{queryErr: errors.New("query refused")}))
		if _, err := store.Load(ctx); err == nil || !strings.Contains(err.Error(), "read assistant settings") {
			t.Errorf("Load query error = %v, want read assistant settings", err)
		}
	})
	t.Run("rows", func(t *testing.T) {
		store := NewSQLConfigStore(openScriptedSettingsDB(t, &scriptedSettingsDriver{rowErr: errors.New("rows broke")}))
		if _, err := store.Load(ctx); err == nil || !strings.Contains(err.Error(), "rows broke") {
			t.Errorf("Load rows error = %v, want rows broke", err)
		}
	})
	t.Run("begin", func(t *testing.T) {
		store := NewSQLConfigStore(openScriptedSettingsDB(t, &scriptedSettingsDriver{beginErr: errors.New("begin refused")}))
		if err := store.Save(ctx, DefaultProviderConfig()); err == nil || !strings.Contains(err.Error(), "begin assistant settings tx") {
			t.Errorf("Save begin error = %v, want begin assistant settings tx", err)
		}
	})
}

func TestNewConfigServiceDefaultsToProcessEnv(t *testing.T) {
	t.Setenv("ATC_ASSISTANT_BASE_URL", "http://process-env.invalid:8080/v1")
	svc := NewConfigService(ConfigServiceOptions{Store: NewMemoryConfigStore()})
	cfg, err := svc.Load(context.Background())
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.BaseURL != "http://process-env.invalid:8080/v1" {
		t.Errorf("base URL = %q, want the process environment value", cfg.BaseURL)
	}
}

func TestEnvNamesForUnknownProvider(t *testing.T) {
	names := envNamesFor("gemini")
	if len(names) != 1 || names[0] != "ATC_ASSISTANT_API_KEY" {
		t.Errorf("envNamesFor(unknown) = %v, want [ATC_ASSISTANT_API_KEY]", names)
	}
}

func TestConfigServiceNilStore(t *testing.T) {
	ctx := context.Background()
	svc := NewConfigService(ConfigServiceOptions{})
	if _, err := svc.Load(ctx); err == nil || !strings.Contains(err.Error(), "store is not configured") {
		t.Errorf("Load error = %v, want store is not configured", err)
	}
	if _, err := svc.Save(ctx, ProviderConfig{}); err == nil || !strings.Contains(err.Error(), "store is not configured") {
		t.Errorf("Save error = %v, want store is not configured", err)
	}
}

func TestConfigServiceLoadStoreError(t *testing.T) {
	boom := errors.New("store offline")
	svc := NewConfigService(ConfigServiceOptions{Store: failingConfigStore{loadErr: boom}})
	if _, err := svc.Load(context.Background()); !errors.Is(err, boom) {
		t.Errorf("Load error = %v, want %v", err, boom)
	}
	if _, err := svc.View(context.Background()); !errors.Is(err, boom) {
		t.Errorf("View error = %v, want %v", err, boom)
	}
}

func TestConfigServiceViewVaultErrors(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryConfigStore()
	if err := store.Save(ctx, ProviderConfig{Provider: ProviderOllama, APIKeyVaultSecretID: "assistant_api_key"}); err != nil {
		t.Fatalf("seed store: %v", err)
	}

	svc := NewConfigService(ConfigServiceOptions{Store: store, Env: func(string) string { return "" }})
	if _, err := svc.View(ctx); err == nil || !strings.Contains(err.Error(), "vault resolver is not configured") {
		t.Errorf("View without vault = %v, want vault resolver is not configured", err)
	}

	boom := errors.New("vault sealed")
	svc = NewConfigService(ConfigServiceOptions{
		Store: store,
		Env:   func(string) string { return "" },
		Vault: SecretResolverFunc(func(context.Context, string) (string, error) { return "", boom }),
	})
	if _, err := svc.View(ctx); !errors.Is(err, boom) {
		t.Errorf("View vault error = %v, want %v", err, boom)
	}
}

func TestConfigServiceSaveValidateRefError(t *testing.T) {
	boom := errors.New("unknown vault variable")
	svc := NewConfigService(ConfigServiceOptions{
		Store:       NewMemoryConfigStore(),
		Env:         func(string) string { return "" },
		ValidateRef: func(string) error { return boom },
	})
	_, err := svc.Save(context.Background(), ProviderConfig{Provider: ProviderOllama, APIKeyVaultSecretID: "missing"})
	if !errors.Is(err, boom) {
		t.Errorf("Save error = %v, want %v", err, boom)
	}
}

func TestConfigServiceSaveStoreError(t *testing.T) {
	boom := errors.New("disk full")
	svc := NewConfigService(ConfigServiceOptions{Store: failingConfigStore{saveErr: boom}, Env: func(string) string { return "" }})
	if _, err := svc.Save(context.Background(), ProviderConfig{Provider: ProviderOllama}); !errors.Is(err, boom) {
		t.Errorf("Save error = %v, want %v", err, boom)
	}
}

func TestConfigServiceResolveErrors(t *testing.T) {
	ctx := context.Background()
	loadErr := errors.New("store offline")
	svc := NewConfigService(ConfigServiceOptions{Store: failingConfigStore{loadErr: loadErr}})
	if _, err := svc.Resolve(ctx); !errors.Is(err, loadErr) {
		t.Errorf("Resolve load error = %v, want %v", err, loadErr)
	}

	store := NewMemoryConfigStore()
	if err := store.Save(ctx, ProviderConfig{Provider: ProviderOllama, APIKeyVaultSecretID: "assistant_api_key"}); err != nil {
		t.Fatalf("seed store: %v", err)
	}
	vaultErr := errors.New("vault sealed")
	svc = NewConfigService(ConfigServiceOptions{
		Store: store,
		Env:   func(string) string { return "" },
		Vault: SecretResolverFunc(func(context.Context, string) (string, error) { return "", vaultErr }),
	})
	if _, err := svc.Resolve(ctx); !errors.Is(err, vaultErr) {
		t.Errorf("Resolve vault error = %v, want %v", err, vaultErr)
	}
}
