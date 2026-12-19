package sql

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func compileOK(t *testing.T, p *Plugin, action string, opts map[string]any) plugin.TaskSpec {
	t.Helper()
	spec, err := p.Compile(plugin.HostFacts{}, action, opts)
	if err != nil {
		t.Fatalf("Compile(%s): %v", action, err)
	}
	return spec
}

func sqlOpts(engine string) map[string]any {
	return map[string]any{
		"engine": engine, "query": "SELECT 1;", "name": "db1",
		"username": "u1", "database": "db1", "roles": "SELECT",
	}
}

func TestCompileModules(t *testing.T) {
	p := New()
	for _, tc := range []struct{ action, engine, want string }{
		{"query", "mariadb", "community.mysql.mysql_query"},
		{"query", "mssql", "ansible.builtin.command"},
		{"query", "sqlite", "community.postgresql.postgresql_query"},
		{"database_create", "mariadb", "community.mysql.mysql_db"},
		{"database_create", "mssql", "ansible.builtin.command"},
		{"database_create", "sqlite", "community.postgresql.postgresql_db"},
		{"database_drop", "mariadb", "community.mysql.mysql_db"},
		{"database_drop", "mssql", "ansible.builtin.command"},
		{"database_drop", "sqlite", "community.postgresql.postgresql_db"},
		{"user_create", "mariadb", "community.mysql.mysql_user"},
		{"user_create", "mssql", "ansible.builtin.command"},
		{"user_create", "sqlite", "community.postgresql.postgresql_user"},
		{"user_drop", "postgres", "community.postgresql.postgresql_user"},
		{"user_drop", "mariadb", "community.mysql.mysql_user"},
		{"user_drop", "mssql", "ansible.builtin.command"},
		{"user_drop", "sqlite", "community.postgresql.postgresql_user"},
		{"user_delete", "mariadb", "community.mysql.mysql_user"},
		{"database_dump", "mariadb", "ansible.builtin.shell"},
		{"database_dump", "mssql", "ansible.builtin.command"},
		{"database_dump", "sqlite", "ansible.builtin.shell"},
	} {
		t.Run(tc.action+"/"+tc.engine, func(t *testing.T) {
			spec := compileOK(t, p, tc.action, sqlOpts(tc.engine))
			if len(spec.Steps) != 1 || spec.Steps[0].Module != tc.want {
				t.Errorf("steps = %+v, want module %q", spec.Steps, tc.want)
			}
		})
	}
}

func TestCompileDefaultsAndAliases(t *testing.T) {
	p := New()
	spec, err := p.Compile(plugin.HostFacts{}, "  QUERY  ", map[string]any{"query": "SELECT 1;"})
	if err != nil || spec.Steps[0].Module != "community.postgresql.postgresql_query" {
		t.Errorf("default engine = %+v, %v", spec, err)
	}
	spec, err = p.Compile(plugin.HostFacts{}, "user_delete", map[string]any{"engine": "PostgreSQL", "username": "u1"})
	if err != nil || spec.Steps[0].Module != "community.postgresql.postgresql_user" || spec.Steps[0].Params["state"] != "absent" {
		t.Errorf("user_delete alias = %+v, %v", spec, err)
	}
}

func TestCompileUserCreateVariants(t *testing.T) {
	p := New()
	params := func(opts map[string]any) (map[string]any, plugin.TaskSpec) {
		spec := compileOK(t, p, "user_create", opts)
		return spec.Steps[0].Params, spec
	}

	got, _ := params(map[string]any{"engine": "mariadb", "username": "u", "roles": "db.*:ALL", "database": "ignored", "password": "pw"})
	if got["priv"] != "db.*:ALL" || got["password"] != "pw" {
		t.Errorf("mariadb params = %+v", got)
	}
	got, _ = params(map[string]any{"engine": "mysql", "username": "u", "roles": "SELECT", "database": "shop"})
	if got["priv"] != "shop.*:SELECT" {
		t.Errorf("mysql priv = %v", got["priv"])
	}
	got, spec := params(map[string]any{"engine": "postgres", "username": "u", "passwordVaultKey": "vault_pw", "roles": "SUPERUSER", "database": "app"})
	if got["password"] != "{{ vault_pw }}" || got["role_attr_flags"] != "SUPERUSER" || got["db"] != "app" || spec.SecretsMasked["db_password"] != "•••••••• (vault: vault_pw)" {
		t.Errorf("postgres params = %+v masked = %+v", got, spec.SecretsMasked)
	}
	if _, spec = params(map[string]any{"engine": "postgres", "username": "u", "password": "plain"}); spec.SecretsMasked["db_password"] != "••••••••" {
		t.Errorf("masked password = %+v", spec.SecretsMasked)
	}
	got, _ = params(map[string]any{"engine": "mssql", "username": "u", "password": "pw", "database": "app"})
	cmd := got["cmd"].(string)
	if !strings.Contains(cmd, "WITH PASSWORD = N") || !strings.Contains(cmd, "pw") || !strings.Contains(cmd, "USE [app]; CREATE USER [u] FOR LOGIN [u];") {
		t.Errorf("mssql cmd = %s", cmd)
	}
	if got, _ = params(map[string]any{"engine": "mssql", "username": "u"}); strings.Contains(got["cmd"].(string), "pw") {
		t.Errorf("expected empty password clause: %s", got["cmd"])
	}
}

func TestCompileDatabaseCreateVariants(t *testing.T) {
	p := New()
	params := compileOK(t, p, "database_create", map[string]any{"engine": "postgres", "name": "app", "owner": "dba"}).Steps[0].Params
	if params["owner"] != "dba" || params["encoding"] != "UTF8" || params["state"] != "present" {
		t.Errorf("postgres create params = %+v", params)
	}
	params = compileOK(t, p, "database_create", map[string]any{"engine": "mariadb", "name": "app", "encoding": "utf8mb4"}).Steps[0].Params
	if params["encoding"] != "utf8mb4" {
		t.Errorf("mariadb encoding = %v", params["encoding"])
	}
}

func TestCompileErrors(t *testing.T) {
	p := New()
	for _, tc := range []struct {
		action string
		opts   map[string]any
	}{
		{"query", map[string]any{}},
		{"database_create", map[string]any{}},
		{"database_drop", map[string]any{}},
		{"user_create", map[string]any{}},
		{"user_drop", map[string]any{}},
		{"database_dump", map[string]any{}},
		{"bogus", map[string]any{}},
	} {
		if _, err := p.Compile(plugin.HostFacts{}, tc.action, tc.opts); err == nil {
			t.Errorf("expected %s to fail", tc.action)
		}
	}
}

func TestCompileTask(t *testing.T) {
	p := New()
	ctx := context.Background()
	if _, err := p.CompileTask(ctx, plugin.HostFacts{}, newapi.TaskRequest{}); err == nil {
		t.Error("expected empty task request to fail")
	}
	if _, err := p.CompileTask(ctx, plugin.HostFacts{}, newapi.TaskRequest{Params: map[string]any{"action": 5}}); err == nil {
		t.Error("expected non-string action param to fail")
	}
	spec, err := p.CompileTask(ctx, plugin.HostFacts{}, newapi.TaskRequest{Action: "query", Params: map[string]any{"query": "SELECT 1;"}})
	if err != nil || spec.Steps[0].Module != "community.postgresql.postgresql_query" {
		t.Errorf("CompileTask(Action) = %+v, %v", spec, err)
	}
	spec, err = p.CompileTask(ctx, plugin.HostFacts{}, newapi.TaskRequest{Params: map[string]any{"action": "database_drop", "name": "legacy"}})
	if err != nil || spec.Steps[0].Params["state"] != "absent" {
		t.Errorf("CompileTask(Params action) = %+v, %v", spec, err)
	}
}

func TestDatabaseDumpVariants(t *testing.T) {
	p := New()
	creds := plugin.HostFacts{Overrides: map[string]string{
		"postgres_socket": "/run/postgresql/.s.PGSQL.5432", "postgres_port": "5433",
		"postgres_user": "pg", "postgres_password": "secret",
	}}
	maria := plugin.HostFacts{Overrides: map[string]string{
		"mariadb_socket": "/run/mysqld/mysqld.sock", "mariadb_port": "3307",
		"mysql_user": "root", "mariadb_password": "pw",
	}}
	for _, tc := range []struct {
		name     string
		h        plugin.HostFacts
		opts     map[string]any
		wantName string
		wantCmd  []string
		masked   bool
	}{
		{"postgres default", plugin.HostFacts{}, map[string]any{"database": "app"}, "/tmp/app_dump.sql", []string{"-Fp", "-f '/tmp/app_dump.sql' 'app'"}, false},
		{"postgres custom", plugin.HostFacts{}, map[string]any{"database": "app", "format": "custom"}, "/tmp/app_dump.dump", []string{"-Fc"}, false},
		{"postgres directory", plugin.HostFacts{}, map[string]any{"database": "app", "format": "directory"}, "/tmp/app_dump_dir", []string{"-Fd"}, false},
		{"postgres tar", plugin.HostFacts{}, map[string]any{"database": "app", "format": "tar"}, "/tmp/app_dump.tar", []string{"-Ft"}, false},
		{"postgres compress", plugin.HostFacts{}, map[string]any{"database": "app", "compress": true}, "/tmp/app_dump.sql.gz", []string{"| gzip >"}, false},
		{"postgres creds", creds, map[string]any{"database": "app", "scope": "data_only", "clean": true}, "/tmp/app_dump.sql", []string{"PGPASSWORD='secret'", "-h '/run/postgresql'", "-p 5433", "-U 'pg'", "--data-only", "--clean"}, true},
		{"postgres host schema", plugin.HostFacts{Overrides: map[string]string{"postgres_host": "db1"}}, map[string]any{"database": "app", "scope": "schema_only"}, "/tmp/app_dump.sql", []string{"-h 'db1'", "--schema-only"}, false},
		{"mariadb all", maria, map[string]any{"engine": "mariadb", "database": "app", "format": "single-transaction", "scope": "schema_only", "clean": true, "compress": true}, "/tmp/app_dump.sql.gz", []string{"-S '/run/mysqld/mysqld.sock'", "-P 3307", "-u 'root'", "-p'pw'", "--single-transaction", "--no-data", "--add-drop-table", "| gzip >"}, true},
		{"mariadb data only", plugin.HostFacts{Overrides: map[string]string{"mysql_host": "db1"}}, map[string]any{"engine": "mysql", "database": "app", "scope": "data_only"}, "/tmp/app_dump.sql", []string{"-h 'db1'", "--no-create-info"}, false},
		{"mssql", plugin.HostFacts{Overrides: map[string]string{"mssql_host": "db1", "mssql_port": "1434", "mssql_user": "sa"}}, map[string]any{"engine": "mssql", "database": "app"}, "/tmp/app_dump.bak", []string{"-S 'db1,1434'", "-U 'sa'", "BACKUP DATABASE [app]", "/tmp/app_dump.bak"}, false},
		{"explicit path", plugin.HostFacts{}, map[string]any{"database": "app", "output_path": "/var/backups/app.sql"}, "/var/backups/app.sql", []string{"-f '/var/backups/app.sql'"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := p.Compile(tc.h, "database_dump", tc.opts)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			if !strings.Contains(spec.Name, tc.wantName) {
				t.Errorf("name %q missing %q", spec.Name, tc.wantName)
			}
			cmd, _ := spec.Steps[0].Params["cmd"].(string)
			for _, want := range tc.wantCmd {
				if !strings.Contains(cmd, want) {
					t.Errorf("cmd missing %q: %s", want, cmd)
				}
			}
			if tc.masked && spec.SecretsMasked["db_password"] != "••••••••" {
				t.Errorf("masked = %+v", spec.SecretsMasked)
			}
		})
	}

	if spec := compileOK(t, p, "database_dump", map[string]any{"name": "legacy"}); !strings.Contains(spec.Name, "/tmp/legacy_dump.sql") {
		t.Errorf("name fallback = %q", spec.Name)
	}
}
