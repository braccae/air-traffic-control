package secrets

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// resetDefault installs a clean process-wide resolver for the duration of a test.
func resetDefault(t *testing.T) {
	t.Helper()
	SetDefault(nil)
	t.Cleanup(func() { SetDefault(nil) })
}

func TestPackageExists(t *testing.T) {
	resetDefault(t)
	if _, err := Exists("k"); err == nil {
		t.Error("Exists without a default resolver should error")
	}

	store := newFakeStore()
	store.set("k", "block", 1)
	SetDefault(NewResolver(Options{Store: store}))

	if ok, err := Exists("k"); err != nil || !ok {
		t.Errorf("Exists(k) = %v, %v; want true, nil", ok, err)
	}
	if ok, err := Exists("missing"); err != nil || ok {
		t.Errorf("Exists(missing) = %v, %v; want false, nil", ok, err)
	}

	store.getErr = errors.New("db gone")
	if _, err := Exists("k"); err == nil || !strings.Contains(err.Error(), "db gone") {
		t.Errorf("Exists should propagate the store error, got %v", err)
	}
}

func TestPackageInvalidate(t *testing.T) {
	resetDefault(t)
	Invalidate("k") // no default resolver: must not panic

	store := newFakeStore()
	store.set("k", "block", 1)
	decryptCalls := 0
	SetDefault(NewResolver(Options{
		Store: store,
		Decrypt: func(context.Context, string, string) (string, error) {
			decryptCalls++
			return "value", nil
		},
	}))
	if _, err := Resolve(context.Background(), "k"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	Invalidate("k")
	if _, err := Resolve(context.Background(), "k"); err != nil {
		t.Fatalf("Resolve after Invalidate: %v", err)
	}
	if decryptCalls != 2 {
		t.Errorf("decrypt calls = %d, want 2 after invalidation", decryptCalls)
	}
}

func TestValidateRef(t *testing.T) {
	resetDefault(t)

	// Empty references and the no-resolver mode are accepted.
	if err := ValidateRef("   "); err != nil {
		t.Errorf("ValidateRef(blank) = %v, want nil", err)
	}
	if err := ValidateRef("anything"); err != nil {
		t.Errorf("ValidateRef without a resolver should skip validation, got %v", err)
	}

	store := newFakeStore()
	store.set("known", "block", 1)
	SetDefault(NewResolver(Options{Store: store}))

	if err := ValidateRef(" known "); err != nil {
		t.Errorf("ValidateRef(known) = %v, want nil", err)
	}

	var nf *NotFoundError
	if err := ValidateRef("unknown"); !errors.As(err, &nf) {
		t.Errorf("ValidateRef(unknown) = %v, want NotFoundError", err)
	} else if nf.Name != "unknown" {
		t.Errorf("NotFoundError.Name = %q, want unknown", nf.Name)
	}

	store.getErr = errors.New("db offline")
	if err := ValidateRef("known"); err == nil || !strings.Contains(err.Error(), "db offline") {
		t.Errorf("ValidateRef should propagate the store error, got %v", err)
	}
}
