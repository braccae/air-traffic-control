package hostcache

import "testing"

// mustExecSQL runs raw statements against a Store's own handle. Tests use it
// to inject rows SQLite accepts at the storage layer but the typed scanners
// reject (NULL in a scanned column, text in an integer column), which is how
// the Scan error branches are reached without mocking database/sql.
func mustExecSQL(t *testing.T, store *Store, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		if _, err := store.SQLDB().Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
}

// TestMalformedRowsSurfaceScanErrors feeds each reader a stored row whose
// column type cannot be scanned into the Go destination and requires the
// method to return the error instead of a zero-valued entry.
func TestMalformedRowsSurfaceScanErrors(t *testing.T) {
	tasksRow := `INSERT INTO tasks (id, start_time, node_target, user, description, progress, status, category, updated_at)
		VALUES ('t', '', '', '', '', 'not-a-number', '', '', 0)`

	cases := []struct {
		name    string
		setup   []string
		surface func(*Store) error
	}{
		{
			name: "GetAllHosts",
			setup: []string{
				`DROP TABLE hosts`,
				`CREATE TABLE hosts (id TEXT, node_json TEXT, sort_order INTEGER, updated_at INTEGER)`,
				`INSERT INTO hosts VALUES ('h', NULL, 0, 0)`,
			},
			surface: func(s *Store) error { _, err := s.GetAllHosts(); return err },
		},
		{
			name:    "GetAllTasks",
			setup:   []string{tasksRow},
			surface: func(s *Store) error { _, err := s.GetAllTasks(0); return err },
		},
		{
			name:    "UpdateTask",
			setup:   []string{tasksRow},
			surface: func(s *Store) error { return s.UpdateTask("t", TaskUpdate{}) },
		},
		{
			name: "GetAllGroupVars",
			setup: []string{
				`DROP TABLE group_vars_cache`,
				`CREATE TABLE group_vars_cache (file_path TEXT, content TEXT, updated_at INTEGER)`,
				`INSERT INTO group_vars_cache VALUES ('f.yml', NULL, 0)`,
			},
			surface: func(s *Store) error { _, err := s.GetAllGroupVars(); return err },
		},
		{
			name: "GetAllCustomFolders",
			setup: []string{
				`DROP TABLE inventory_folders`,
				`CREATE TABLE inventory_folders (id TEXT, name TEXT, created_at INTEGER)`,
				`INSERT INTO inventory_folders VALUES ('f', NULL, 0)`,
			},
			surface: func(s *Store) error { _, err := s.GetAllCustomFolders(); return err },
		},
		{
			name: "GetAllTagChunks",
			setup: []string{
				`DROP TABLE tag_inventory_chunks`,
				`CREATE TABLE tag_inventory_chunks (id TEXT, tag TEXT, ssh_user TEXT, vault_secret_id TEXT, auth_method TEXT, created_at INTEGER)`,
				`INSERT INTO tag_inventory_chunks VALUES ('c', 'tag:host', NULL, NULL, NULL, 0)`,
			},
			surface: func(s *Store) error { _, err := s.GetAllTagChunks(); return err },
		},
		{
			name: "ListVaultVariables",
			setup: []string{
				`DROP TABLE vault_variables`,
				`CREATE TABLE vault_variables (name TEXT, vault_block TEXT, created_at INTEGER, updated_at INTEGER)`,
				`INSERT INTO vault_variables VALUES (NULL, 'block', 0, 0)`,
			},
			surface: func(s *Store) error { _, err := s.ListVaultVariables(); return err },
		},
		{
			name: "GetVaultAuditEvents",
			setup: []string{
				`DROP TABLE vault_audit_log`,
				`CREATE TABLE vault_audit_log (id TEXT, timestamp INTEGER, variable_name TEXT, actor TEXT, host TEXT, action TEXT, password_source TEXT)`,
				`INSERT INTO vault_audit_log VALUES ('e', 0, NULL, '', '', '', '')`,
			},
			surface: func(s *Store) error { _, err := s.GetVaultAuditEvents("", "", 0); return err },
		},
		{
			name: "GetAllRcloneRemotes",
			setup: []string{
				`DROP TABLE rclone_remotes`,
				`CREATE TABLE rclone_remotes (id TEXT, name TEXT, provider TEXT, type TEXT, config_json TEXT, created_at INTEGER, updated_at INTEGER)`,
				`INSERT INTO rclone_remotes VALUES ('r', NULL, '', '', '', 0, 0)`,
			},
			surface: func(s *Store) error { _, err := s.GetAllRcloneRemotes(); return err },
		},
		{
			name: "GetRcloneMounts",
			setup: []string{
				`DROP TABLE rclone_mounts`,
				`CREATE TABLE rclone_mounts (node_id TEXT, remote_id TEXT, remote_name TEXT, mount_target TEXT, policy TEXT, status TEXT, error TEXT, installed_at INTEGER, updated_at INTEGER)`,
				`INSERT INTO rclone_mounts VALUES ('n', 'r', NULL, '', '', '', NULL, 0, 0)`,
			},
			surface: func(s *Store) error { _, err := s.GetRcloneMounts(""); return err },
		},
		{
			name: "GetAllCronSchedules",
			setup: []string{
				`INSERT INTO cron_schedules (id, name, cron_expression, enabled, scope_kind, scope_target, task_kind, payload_json, created_at, updated_at)
				 VALUES ('c', 'c', '* * * * *', 'not-a-number', 'host', 'n', 'probe', '{}', 0, 0)`,
			},
			surface: func(s *Store) error { _, err := s.GetAllCronSchedules(); return err },
		},
		{
			name: "ListDueCronSchedules",
			setup: []string{
				`DROP TABLE cron_schedules`,
				`CREATE TABLE cron_schedules (
					id TEXT, name TEXT, cron_expression TEXT, enabled INTEGER, scope_kind TEXT,
					scope_target TEXT, task_kind TEXT, payload_json TEXT, created_at INTEGER,
					updated_at INTEGER, next_run_at INTEGER, last_run_at INTEGER,
					last_run_status TEXT, last_run_task_id TEXT, last_run_error TEXT)`,
				`INSERT INTO cron_schedules (id, name, cron_expression, enabled, scope_kind, scope_target, task_kind, payload_json, created_at, updated_at, next_run_at)
				 VALUES ('c', 'c', '* * * * *', 1, 'host', 'n', 'probe', '{}', NULL, 0, 5)`,
			},
			surface: func(s *Store) error { _, err := s.ListDueCronSchedules(10); return err },
		},
		{
			name: "ListFirewallRules",
			setup: []string{
				`INSERT INTO firewall_rules (id, host_id, plugin, kind, params_json, permanent, adopted, created_at, updated_at)
				 VALUES ('fw', 'h', 'nft', 'allow_port', '{}', 0, 0, 'not-a-number', 0)`,
			},
			surface: func(s *Store) error { _, err := s.ListFirewallRules("h"); return err },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := openInvalidationStore(t)
			mustExecSQL(t, store, tc.setup...)
			if err := tc.surface(store); err == nil {
				t.Fatalf("%s accepted the malformed row", tc.name)
			}
		})
	}
}
