package dhcpdns

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
)

func newMutationClient(t *testing.T, srvURL string) *piHoleClient {
	t.Helper()
	client, err := newPiHoleClient(srvURL, "test-token", &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatalf("newPiHoleClient: %v", err)
	}
	return client
}

func TestApplyPiHoleMutation_AddRecord(t *testing.T) {
	srv, rec := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth":
			authOK(w, r)
		default:
			if r.Method != http.MethodPut || !strings.HasPrefix(r.URL.Path, "/api/config/dns/hosts/") {
				http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
				return
			}
			w.WriteHeader(http.StatusCreated)
		}
	})

	spec, err := applyPiHoleMutation(context.Background(), newMutationClient(t, srv.URL), actionAddRecord, map[string]any{
		"name": "nas.lan",
		"ip":   "192.168.1.10",
	})
	if err != nil {
		t.Fatalf("applyPiHoleMutation: %v", err)
	}

	call := rec.last()
	if call.Method != http.MethodPut {
		t.Errorf("method = %s, want PUT", call.Method)
	}
	if want := "/api/config/dns/hosts/192.168.1.10%20nas.lan"; call.EscapedPath != want {
		t.Errorf("path = %s, want %s", call.EscapedPath, want)
	}
	if call.Body != "" {
		t.Errorf("body = %q, want empty", call.Body)
	}
	if call.SID != "test-sid" {
		t.Errorf("X-FTL-SID = %q, want test-sid", call.SID)
	}

	if len(spec.Steps) != 1 || spec.Steps[0].Module != "ansible.builtin.debug" || spec.Steps[0].DelegateTo != "localhost" {
		t.Errorf("receipt spec = %+v, want one localhost debug step", spec)
	}
	raw, _ := json.Marshal(spec)
	if strings.Contains(string(raw), "test-token") {
		t.Errorf("task spec leaks the token: %s", raw)
	}
}

func TestApplyPiHoleMutation_RemoveRecord(t *testing.T) {
	srv, rec := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth":
			authOK(w, r)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})

	if _, err := applyPiHoleMutation(context.Background(), newMutationClient(t, srv.URL), actionRemoveRecord, map[string]any{
		"name": "nas.lan",
		"ip":   "192.168.1.10",
	}); err != nil {
		t.Fatalf("applyPiHoleMutation: %v", err)
	}

	call := rec.last()
	if call.Method != http.MethodDelete {
		t.Errorf("method = %s, want DELETE", call.Method)
	}
	if want := "/api/config/dns/hosts/192.168.1.10%20nas.lan"; call.EscapedPath != want {
		t.Errorf("path = %s, want %s", call.EscapedPath, want)
	}
}

func TestApplyPiHoleMutation_SetBlocking(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		srv, rec := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/auth":
				authOK(w, r)
			case "/api/dns/blocking":
				writeJSON(w, http.StatusOK, `{"blocking":"enabled","timer":null,"took":0.001}`)
			default:
				http.NotFound(w, r)
			}
		})

		if _, err := applyPiHoleMutation(context.Background(), newMutationClient(t, srv.URL), actionSetBlocking, map[string]any{
			"enabled": enabled,
		}); err != nil {
			t.Fatalf("applyPiHoleMutation(enabled=%v): %v", enabled, err)
		}

		call := rec.last()
		if call.Method != http.MethodPost || call.Path != "/api/dns/blocking" {
			t.Errorf("call = %s %s, want POST /api/dns/blocking", call.Method, call.Path)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(call.Body), &body); err != nil {
			t.Fatalf("body %q is not JSON: %v", call.Body, err)
		}
		if body["blocking"] != enabled {
			t.Errorf("body blocking = %v, want %v", body["blocking"], enabled)
		}
		if v, ok := body["timer"]; !ok || v != nil {
			t.Errorf("body timer = %v (present=%v), want explicit null", v, ok)
		}
	}
}

func TestApplyPiHoleMutation_IdempotentOutcomes(t *testing.T) {
	t.Run("already present is success", func(t *testing.T) {
		srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/auth" {
				authOK(w, r)
				return
			}
			writeJSON(w, http.StatusBadRequest, `{"error":{"key":"bad_request","message":"Item already present","hint":null}}`)
		})
		if _, err := applyPiHoleMutation(context.Background(), newMutationClient(t, srv.URL), actionAddRecord, map[string]any{
			"name": "nas.lan", "ip": "192.168.1.10",
		}); err != nil {
			t.Fatalf("an existing record must be an idempotent success, got %v", err)
		}
	})

	t.Run("missing record on delete is success", func(t *testing.T) {
		srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/auth" {
				authOK(w, r)
				return
			}
			writeJSON(w, http.StatusNotFound, `{"took":0.001}`)
		})
		if _, err := applyPiHoleMutation(context.Background(), newMutationClient(t, srv.URL), actionRemoveRecord, map[string]any{
			"name": "nas.lan", "ip": "192.168.1.10",
		}); err != nil {
			t.Fatalf("deleting a missing record must be an idempotent success, got %v", err)
		}
	})
}

func TestApplyPiHoleMutation_RealFailureIsReturned(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth" {
			authOK(w, r)
			return
		}
		writeJSON(w, http.StatusInternalServerError, `{"error":{"key":"internal","message":"boom","hint":null}}`)
	})
	_, err := applyPiHoleMutation(context.Background(), newMutationClient(t, srv.URL), actionAddRecord, map[string]any{
		"name": "nas.lan", "ip": "192.168.1.10",
	})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error = %v, want the real server failure", err)
	}
}

func TestApplyPiHoleMutation_UnknownAction(t *testing.T) {
	srv, _ := newPiHoleServer(t, func(w http.ResponseWriter, r *http.Request) { authOK(w, r) })
	if _, err := applyPiHoleMutation(context.Background(), newMutationClient(t, srv.URL), "nope", nil); err == nil {
		t.Fatal("unknown action should fail")
	}
}

func TestValidateAction(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{OSFamily: "linux"}

	valid := map[string]any{"name": "nas.lan", "ip": "192.168.1.10"}
	if err := p.ValidateAction(facts, actionAddRecord, valid); err != nil {
		t.Errorf("valid add action rejected: %v", err)
	}
	if err := p.ValidateAction(facts, "add_record", valid); err != nil {
		t.Errorf("alias add_record rejected: %v", err)
	}
	if err := p.ValidateAction(facts, actionSetBlocking, map[string]any{"enabled": false}); err != nil {
		t.Errorf("valid blocking action rejected: %v", err)
	}

	tests := []struct {
		name   string
		action string
		opts   map[string]any
	}{
		{name: "missing ip", action: actionAddRecord, opts: map[string]any{"name": "nas.lan"}},
		{name: "invalid ip", action: actionAddRecord, opts: map[string]any{"name": "nas.lan", "ip": "999.1.1.1"}},
		{name: "invalid name", action: actionAddRecord, opts: map[string]any{"name": "bad name", "ip": "192.168.1.10"}},
		{name: "missing enabled", action: actionSetBlocking, opts: map[string]any{}},
		{name: "invalid enabled", action: actionSetBlocking, opts: map[string]any{"enabled": "maybe"}},
		{name: "unknown action", action: "nope", opts: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := p.ValidateAction(facts, tc.action, tc.opts); err == nil {
				t.Fatalf("ValidateAction(%s, %v) should fail", tc.action, tc.opts)
			}
		})
	}
}

func TestCompileWithoutBaseURLFailsLoudly(t *testing.T) {
	// No global settings store is installed in this test, so no Pi-hole base
	// URL can be resolved and Compile must refuse instead of inventing one.
	if _, err := New().Compile(plugin.HostFacts{OSFamily: "linux"}, actionSetBlocking, map[string]any{"enabled": true}); err == nil {
		t.Fatal("Compile should fail without a configured Pi-hole base URL")
	}
}
