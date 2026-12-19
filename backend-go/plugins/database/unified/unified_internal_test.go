package unified

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	_ "air-traffic-control/backend/plugins/connection/local"
)

// fakeRunner is a scripted plugin.Runner: fn decides the reply per command.
type fakeRunner struct {
	fn func(cmd string) (string, error)
}

func (f fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	if f.fn == nil {
		return "", nil
	}
	return f.fn(cmd)
}

// mapRunner matches commands by substring, mirroring the external stubRunner.
func mapRunner(responses map[string]string) fakeRunner {
	return fakeRunner{fn: func(cmd string) (string, error) {
		for pattern, response := range responses {
			if strings.Contains(cmd, pattern) {
				return response, nil
			}
		}
		return "", nil
	}}
}

func TestEngineSpecsAreConsistent(t *testing.T) {
	seen := map[string]bool{}
	for _, spec := range engineSpecs {
		if seen[spec.Name] {
			t.Errorf("duplicate engine spec %q", spec.Name)
		}
		seen[spec.Name] = true
		if len(spec.OverrideKeys) == 0 {
			t.Errorf("engine %q has no override keys", spec.Name)
		}
		if got := specFor(spec.Name); got.Name != spec.Name || got.Kind != spec.Kind {
			t.Errorf("specFor(%q) = %+v, want %+v", spec.Name, got, spec)
		}
		if got := normalizeEngine(spec.Name); got != spec.Name {
			t.Errorf("normalizeEngine(%q) = %q, want %q", spec.Name, got, spec.Name)
		}
	}
	if got := specFor("db2"); got.Name != "" {
		t.Errorf("specFor(unknown) = %+v, want zero spec", got)
	}
}

func TestNormalizeEngine(t *testing.T) {
	cases := map[string]string{
		"postgres":   "postgres",
		"PostgreSQL": "postgres",
		" pgsql ":    "postgres",
		"mysql":      "mariadb",
		"MariaDB":    "mariadb",
		"mssql":      "mssql",
		"sqlserver":  "mssql",
		"REDIS":      "redis",
		"mongodb":    "mongodb",
		"mongo":      "mongodb",
		"rocksdb":    "rocksdb",
		"db2":        "",
		"":           "",
	}
	for raw, want := range cases {
		if got := normalizeEngine(raw); got != want {
			t.Errorf("normalizeEngine(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestConnConfigAddress(t *testing.T) {
	cases := []struct {
		name string
		cfg  connConfig
		want string
	}{
		{"tcp", connConfig{Host: "127.0.0.1", Port: 5432}, "127.0.0.1:5432"},
		{"ipv6", connConfig{Host: "::1", Port: 1433}, "[::1]:1433"},
		{"socket wins", connConfig{Host: "127.0.0.1", Port: 5432, Socket: "/run/pg.sock"}, "unix:/run/pg.sock"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.address(); got != tc.want {
				t.Errorf("address() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNoDeadlineConnSettersAreNoOps(t *testing.T) {
	c := noDeadlineConn{}
	if err := c.SetDeadline(time.Now()); err != nil {
		t.Errorf("SetDeadline: %v", err)
	}
	if err := c.SetReadDeadline(time.Now()); err != nil {
		t.Errorf("SetReadDeadline: %v", err)
	}
	if err := c.SetWriteDeadline(time.Now()); err != nil {
		t.Errorf("SetWriteDeadline: %v", err)
	}
}

func TestDefaultUserAndDatabase(t *testing.T) {
	users := map[string]string{"postgres": "postgres", "mariadb": "root", "mssql": "sa", "redis": "", "mongodb": "", "unknown": ""}
	for engine, want := range users {
		if got := defaultUser(engine); got != want {
			t.Errorf("defaultUser(%q) = %q, want %q", engine, got, want)
		}
	}
	databases := map[string]string{"postgres": "postgres", "mongodb": "admin", "mariadb": "", "redis": "", "unknown": ""}
	for engine, want := range databases {
		if got := defaultDatabase(engine); got != want {
			t.Errorf("defaultDatabase(%q) = %q, want %q", engine, got, want)
		}
	}
}

func TestCLIPackages(t *testing.T) {
	cases := []struct {
		engine string
		pkgMgr string
		want   []string
	}{
		{"postgres", "apt", []string{"postgresql-client"}},
		{"postgres", "apk", []string{"postgresql-client"}},
		{"postgres", "dnf", []string{"postgresql"}},
		{"mariadb", "apt", []string{"default-mysql-client"}},
		{"mariadb", "apk", []string{"mariadb-client"}},
		{"mariadb", "dnf", []string{"mariadb"}},
		{"mssql", "apt", []string{"mssql-tools18"}},
		{"redis", "apt", []string{"redis-tools"}},
		{"redis", "apk", []string{"redis"}},
		{"redis", "dnf", []string{"redis"}},
		{"mongodb", "apt", []string{"mongodb-mongosh"}},
		{"rocksdb", "apt", []string{"rocksdb-tools"}},
		{"db2", "apt", nil},
	}
	for _, tc := range cases {
		if got := cliPackages(tc.engine, tc.pkgMgr); !slices.Equal(got, tc.want) {
			t.Errorf("cliPackages(%q, %q) = %v, want %v", tc.engine, tc.pkgMgr, got, tc.want)
		}
	}
}

func TestCompileInstallCLIClientVariants(t *testing.T) {
	p := New()
	if _, err := p.Compile(plugin.HostFacts{}, "install_cli_client", nil); err == nil {
		t.Error("expected an error when the engine option is missing")
	}
	if _, err := p.Compile(plugin.HostFacts{}, "install_cli_client", map[string]any{"engine": 42}); err == nil {
		t.Error("expected an error for a non-string engine option")
	}
	if _, err := p.Compile(plugin.HostFacts{}, "install_cli_client", map[string]any{"engine": "db2"}); err == nil {
		t.Error("expected an error for an unknown engine")
	}
	task, err := p.Compile(plugin.HostFacts{ActivePackage: "apk"}, "install_cli_client", map[string]any{"engine": "MySQL"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(task.Name, "mariadb") {
		t.Errorf("expected normalized engine in task name, got %q", task.Name)
	}
	if got := task.Steps[0].Params["name"]; !slices.Equal(got.([]string), []string{"mariadb-client"}) {
		t.Errorf("unexpected packages: %v", got)
	}
}

func TestDetectCLI(t *testing.T) {
	nilRunner := detectCLI(context.Background(), nil, "postgres")
	if nilRunner != "" {
		t.Errorf("expected empty path without a runner, got %q", nilRunner)
	}
	cases := map[string]string{
		"postgres": "/usr/bin/psql\n/opt/other\n",
		"mariadb":  "/usr/bin/mariadb\n",
		"mssql":    "/opt/mssql-tools18/bin/sqlcmd\n",
		"redis":    "/usr/bin/redis-cli\n",
		"mongodb":  "/usr/bin/mongosh\n",
		"rocksdb":  "/usr/bin/ldb\n",
	}
	for engine, output := range cases {
		runner := mapRunner(map[string]string{"command -v": output})
		want := strings.TrimSpace(strings.Split(output, "\n")[0])
		if got := detectCLI(context.Background(), runner, engine); got != want {
			t.Errorf("detectCLI(%q) = %q, want %q", engine, got, want)
		}
	}
	if got := detectCLI(context.Background(), mapRunner(map[string]string{"command -v": "/usr/bin/x\n"}), "db2"); got != "" {
		t.Errorf("expected no CLI for unknown engine, got %q", got)
	}
	failing := fakeRunner{fn: func(string) (string, error) { return "", errors.New("command failed") }}
	if got := detectCLI(context.Background(), failing, "postgres"); got != "" {
		t.Errorf("expected empty path on runner error, got %q", got)
	}
	blank := mapRunner(map[string]string{"command -v": "  \n"})
	if got := detectCLI(context.Background(), blank, "postgres"); got != "" {
		t.Errorf("expected empty path on blank output, got %q", got)
	}
}

func TestCheckReachable(t *testing.T) {
	t.Run("tcp success", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				_ = conn.Close()
			}
		}()
		t.Cleanup(func() {
			_ = ln.Close()
			<-done
		})
		addr := ln.Addr().(*net.TCPAddr)
		ok, msg := checkReachable(connConfig{Host: "127.0.0.1", Port: addr.Port}, time.Second)
		if !ok || msg != "" {
			t.Errorf("expected reachable, got ok=%v msg=%q", ok, msg)
		}
	})

	t.Run("unix socket success", func(t *testing.T) {
		socket := t.TempDir() + "/s"
		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatalf("listen unix: %v", err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				_ = conn.Close()
			}
		}()
		t.Cleanup(func() {
			_ = ln.Close()
			<-done
		})
		ok, msg := checkReachable(connConfig{Socket: socket}, time.Second)
		if !ok || msg != "" {
			t.Errorf("expected reachable over unix socket, got ok=%v msg=%q", ok, msg)
		}
	})

	t.Run("failure", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		ok, msg := checkReachable(connConfig{Host: "127.0.0.1", Port: port}, time.Second)
		if ok {
			t.Error("expected unreachable after closing the listener")
		}
		if msg == "" {
			t.Error("expected an error message")
		}
	})
}

func TestFirstOverride(t *testing.T) {
	if got := firstOverride(nil, []string{"postgres"}, "_host"); got != "" {
		t.Errorf("nil overrides: got %q", got)
	}
	overrides := map[string]string{
		"postgres_host":   "192.0.2.10",
		"postgresql_host": "192.0.2.11",
		"redis_host":      "   ",
	}
	if got := firstOverride(overrides, []string{"postgres", "postgresql"}, "_host"); got != "192.0.2.10" {
		t.Errorf("expected first key to win, got %q", got)
	}
	if got := firstOverride(overrides, []string{"postgresql", "postgres"}, "_host"); got != "192.0.2.11" {
		t.Errorf("expected postgresql key, got %q", got)
	}
	if got := firstOverride(overrides, []string{"redis"}, "_host"); got != "" {
		t.Errorf("expected whitespace to be ignored, got %q", got)
	}
}

func TestConfiguredEngine(t *testing.T) {
	cfg, ok := configuredEngine(specFor("postgres"), plugin.HostFacts{HostRoute: "127.0.0.1"})
	if ok {
		t.Error("expected unconfigured engine")
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != 5432 {
		t.Errorf("expected host/port defaults, got %+v", cfg)
	}

	cfg, ok = configuredEngine(specFor("postgres"), plugin.HostFacts{
		HostRoute: "127.0.0.1",
		Overrides: map[string]string{"postgres_host": "192.0.2.20"},
	})
	if !ok || cfg.Host != "192.0.2.20" {
		t.Errorf("expected configured engine with override host, got ok=%v cfg=%+v", ok, cfg)
	}

	if _, ok := configuredEngine(specFor("mariadb"), plugin.HostFacts{
		Overrides: map[string]string{"mysql_user": "root"},
	}); !ok {
		t.Error("expected the mysql alias override key to mark mariadb configured")
	}

	if _, ok := configuredEngine(specFor("redis"), plugin.HostFacts{
		Overrides: map[string]string{"redis_host": "   "},
	}); ok {
		t.Error("expected whitespace-only overrides to be ignored")
	}
}

func TestResolveEngineConfigPrecedence(t *testing.T) {
	cfg := resolveEngineConfig(specFor("postgres"), plugin.QueryRequest{
		Host:     "192.0.2.30",
		Port:     6543,
		User:     "requser",
		Password: "reqpass",
		Database: "reqdb",
		Socket:   "/tmp/req.sock",
	}, plugin.HostFacts{
		HostRoute: "127.0.0.1",
		Overrides: map[string]string{
			"postgres_host":     "192.0.2.31",
			"postgres_port":     "7777",
			"postgres_user":     "ovuser",
			"postgres_password": "ovpass",
			"postgres_database": "ovdb",
			"postgres_socket":   "/tmp/ov.sock",
			"user":              "sshuser",
		},
	})
	if cfg.Host != "192.0.2.30" || cfg.Port != 6543 || cfg.User != "requser" ||
		cfg.Password != "reqpass" || cfg.Database != "reqdb" || cfg.Socket != "/tmp/req.sock" {
		t.Errorf("request fields must win over overrides, got %+v", cfg)
	}
	if cfg.DialFunc == nil {
		t.Error("expected a dialer for the local route")
	}
}

func TestResolveEngineConfigFromOverrides(t *testing.T) {
	cfg := resolveEngineConfig(specFor("postgres"), plugin.QueryRequest{}, plugin.HostFacts{
		HostRoute: "127.0.0.1",
		Overrides: map[string]string{
			"postgres_port":     "not-a-number",
			"postgres_user":     "ovuser",
			"postgres_password": "ovpass",
			"postgres_database": "ovdb",
			"postgres_socket":   "/tmp/pg.sock",
		},
	})
	if cfg.Port != 5432 {
		t.Errorf("expected invalid port override to fall back to the default, got %d", cfg.Port)
	}
	if cfg.User != "ovuser" || cfg.Password != "ovpass" || cfg.Database != "ovdb" || cfg.Socket != "/tmp/pg.sock" {
		t.Errorf("expected overrides to fill the gaps, got %+v", cfg)
	}

	cfg = resolveEngineConfig(specFor("mariadb"), plugin.QueryRequest{}, plugin.HostFacts{
		HostRoute: "127.0.0.1",
		Overrides: map[string]string{"mariadb_port": "13306"},
	})
	if cfg.Port != 13306 || cfg.User != "root" {
		t.Errorf("expected port override and default user, got %+v", cfg)
	}
}

func TestResolveEngineConfigHostFallbacks(t *testing.T) {
	cases := []struct {
		name string
		h    plugin.HostFacts
		want string
	}{
		{"ip override", plugin.HostFacts{Overrides: map[string]string{"ip": "192.0.2.40"}}, "192.0.2.40"},
		{"host override", plugin.HostFacts{Overrides: map[string]string{"host": "192.0.2.41"}}, "192.0.2.41"},
		{"host route", plugin.HostFacts{HostRoute: "localhost"}, "localhost"},
		{"loopback fallback", plugin.HostFacts{}, "127.0.0.1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveEngineConfig(specFor("redis"), plugin.QueryRequest{}, tc.h).Host; got != tc.want {
				t.Errorf("Host = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveEngineConfigUserDefaults(t *testing.T) {
	// SQL engines inherit the SSH user when the request carries none.
	cfg := resolveEngineConfig(specFor("postgres"), plugin.QueryRequest{}, plugin.HostFacts{
		Overrides: map[string]string{"user": "deploy"},
	})
	if cfg.User != "deploy" {
		t.Errorf("expected SQL user from the SSH override, got %q", cfg.User)
	}
	// Non-SQL engines must not inherit it: redis/mongo would attempt SASL auth.
	cfg = resolveEngineConfig(specFor("redis"), plugin.QueryRequest{}, plugin.HostFacts{
		Overrides: map[string]string{"user": "deploy"},
	})
	if cfg.User != "" {
		t.Errorf("expected no inherited user for redis, got %q", cfg.User)
	}
	// The SSH user override is applied first for SQL engines, so it wins over
	// the engine-specific user override.
	cfg = resolveEngineConfig(specFor("postgres"), plugin.QueryRequest{}, plugin.HostFacts{
		Overrides: map[string]string{"user": "deploy", "postgres_user": "postgres"},
	})
	if cfg.User != "deploy" {
		t.Errorf("expected the SSH user to win for SQL engines, got %q", cfg.User)
	}
}

func TestResolveEngineConfigExplicitHostSkipsTunnel(t *testing.T) {
	cfg := resolveEngineConfig(specFor("postgres"), plugin.QueryRequest{}, plugin.HostFacts{
		HostRoute: "127.0.0.1",
		Overrides: map[string]string{"postgres_host": "192.0.2.50"},
	})
	if cfg.Host != "192.0.2.50" {
		t.Errorf("Host = %q, want explicit override", cfg.Host)
	}
	// The SSH tunnel branch is skipped for an explicit remote host, but the
	// connection plugin still provides a dialer.
	if cfg.DialFunc == nil {
		t.Error("expected a dialer from the connection plugin")
	}
}

func TestResolveEngineConfigNoConnectionPlugin(t *testing.T) {
	cfg := resolveEngineConfig(specFor("redis"), plugin.QueryRequest{}, plugin.HostFacts{
		HostRoute:        "127.0.0.1",
		ActiveConnection: "connection/does-not-exist",
	})
	if cfg.DialFunc != nil {
		t.Error("expected no dialer when the connection plugin is unknown")
	}
}

func TestPluginMetadataHelpers(t *testing.T) {
	p := New()
	meta := p.Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindDatabase || meta.Name != "unified" || meta.Order != 1 {
		t.Errorf("unexpected meta: %+v", meta)
	}
	if !p.Compatible(plugin.HostFacts{OSFamily: "windows"}) || !p.Compatible(plugin.HostFacts{}) {
		t.Error("the driver layer must be compatible with any host")
	}
	req := p.Requirements()
	if len(req.HostPackages) != 0 || len(req.ControllerCollections) != 0 {
		t.Errorf("expected no host requirements, got %+v", req)
	}
}

func TestProbeConfiguredEngineWithCLI(t *testing.T) {
	p := New()
	runner := mapRunner(map[string]string{"command -v psql": "/usr/bin/psql\n"})
	det, err := p.Probe(context.Background(), runner, plugin.HostFacts{
		HostRoute: "127.0.0.1",
		Overrides: map[string]string{"postgres_port": "1"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected {
		t.Error("unified must never be reported as a detected tab")
	}
	if det.Status != "INTERNAL" {
		t.Errorf("Status = %q, want INTERNAL", det.Status)
	}
}
