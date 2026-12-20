package agent

// Internal tests for the helper and store files: fsutil, enrollment, registry
// and audit. Being in package agent lets them drive unexported seams
// (FileEnrollmentStore.now, JSONLAuditLog.file) without adding production
// hooks.
//
// Documented ceilings:
//   - enrollment.go:93 (randomToken failure): crypto/rand aborts the process
//     on entropy failure instead of returning an error, so the arm cannot be
//     reached from a test.
//   - fsutil.go:25 (chmod), :29 (write), :33 (sync) and :37 (close):
//     writeFileAtomic operates on a fresh descriptor from os.CreateTemp in a
//     writable directory, so those syscalls only fail with an injected broken
//     descriptor, which would need a production seam. The reachable arms
//     (CreateTemp and rename failures) are covered in fsutil_internal_test.go.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- registry.go -----------------------------------------------------------

func TestRegistryListReturnsSessionsSortedByHostID(t *testing.T) {
	reg := NewRegistry()
	// Register out of order so the sort comparator has real work to do.
	reg.Register(&Session{id: "s-b", hostID: "node-b", agentVersion: "2.0.0"})
	reg.Register(&Session{id: "s-a", hostID: "node-a", agentVersion: "1.0.0"})

	infos := reg.List()
	if len(infos) != 2 {
		t.Fatalf("List returned %d sessions, want 2", len(infos))
	}
	if infos[0].HostID != "node-a" || infos[1].HostID != "node-b" {
		t.Fatalf("List order = [%q %q], want [node-a node-b]", infos[0].HostID, infos[1].HostID)
	}
	// The snapshot carries each session's own metadata, not a shared one.
	if infos[0].AgentVersion != "1.0.0" || infos[1].AgentVersion != "2.0.0" {
		t.Fatalf("List metadata = [%q %q], want [1.0.0 2.0.0]", infos[0].AgentVersion, infos[1].AgentVersion)
	}
}

func TestDefaultServerSetAndClear(t *testing.T) {
	previous := DefaultServer()
	t.Cleanup(func() { SetDefaultServer(previous) })

	srv := &Server{}
	SetDefaultServer(srv)
	if got := DefaultServer(); got != srv {
		t.Fatalf("DefaultServer = %p, want %p", got, srv)
	}
	SetDefaultServer(nil)
	if got := DefaultServer(); got != nil {
		t.Fatalf("DefaultServer after clear = %p, want nil", got)
	}
}

// --- enrollment.go ---------------------------------------------------------

func TestOpenFileEnrollmentStoreRejectsCorruptJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt store: %v", err)
	}
	_, err := OpenFileEnrollmentStore(path)
	if err == nil || !strings.Contains(err.Error(), "parse enrollment store") || !strings.Contains(err.Error(), path) {
		t.Fatalf("OpenFileEnrollmentStore(corrupt) = %v, want a parse error naming %s", err, path)
	}
}

func TestOpenFileEnrollmentStoreInitializesNilTokenMap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment.json")
	// An explicit null (unlike a missing key) unmarshals to a nil map.
	if err := os.WriteFile(path, []byte(`{"tokens":null}`), 0o600); err != nil {
		t.Fatalf("write store: %v", err)
	}
	store, err := OpenFileEnrollmentStore(path)
	if err != nil {
		t.Fatalf("OpenFileEnrollmentStore: %v", err)
	}
	if store.data.Tokens == nil {
		t.Fatal("Tokens map was not initialized from a store with tokens:null")
	}
	// A Create on the loaded store must not panic on the nil map.
	if _, _, err := store.Create(context.Background(), "node-a", time.Hour); err != nil {
		t.Fatalf("Create after loading tokens:null: %v", err)
	}
}

func TestFileEnrollmentStoreSaveFailureIsReturned(t *testing.T) {
	store, err := OpenFileEnrollmentStore(filepath.Join(t.TempDir(), "enrollment.json"))
	if err != nil {
		t.Fatalf("OpenFileEnrollmentStore: %v", err)
	}
	if _, _, err := store.Create(context.Background(), "node-a", time.Hour); err != nil {
		t.Fatalf("seed Create: %v", err)
	}
	// time.Time only JSON-marshals years in [0,9999]. A year-10000 clock both
	// expires the seeded record (the prune arm) and makes saveLocked fail.
	store.now = func() time.Time { return time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }
	if _, _, err := store.Create(context.Background(), "node-b", time.Hour); err == nil || !strings.Contains(err.Error(), "marshal enrollment store") {
		t.Fatalf("Create with an unmarshalable clock = %v, want the marshal error", err)
	}
}

func TestFileEnrollmentStoreCreateCancelledContext(t *testing.T) {
	store, err := OpenFileEnrollmentStore(filepath.Join(t.TempDir(), "enrollment.json"))
	if err != nil {
		t.Fatalf("OpenFileEnrollmentStore: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := store.Create(ctx, "node-a", time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("Create with a cancelled context = %v, want context.Canceled", err)
	}
}

func TestFileEnrollmentStoreCreatePrunesExpiredTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment.json")
	store, err := OpenFileEnrollmentStore(path)
	if err != nil {
		t.Fatalf("OpenFileEnrollmentStore: %v", err)
	}
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	_, first, err := store.Create(context.Background(), "node-a", time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	now = now.Add(2 * time.Hour)
	if _, _, err := store.Create(context.Background(), "node-b", time.Hour); err != nil {
		t.Fatalf("Create after expiry: %v", err)
	}
	if _, ok := store.data.Tokens[first.TokenHash]; ok {
		t.Fatal("expired token still in memory after Create")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	var persisted enrollmentState
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("unmarshal store: %v", err)
	}
	if _, ok := persisted.Tokens[first.TokenHash]; ok {
		t.Fatal("expired token still persisted after Create")
	}
	if len(persisted.Tokens) != 1 {
		t.Fatalf("persisted tokens = %d, want 1", len(persisted.Tokens))
	}
}

func TestFileEnrollmentStoreConsumeRejectsBadInput(t *testing.T) {
	store, err := OpenFileEnrollmentStore(filepath.Join(t.TempDir(), "enrollment.json"))
	if err != nil {
		t.Fatalf("OpenFileEnrollmentStore: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Consume(ctx, "token"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Consume with a cancelled context = %v, want context.Canceled", err)
	}
	// Empty and whitespace-only tokens are rejected before hashing.
	for _, token := range []string{"", "   "} {
		if _, err := store.Consume(context.Background(), token); !errors.Is(err, ErrEnrollmentTokenInvalid) {
			t.Fatalf("Consume(%q) = %v, want ErrEnrollmentTokenInvalid", token, err)
		}
	}
}

// --- audit.go --------------------------------------------------------------

func TestOpenJSONLAuditLogParentIsRegularFile(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	// MkdirAll on a path whose component is a file fails with ENOTDIR.
	_, err := OpenJSONLAuditLog(filepath.Join(blocker, "audit.jsonl"))
	if err == nil || !strings.Contains(err.Error(), "create audit log directory") {
		t.Fatalf("OpenJSONLAuditLog under a regular file = %v, want the mkdir error", err)
	}
}

func TestJSONLAuditLogNormalizesEventTimeToUTC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	logger, err := OpenJSONLAuditLog(path)
	if err != nil {
		t.Fatalf("OpenJSONLAuditLog: %v", err)
	}
	defer func() { _ = logger.Close() }()

	zone := time.FixedZone("UTC+5:30", 5*3600+1800)
	eventTime := time.Date(2026, 3, 4, 10, 20, 30, 0, zone)
	if err := logger.Log(AuditEvent{Event: AuditExec, Time: eventTime}); err != nil {
		t.Fatalf("Log: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	// The event keeps its instant but is written in UTC (Z suffix).
	if !strings.Contains(string(raw), "2026-03-04T04:50:30Z") {
		t.Fatalf("audit line = %q, want the UTC timestamp 2026-03-04T04:50:30Z", raw)
	}
	var written AuditEvent
	if err := json.Unmarshal(raw, &written); err != nil {
		t.Fatalf("unmarshal audit line: %v", err)
	}
	if !written.Time.Equal(eventTime) || written.Time.Location() != time.UTC {
		t.Fatalf("written time = %v (%v), want %v in UTC", written.Time, written.Time.Location(), eventTime)
	}
}

func TestJSONLAuditLogMarshalError(t *testing.T) {
	logger, err := OpenJSONLAuditLog(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("OpenJSONLAuditLog: %v", err)
	}
	defer func() { _ = logger.Close() }()
	// time.Time refuses to marshal years above 9999.
	err = logger.Log(AuditEvent{Event: AuditExec, Time: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)})
	if err == nil || !strings.Contains(err.Error(), "marshal audit event") {
		t.Fatalf("Log with an unmarshalable time = %v, want the marshal error", err)
	}
}

func TestJSONLAuditLogWriteError(t *testing.T) {
	logger, err := OpenJSONLAuditLog(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("OpenJSONLAuditLog: %v", err)
	}
	// Close the descriptor behind the logger: the nil-file guard cannot see
	// it, so the write itself fails.
	if err := logger.file.Close(); err != nil {
		t.Fatalf("close underlying file: %v", err)
	}
	if err := logger.Log(AuditEvent{Event: AuditExec}); err == nil || !strings.Contains(err.Error(), "write audit event") {
		t.Fatalf("Log after closing the file = %v, want the write error", err)
	}
	_ = logger.Close() // still safe: it reports the already-closed file once
}

func TestJSONLAuditLogSyncErrorOnPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	// A pipe accepts the small write but fsync on it fails with EINVAL.
	logger := &JSONLAuditLog{file: w}
	err = logger.Log(AuditEvent{Event: AuditExec})
	if err == nil || !strings.Contains(err.Error(), "sync audit event") {
		t.Fatalf("Log on a pipe = %v, want the sync error", err)
	}
	buf := make([]byte, 256)
	n, readErr := r.Read(buf)
	if readErr != nil {
		t.Fatalf("read piped audit line: %v", readErr)
	}
	if !strings.Contains(string(buf[:n]), `"event":"exec"`) {
		t.Fatalf("piped audit line = %q, want the written event", buf[:n])
	}
}
