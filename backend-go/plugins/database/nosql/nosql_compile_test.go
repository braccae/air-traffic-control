package nosql

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestCompileErrorsAndDefaults(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{}

	cases := []struct {
		action string
		opts   map[string]any
		want   string
	}{
		{"query", map[string]any{}, "command is required"},
		{"database_create", map[string]any{}, "name is required"},
		{"database_drop", map[string]any{}, "name is required"},
		{"user_create", map[string]any{}, "username is required"},
		{"user_delete", map[string]any{}, "username is required"},
		{"bogus", map[string]any{}, "unsupported nosql action"},
	}
	for _, tc := range cases {
		if _, err := p.Compile(facts, tc.action, tc.opts); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Compile(%q) error = %v, want containing %q", tc.action, err, tc.want)
		}
	}

	// An empty engine falls back to the settings default (redis).
	task, err := p.Compile(facts, "query", map[string]any{"command": "PING"})
	if err != nil {
		t.Fatalf("Compile default engine failed: %v", err)
	}
	if task.Steps[0].Params["cmd"] != "redis-cli PING" {
		t.Errorf("expected redis default engine, got %v", task.Steps[0].Params["cmd"])
	}

	// A plain password is masked without naming a vault variable.
	task, err = p.Compile(facts, "user_create", map[string]any{
		"engine": "redis", "username": "u", "password": "topsecret",
	})
	if err != nil {
		t.Fatalf("Compile user_create failed: %v", err)
	}
	if task.SecretsMasked["db_password"] != "••••••••" {
		t.Errorf("unexpected masked secret: %q", task.SecretsMasked["db_password"])
	}
}

func TestCompileQueryTaskEngines(t *testing.T) {
	cases := []struct {
		engine, db, command string
		param, wantModule   string
		want                string
	}{
		{"mongodb", "app", "db.users.find()", "cmd", "ansible.builtin.command", "mongosh --quiet 'app' --eval 'db.users.find()'"},
		{"couchdb", "", "/_all_dbs", "url", "ansible.builtin.uri", "http://127.0.0.1:5984/_all_dbs"},
		{"couchdb", "", "_all_dbs", "url", "ansible.builtin.uri", "http://127.0.0.1:5984/_all_dbs"},
		{"rocksdb", "/data/db", "scan", "cmd", "ansible.builtin.command", "ldb --db='/data/db' scan"},
		{"redis", "", "GET k", "cmd", "ansible.builtin.command", "redis-cli GET k"},
		{"valkey", "", "GET k", "cmd", "ansible.builtin.command", "redis-cli GET k"},
		{"unknown-engine", "", "PING", "cmd", "ansible.builtin.command", "redis-cli PING"},
	}
	for _, tc := range cases {
		task, err := compileQueryTask(tc.engine, tc.db, tc.command, 10, map[string]string{"db_password": "masked"})
		if err != nil {
			t.Fatalf("compileQueryTask(%q) failed: %v", tc.engine, err)
		}
		if task.Steps[0].Module != tc.wantModule {
			t.Errorf("compileQueryTask(%q) module = %q, want %q", tc.engine, task.Steps[0].Module, tc.wantModule)
		}
		if got := task.Steps[0].Params[tc.param].(string); !strings.Contains(got, tc.want) {
			t.Errorf("compileQueryTask(%q) %s = %q, want containing %q", tc.engine, tc.param, got, tc.want)
		}
		if task.SecretsMasked["db_password"] != "masked" {
			t.Errorf("compileQueryTask(%q) did not propagate masked secrets: %+v", tc.engine, task.SecretsMasked)
		}
	}
}

func TestCompileDatabaseTasks(t *testing.T) {
	cases := []struct {
		engine, name string
		wantModule   string
		wantCmd      string
	}{
		{"mongodb", "events", "community.mongodb.mongodb_collection", ""},
		{"couchdb", "events", "ansible.builtin.uri", ""},
		{"rocksdb", "/data/events", "ansible.builtin.file", ""},
		{"redis", "events", "ansible.builtin.command", "SET 'events':created"},
		{"valkey", "events", "ansible.builtin.command", "SET 'events':created"},
		{"", "events", "ansible.builtin.command", "SET 'events':created"},
	}
	for _, tc := range cases {
		create, err := compileDatabaseCreateTask(tc.engine, tc.name, nil)
		if err != nil {
			t.Fatalf("compileDatabaseCreateTask(%q) failed: %v", tc.engine, err)
		}
		if create.Steps[0].Module != tc.wantModule {
			t.Errorf("create(%q) module = %q, want %q", tc.engine, create.Steps[0].Module, tc.wantModule)
		}
		if tc.wantCmd != "" && !strings.Contains(create.Steps[0].Params["cmd"].(string), tc.wantCmd) {
			t.Errorf("create(%q) cmd = %v, want containing %q", tc.engine, create.Steps[0].Params["cmd"], tc.wantCmd)
		}

		drop, err := compileDatabaseDropTask(tc.engine, tc.name, nil)
		if err != nil {
			t.Fatalf("compileDatabaseDropTask(%q) failed: %v", tc.engine, err)
		}
		if drop.Steps[0].Module != tc.wantModule {
			t.Errorf("drop(%q) module = %q, want %q", tc.engine, drop.Steps[0].Module, tc.wantModule)
		}
		if tc.wantCmd != "" && !strings.Contains(drop.Steps[0].Params["cmd"].(string), "FLUSHDB") {
			t.Errorf("drop(%q) cmd = %v, want FLUSHDB", tc.engine, drop.Steps[0].Params["cmd"])
		}
	}
}

func TestCompileUserCreateTaskEngines(t *testing.T) {
	masked := map[string]string{"db_password": "masked"}

	// MongoDB defaults: admin database and readWrite role, no password param.
	task, err := compileUserCreateTask("mongodb", "u", "", "", nil, masked)
	if err != nil {
		t.Fatalf("mongo user create failed: %v", err)
	}
	if task.Steps[0].Module != "community.mongodb.mongodb_user" || task.Steps[0].Params["database"] != "admin" {
		t.Errorf("unexpected mongo user task: %+v", task.Steps[0])
	}
	roles := task.Steps[0].Params["roles"].([]map[string]any)
	if len(roles) != 1 || roles[0]["role"] != "readWrite" {
		t.Errorf("unexpected default roles: %+v", roles)
	}
	if _, ok := task.Steps[0].Params["password"]; ok {
		t.Error("did not expect a password param without one supplied")
	}

	// Explicit roles are split and bound to the database; plain password passes through.
	task, _ = compileUserCreateTask("mongodb", "u", "root, readWrite", "app", map[string]any{"password": "pw"}, masked)
	roles = task.Steps[0].Params["roles"].([]map[string]any)
	if len(roles) != 2 || roles[1]["role"] != "readWrite" || roles[1]["db"] != "app" {
		t.Errorf("unexpected roles: %+v", roles)
	}
	if task.Steps[0].Params["password"] != "pw" {
		t.Errorf("expected plain password, got %v", task.Steps[0].Params["password"])
	}

	// A vault key wins over a plain password.
	task, _ = compileUserCreateTask("mongodb", "u", "root", "", map[string]any{
		"password": "pw", "passwordVaultKey": "vault_pw",
	}, masked)
	if task.Steps[0].Params["password"] != "{{ vault_pw }}" {
		t.Errorf("expected vault template, got %v", task.Steps[0].Params["password"])
	}

	// CouchDB user document.
	task, _ = compileUserCreateTask("couchdb", "u", "role1 role2", "", map[string]any{"passwordVaultKey": "v"}, masked)
	if task.Steps[0].Module != "ansible.builtin.uri" {
		t.Errorf("unexpected couchdb module: %s", task.Steps[0].Module)
	}
	body := task.Steps[0].Params["body"].(map[string]any)
	if body["_id"] != "org.couchdb.user:u" || body["name"] != "u" || body["type"] != "user" {
		t.Errorf("unexpected couchdb user doc: %+v", body)
	}
	if roles, ok := body["roles"].([]string); !ok || len(roles) != 2 {
		t.Errorf("unexpected couchdb roles: %+v", body["roles"])
	}
	if body["password"] != "{{ v }}" {
		t.Errorf("expected vault template in couchdb user doc, got %v", body["password"])
	}

	// Redis ACL with password and explicit permissions.
	task, _ = compileUserCreateTask("redis", "u", "~app:* +@read", "", map[string]any{"password": "pw"}, masked)
	if cmd := task.Steps[0].Params["cmd"].(string); cmd != "redis-cli ACL SETUSER u on >pw ~app:* +@read" {
		t.Errorf("unexpected redis ACL command: %q", cmd)
	}

	// Redis defaults grant all keys/commands when no roles are given.
	task, _ = compileUserCreateTask("valkey", "u", "", "", nil, masked)
	if cmd := task.Steps[0].Params["cmd"].(string); !strings.Contains(cmd, "~* +@all") {
		t.Errorf("expected default ACL permissions, got %q", cmd)
	}
}

func TestCompileUserDeleteTaskEngines(t *testing.T) {
	task, err := compileUserDeleteTask("mongodb", "u", "", nil)
	if err != nil {
		t.Fatalf("mongo user delete failed: %v", err)
	}
	if task.Steps[0].Params["database"] != "admin" || task.Steps[0].Params["state"] != "absent" {
		t.Errorf("unexpected mongo delete params: %+v", task.Steps[0].Params)
	}
	task, _ = compileUserDeleteTask("mongodb", "u", "app", nil)
	if task.Steps[0].Params["database"] != "app" {
		t.Errorf("expected explicit database, got %+v", task.Steps[0].Params)
	}

	task, _ = compileUserDeleteTask("couchdb", "u", "", nil)
	if task.Steps[0].Module != "ansible.builtin.uri" || task.Steps[0].Params["method"] != "DELETE" {
		t.Errorf("unexpected couchdb delete task: %+v", task.Steps[0])
	}

	for _, engine := range []string{"redis", "valkey", "other"} {
		task, err := compileUserDeleteTask(engine, "u", "", nil)
		if err != nil {
			t.Fatalf("user delete (%q) failed: %v", engine, err)
		}
		if !strings.Contains(task.Steps[0].Params["cmd"].(string), "ACL DELUSER 'u'") {
			t.Errorf("unexpected ACL delete command for %q: %v", engine, task.Steps[0].Params["cmd"])
		}
	}
}

func TestCompileTaskActionResolution(t *testing.T) {
	p := New()
	task, err := p.CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{
		Params: map[string]any{"action": "query", "engine": "redis", "command": "PING"},
	})
	if err != nil {
		t.Fatalf("CompileTask failed: %v", err)
	}
	if task.Steps[0].Params["cmd"] != "redis-cli PING" {
		t.Errorf("unexpected CompileTask step: %+v", task.Steps[0])
	}

	if _, err := p.CompileTask(context.Background(), plugin.HostFacts{}, newapi.TaskRequest{}); err == nil {
		t.Error("expected error for empty action")
	}
}
