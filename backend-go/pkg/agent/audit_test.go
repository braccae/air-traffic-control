package agent_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/agent"
)

func TestJSONLAuditLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	logger, err := agent.OpenJSONLAuditLog(path)
	if err != nil {
		t.Fatalf("OpenJSONLAuditLog: %v", err)
	}
	if logger.Path() != path {
		t.Errorf("Path = %q, want %q", logger.Path(), path)
	}

	if err := logger.Log(agent.AuditEvent{Event: agent.AuditExec, HostID: "node-a", RequestID: "r1", Detail: "uptime", Outcome: "ok"}); err != nil {
		t.Fatalf("Log: %v", err)
	}
	if err := logger.Log(agent.AuditEvent{Event: agent.AuditFileWrite, HostID: "node-a", Outcome: "error", Error: "permission denied"}); err != nil {
		t.Fatalf("Log: %v", err)
	}
	if err := logger.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := logger.Close(); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}
	if err := logger.Log(agent.AuditEvent{Event: agent.AuditExec}); err == nil {
		t.Error("expected Log after Close to fail")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("audit lines = %d, want 2", len(lines))
	}
	var first agent.AuditEvent
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("unmarshal first event: %v", err)
	}
	if first.Event != agent.AuditExec || first.HostID != "node-a" || first.Time.IsZero() {
		t.Errorf("unexpected first event: %+v", first)
	}

	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("audit log mode = %v, %v; want 0600", info, err)
	}
}

func TestJSONLAuditLogErrors(t *testing.T) {
	if _, err := agent.OpenJSONLAuditLog(""); err == nil {
		t.Error("expected an error for an empty path")
	}
	logger, err := agent.OpenJSONLAuditLog(filepath.Join(t.TempDir(), "missing", "audit.jsonl"))
	if err != nil {
		t.Errorf("expected the parent directory to be created, got %v", err)
	} else if err := logger.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}

	var nilLogger *agent.JSONLAuditLog
	if err := nilLogger.Log(agent.AuditEvent{}); err != nil {
		t.Errorf("nil Log = %v, want nil", err)
	}
	if err := nilLogger.Close(); err != nil {
		t.Errorf("nil Close = %v, want nil", err)
	}
	if nilLogger.Path() != "" {
		t.Errorf("nil Path = %q, want empty", nilLogger.Path())
	}
}
