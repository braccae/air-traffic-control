package smb_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/plugins/share/smb"
)

func TestValidateActionAliasesAndNormalization(t *testing.T) {
	p := smb.New()

	valid := []struct {
		action string
		opts   map[string]any
	}{
		{"smb", map[string]any{"name": "media", "path": "/srv/media"}},
		{" SMB ", map[string]any{"name": "media", "path": "/srv/media"}},
		{"delete", map[string]any{"name": "media"}},
		{"share", map[string]any{"shareName": "media", "sharePath": "/srv/media"}},
		{"reload", nil},
	}
	for _, tc := range valid {
		if err := p.ValidateAction(linuxFacts, tc.action, tc.opts); err != nil {
			t.Errorf("ValidateAction(%q) returned error: %v", tc.action, err)
		}
	}
}

func TestValidateActionRejectsUnnormalizedAliases(t *testing.T) {
	p := smb.New()

	if err := p.ValidateAction(linuxFacts, "share", map[string]any{"shareName": "   ", "sharePath": "/srv/media"}); err == nil {
		t.Error("expected blank shareName to leave the required name missing")
	}
	if err := p.ValidateAction(linuxFacts, "share", map[string]any{"shareName": 42, "sharePath": "/srv/media"}); err == nil {
		t.Error("expected non-string shareName to leave the required name missing")
	}
	if err := p.ValidateAction(linuxFacts, "share", map[string]any{"name": "media", "sharePath": 42}); err == nil {
		t.Error("expected non-string sharePath to leave the required path missing")
	}
	if err := p.ValidateAction(linuxFacts, "delete", map[string]any{}); err == nil {
		t.Error("expected delete alias without a name to fail")
	}
}

func TestValidateActionDoesNotMutateCallerOptions(t *testing.T) {
	opts := map[string]any{"shareName": " media ", "sharePath": "/srv/media"}
	if err := smb.New().ValidateAction(linuxFacts, "share", opts); err != nil {
		t.Fatalf("ValidateAction returned error: %v", err)
	}
	if _, ok := opts["name"]; ok {
		t.Error("expected ValidateAction to normalize a copy, not the caller map")
	}
	if opts["shareName"] != " media " {
		t.Errorf("expected caller values to be untouched, got %+v", opts)
	}
}

func TestValidateActionUnknownAction(t *testing.T) {
	err := smb.New().ValidateAction(linuxFacts, "explode", map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "unsupported smb action") {
		t.Fatalf("expected unsupported action error, got %v", err)
	}
}
