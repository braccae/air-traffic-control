package settingsframework_test

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

func TestMemoryStore_ValueConversions(t *testing.T) {
	store := settingsframework.NewMemoryStore()
	if err := store.Save("demo/page", map[string]any{
		"text":   "hello",
		"number": 42,
		"nil":    nil,
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	if got, ok := store.Value("demo/page", "text"); !ok || got != "hello" {
		t.Fatalf("Value(text) = %q, %v; want hello, true", got, ok)
	}
	if got, ok := store.Value("demo/page", "number"); !ok || got != "42" {
		t.Fatalf("Value(number) = %q, %v; want 42, true", got, ok)
	}
	if got, ok := store.Value("demo/page", "nil"); ok || got != "" {
		t.Fatalf("Value(nil) = %q, %v; want empty, false", got, ok)
	}
	if got, ok := store.Value("demo/page", "missing"); ok || got != "" {
		t.Fatalf("Value(missing) = %q, %v; want empty, false", got, ok)
	}
	if got, ok := store.Value("unknown/page", "text"); ok || got != "" {
		t.Fatalf("Value(unknown page) = %q, %v; want empty, false", got, ok)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestMemoryStore_LoadReturnsCopy(t *testing.T) {
	store := settingsframework.NewMemoryStore()
	if err := store.Save("demo/page", map[string]any{"field": "original"}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	loaded, err := store.Load("demo/page")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	loaded["field"] = "mutated"

	if got, _ := store.Value("demo/page", "field"); got != "original" {
		t.Fatalf("mutating a Load result changed the store: %q", got)
	}
}
