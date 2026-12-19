package hostcache

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestOpenRejectsBadInputs covers the early failures of openStore: empty path,
// unusable parent directory, missing read-only database and a directory path.
func TestOpenRejectsBadInputs(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Fatal(`Open("") succeeded`)
	}
	notDir := filepath.Join(t.TempDir(), "not-a-dir")
	requireNoError(t, os.WriteFile(notDir, []byte("x"), 0o644), "write file")
	if _, err := Open(filepath.Join(notDir, "cache.sqlite")); err == nil {
		t.Fatal("Open with a regular file as parent directory succeeded")
	}
	if _, err := OpenReadOnly(filepath.Join(t.TempDir(), "missing.sqlite")); err == nil {
		t.Fatal("OpenReadOnly on a missing database succeeded")
	}
	if _, err := Open(t.TempDir()); err == nil {
		t.Fatal("Open on a directory succeeded")
	}
}

// TestBackupPathAndErrorPaths covers the snapshot path getter and the failure
// branches of Backup: no-op for file stores, unusable target directories, an
// existing non-empty target and a closed handle.
func TestBackupPathAndErrorPaths(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cache.sqlite")
	fileStore, err := Open(dbPath)
	requireNoError(t, err, "Open file store")
	if got := fileStore.BackupPath(); got != dbPath {
		t.Fatalf("BackupPath() = %q, want %q", got, dbPath)
	}
	// The database is its own snapshot target, so Backup is a no-op.
	if err := fileStore.Backup(); err != nil {
		t.Fatalf("Backup on a file store = %v, want nil", err)
	}
	requireNoError(t, fileStore.Close(), "Close file store")

	mem, err := Open(":memory:")
	requireNoError(t, err, "Open :memory:")
	t.Cleanup(func() { _ = mem.Close() })

	// Parent path is a regular file: creating the backup directory fails.
	notDir := filepath.Join(t.TempDir(), "not-a-dir")
	requireNoError(t, os.WriteFile(notDir, []byte("x"), 0o644), "write file")
	mem.backupPath = filepath.Join(notDir, "backup.sqlite")
	if err := mem.Backup(); err == nil {
		t.Fatal("Backup succeeded with a file as backup directory")
	}

	// Target exists as a non-empty directory: it cannot be removed/replaced.
	blocked := filepath.Join(t.TempDir(), "blocked.sqlite")
	requireNoError(t, os.MkdirAll(blocked, 0o755), "mkdir blocked")
	requireNoError(t, os.WriteFile(filepath.Join(blocked, "keep"), []byte("x"), 0o644), "write blocked child")
	mem.backupPath = blocked
	if err := mem.Backup(); err == nil {
		t.Fatal("Backup succeeded with a non-empty directory as target")
	}

	// Closed handle: disabling WAL for the snapshot fails.
	mem.backupPath = filepath.Join(t.TempDir(), "closed.sqlite")
	requireNoError(t, mem.SQLDB().Close(), "close in-memory database")
	if err := mem.Backup(); err == nil {
		t.Fatal("Backup succeeded on a closed database")
	}
}

// TestMethodsReportClosedDatabase exercises the error returns of the store API
// when the underlying pool is already closed.
func TestMethodsReportClosedDatabase(t *testing.T) {
	store := openInvalidationStore(t)
	requireNoError(t, store.SQLDB().Close(), "close database")

	nextRun := int64(1)
	progress := 1
	checks := map[string]error{
		"SeedHostsIfEmpty":       func() error { _, err := store.SeedHostsIfEmpty(nil); return err }(),
		"GetAllHosts":            func() error { _, err := store.GetAllHosts(); return err }(),
		"GetHostByID":            func() error { _, _, err := store.GetHostByID("x"); return err }(),
		"UpsertHost":             store.UpsertHost(NodeRecord{ID: "x", NodeJSON: json.RawMessage(`{}`)}),
		"DeleteHost":             func() error { _, err := store.DeleteHost("x"); return err }(),
		"GetHostTelemetry":       func() error { _, _, err := store.GetHostTelemetry("x"); return err }(),
		"UpsertHostContainers":   store.UpsertHostContainers("x", ContainersUpdate{}),
		"AddCustomIdentity":      store.AddCustomIdentity("x", json.RawMessage(`{}`)),
		"GetHostContainers":      func() error { _, _, err := store.GetHostContainers("x"); return err }(),
		"GetHostSection":         func() error { _, _, err := store.GetHostSection("x", "interfaces"); return err }(),
		"InvalidateHostSections": store.InvalidateHostSections("x"),
		"DeleteHostSections":     store.DeleteHostSections("x", []string{"interfaces"}),
		"SaveTask":               store.SaveTask(Task{ID: "x"}),
		"GetTask":                func() error { _, err := store.GetTask("x"); return err }(),
		"GetAllTasks":            func() error { _, err := store.GetAllTasks(0); return err }(),
		"UpdateTask":             store.UpdateTask("x", TaskUpdate{Progress: &progress}),
		"SeedGroupVarsIfEmpty":   func() error { _, err := store.SeedGroupVarsIfEmpty(nil); return err }(),
		"GetAllGroupVars":        func() error { _, err := store.GetAllGroupVars(); return err }(),
		"DeleteCustomFolder":     func() error { _, err := store.DeleteCustomFolder("f"); return err }(),
		"UpsertTagChunk":         store.UpsertTagChunk(TagChunk{ID: "c"}),
		"GetVaultVariable":       func() error { _, _, err := store.GetVaultVariable("v"); return err }(),
		"GetVaultAuditEvents":    func() error { _, err := store.GetVaultAuditEvents("", "", 0); return err }(),
		"UpsertRcloneRemote":     store.UpsertRcloneRemote(RcloneRemote{ID: "r"}),
		"DeleteRcloneRemote":     func() error { _, err := store.DeleteRcloneRemote("r"); return err }(),
		"UpsertRcloneMount":      store.UpsertRcloneMount(RcloneMount{NodeID: "n", RemoteID: "r"}),
		"GetRcloneMounts":        func() error { _, err := store.GetRcloneMounts(""); return err }(),
		"UpsertCronSchedule":     store.UpsertCronSchedule(CronSchedule{ID: "c"}),
		"ListDueCronSchedules":   func() error { _, err := store.ListDueCronSchedules(1); return err }(),
		"SetCronScheduleNextRun": store.SetCronScheduleNextRun("c", &nextRun),
		"RecordCronScheduleRun":  store.RecordCronScheduleRun("c", "OK", 1, nil, nil),
		"UpsertFirewallRule":     store.UpsertFirewallRule(FirewallRule{HostID: "h"}),
		"ListFirewallRules":      func() error { _, err := store.ListFirewallRules("h"); return err }(),
		"DeleteFirewallRule":     store.DeleteFirewallRule("h", "fw"),
	}
	for name, err := range checks {
		if err == nil {
			t.Errorf("%s returned a nil error on a closed database", name)
		}
	}
}

// TestStoreConcurrentAccess runs writers and readers against one Store in
// parallel; it is meaningful under -race and must not lose any host.
func TestStoreConcurrentAccess(t *testing.T) {
	store := openInvalidationStore(t)
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers*3)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("node-%d", i)
			if err := store.UpsertHost(NodeRecord{ID: id, Name: id}); err != nil {
				errs <- err
				return
			}
			if err := store.UpsertHostTelemetry(id, json.RawMessage(`{"cpu":1}`)); err != nil {
				errs <- err
			}
			if _, err := store.GetAllHosts(); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent access: %v", err)
	}
	hosts, err := store.GetAllHosts()
	requireNoError(t, err, "GetAllHosts")
	if len(hosts) != workers {
		t.Fatalf("got %d hosts after concurrent upserts, want %d", len(hosts), workers)
	}
}
