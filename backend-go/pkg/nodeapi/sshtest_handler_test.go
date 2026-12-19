package nodeapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/secrets"
)

func sshTestRequest(t *testing.T, handler http.HandlerFunc, method, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/ssh/test", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler(rec, req)
	var decoded map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return rec, decoded
}

func TestSSHTestHandlerRejectsInvalidRequests(t *testing.T) {
	handler := nodeapi.NewSSHTestHandler(nil)

	rec, data := sshTestRequest(t, handler, http.MethodGet, "")
	if rec.Code != http.StatusMethodNotAllowed || data["success"] != false {
		t.Fatalf("GET: %d %+v", rec.Code, data)
	}

	rec, data = sshTestRequest(t, handler, http.MethodPost, "{")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed json: %d %+v", rec.Code, data)
	}

	rec, data = sshTestRequest(t, handler, http.MethodPost, `{"sshUser":"core"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(data["error"].(string), "host is required") {
		t.Fatalf("missing host: %d %+v", rec.Code, data)
	}

	rec, data = sshTestRequest(t, handler, http.MethodPost, `{"host":"192.0.2.10"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(data["error"].(string), "sshUser is required") {
		t.Fatalf("missing sshUser: %d %+v", rec.Code, data)
	}
}

func TestSSHTestHandlerDefaultsPortAndReportsMissingPool(t *testing.T) {
	handler := nodeapi.NewSSHTestHandler(nil)

	rec, data := sshTestRequest(t, handler, http.MethodPost, `{"host":"192.0.2.10","sshUser":"core","port":70000,"timeoutMs":-1}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 without a pool, got %d %+v", rec.Code, data)
	}
	if port, _ := data["port"].(float64); port != 22 {
		t.Errorf("port = %v, want the 22 default", data["port"])
	}
	if !strings.Contains(data["error"].(string), "pool is not configured") {
		t.Errorf("error = %v", data["error"])
	}
}

func TestSSHTestHandlerSurfacesUnresolvedVaultRef(t *testing.T) {
	// A resolver with no store makes every vault lookup fail loudly.
	secrets.SetDefault(secrets.NewResolver(secrets.Options{}))
	t.Cleanup(func() { secrets.SetDefault(nil) })

	handler := nodeapi.NewSSHTestHandler(nil)
	rec, data := sshTestRequest(t, handler, http.MethodPost, `{"host":"192.0.2.10","sshUser":"core","vaultSecretId":"missing-secret"}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d %+v", rec.Code, data)
	}
	if !strings.Contains(data["error"].(string), "vault secret store is not configured") {
		t.Errorf("error = %v, want the vault resolution failure", data["error"])
	}
	if data["vaultSecretId"] != "missing-secret" {
		t.Errorf("vaultSecretId = %v, want it echoed in the response", data["vaultSecretId"])
	}
}
