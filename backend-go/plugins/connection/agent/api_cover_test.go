package agent_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/agent"
)

// TestAgentAPIStatusMethodNotAllowed covers handleStatus's 405 arm: only GET
// is accepted and the rejected method is echoed in the error body.
func TestAgentAPIStatusMethodNotAllowed(t *testing.T) {
	api, _ := newTestAgentAPI(t)
	rec := serve(t, api, http.MethodPost, "/api/agent/status", "")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusMethodNotAllowed, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "method POST not allowed") {
		t.Errorf("body = %q, want the rejected method in the error", body)
	}
}

// TestAgentAPIStatusReportsBoundAddress covers the boundAddress arm of
// handleStatus: it is only emitted once the listener has been started, and it
// must match the real bound address.
func TestAgentAPIStatusReportsBoundAddress(t *testing.T) {
	api, server := newTestAgentAPI(t)
	if server.Addr() != nil {
		t.Fatalf("Addr before Start = %v, want nil", server.Addr())
	}
	if err := server.Start(); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(server.Stop)
	bound := server.Addr()
	if bound == nil {
		t.Fatal("Addr after Start = nil")
	}

	rec := serve(t, api, http.MethodGet, "/api/agent/status", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if got, _ := status["boundAddress"].(string); got != bound.String() {
		t.Errorf("boundAddress = %v, want %q", status["boundAddress"], bound)
	}
}

// TestAgentAPIEnrollmentAuditFailure covers the audit-write error arm: after
// the server stops, its audit trail is closed while the enrollment store is
// still usable, so a valid request mints a token but cannot be audited and
// must answer 500 instead of silently succeeding.
func TestAgentAPIEnrollmentAuditFailure(t *testing.T) {
	api, server := newTestAgentAPI(t)
	server.Stop() // closes the audit trail; the enrollment store stays open

	rec := serve(t, api, http.MethodPost, "/api/agent/enrollment-tokens", `{"hostId":"node-a"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d (%s)", rec.Code, http.StatusInternalServerError, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "audit trail unavailable") {
		t.Errorf("body = %q, want the audit trail error", body)
	}
}

// The 501 arm of handleRevoke is a ceiling: it needs a CA that does not
// implement RevokeHost, but NewServer always builds *FileCA
// (pkg/agent/server.go CA()) and *FileCA implements RevokeHost
// (pkg/agent/ca.go), with no CA injection point in the plugin or server.

// TestAgentAPIRevokeFailure covers the 500 arm of handleRevoke: RevokeHost
// mutates the in-memory CA state first and then persists it, so removing the
// CA directory after issuing a certificate makes the persist step fail.
func TestAgentAPIRevokeFailure(t *testing.T) {
	api, server := newTestAgentAPI(t)
	if _, err := server.CA().Issue(t.Context(), agent.IssueRequest{HostID: "node-a", Kind: agent.CertificateClient}); err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if err := os.RemoveAll(server.Config().CADir); err != nil {
		t.Fatalf("RemoveAll(%s): %v", server.Config().CADir, err)
	}

	rec := serve(t, api, http.MethodPost, "/api/agent/revoke", `{"hostId":"node-a","reason":"decommissioned"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("revoke = %d, want %d (%s)", rec.Code, http.StatusInternalServerError, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "revoke node-a") {
		t.Errorf("body = %q, want the failing host in the error", body)
	}
}

// The PEM fallback of caCertificate is a ceiling: it only runs when the CA
// does not implement Certificate(), and Server.CA() is always *FileCA
// (pkg/agent/server.go), which implements it (pkg/agent/ca.go Certificate).
