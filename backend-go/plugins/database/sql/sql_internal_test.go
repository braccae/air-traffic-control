package sql

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// runnerFunc adapts a function to plugin.Runner for offline, scripted tests.
type runnerFunc func(cmd string) (string, error)

func (f runnerFunc) RunCommand(_ context.Context, cmd string) (string, error) { return f(cmd) }

// scriptedRunner replies with the first scripted response whose match is a
// substring of the command. It optionally records every command it receives.
type scriptedRunner struct {
	replies []scriptedReply
	seen    *[]string
}

type scriptedReply struct {
	match string
	out   string
	err   error
}

func (r scriptedRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	if r.seen != nil {
		*r.seen = append(*r.seen, cmd)
	}
	for _, reply := range r.replies {
		if strings.Contains(cmd, reply.match) {
			return reply.out, reply.err
		}
	}
	return "", nil
}

func TestCompatibleOSFamilies(t *testing.T) {
	p := New()
	for _, tc := range []struct {
		osFamily string
		want     bool
	}{
		{"", true},
		{"linux", true},
		{"freebsd", true},
		{"darwin", true},
		{"Linux", true},
		{"windows", false},
		{"Windows", false},
		{" WINDOWS ", false},
		{"router_switch", false},
	} {
		if got := p.Compatible(plugin.HostFacts{OSFamily: tc.osFamily}); got != tc.want {
			t.Errorf("Compatible(OSFamily=%q) = %v, want %v", tc.osFamily, got, tc.want)
		}
	}
}

func TestPgrepEngineProcesses(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  string
		want []string
	}{
		{"pgrep lines", "101 postgres\n202 mysqld\n303 sqlservr\n404 postmaster\n505 mariadbd", []string{"mariadbd", "mysqld", "postgres", "postmaster", "sqlservr"}},
		{"error echoing command", "pgrep : The term 'pgrep' is not recognized.\n+ pgrep -l '^(postgres|postmaster|mysqld|mariadbd|sqlservr)$'", nil},
		{"process name without pid", "postgres\nmysqld", nil},
		{"non numeric pid", "pid postgres", nil},
		{"unrelated process", "101 nginx", nil},
		{"uppercase process name", "101 Postgres", []string{"postgres"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := pgrepEngineProcesses(tc.out)
			if len(got) != len(tc.want) {
				t.Fatalf("pgrepEngineProcesses(%q) = %v, want %v", tc.out, got, tc.want)
			}
			for _, name := range tc.want {
				if !got[name] {
					t.Errorf("pgrepEngineProcesses(%q) missing %q: %v", tc.out, name, got)
				}
			}
		})
	}
}

func TestProbeIgnoresEngineWordsInErrorText(t *testing.T) {
	psError := "pgrep : The term 'pgrep' is not recognized as the name of a cmdlet, function, script file, or operable program.\n" +
		"At line:1 char:1\n" +
		"+ pgrep -l '^(postgres|postmaster|mysqld|mariadbd|sqlservr)$' 2>/dev/null || true\n" +
		"+ ~~~~~\n" +
		"    + CategoryInfo          : ObjectNotFound: (pgrep:String) [], CommandNotFoundException"
	det, err := New().Probe(context.Background(), scriptedRunner{replies: []scriptedReply{{match: "pgrep", out: psError}}}, plugin.HostFacts{OSFamily: "windows"})
	if err != nil {
		t.Fatalf("Probe error: %v", err)
	}
	if det.Detected {
		t.Errorf("Probe fabricated an engine from error text: %+v", det)
	}
	if det.Status != "UNAVAILABLE" {
		t.Errorf("Probe status = %q, want UNAVAILABLE", det.Status)
	}
	if strings.Contains(det.Details, "Engines:") {
		t.Errorf("Probe listed engines from error text: %+v", det)
	}
}

func TestProbeOfflineAndError(t *testing.T) {
	p := New()
	ctx := context.Background()
	det, err := p.Probe(ctx, nil, plugin.HostFacts{})
	if err != nil || det.Detected || det.Status != "OFFLINE" || det.Error != "runner is nil" {
		t.Errorf("nil runner = %+v, %v", det, err)
	}
	errRunner := runnerFunc(func(string) (string, error) { return "", errors.New("boom") })
	if det, err = p.Probe(ctx, errRunner, plugin.HostFacts{}); err != nil || det.Detected || det.Status != "ERROR" || !strings.Contains(det.Error, "boom") {
		t.Errorf("error runner = %+v, %v", det, err)
	}
}

func TestProbeDetectionSources(t *testing.T) {
	p := New()
	for _, tc := range []struct {
		name    string
		replies []scriptedReply
		over    map[string]string
		want    string
	}{
		{"processes", []scriptedReply{
			{match: "pgrep -l", out: "101 postgres\n202 mysqld\n303 sqlservr"},
		}, nil, "ONLINE (mariadb, mssql, postgres)"},
		{"mariadbd akonadi ignored", []scriptedReply{
			{match: "pgrep -l", out: "404 mariadbd"},
			{match: "pgrep -a", out: "404 mariadbd /usr/lib/akonadi/akonadiserver"},
		}, nil, "UNAVAILABLE"},
		{"mariadbd accepted when pgrep -a empty", []scriptedReply{
			{match: "pgrep -l", out: "404 mariadbd"},
		}, nil, "ONLINE (mariadb)"},
		{"mariadbd non-akonadi", []scriptedReply{
			{match: "pgrep -l", out: "404 mariadbd"},
			{match: "pgrep -a", out: "404 mariadbd /usr/sbin/mariadbd"},
		}, nil, "ONLINE (mariadb)"},
		{"sockets and listening port", []scriptedReply{
			{match: "for s in", out: "PG_SOCK:/run/postgresql/.s.PGSQL.5432\nMARIA_SOCK:/run/mysqld/mysqld.sock\nMSSQL_SOCK:/var/opt/mssql/.system/mssql.sock\n===SS===\nLISTEN 0 128 0.0.0.0:5432 0.0.0.0:*"},
		}, nil, "ONLINE (mariadb, mssql, postgres)"},
		{"listening ports only", []scriptedReply{
			{match: "for s in", out: "===SS===\nLISTEN 0 128 [::]:3306 [::]:*\nLISTEN 0 128 127.0.0.1:1433 0.0.0.0:*"},
		}, nil, "ONLINE (mariadb, mssql)"},
		{"explicit overrides", nil, map[string]string{
			"sql_engine": "sqlite", "postgres_host": "db1", "mariadb_port": "3307", "mssql_socket": "/run/mssql.sock",
		}, "ONLINE (mariadb, mssql, postgres, sqlite)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			det, err := p.Probe(context.Background(), scriptedRunner{replies: tc.replies}, plugin.HostFacts{OSFamily: "linux", Overrides: tc.over})
			if err != nil || det.Status != tc.want || det.Detected != (tc.want != "UNAVAILABLE") {
				t.Errorf("Probe = %+v, %v, want %q", det, err, tc.want)
			}
		})
	}
}

func TestProbeUsesConfiguredPortsAndSockets(t *testing.T) {
	seen := []string{}
	_, _ = New().Probe(context.Background(), scriptedRunner{seen: &seen}, plugin.HostFacts{Overrides: map[string]string{
		"postgres_port": "5433", "postgres_socket": "/custom/pg.sock", "mariadb_socket": "/custom/maria.sock",
	}})
	joined := strings.Join(seen, "\n")
	for _, want := range []string{"5433", "/custom/pg.sock", "/custom/maria.sock"} {
		if !strings.Contains(joined, want) {
			t.Errorf("probe commands missing %q:\n%s", want, joined)
		}
	}
}

func TestReadNilRunnerAndMSSQL(t *testing.T) {
	p := New()
	if _, err := p.Read(context.Background(), nil, plugin.HostFacts{}); err == nil {
		t.Fatal("expected Read with nil runner to fail")
	}
	r := scriptedRunner{replies: []scriptedReply{
		{match: "command -v sqlcmd", out: "/opt/mssql-tools/bin/sqlcmd"},
		{match: "SELECT @@VERSION;", out: "Microsoft SQL Server 2022\nmore text"},
		{match: "SELECT name FROM sys.databases;", out: "master\n-\ntempdb\n"},
		{match: "sys.server_principals", out: "sa SQL_LOGIN\n- header\n"},
	}}
	res, err := p.Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	data := res.(map[string]any)
	// Nothing is detected on this host, so only the engine with an installed
	// client (MSSQL) is inspected; the UNAVAILABLE details must not fabricate
	// the other two.
	if data["count"] != 1 {
		t.Errorf("count = %v, want only the engine with a client", data["count"])
	}
	var found bool
	for _, st := range data["engines"].([]EngineStatus) {
		if st.Engine != "mssql" {
			continue
		}
		found = true
		if st.Status != "active" || st.Version != "Microsoft SQL Server 2022" || strings.Join(st.Databases, ",") != "master,tempdb" {
			t.Errorf("mssql status = %+v", st)
		}
		if len(st.Users) != 1 || st.Users[0].Username != "sa" || strings.Join(st.Users[0].Roles, ",") != "SQL_LOGIN" {
			t.Errorf("mssql users = %+v", st.Users)
		}
	}
	if !found {
		t.Error("mssql engine missing from Read result")
	}
}

// TestReadUnsupportedOnWindows pins the Windows guard: the plugin's commands
// are POSIX shell, so Read must fail before running anything instead of
// parsing PowerShell CLIXML error text as engine data.
func TestReadUnsupportedOnWindows(t *testing.T) {
	seen := []string{}
	clixml := "#< CLIXML\n" +
		"<Objs Version=\"1.1.0.1\" xmlns=\"http://schemas.microsoft.com/powershell/2004/04\">" +
		"<S S=\"error\">pgrep : The term 'pgrep' is not recognized as the name of a cmdlet.</S>" +
		"<S S=\"error\">+ pgrep -l '^(postgres|postmaster|mysqld|mariadbd|sqlservr)$'</S></Objs>"
	res, err := New().Read(context.Background(), scriptedRunner{seen: &seen, replies: []scriptedReply{{match: "", out: clixml}}}, plugin.HostFacts{OSFamily: " Windows "})
	if err == nil || !strings.Contains(err.Error(), "not supported on Windows") {
		t.Fatalf("Read error = %v, want unsupported Windows error", err)
	}
	if res != nil {
		t.Errorf("Read result = %+v, want nil", res)
	}
	if len(seen) != 0 {
		t.Errorf("Read ran %d commands on a Windows host, want 0: %v", len(seen), seen)
	}
}

// TestReadDetectedEngine covers the positive detection path through Read.
func TestReadDetectedEngine(t *testing.T) {
	res, err := New().Read(context.Background(), scriptedRunner{replies: []scriptedReply{
		{match: "pgrep -l", out: "101 postgres"},
		{match: "command -v psql", out: "/usr/bin/psql"},
		{match: "SELECT version();", out: "PostgreSQL 16.2"},
		{match: "pg_database", out: "postgres"},
		{match: "SELECT usename, usesuper", out: "postgres|t|t"},
		{match: "pg_stat_activity", out: "1"},
	}}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	data := res.(map[string]any)
	if data["count"] != 1 {
		t.Errorf("count = %v, want 1", data["count"])
	}
	engines := data["engines"].([]EngineStatus)
	if len(engines) != 1 || engines[0].Engine != "postgres" || engines[0].Version != "PostgreSQL 16.2" {
		t.Errorf("engines = %+v, want the detected postgres engine", engines)
	}
}

// TestReadUndetectedEnginesAreNotInspected pins the fix for a host with no SQL
// engine at all: Probe's UNAVAILABLE details name every supported engine, but
// Read must return zero engines instead of fabricating them as active.
func TestReadUndetectedEnginesAreNotInspected(t *testing.T) {
	seen := []string{}
	res, err := New().Read(context.Background(), scriptedRunner{seen: &seen}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	data := res.(map[string]any)
	if data["count"] != 0 {
		t.Errorf("count = %v, want 0", data["count"])
	}
	if engines := data["engines"].([]EngineStatus); len(engines) != 0 {
		t.Errorf("engines = %+v, want none", engines)
	}
	for _, cmd := range seen {
		for _, inspect := range []string{"SELECT version();", "SELECT VERSION();", "SELECT @@VERSION;"} {
			if strings.Contains(cmd, inspect) {
				t.Errorf("undetected engine was inspected with %q: %s", inspect, cmd)
			}
		}
	}
}

func TestInspectPostgres(t *testing.T) {
	ctx := context.Background()
	h := plugin.HostFacts{Overrides: map[string]string{
		"postgres_port": "5433", "postgres_socket": "/run/postgresql/.s.PGSQL.5433",
		"postgres_user": "admin", "postgres_database": "app", "postgres_password": "s3cr3t",
	}}
	seen := []string{}
	st := inspectPostgres(ctx, runnerFunc(func(cmd string) (string, error) {
		seen = append(seen, cmd)
		switch {
		case strings.Contains(cmd, "SELECT version();"):
			return "PostgreSQL 16.2 on x86_64\nsecond line", nil
		case strings.Contains(cmd, "pg_database"):
			return "postgres\napp_db\n", nil
		case strings.Contains(cmd, "SELECT usename, usesuper, usecreatedb"):
			return "postgres|t|t\napp|false|true\nreader|f|f", nil
		case strings.Contains(cmd, "pg_stat_activity"):
			return "7", nil
		}
		return "", nil
	}), "/usr/bin/psql", h, true)
	if st.Version != "PostgreSQL 16.2 on x86_64" || st.Status != "active" || strings.Join(st.Databases, ",") != "app_db,postgres" {
		t.Errorf("status = %+v", st)
	}
	for i, want := range []string{"superuser,createdb", "createdb", ""} {
		if got := strings.Join(st.Users[i].Roles, ","); got != want {
			t.Errorf("user %d roles = %q, want %q", i, got, want)
		}
	}
	for key, want := range map[string]any{
		"port": "5433", "socket": "/run/postgresql/.s.PGSQL.5433", "user": "admin",
		"database": "app", "active_connections": "7",
	} {
		if st.Metrics[key] != want {
			t.Errorf("metric %s = %v, want %v", key, st.Metrics[key], want)
		}
	}
	joined := strings.Join(seen, "\n")
	for _, want := range []string{"PGPASSWORD='s3cr3t'", "-h '/run/postgresql'", "-p 5433", "-U 'admin'", "-d 'app'"} {
		if !strings.Contains(joined, want) {
			t.Errorf("commands missing %q:\n%s", want, joined)
		}
	}

	// Socket-directory fallback when the default connection returns nothing.
	sock := inspectPostgres(ctx, runnerFunc(func(cmd string) (string, error) {
		if strings.Contains(cmd, "[ -S '/custom/sock'/.s.PGSQL.5432 ]") && strings.Contains(cmd, "SELECT version();") {
			return "PostgreSQL 15", nil
		}
		return "", nil
	}), "/usr/bin/psql", plugin.HostFacts{Overrides: map[string]string{"postgres_socket": "/custom/sock/.s.PGSQL.5432"}}, false)
	if sock.Version != "PostgreSQL 15" || sock.Metrics["socket"] != "/custom/sock/.s.PGSQL.5432" {
		t.Errorf("socket fallback = %+v", sock)
	}

	// Container-exec fallback when no psql client is installed.
	ctr := inspectPostgres(ctx, runnerFunc(func(cmd string) (string, error) {
		if !strings.Contains(cmd, "for rt in") {
			return "", nil
		}
		switch {
		case strings.Contains(cmd, "SELECT version();"):
			return "PostgreSQL 14", nil
		case strings.Contains(cmd, "pg_database"):
			return "db1", nil
		case strings.Contains(cmd, "SELECT usename ||"):
			return "admin|t|f", nil
		case strings.Contains(cmd, "pg_stat_activity"):
			return "2", nil
		}
		return "", nil
	}), "", plugin.HostFacts{}, false)
	if ctr.Version != "PostgreSQL 14" || ctr.Users[0].Roles[0] != "superuser" || ctr.Metrics["active_connections"] != "2" {
		t.Errorf("container fallback = %+v", ctr)
	}

	for _, detected := range []bool{false, true} {
		empty := inspectPostgres(ctx, runnerFunc(func(string) (string, error) { return "", nil }), "", plugin.HostFacts{}, detected)
		want := "inactive"
		if detected {
			want = "active"
		}
		if empty.Status != want || len(empty.Databases) != 0 || len(empty.Users) != 0 {
			t.Errorf("detected=%v status = %+v, want %q", detected, empty, want)
		}
	}
}

func TestInspectMariaDB(t *testing.T) {
	ctx := context.Background()
	h := plugin.HostFacts{Overrides: map[string]string{
		"mariadb_port": "3307", "mariadb_socket": "/run/mysqld/mysqld.sock",
		"mysql_user": "root", "mysql_database": "shop", "mariadb_password": "pw",
	}}
	st := inspectMariaDB(ctx, runnerFunc(func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "SELECT VERSION();"):
			return "11.2.2-MariaDB", nil
		case strings.Contains(cmd, "SHOW DATABASES;"):
			return "mysql\nshop\ninformation_schema\n", nil
		case strings.Contains(cmd, "SELECT User, Host FROM mysql.user;"):
			return "root localhost\napp %\n", nil
		case strings.Contains(cmd, "Threads_connected"):
			return "Threads_connected 12", nil
		}
		return "", nil
	}), "/usr/bin/mariadb", h, true)
	if st.Version != "11.2.2-MariaDB" || st.Status != "active" || strings.Join(st.Databases, ",") != "information_schema,mysql,shop" {
		t.Errorf("status = %+v", st)
	}
	if len(st.Users) != 2 || strings.Join(st.Users[0].Roles, ",") != "host:localhost" || strings.Join(st.Users[1].Roles, ",") != "host:%" {
		t.Errorf("users = %+v", st.Users)
	}
	for key, want := range map[string]any{
		"port": "3307", "socket": "/run/mysqld/mysqld.sock", "user": "root",
		"database": "shop", "threads_connected": "12",
	} {
		if st.Metrics[key] != want {
			t.Errorf("metric %s = %v, want %v", key, st.Metrics[key], want)
		}
	}

	sock := inspectMariaDB(ctx, runnerFunc(func(cmd string) (string, error) {
		if strings.Contains(cmd, "[ -S '/tmp/mysql.sock' ]") && strings.Contains(cmd, "SELECT VERSION();") {
			return "10.5-MariaDB", nil
		}
		return "", nil
	}), "/usr/bin/mariadb", plugin.HostFacts{Overrides: map[string]string{"mysql_socket": "/tmp/mysql.sock"}}, false)
	if sock.Version != "10.5-MariaDB" || sock.Metrics["socket"] != "/tmp/mysql.sock" {
		t.Errorf("socket fallback = %+v", sock)
	}

	ctr := inspectMariaDB(ctx, runnerFunc(func(cmd string) (string, error) {
		if !strings.Contains(cmd, "for rt in") {
			return "", nil
		}
		switch {
		case strings.Contains(cmd, "SELECT VERSION();"):
			return "10.6-MariaDB", nil
		case strings.Contains(cmd, "SHOW DATABASES;"):
			return "db1", nil
		case strings.Contains(cmd, "mysql.user"):
			return "root localhost", nil
		case strings.Contains(cmd, "Threads_connected"):
			return "Threads_connected 3", nil
		}
		return "", nil
	}), "", plugin.HostFacts{}, false)
	if ctr.Version != "10.6-MariaDB" || ctr.Metrics["threads_connected"] != "3" {
		t.Errorf("container fallback = %+v", ctr)
	}

	for _, detected := range []bool{false, true} {
		empty := inspectMariaDB(ctx, runnerFunc(func(string) (string, error) { return "", nil }), "", plugin.HostFacts{}, detected)
		want := "inactive"
		if detected {
			want = "active"
		}
		if empty.Status != want {
			t.Errorf("detected=%v status = %+v, want %q", detected, empty, want)
		}
	}
}

func TestInspectMSSQL(t *testing.T) {
	ctx := context.Background()
	seen := []string{}
	h := plugin.HostFacts{Overrides: map[string]string{
		"mssql_socket": "/var/opt/mssql/.system/mssql.sock", "mssql_user": "sa",
		"mssql_database": "master", "mssql_password": "P@ss",
	}}
	st := inspectMSSQL(ctx, runnerFunc(func(cmd string) (string, error) {
		seen = append(seen, cmd)
		switch {
		case strings.Contains(cmd, "SELECT @@VERSION;"):
			return "Microsoft SQL Server 2022\nsecond", nil
		case strings.Contains(cmd, "SELECT name FROM sys.databases;"):
			return "master\ntempdb\n", nil
		case strings.Contains(cmd, "sys.server_principals"):
			return "sa SQL_LOGIN\npublic SERVER_ROLE\n", nil
		}
		return "", nil
	}), "/opt/mssql-tools/bin/sqlcmd", h, true)
	if st.Version != "Microsoft SQL Server 2022" || st.Status != "active" || strings.Join(st.Databases, ",") != "master,tempdb" {
		t.Errorf("status = %+v", st)
	}
	if len(st.Users) != 2 || st.Users[0].Roles[0] != "SQL_LOGIN" {
		t.Errorf("users = %+v", st.Users)
	}
	for key, want := range map[string]any{
		"port": "1433", "socket": "/var/opt/mssql/.system/mssql.sock", "user": "sa", "database": "master",
	} {
		if st.Metrics[key] != want {
			t.Errorf("metric %s = %v, want %v", key, st.Metrics[key], want)
		}
	}
	if joined := strings.Join(seen, "\n"); !strings.Contains(joined, "-S '/var/opt/mssql/.system/mssql.sock'") || !strings.Contains(joined, "-U 'sa'") {
		t.Errorf("sqlcmd flags missing:\n%s", joined)
	}

	errRunner := runnerFunc(func(string) (string, error) { return "ignored", errors.New("no connection") })
	for _, detected := range []bool{false, true} {
		failed := inspectMSSQL(ctx, errRunner, "", plugin.HostFacts{}, detected)
		want := "inactive"
		if detected {
			want = "active"
		}
		if failed.Status != want {
			t.Errorf("detected=%v status = %+v, want %q", detected, failed, want)
		}
	}
}

func TestFlagBuilders(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  func(plugin.HostFacts) string
		h    plugin.HostFacts
		want string
	}{
		{"postgres empty", buildPostgresFlags, plugin.HostFacts{}, ""},
		{"postgres socket", buildPostgresFlags, plugin.HostFacts{Overrides: map[string]string{"postgres_socket": "/run/postgresql/.s.PGSQL.5432"}}, "-h '/run/postgresql'"},
		{"postgres socket dir", buildPostgresFlags, plugin.HostFacts{Overrides: map[string]string{"postgres_socket": "/run/postgresql"}}, "-h '/run/postgresql'"},
		{"postgres all", buildPostgresFlags, plugin.HostFacts{Overrides: map[string]string{"postgres_host": "db1", "postgres_port": "5433", "postgres_user": "u", "postgres_database": "d"}}, "-h 'db1' -p 5433 -U 'u' -d 'd'"},
		{"mariadb empty", buildMariaDBFlags, plugin.HostFacts{}, ""},
		{"mariadb socket", buildMariaDBFlags, plugin.HostFacts{Overrides: map[string]string{"mysql_socket": "/tmp/mysql.sock"}}, "-S '/tmp/mysql.sock'"},
		{"mariadb host", buildMariaDBFlags, plugin.HostFacts{Overrides: map[string]string{"mysql_host": "db1"}}, "-h 'db1'"},
		{"mariadb all", buildMariaDBFlags, plugin.HostFacts{Overrides: map[string]string{"mariadb_port": "3307", "mysql_user": "root", "mariadb_password": "pw", "mysql_database": "shop"}}, "-P 3307 -u 'root' -p'pw' -D 'shop'"},
		{"mssql default", buildMSSQLFlags, plugin.HostFacts{}, "-S 'localhost'"},
		{"mssql socket", buildMSSQLFlags, plugin.HostFacts{Overrides: map[string]string{"mssql_socket": "/run/mssql.sock"}}, "-S '/run/mssql.sock'"},
		{"mssql host and port", buildMSSQLFlags, plugin.HostFacts{Overrides: map[string]string{"mssql_host": "db1", "mssql_port": "1434"}}, "-S 'db1,1434'"},
		{"mssql host only", buildMSSQLFlags, plugin.HostFacts{Overrides: map[string]string{"mssql_host": "db1"}}, "-S 'db1'"},
		{"mssql default port", buildMSSQLFlags, plugin.HostFacts{Overrides: map[string]string{"mssql_port": "1433"}}, "-S 'localhost'"},
		{"mssql custom port", buildMSSQLFlags, plugin.HostFacts{Overrides: map[string]string{"mssql_port": "1434"}}, "-S 'localhost,1434'"},
		{"mssql credentials", buildMSSQLFlags, plugin.HostFacts{Overrides: map[string]string{"mssql_user": "sa", "mssql_password": "pw", "mssql_database": "master"}}, "-S 'localhost' -U 'sa' -P 'pw' -d 'master'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.got(tc.h); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOptionHelpers(t *testing.T) {
	if optString(nil, "x") != "" || optString(map[string]any{"x": 5}, "x") != "" || optString(map[string]any{"x": "  v  "}, "x") != "v" {
		t.Error("unexpected optString result")
	}
	for _, tc := range []struct {
		opts map[string]any
		want bool
	}{
		{nil, false},
		{map[string]any{"x": true}, true},
		{map[string]any{"x": false}, false},
		{map[string]any{"x": "TRUE"}, true},
		{map[string]any{"x": "1"}, true},
		{map[string]any{"x": " yes "}, true},
		{map[string]any{"x": "no"}, false},
		{map[string]any{"x": 1}, false},
	} {
		if got := optBool(tc.opts, "x"); got != tc.want {
			t.Errorf("optBool(%v) = %v, want %v", tc.opts, got, tc.want)
		}
	}
	for _, tc := range []struct {
		opts map[string]any
		want int
	}{
		{nil, 9},
		{map[string]any{"x": 3}, 3},
		{map[string]any{"x": 4.9}, 4},
		{map[string]any{"x": "12"}, 12},
		{map[string]any{"x": "nope"}, 9},
		{map[string]any{"x": true}, 9},
	} {
		if got := optIntDefault(tc.opts, "x", 9); got != tc.want {
			t.Errorf("optIntDefault(%v) = %d, want %d", tc.opts, got, tc.want)
		}
	}
	if truncate("short", 10) != "short" || truncate("line1\nline2", 100) != "line1 line2" || truncate("0123456789abc", 5) != "01234..." {
		t.Error("unexpected truncate result")
	}
	if !contains([]string{"a", "b"}, "b") || contains([]string{"a"}, "c") {
		t.Error("unexpected contains result")
	}
}

func TestHasListeningPort(t *testing.T) {
	for _, tc := range []struct {
		ss, port string
		want     bool
	}{
		{"", "5432", false},
		{"LISTEN 0 128 0.0.0.0:5432 0.0.0.0:*", "", false},
		{"LISTEN 0 128 0.0.0.0:5432 0.0.0.0:*", "5432", true},
		{"LISTEN 0 128 [::]:3306 [::]:*", " 3306 ", true},
		{"LISTEN 0 128 0.0.0.0:5433 0.0.0.0:*", "5432", false},
	} {
		if got := hasListeningPort(tc.ss, tc.port); got != tc.want {
			t.Errorf("hasListeningPort(%q, %q) = %v, want %v", tc.ss, tc.port, got, tc.want)
		}
	}
}

func TestRequirementsAndSettingsPage(t *testing.T) {
	p := New()
	req := p.Requirements()
	if len(req.HostPackages["dnf"]) == 0 || len(req.HostPackages["apt"]) == 0 || len(req.HostPackages["apk"]) == 0 {
		t.Errorf("expected host packages for all package managers: %+v", req.HostPackages)
	}
	if len(req.ControllerCollections) == 0 {
		t.Error("expected controller collections")
	}
	if page := p.SettingsPage(); page.ID != SettingsPageID {
		t.Errorf("SettingsPage ID = %q, want %q", page.ID, SettingsPageID)
	}
}
