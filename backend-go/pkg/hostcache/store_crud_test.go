package hostcache

import (
	"encoding/json"
	"testing"
)

// requireNoError fails the test with context when err is not nil.
func requireNoError(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func boolPtr(b bool) *bool { return &b }

// TestUpsertHostsAssignsOrderAndDefaults covers the batch upsert: position
// becomes sort_order and a record without a blob is marshalled with defaults.
func TestUpsertHostsAssignsOrderAndDefaults(t *testing.T) {
	store := openInvalidationStore(t)
	requireNoError(t, store.UpsertHosts([]NodeRecord{
		{ID: "h1", Name: "one", NodeJSON: json.RawMessage(`{"id":"h1","name":"one"}`)},
		{ID: "h2", Name: "two"}, // no blob: the row is marshalled from the record
	}), "UpsertHosts")

	hosts, err := store.GetAllHosts()
	requireNoError(t, err, "GetAllHosts")
	if len(hosts) != 2 || hosts[0].SortOrder != 0 || hosts[1].SortOrder != 1 {
		t.Fatalf("hosts = %+v, want two rows ordered by position", hosts)
	}
	var port int
	var sshUser string
	requireNoError(t, store.SQLDB().QueryRow(`SELECT port, ssh_user FROM hosts WHERE id = 'h2'`).Scan(&port, &sshUser), "read defaults")
	if port != 22 || sshUser != "core" {
		t.Fatalf("defaults = %d/%q, want 22/core", port, sshUser)
	}
}

// TestCorruptNodeJSONReturnsDecodeError stores an invalid blob and checks that
// every reader surfaces the decode error instead of a half-filled row.
func TestCorruptNodeJSONReturnsDecodeError(t *testing.T) {
	store := openInvalidationStore(t)
	requireNoError(t, store.UpsertHost(NodeRecord{ID: "bad", Name: "bad", NodeJSON: json.RawMessage(`{not-json`)}), "UpsertHost")

	if _, err := store.GetAllHosts(); err == nil {
		t.Fatal("GetAllHosts accepted corrupt node_json")
	}
	if _, _, err := store.GetHostByID("bad"); err == nil {
		t.Fatal("GetHostByID accepted corrupt node_json")
	}
	if _, err := store.SeedHostsIfEmpty(nil); err == nil {
		t.Fatal("SeedHostsIfEmpty accepted corrupt node_json")
	}
}

// TestHostContainersMergeAndCustomIdentities covers the merge rules of
// UpsertHostContainers and the AddCustomIdentity prepend/insert paths.
func TestHostContainersMergeAndCustomIdentities(t *testing.T) {
	store := openInvalidationStore(t)
	const hostID = "node-1"

	requireNoError(t, store.UpsertHostContainers(hostID, ContainersUpdate{
		ProbedUsersJSON: json.RawMessage(`["core"]`), IdentitiesJSON: json.RawMessage(`[{"user":"core"}]`),
		RootContainersJSON: json.RawMessage(`["root"]`), RootPodsJSON: json.RawMessage(`["pod-a"]`),
		DockerContainersJSON: json.RawMessage(`["docker-a"]`), HasDocker: boolPtr(true),
	}), "UpsertHostContainers")

	// A nil rootPods/dockerContainers/HasDocker preserves what is stored while
	// an explicitly supplied field is replaced.
	requireNoError(t, store.UpsertHostContainers(hostID, ContainersUpdate{ProbedUsersJSON: json.RawMessage(`["core","apps"]`)}), "UpsertHostContainers preserve")

	got, ok, err := store.GetHostContainers(hostID)
	requireNoError(t, err, "GetHostContainers")
	if !ok {
		t.Fatal("containers row missing after upsert")
	}
	if string(got.ProbedUsersJSON) != `["core","apps"]` || string(got.RootPodsJSON) != `["pod-a"]` ||
		string(got.DockerContainersJSON) != `["docker-a"]` || !got.HasDocker {
		t.Fatalf("merge rules violated: %+v", got)
	}

	// Custom identities are prepended and kept across container updates.
	requireNoError(t, store.AddCustomIdentity(hostID, json.RawMessage(`{"id":"a"}`)), "AddCustomIdentity a")
	requireNoError(t, store.AddCustomIdentity(hostID, json.RawMessage(`{"id":"b"}`)), "AddCustomIdentity b")
	requireNoError(t, store.UpsertHostContainers(hostID, ContainersUpdate{HasDocker: boolPtr(false)}), "UpsertHostContainers hasDocker")

	got, ok, err = store.GetHostContainers(hostID)
	requireNoError(t, err, "GetHostContainers #2")
	if !ok || string(got.CustomIdentitiesJSON) != `[{"id":"b"},{"id":"a"}]` || got.HasDocker {
		t.Fatalf("after custom identities = %+v ok=%v, want newest first and hasDocker false", got, ok)
	}

	// AddCustomIdentity on a host without a container row creates it.
	requireNoError(t, store.AddCustomIdentity("node-2", json.RawMessage(`{"id":"x"}`)), "AddCustomIdentity new row")
	got, ok, err = store.GetHostContainers("node-2")
	requireNoError(t, err, "GetHostContainers node-2")
	if !ok || string(got.CustomIdentitiesJSON) != `[{"id":"x"}]` || got.HasDocker {
		t.Fatalf("new row = %+v ok=%v, want only the custom identity", got, ok)
	}
}

// TestInvalidateHostSections covers both the per-host and the global delete.
func TestInvalidateHostSections(t *testing.T) {
	store := openInvalidationStore(t)
	seedHostCacheRows(t, store, "node-a", "interfaces", "firewall")
	seedHostCacheRows(t, store, "node-b", "interfaces")

	requireNoError(t, store.InvalidateHostSections("node-a"), "InvalidateHostSections(node-a)")
	requireRowCount(t, store, `SELECT COUNT(*) FROM host_section_cache WHERE host_id = ?`, 0, "node-a")
	requireRowCount(t, store, `SELECT COUNT(*) FROM host_section_cache WHERE host_id = ?`, 1, "node-b")
	requireNoError(t, store.InvalidateHostSections(""), "InvalidateHostSections(all)")
	requireRowCount(t, store, `SELECT COUNT(*) FROM host_section_cache`, 0)
}

// TestTaskListingAndUpdates covers task ordering, the limit fallback, NULL
// progress_eta/log_json scanning and the merge semantics of UpdateTask.
func TestTaskListingAndUpdates(t *testing.T) {
	store := openInvalidationStore(t)
	requireNoError(t, store.SaveTask(Task{
		ID: "t1", StartTime: "2026-01-01 00:00:00", NodeTarget: "n1", User: "core",
		Description: "queued", Status: "QUEUED", Category: "ansible",
	}), "SaveTask t1")
	requireNoError(t, store.SaveTask(Task{
		ID: "t2", StartTime: "2026-01-01 00:01:00", NodeTarget: "n1", User: "core",
		Description: "running", Progress: 40, ProgressEta: "TASK [Gathering Facts]",
		Status: "RUNNING", Category: "ansible", Logs: json.RawMessage(`["line"]`),
	}), "SaveTask t2")

	// A row written outside SaveTask can carry NULL progress_eta/log_json; it
	// must scan into the zero values. updated_at is pinned for a stable order.
	_, err := store.SQLDB().Exec(`INSERT INTO tasks
		(id, start_time, node_target, user, description, progress, status, category, updated_at)
		VALUES ('t3', '2026-01-01 00:02:00', 'n1', 'core', 'interrupted', 50, 'FAILED', 'ansible', 3000)`)
	requireNoError(t, err, "insert t3")
	_, err = store.SQLDB().Exec(`UPDATE tasks SET updated_at = 1000 WHERE id = 't1'`)
	requireNoError(t, err, "pin t1")
	_, err = store.SQLDB().Exec(`UPDATE tasks SET updated_at = 2000 WHERE id = 't2'`)
	requireNoError(t, err, "pin t2")

	all, err := store.GetAllTasks(0) // non-positive limit falls back to 50
	requireNoError(t, err, "GetAllTasks")
	if len(all) != 3 || all[0].ID != "t3" || all[1].ID != "t2" || all[2].ID != "t1" {
		t.Fatalf("GetAllTasks order = %+v, want t3, t2, t1", all)
	}
	limited, err := store.GetAllTasks(1)
	requireNoError(t, err, "GetAllTasks(1)")
	if len(limited) != 1 || limited[0].ID != "t3" {
		t.Fatalf("GetAllTasks(1) = %+v, want only t3", limited)
	}

	nulls, err := store.GetTask("t3")
	requireNoError(t, err, "GetTask t3")
	if nulls == nil || nulls.ProgressEta != "" || nulls.Logs != nil {
		t.Fatalf("GetTask(t3) = %+v, want empty eta and nil logs", nulls)
	}
	saved, err := store.GetTask("t1") // SaveTask normalises absent logs to []
	requireNoError(t, err, "GetTask t1")
	if saved == nil || saved.ProgressEta != "" || string(saved.Logs) != `[]` {
		t.Fatalf("GetTask(t1) = %+v, want empty eta and [] logs", saved)
	}
	if missing, err := store.GetTask("missing"); missing != nil || err != nil {
		t.Fatalf("GetTask(missing) = %v, %v; want nil, nil", missing, err)
	}

	progress, eta, status := 55, "TASK [Install]", "OK"
	requireNoError(t, store.UpdateTask("t2", TaskUpdate{
		Progress: &progress, ProgressEta: &eta, Status: &status, Logs: json.RawMessage(`["done"]`),
	}), "UpdateTask t2")
	updated, err := store.GetTask("t2")
	requireNoError(t, err, "GetTask t2")
	if updated.Progress != 55 || updated.ProgressEta != eta || updated.Status != status || string(updated.Logs) != `["done"]` {
		t.Fatalf("UpdateTask did not apply all fields: %+v", updated)
	}

	// A nil-field update leaves every value unchanged.
	requireNoError(t, store.UpdateTask("t2", TaskUpdate{}), "UpdateTask no-op")
	again, err := store.GetTask("t2")
	requireNoError(t, err, "GetTask t2 again")
	if again.Progress != 55 || again.Status != status || string(again.Logs) != `["done"]` {
		t.Fatalf("nil update changed the task: %+v", again)
	}
	// A missing task is a no-op, not an error.
	requireNoError(t, store.UpdateTask("missing", TaskUpdate{Status: &status}), "UpdateTask missing")
}

// TestGroupVarsCRUD covers seeding (once), upsert, listing and delete.
func TestGroupVarsCRUD(t *testing.T) {
	store := openInvalidationStore(t)
	seeded, err := store.SeedGroupVarsIfEmpty(map[string]string{"a.yml": "a: 1"})
	requireNoError(t, err, "SeedGroupVarsIfEmpty")
	if len(seeded) != 1 || seeded["a.yml"] != "a: 1" {
		t.Fatalf("seeded = %v, want a.yml", seeded)
	}
	// A second seed must not overwrite or add anything.
	again, err := store.SeedGroupVarsIfEmpty(map[string]string{"b.yml": "b: 2"})
	requireNoError(t, err, "SeedGroupVarsIfEmpty #2")
	if _, ok := again["b.yml"]; ok || again["a.yml"] != "a: 1" {
		t.Fatalf("second seed changed the cache: %v", again)
	}

	requireNoError(t, store.UpsertGroupVar("a.yml", "a: 2"), "UpsertGroupVar update")
	requireNoError(t, store.UpsertGroupVar("c.yml", "c: 3"), "UpsertGroupVar insert")
	all, err := store.GetAllGroupVars()
	requireNoError(t, err, "GetAllGroupVars")
	if len(all) != 2 || all["a.yml"] != "a: 2" || all["c.yml"] != "c: 3" {
		t.Fatalf("GetAllGroupVars = %v", all)
	}
	deleted, err := store.DeleteGroupVar("c.yml")
	requireNoError(t, err, "DeleteGroupVar")
	if !deleted {
		t.Fatal("DeleteGroupVar reported no deletion")
	}
	deleted, err = store.DeleteGroupVar("c.yml")
	requireNoError(t, err, "DeleteGroupVar again")
	if deleted {
		t.Fatal("DeleteGroupVar deleted a missing row")
	}
}

// TestCustomFolderListingAndMissingDelete covers folded listing order and the
// not-found delete result.
func TestCustomFolderListingAndMissingDelete(t *testing.T) {
	store := openInvalidationStore(t)
	requireNoError(t, store.UpsertCustomFolder(CustomFolder{ID: "f2", Name: "Beta", CreatedAt: 2}), "UpsertCustomFolder f2")
	requireNoError(t, store.UpsertCustomFolder(CustomFolder{ID: "f1", Name: "Alpha", CreatedAt: 1}), "UpsertCustomFolder f1")

	folders, err := store.GetAllCustomFolders()
	requireNoError(t, err, "GetAllCustomFolders")
	if len(folders) != 2 || folders[0].ID != "f1" || folders[1].ID != "f2" {
		t.Fatalf("GetAllCustomFolders = %+v, want name order", folders)
	}
	deleted, err := store.DeleteCustomFolder("missing")
	requireNoError(t, err, "DeleteCustomFolder missing")
	if deleted {
		t.Fatal("DeleteCustomFolder reported deleting a missing folder")
	}
}

// TestTagChunkCRUD covers nullable optional columns, ordering and delete.
func TestTagChunkCRUD(t *testing.T) {
	store := openInvalidationStore(t)
	requireNoError(t, store.UpsertTagChunk(TagChunk{ID: "c2", Tag: "tag:worker", SSHUser: "core", VaultSecretID: "ssh_key", AuthMethod: "ssh", CreatedAt: 20}), "UpsertTagChunk c2")
	requireNoError(t, store.UpsertTagChunk(TagChunk{ID: "c1", Tag: "tag:host", AuthMethod: "tailscale", CreatedAt: 10}), "UpsertTagChunk c1")

	chunks, err := store.GetAllTagChunks()
	requireNoError(t, err, "GetAllTagChunks")
	if len(chunks) != 2 || chunks[0].ID != "c1" || chunks[1].SSHUser != "core" || chunks[1].VaultSecretID != "ssh_key" {
		t.Fatalf("GetAllTagChunks = %+v, want created_at order and optional columns", chunks)
	}
	// Upserting the same id with empty optional fields stores NULL.
	requireNoError(t, store.UpsertTagChunk(TagChunk{ID: "c2", Tag: "tag:worker", AuthMethod: "password", CreatedAt: 20}), "UpsertTagChunk c2 update")
	chunks, err = store.GetAllTagChunks()
	requireNoError(t, err, "GetAllTagChunks #2")
	if chunks[1].SSHUser != "" || chunks[1].VaultSecretID != "" || chunks[1].AuthMethod != "password" {
		t.Fatalf("update did not clear optional columns: %+v", chunks[1])
	}
	deleted, err := store.DeleteTagChunk("c1")
	requireNoError(t, err, "DeleteTagChunk")
	if !deleted {
		t.Fatal("DeleteTagChunk reported no deletion")
	}
	deleted, err = store.DeleteTagChunk("c1")
	requireNoError(t, err, "DeleteTagChunk again")
	if deleted {
		t.Fatal("DeleteTagChunk deleted a missing row")
	}
}

// TestVaultVariablesAndAuditLog covers vault variable CRUD and all four audit
// query branches plus the limit clamping.
func TestVaultVariablesAndAuditLog(t *testing.T) {
	store := openInvalidationStore(t)
	requireNoError(t, store.UpsertVaultVariable("zeta", "z1"), "UpsertVaultVariable zeta")
	requireNoError(t, store.UpsertVaultVariable("alpha", "a1"), "UpsertVaultVariable alpha")
	requireNoError(t, store.UpsertVaultVariable("alpha", "a2"), "UpsertVaultVariable alpha update")

	v, ok, err := store.GetVaultVariable("alpha")
	requireNoError(t, err, "GetVaultVariable")
	if !ok || v.VaultBlock != "a2" {
		t.Fatalf("GetVaultVariable = %+v ok=%v, want a2", v, ok)
	}
	if _, ok, err := store.GetVaultVariable("missing"); ok || err != nil {
		t.Fatalf("GetVaultVariable(missing) = ok=%v err=%v, want false/nil", ok, err)
	}
	vars, err := store.ListVaultVariables()
	requireNoError(t, err, "ListVaultVariables")
	if len(vars) != 2 || vars[0].Name != "alpha" || vars[1].Name != "zeta" {
		t.Fatalf("ListVaultVariables = %+v, want name order", vars)
	}
	deleted, err := store.DeleteVaultVariable("zeta")
	requireNoError(t, err, "DeleteVaultVariable")
	if !deleted {
		t.Fatal("DeleteVaultVariable reported no deletion")
	}
	deleted, err = store.DeleteVaultVariable("zeta")
	requireNoError(t, err, "DeleteVaultVariable again")
	if deleted {
		t.Fatal("DeleteVaultVariable deleted a missing row")
	}

	events := []VaultAuditEvent{
		{ID: "e1", Timestamp: 100, VariableName: "alpha", Actor: "a", Host: "h1", Action: "read", PasswordSource: "env"},
		{ID: "e2", Timestamp: 200, VariableName: "alpha", Actor: "a", Host: "h2", Action: "write", PasswordSource: "file"},
		{ID: "e3", Timestamp: 300, VariableName: "beta", Actor: "b", Host: "h1", Action: "read", PasswordSource: "prompt"},
	}
	for _, ev := range events {
		requireNoError(t, store.RecordVaultAuditEvent(ev), "RecordVaultAuditEvent "+ev.ID)
	}
	cases := []struct {
		name              string
		varName, host     string
		limit, wantEvents int
	}{
		{"no filter", "", "", 0, 3}, // limit <= 0 defaults to 200
		{"by variable", "alpha", "", 10, 2},
		{"by host", "", "h1", 10, 2},
		{"by variable and host", "alpha", "h1", 10, 1},
		{"limit clamp", "", "", 5000, 3}, // limit > 1000 clamps to 1000
		{"limit applied", "", "", 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := store.GetVaultAuditEvents(tc.varName, tc.host, tc.limit)
			requireNoError(t, err, "GetVaultAuditEvents")
			if len(got) != tc.wantEvents {
				t.Fatalf("got %d events, want %d", len(got), tc.wantEvents)
			}
		})
	}
	all, err := store.GetVaultAuditEvents("", "", 0)
	requireNoError(t, err, "GetVaultAuditEvents all")
	if all[0].ID != "e3" {
		t.Fatalf("audit events not ordered by timestamp DESC: %+v", all)
	}
}

// TestRcloneRemotesAndMounts covers remote CRUD, name lookup, mount merge and
// the mount cleanup performed when a remote is deleted.
func TestRcloneRemotesAndMounts(t *testing.T) {
	store := openInvalidationStore(t)
	requireNoError(t, store.UpsertRcloneRemote(RcloneRemote{ID: "r2", Name: "backup", Provider: "s3", Type: "s3", ConfigJSON: `{}`, CreatedAt: 1, UpdatedAt: 1}), "UpsertRcloneRemote r2")
	requireNoError(t, store.UpsertRcloneRemote(RcloneRemote{ID: "r1", Name: "archive", Provider: "local", Type: "local", ConfigJSON: `{}`, CreatedAt: 2, UpdatedAt: 2}), "UpsertRcloneRemote r1")
	// Same id updates in place.
	requireNoError(t, store.UpsertRcloneRemote(RcloneRemote{ID: "r2", Name: "backup2", Provider: "s3", Type: "s3", ConfigJSON: `{"k":"v"}`, CreatedAt: 1, UpdatedAt: 3}), "UpsertRcloneRemote r2 update")

	remotes, err := store.GetAllRcloneRemotes()
	requireNoError(t, err, "GetAllRcloneRemotes")
	if len(remotes) != 2 || remotes[0].ID != "r1" || remotes[1].Name != "backup2" {
		t.Fatalf("GetAllRcloneRemotes = %+v, want name order with the update applied", remotes)
	}
	if r, ok, err := store.GetRcloneRemote("r1"); err != nil || !ok || r.Name != "archive" {
		t.Fatalf("GetRcloneRemote(r1) = %+v ok=%v err=%v", r, ok, err)
	}
	if _, ok, err := store.GetRcloneRemote("missing"); ok || err != nil {
		t.Fatalf("GetRcloneRemote(missing) = ok=%v err=%v, want false/nil", ok, err)
	}
	if r, ok, err := store.GetRcloneRemoteByName("backup2"); err != nil || !ok || r.ID != "r2" {
		t.Fatalf("GetRcloneRemoteByName = %+v ok=%v err=%v", r, ok, err)
	}
	if _, ok, err := store.GetRcloneRemoteByName("missing"); ok || err != nil {
		t.Fatalf("GetRcloneRemoteByName(missing) = ok=%v err=%v, want false/nil", ok, err)
	}

	mountErr := "boom"
	requireNoError(t, store.UpsertRcloneMount(RcloneMount{NodeID: "n1", RemoteID: "r1", RemoteName: "archive", MountTarget: "/mnt/a", Policy: "p", Status: "ok", InstalledAt: 1, UpdatedAt: 1}), "UpsertRcloneMount n1")
	requireNoError(t, store.UpsertRcloneMount(RcloneMount{NodeID: "n2", RemoteID: "r1", RemoteName: "archive", MountTarget: "/mnt/b", Policy: "p", Status: "error", Error: &mountErr, InstalledAt: 2, UpdatedAt: 2}), "UpsertRcloneMount n2")
	// Same (node, remote) key updates in place.
	requireNoError(t, store.UpsertRcloneMount(RcloneMount{NodeID: "n1", RemoteID: "r1", RemoteName: "archive2", MountTarget: "/mnt/a2", Policy: "q", Status: "ok", InstalledAt: 1, UpdatedAt: 3}), "UpsertRcloneMount n1 update")

	mounts, err := store.GetRcloneMounts("")
	requireNoError(t, err, "GetRcloneMounts all")
	if len(mounts) != 2 {
		t.Fatalf("GetRcloneMounts all = %+v, want 2", mounts)
	}
	filtered, err := store.GetRcloneMounts("n2")
	requireNoError(t, err, "GetRcloneMounts n2")
	if len(filtered) != 1 || filtered[0].Error == nil || *filtered[0].Error != mountErr {
		t.Fatalf("GetRcloneMounts(n2) = %+v, want the error field", filtered)
	}
	deleted, err := store.DeleteRcloneMount("n2", "r1")
	requireNoError(t, err, "DeleteRcloneMount")
	if !deleted {
		t.Fatal("DeleteRcloneMount reported no deletion")
	}
	deleted, err = store.DeleteRcloneMount("n2", "r1")
	requireNoError(t, err, "DeleteRcloneMount again")
	if deleted {
		t.Fatal("DeleteRcloneMount deleted a missing row")
	}

	// Deleting the remote also removes its remaining mount.
	deleted, err = store.DeleteRcloneRemote("r1")
	requireNoError(t, err, "DeleteRcloneRemote")
	if !deleted {
		t.Fatal("DeleteRcloneRemote reported no deletion")
	}
	mounts, err = store.GetRcloneMounts("n1")
	requireNoError(t, err, "GetRcloneMounts after remote delete")
	if len(mounts) != 0 {
		t.Fatalf("mounts for the deleted remote survived: %+v", mounts)
	}
	deleted, err = store.DeleteRcloneRemote("r1")
	requireNoError(t, err, "DeleteRcloneRemote again")
	if deleted {
		t.Fatal("DeleteRcloneRemote deleted a missing remote")
	}
}

// TestCronScheduleLifecycle covers upsert/read/list-due/update-run/delete.
func TestCronScheduleLifecycle(t *testing.T) {
	store := openInvalidationStore(t)
	nextRun := int64(1000)
	requireNoError(t, store.UpsertCronSchedule(CronSchedule{
		ID: "c2", Name: "second", CronExpression: "* * * * *", Enabled: true, ScopeKind: "host", ScopeTarget: "n1",
		TaskKind: "probe", PayloadJSON: json.RawMessage(`{"a":1}`), CreatedAt: 2, UpdatedAt: 2, NextRunAt: &nextRun,
	}), "UpsertCronSchedule c2")
	requireNoError(t, store.UpsertCronSchedule(CronSchedule{
		ID: "c1", Name: "first", CronExpression: "0 * * * *", Enabled: false, ScopeKind: "all",
		TaskKind: "backup", PayloadJSON: json.RawMessage(`{}`), CreatedAt: 1, UpdatedAt: 1,
	}), "UpsertCronSchedule c1")
	// Same id updates in place.
	requireNoError(t, store.UpsertCronSchedule(CronSchedule{
		ID: "c2", Name: "second renamed", CronExpression: "*/5 * * * *", Enabled: true, ScopeKind: "host", ScopeTarget: "n1",
		TaskKind: "probe", PayloadJSON: json.RawMessage(`{"a":2}`), CreatedAt: 2, UpdatedAt: 3, NextRunAt: &nextRun,
	}), "UpsertCronSchedule c2 update")

	all, err := store.GetAllCronSchedules()
	requireNoError(t, err, "GetAllCronSchedules")
	if len(all) != 2 || all[0].ID != "c1" || all[1].Name != "second renamed" {
		t.Fatalf("GetAllCronSchedules = %+v, want created_at order with the update applied", all)
	}
	if all[0].NextRunAt != nil || all[0].LastRunStatus != nil {
		t.Fatalf("NULL optional columns not read as nil: %+v", all[0])
	}
	if all[1].NextRunAt == nil || *all[1].NextRunAt != nextRun {
		t.Fatalf("NextRunAt = %v, want %d", all[1].NextRunAt, nextRun)
	}

	csrf, ok, err := store.GetCronSchedule("c2")
	requireNoError(t, err, "GetCronSchedule")
	if !ok || csrf.ID != "c2" {
		t.Fatalf("GetCronSchedule(c2) = %+v ok=%v", csrf, ok)
	}
	if _, ok, err := store.GetCronSchedule("missing"); ok || err != nil {
		t.Fatalf("GetCronSchedule(missing) = ok=%v err=%v, want false/nil", ok, err)
	}

	due, err := store.ListDueCronSchedules(2000)
	requireNoError(t, err, "ListDueCronSchedules due")
	if len(due) != 1 || due[0].ID != "c2" {
		t.Fatalf("ListDueCronSchedules = %+v, want only the enabled due schedule", due)
	}
	due, err = store.ListDueCronSchedules(500)
	requireNoError(t, err, "ListDueCronSchedules not yet due")
	if len(due) != 0 {
		t.Fatalf("ListDueCronSchedules(500) = %+v, want none", due)
	}

	requireNoError(t, store.SetCronScheduleNextRun("c2", nil), "SetCronScheduleNextRun nil")
	csrf, _, err = store.GetCronSchedule("c2")
	requireNoError(t, err, "GetCronSchedule after clear")
	if csrf.NextRunAt != nil {
		t.Fatalf("NextRunAt = %v after clearing, want nil", csrf.NextRunAt)
	}

	taskID, lastErr := "task-1", "oops"
	requireNoError(t, store.RecordCronScheduleRun("c2", "FAILED", 1234, &taskID, &lastErr), "RecordCronScheduleRun failed")
	csrf, _, err = store.GetCronSchedule("c2")
	requireNoError(t, err, "GetCronSchedule after failed run")
	if csrf.LastRunStatus == nil || *csrf.LastRunStatus != "FAILED" || csrf.LastRunTaskID == nil || csrf.LastRunError == nil {
		t.Fatalf("run outcome not stored: %+v", csrf)
	}
	requireNoError(t, store.RecordCronScheduleRun("c2", "OK", 2345, nil, nil), "RecordCronScheduleRun ok")
	csrf, _, err = store.GetCronSchedule("c2")
	requireNoError(t, err, "GetCronSchedule after ok run")
	if csrf.LastRunStatus == nil || *csrf.LastRunStatus != "OK" || csrf.LastRunTaskID != nil || csrf.LastRunError != nil {
		t.Fatalf("run outcome not replaced: %+v", csrf)
	}

	deleted, err := store.DeleteCronSchedule("c1")
	requireNoError(t, err, "DeleteCronSchedule")
	if !deleted {
		t.Fatal("DeleteCronSchedule reported no deletion")
	}
	deleted, err = store.DeleteCronSchedule("c1")
	requireNoError(t, err, "DeleteCronSchedule again")
	if deleted {
		t.Fatal("DeleteCronSchedule deleted a missing row")
	}
}

// TestFirewallRulesCRUD covers generated ids/timestamps, params round-trip,
// host isolation, update and delete.
func TestFirewallRulesCRUD(t *testing.T) {
	store := openInvalidationStore(t)
	// Empty id/params: the store generates an id and stores an empty object.
	requireNoError(t, store.UpsertFirewallRule(FirewallRule{HostID: "h1", Plugin: "nft", Kind: "allow_port"}), "UpsertFirewallRule generated")

	rules, err := store.ListFirewallRules("h1")
	requireNoError(t, err, "ListFirewallRules h1")
	if len(rules) != 1 || rules[0].ID == "" || rules[0].CreatedAt == 0 || rules[0].UpdatedAt == 0 {
		t.Fatalf("generated rule = %+v, want id and timestamps", rules)
	}
	if rules[0].Params == nil || len(rules[0].Params) != 0 {
		t.Fatalf("generated params = %v, want an empty map", rules[0].Params)
	}

	requireNoError(t, store.UpsertFirewallRule(FirewallRule{
		ID: "fw-1", HostID: "h1", Plugin: "nft", Kind: "deny_port",
		Params: map[string]string{"port": "22"}, Permanent: true, Adopted: true, CreatedAt: 5,
	}), "UpsertFirewallRule explicit")
	rules, err = store.ListFirewallRules("h1")
	requireNoError(t, err, "ListFirewallRules h1 #2")
	if len(rules) != 2 || rules[0].ID != "fw-1" || rules[0].Params["port"] != "22" || !rules[0].Permanent || !rules[0].Adopted {
		t.Fatalf("ListFirewallRules = %+v, want fw-1 first with params and flags", rules)
	}

	// Conflict path: same id, params and flags replaced.
	requireNoError(t, store.UpsertFirewallRule(FirewallRule{ID: "fw-1", HostID: "h1", Plugin: "nft", Kind: "deny_port", Params: map[string]string{"port": "23"}, CreatedAt: 5}), "UpsertFirewallRule update")
	rules, err = store.ListFirewallRules("h1")
	requireNoError(t, err, "ListFirewallRules h1 #3")
	if rules[0].Params["port"] != "23" || rules[0].Permanent || rules[0].Adopted {
		t.Fatalf("update did not replace params/flags: %+v", rules[0])
	}
	if other, err := store.ListFirewallRules("h2"); err != nil || len(other) != 0 {
		t.Fatalf("ListFirewallRules(h2) = %+v err=%v, want empty", other, err)
	}

	requireNoError(t, store.DeleteFirewallRule("h1", "fw-1"), "DeleteFirewallRule")
	rules, err = store.ListFirewallRules("h1")
	requireNoError(t, err, "ListFirewallRules h1 #4")
	if len(rules) != 1 {
		t.Fatalf("ListFirewallRules after delete = %+v, want 1", rules)
	}
}
