package dhcpdns

// Ceilings in mutations.go that no offline input can reach:
//
// mutations.go:170 - the post-switch `return nil` in ValidateAction is
// unreachable. The spec loop only runs its body when spec.Name equals the
// normalized action, and ManagementActions declares exactly add_dns_record,
// remove_dns_record and set_blocking, each of which matches one of the three
// switch cases and returns from inside it. No action can match a spec and fall
// through the switch.

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestActionsProjectsManagementActions(t *testing.T) {
	p := New()
	management := p.ManagementActions()
	actions := p.Actions()
	if len(actions) != len(management) {
		t.Fatalf("Actions() returned %d specs, ManagementActions() returned %d", len(actions), len(management))
	}
	for i, spec := range management {
		if !reflect.DeepEqual(actions[i], spec.ActionSpec) {
			t.Errorf("Actions()[%d] = %+v, want %+v", i, actions[i], spec.ActionSpec)
		}
	}
}

func TestOptStringNilAndNonString(t *testing.T) {
	if got := optString(nil, "name"); got != "" {
		t.Errorf("optString(nil) = %q, want empty", got)
	}
	if got := optString(map[string]any{"name": 42}, "name"); got != "" {
		t.Errorf("optString(non-string) = %q, want empty", got)
	}
	if got := optString(map[string]any{"name": "  nas.lan  "}, "name"); got != "nas.lan" {
		t.Errorf("optString(string) = %q, want the trimmed value", got)
	}
}

func TestOptBoolSpellings(t *testing.T) {
	if v, ok := optBool(nil, "enabled"); v || ok {
		t.Errorf("optBool(nil) = (%v, %v), want (false, false)", v, ok)
	}

	for _, raw := range []string{"true", "1", "yes", "on", "enabled", "TRUE", " Yes "} {
		if v, ok := optBool(map[string]any{"enabled": raw}, "enabled"); !ok || !v {
			t.Errorf("optBool(%q) = (%v, %v), want (true, true)", raw, v, ok)
		}
	}
	for _, raw := range []string{"false", "0", "no", "off", "disabled", "FALSE", " Off "} {
		if v, ok := optBool(map[string]any{"enabled": raw}, "enabled"); !ok || v {
			t.Errorf("optBool(%q) = (%v, %v), want (false, true)", raw, v, ok)
		}
	}
	if v, ok := optBool(map[string]any{"enabled": "maybe"}, "enabled"); v || ok {
		t.Errorf("optBool(maybe) = (%v, %v), want (false, false)", v, ok)
	}
}

func TestValidateDNSNameRejections(t *testing.T) {
	for _, name := range []string{"nas.lan", "a-b_c.example.com.", "192-168-1-10.lan"} {
		if err := validateDNSName(name); err != nil {
			t.Errorf("validateDNSName(%q) = %v, want nil", name, err)
		}
	}

	tests := []struct {
		name string
		why  string
	}{
		{"", "empty name"},
		{"   ", "blank name"},
		{strings.Repeat("a", 254), "name longer than 253 characters"},
		{"a..b", "empty label"},
		{strings.Repeat("a", 64) + ".lan", "label longer than 63 characters"},
	}
	for _, tc := range tests {
		if err := validateDNSName(tc.name); err == nil {
			t.Errorf("validateDNSName(%q) (%s) = nil, want error", tc.name, tc.why)
		}
	}
}

func TestCompileRejectsInvalidInput(t *testing.T) {
	facts := plugin.HostFacts{OSFamily: "linux"}
	if _, err := New().Compile(facts, "nope", nil); err == nil {
		t.Fatal("Compile(unknown action) should fail validation")
	}
	if _, err := New().Compile(facts, actionAddRecord, map[string]any{"name": "nas.lan"}); err == nil {
		t.Fatal("Compile(add without ip) should fail validation")
	}
}

func TestApplyMutationRejectsInvalidBaseURL(t *testing.T) {
	withGlobalSettings(t, map[string]any{
		FieldPiHoleBaseURL:  "not-a-url",
		FieldPiHoleAPIToken: "test-token",
	})
	_, err := New().Compile(plugin.HostFacts{OSFamily: "linux"}, actionSetBlocking, map[string]any{"enabled": true})
	if err == nil || !strings.Contains(err.Error(), "absolute http(s) URL") {
		t.Fatalf("Compile = %v, want the base URL error", err)
	}
}

func TestApplyMutationPropagatesLoginFailure(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusUnauthorized, `{"error":{"key":"unauthorized","message":"Unauthorized","hint":null}}`)
	})
	withGlobalSettings(t, map[string]any{
		FieldPiHoleBaseURL:  srv.URL,
		FieldPiHoleAPIToken: "test-token",
	})
	_, err := New().Compile(plugin.HostFacts{OSFamily: "linux"}, actionSetBlocking, map[string]any{"enabled": true})
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("Compile = %v, want the login failure", err)
	}
}

func TestApplyMutationSuccess(t *testing.T) {
	srv, rec := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/auth":
			authOK(w, r)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/config/dns/hosts/"):
			w.WriteHeader(http.StatusCreated)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
		}
	})
	withGlobalSettings(t, map[string]any{
		FieldPiHoleBaseURL:  srv.URL,
		FieldPiHoleAPIToken: "test-token",
	})

	spec, err := New().Compile(plugin.HostFacts{OSFamily: "linux"}, actionAddRecord, map[string]any{
		"name": "nas.lan",
		"ip":   "192.168.1.10",
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if spec.Name != "Add local DNS record nas.lan" {
		t.Errorf("spec.Name = %q, want the add receipt", spec.Name)
	}
	if len(spec.Steps) != 1 || spec.Steps[0].Module != "ansible.builtin.debug" {
		t.Errorf("spec.Steps = %+v, want one debug receipt", spec.Steps)
	}

	call := rec.last()
	if want := "/api/config/dns/hosts/192.168.1.10%20nas.lan"; call.Method != http.MethodPut || call.EscapedPath != want {
		t.Errorf("last call = %s %s, want PUT %s", call.Method, call.EscapedPath, want)
	}
}

func TestApplyPiHoleMutationLoginFailure(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusUnauthorized, `{"error":{"key":"unauthorized","message":"Unauthorized","hint":null}}`)
	})
	_, err := applyPiHoleMutation(context.Background(), newMutationClient(t, srv.URL), actionAddRecord, map[string]any{
		"name": "nas.lan",
		"ip":   "192.168.1.10",
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("applyPiHoleMutation = %v, want the login failure", err)
	}
}

func TestApplyPiHoleMutationRemoveFailure(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth" {
			authOK(w, r)
			return
		}
		writeJSON(w, http.StatusInternalServerError, `{"error":{"key":"internal","message":"delete failed","hint":null}}`)
	})
	_, err := applyPiHoleMutation(context.Background(), newMutationClient(t, srv.URL), actionRemoveRecord, map[string]any{
		"name": "nas.lan",
		"ip":   "192.168.1.10",
	})
	if err == nil || !strings.Contains(err.Error(), "delete failed") {
		t.Fatalf("applyPiHoleMutation = %v, want the delete failure", err)
	}
}

func TestApplyPiHoleMutationSetBlockingFailure(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth" {
			authOK(w, r)
			return
		}
		writeJSON(w, http.StatusInternalServerError, `{"error":{"key":"internal","message":"blocking failed","hint":null}}`)
	})
	_, err := applyPiHoleMutation(context.Background(), newMutationClient(t, srv.URL), actionSetBlocking, map[string]any{"enabled": true})
	if err == nil || !strings.Contains(err.Error(), "blocking failed") {
		t.Fatalf("applyPiHoleMutation = %v, want the blocking failure", err)
	}
}
