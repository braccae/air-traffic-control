package settingsframework_test

import (
	"errors"
	"path/filepath"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

// stubStore is a Store whose failure modes can be selected per test so the
// adapter's error branches are exercised without a real database.
type stubStore struct {
	loadErr error
	saveErr error
}

func (s *stubStore) Load(string) (map[string]any, error) { return nil, s.loadErr }
func (s *stubStore) Save(string, map[string]any) error   { return s.saveErr }
func (s *stubStore) Value(string, string) (string, bool) { return "", false }
func (s *stubStore) Close() error                        { return nil }

func TestStoreAdapter_NilStoreFallsBackToGlobal(t *testing.T) {
	old := plugin.GlobalSettingsStore()
	t.Cleanup(func() { plugin.SetGlobalSettingsStore(old) })

	// No explicit store and no process-wide store: read paths degrade to empty
	// results while writes report the store as unavailable.
	plugin.SetGlobalSettingsStore(nil)
	adapter := settingsframework.NewStoreAdapter(nil)

	if got := adapter.Underlying(); got != nil {
		t.Fatalf("Underlying() = %v, want nil without a global store", got)
	}
	values, err := adapter.Load("demo/page")
	if err != nil {
		t.Fatalf("Load without store: %v", err)
	}
	if len(values) != 0 {
		t.Fatalf("Load without store = %v, want empty map", values)
	}
	if err := adapter.Save("demo/page", map[string]any{"a": 1}); err == nil {
		t.Fatal("Save without store should fail")
	}
	if _, ok := adapter.Value("demo/page", "a"); ok {
		t.Fatal("Value without store should report unset")
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("Close without explicit store: %v", err)
	}

	// With a process-wide store installed the adapter resolves to it
	// dynamically on every operation.
	global, err := plugin.NewSettingsStore(filepath.Join(t.TempDir(), "global-settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	defer global.Close()
	plugin.SetGlobalSettingsStore(global)

	if got := adapter.Underlying(); got != global {
		t.Fatalf("Underlying() = %v, want the global store", got)
	}
	if err := adapter.Save("demo/page", map[string]any{"a": "b"}); err != nil {
		t.Fatalf("Save through global store: %v", err)
	}
	if got, ok := adapter.Value("demo/page", "a"); !ok || got != "b" {
		t.Fatalf("Value through global store = %q, %v; want b, true", got, ok)
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("Close must not close the borrowed global store: %v", err)
	}
}

func TestNewSQLiteStoreAdapter_InvalidPath(t *testing.T) {
	// A directory cannot be used as a SQLite database, so opening the store
	// fails and the adapter reports the error instead of a half-initialized
	// value.
	adapter, raw, err := settingsframework.NewSQLiteStoreAdapter(t.TempDir())
	if err == nil {
		if adapter != nil {
			_ = adapter.Close()
		}
		if raw != nil {
			_ = raw.Close()
		}
		t.Fatal("expected NewSQLiteStoreAdapter to reject a directory path")
	}
	if adapter != nil || raw != nil {
		t.Fatalf("on error adapter=%v raw=%v, want both nil", adapter, raw)
	}
}

func TestStoreAdapter_ErrorPropagation(t *testing.T) {
	page := buildResticSettingsPage().SettingsPage
	boom := errors.New("boom")
	adapter := settingsframework.NewStoreAdapter(&stubStore{loadErr: boom, saveErr: boom})

	if _, err := adapter.EffectiveValues(page); !errors.Is(err, boom) {
		t.Fatalf("EffectiveValues error = %v, want %v", err, boom)
	}

	if _, err := adapter.ValidateAndSave(page, map[string]any{"repoPath": "/srv/restic"}); !errors.Is(err, boom) {
		t.Fatalf("ValidateAndSave save error = %v, want %v", err, boom)
	}

	// Coercion failures short-circuit before the store is touched.
	if _, err := adapter.ValidateAndSaveScoped(newapi.SettingsScopeNode, "node-a", page, map[string]any{"repoPath": ""}); err == nil {
		t.Fatal("ValidateAndSaveScoped should reject an empty required field")
	}

	if _, err := adapter.ValidateAndSaveScoped(newapi.SettingsScopeNode, "node-a", page, map[string]any{"repoPath": "/srv/restic"}); !errors.Is(err, boom) {
		t.Fatalf("ValidateAndSaveScoped save error = %v, want %v", err, boom)
	}
}

func TestStoreAdapter_DefaultFallbacksAndSecrets(t *testing.T) {
	adapter := settingsframework.NewStoreAdapter(settingsframework.NewMemoryStore())

	if got := adapter.StringOrDefault("demo/page", "missing", "fallback"); got != "fallback" {
		t.Fatalf("StringOrDefault = %q, want fallback", got)
	}
	if got := adapter.IntOrDefault("demo/page", "missing", 7); got != 7 {
		t.Fatalf("IntOrDefault = %d, want 7", got)
	}
	if got := adapter.BoolOrDefault("demo/page", "missing", true); got != true {
		t.Fatalf("BoolOrDefault = %v, want true", got)
	}

	if _, ok := adapter.SecretValue("demo/page", "missing"); ok {
		t.Fatal("SecretValue for an unset field should report false")
	}
	if err := adapter.Save("demo/page", map[string]any{
		"masked": plugin.MaskedSecretValue("masked"),
		"blank":  "   ",
		"real":   "  plaintext-secret  ",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, ok := adapter.SecretValue("demo/page", "masked"); ok {
		t.Fatal("SecretValue must not return a mask placeholder")
	}
	if _, ok := adapter.SecretValue("demo/page", "blank"); ok {
		t.Fatal("SecretValue must not return a blank value")
	}
	if got, ok := adapter.SecretValue("demo/page", "real"); !ok || got != "plaintext-secret" {
		t.Fatalf("SecretValue = %q, %v; want trimmed plaintext", got, ok)
	}

	// Scoped loads share the same keying as scoped saves.
	if err := adapter.SaveScoped(newapi.SettingsScopeNode, "node-a", "demo/page", map[string]any{"field": "node-value"}); err != nil {
		t.Fatalf("SaveScoped: %v", err)
	}
	loaded, err := adapter.LoadScoped(newapi.SettingsScopeNode, "node-a", "demo/page")
	if err != nil {
		t.Fatalf("LoadScoped: %v", err)
	}
	if got := loaded["field"]; got != "node-value" {
		t.Fatalf("LoadScoped field = %v, want node-value", got)
	}
}
