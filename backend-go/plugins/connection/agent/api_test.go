package agent_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/agent"
	agentconn "air-traffic-control/backend/plugins/connection/agent"
)

func newTestAgentAPI(t *testing.T) (*agentconn.API, *agent.Server) {
	t.Helper()
	dir := t.TempDir()
	server, err := agent.NewServer(agent.Config{
		Listen:       "127.0.0.1:0",
		CADir:        filepath.Join(dir, "ca"),
		AuditLogPath: filepath.Join(dir, "audit.jsonl"),
		ServerName:   "atc-agent",
	})
	if err != nil {
		t.Fatalf("agent.NewServer: %v", err)
	}
	t.Cleanup(server.Stop)
	api, err := agentconn.NewAPI(server)
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return api, server
}

func serve(t *testing.T, api *agentconn.API, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux)
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestAgentAPIStatusAndCA(t *testing.T) {
	api, _ := newTestAgentAPI(t)

	rec := serve(t, api, http.MethodGet, "/api/agent/status", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status["enabled"] != true || status["serverName"] != "atc-agent" {
		t.Errorf("unexpected status payload: %+v", status)
	}
	if _, ok := status["sessions"]; !ok {
		t.Errorf("status is missing sessions: %+v", status)
	}

	rec = serve(t, api, http.MethodGet, "/api/agent/ca", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "BEGIN CERTIFICATE") {
		t.Fatalf("CA response = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-pem-file" {
		t.Errorf("CA content type = %q", ct)
	}

	if rec := serve(t, api, http.MethodPost, "/api/agent/ca", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST CA = %d, want 405", rec.Code)
	}
}

func TestAgentAPIEnrollmentTokens(t *testing.T) {
	api, server := newTestAgentAPI(t)

	rec := serve(t, api, http.MethodPost, "/api/agent/enrollment-tokens", `{"hostId":"node-a","ttlMinutes":5}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create token = %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("the token response must not be cached")
	}
	var resp struct {
		HostID string `json:"hostId"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode token response: %v", err)
	}
	if resp.HostID != "node-a" || resp.Token == "" {
		t.Fatalf("unexpected token response: %+v", resp)
	}

	hostID, err := server.Enrollment().Consume(t.Context(), resp.Token)
	if err != nil || hostID != "node-a" {
		t.Fatalf("Consume(%q) = %q, %v", resp.Token, hostID, err)
	}

	for _, tc := range []struct {
		name   string
		method string
		body   string
		want   int
	}{
		{"wrong method", http.MethodGet, "", http.StatusMethodNotAllowed},
		{"bad json", http.MethodPost, "{", http.StatusBadRequest},
		{"missing host", http.MethodPost, `{}`, http.StatusBadRequest},
		{"invalid host", http.MethodPost, `{"hostId":"bad host"}`, http.StatusBadRequest},
		{"unknown field", http.MethodPost, `{"hostId":"node-a","bogus":1}`, http.StatusBadRequest},
	} {
		if rec := serve(t, api, tc.method, "/api/agent/enrollment-tokens", tc.body); rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
}

func TestAgentAPIRevoke(t *testing.T) {
	api, server := newTestAgentAPI(t)

	// Issue a real certificate so revoke has something to do.
	issued, err := server.CA().Issue(t.Context(), agent.IssueRequest{HostID: "node-a", Kind: agent.CertificateClient})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	rec := serve(t, api, http.MethodPost, "/api/agent/revoke", `{"hostId":"node-a","reason":"decommissioned"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Revoked int    `json:"revoked"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode revoke response: %v", err)
	}
	if resp.Revoked != 1 || resp.Reason != "decommissioned" {
		t.Errorf("unexpected revoke response: %+v", resp)
	}
	if revoked, err := server.CA().IsRevoked(t.Context(), agent.SerialString(issued.Certificate)); err != nil || !revoked {
		t.Errorf("certificate revoked = %v, %v; want true", revoked, err)
	}

	// Revoking an unknown host is a successful no-op, not an error.
	if rec := serve(t, api, http.MethodPost, "/api/agent/revoke", `{"hostId":"ghost"}`); rec.Code != http.StatusOK {
		t.Errorf("revoke unknown host = %d: %s", rec.Code, rec.Body.String())
	}

	for _, tc := range []struct {
		name   string
		method string
		body   string
		want   int
	}{
		{"wrong method", http.MethodGet, "", http.StatusMethodNotAllowed},
		{"bad json", http.MethodPost, "{", http.StatusBadRequest},
		{"missing host", http.MethodPost, `{}`, http.StatusBadRequest},
	} {
		if rec := serve(t, api, tc.method, "/api/agent/revoke", tc.body); rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
}

func TestNewAPIRequiresServer(t *testing.T) {
	if _, err := agentconn.NewAPI(nil); err == nil {
		t.Fatal("expected an error for a nil server")
	}
}
