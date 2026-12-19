package unified

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"air-traffic-control/backend/pkg/plugin"
)

func TestPostgresDSN(t *testing.T) {
	dsn := postgresDSN(connConfig{Host: "127.0.0.1", Port: 5432, User: "alice", Password: "s3cr3t", Database: "appdb"})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	if u.Scheme != "postgres" || u.Host != "127.0.0.1:5432" || u.Path != "/appdb" {
		t.Errorf("unexpected dsn shape: %s", dsn)
	}
	if u.User == nil || u.User.Username() != "alice" {
		t.Errorf("unexpected user: %v", u.User)
	}
	if pw, _ := u.User.Password(); pw != "s3cr3t" {
		t.Errorf("unexpected password: %q", pw)
	}
	q := u.Query()
	if q.Get("sslmode") != "disable" || q.Get("connect_timeout") != "5" || q.Get("application_name") != "air-traffic-control" {
		t.Errorf("unexpected query params: %v", q)
	}

	socketDSN := postgresDSN(connConfig{Socket: "/run/postgresql", Database: "db"})
	u, err = url.Parse(socketDSN)
	if err != nil {
		t.Fatalf("parse socket dsn: %v", err)
	}
	if u.Host != "" {
		t.Errorf("expected no host for socket dsn, got %q", u.Host)
	}
	if u.Query().Get("host") != "/run/postgresql" {
		t.Errorf("expected socket in host param, got %q", u.Query().Get("host"))
	}
	if u.User != nil {
		t.Errorf("expected no user info, got %v", u.User)
	}
}

func TestMySQLDSN(t *testing.T) {
	mc, err := mysql.ParseDSN(mysqlDSN(connConfig{Host: "127.0.0.1", Port: 3306, User: "u", Password: "p", Database: "db"}))
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	if mc.User != "u" || mc.Passwd != "p" || mc.DBName != "db" {
		t.Errorf("unexpected credentials: %+v", mc)
	}
	if mc.Net != "tcp" || mc.Addr != "127.0.0.1:3306" {
		t.Errorf("unexpected network target: %s %s", mc.Net, mc.Addr)
	}
	if !mc.ParseTime || mc.Timeout != 5*time.Second || mc.ReadTimeout != 60*time.Second || mc.WriteTimeout != 60*time.Second {
		t.Errorf("unexpected timeouts/options: %+v", mc)
	}
	if !strings.Contains(mysqlDSN(connConfig{Host: "127.0.0.1", Port: 3306, User: "u", Password: "p", Database: "db"}), "charset=utf8mb4") {
		t.Error("expected charset param in mysql dsn")
	}

	socketCfg, err := mysql.ParseDSN(mysqlDSN(connConfig{Socket: "/run/mysqld/mysqld.sock", Database: "db"}))
	if err != nil {
		t.Fatalf("parse socket dsn: %v", err)
	}
	if socketCfg.Net != "unix" || socketCfg.Addr != "/run/mysqld/mysqld.sock" {
		t.Errorf("unexpected socket target: %s %s", socketCfg.Net, socketCfg.Addr)
	}
}

func TestMSSQLDSN(t *testing.T) {
	dsn := mssqlDSN(connConfig{Host: "127.0.0.1", Port: 1433, User: "sa", Password: "P@ss w0rd", Database: "master"})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	if u.Scheme != "sqlserver" || u.Host != "127.0.0.1:1433" {
		t.Errorf("unexpected dsn shape: %s", dsn)
	}
	if u.User == nil || u.User.Username() != "sa" {
		t.Errorf("unexpected user: %v", u.User)
	}
	if pw, _ := u.User.Password(); pw != "P@ss w0rd" {
		t.Errorf("unexpected password: %q", pw)
	}
	q := u.Query()
	if q.Get("database") != "master" || q.Get("encrypt") != "disable" || q.Get("connection timeout") != "5" {
		t.Errorf("unexpected query params: %v", q)
	}

	u, err = url.Parse(mssqlDSN(connConfig{Host: "127.0.0.1", Port: 1433, Database: "master"}))
	if err != nil {
		t.Fatalf("parse anonymous dsn: %v", err)
	}
	if u.User != nil {
		t.Errorf("expected no user info, got %v", u.User)
	}
}

func TestSQLIsRead(t *testing.T) {
	read := []string{
		"SELECT 1", "select 1", "  WITH x AS (SELECT 1) SELECT * FROM x",
		"SHOW TABLES", "EXPLAIN SELECT 1", "DESCRIBE t", "DESC t", "VALUES (1)", "TABLE t", "PRAGMA table_info(t)",
	}
	for _, stmt := range read {
		if !sqlIsRead(stmt) {
			t.Errorf("expected %q to be a read statement", stmt)
		}
	}
	write := []string{"", "INSERT INTO t VALUES (1)", "UPDATE t SET x = 1", "DELETE FROM t", "CREATE TABLE t (x int)", "DROP TABLE t"}
	for _, stmt := range write {
		if sqlIsRead(stmt) {
			t.Errorf("expected %q not to be a read statement", stmt)
		}
	}
}

func TestNormalizeValue(t *testing.T) {
	if got := normalizeValue([]byte("hello")); got != "hello" {
		t.Errorf("[]byte = %v, want hello", got)
	}
	ts := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	if got := normalizeValue(ts); got != ts.Format(time.RFC3339Nano) {
		t.Errorf("time = %v, want RFC3339Nano string", got)
	}
	if got := normalizeValue(int64(7)); got != int64(7) {
		t.Errorf("int64 = %v, want passthrough", got)
	}
	if got := normalizeValue(nil); got != nil {
		t.Errorf("nil = %v, want nil", got)
	}
	if got := normalizeValue("plain"); got != "plain" {
		t.Errorf("string = %v, want passthrough", got)
	}
}

func TestSplitRedisArgs(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"SET key value", []string{"SET", "key", "value"}},
		{"GET 'a b'", []string{"GET", "a b"}},
		{`SET k "v x"`, []string{"SET", "k", "v x"}},
		{`SET k a\ b`, []string{"SET", "k", "a b"}},
		{`SET k 'it\'s'`, []string{"SET", "k", "it's"}},
		{"  SET\tkey\nvalue  ", []string{"SET", "key", "value"}},
		{"", nil},
		{"cmd ''", []string{"cmd"}},
		{"SET k 'unterminated", []string{"SET", "k", "unterminated"}},
		{`\x`, []string{"x"}},
	}
	for _, tc := range cases {
		got := splitRedisArgs(tc.in)
		if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
			t.Errorf("splitRedisArgs(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFormatRedisReply(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{nil, "(nil)"},
		{"ok", "ok"},
		{[]byte("raw"), "raw"},
		{int64(42), "42"},
		{[]any{"a", int64(2), nil}, "a\n2\n(nil)"},
		{3.5, "3.5"},
		{true, "true"},
	}
	for _, tc := range cases {
		if got := formatRedisReply(tc.in); got != tc.want {
			t.Errorf("formatRedisReply(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMongoURI(t *testing.T) {
	uri := mongoURI(connConfig{Host: "127.0.0.1", Port: 27017, User: "u", Password: "p", Database: "app"})
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse uri: %v", err)
	}
	if u.Scheme != "mongodb" || u.Host != "127.0.0.1:27017" || u.Path != "/app" {
		t.Errorf("unexpected uri shape: %s", uri)
	}
	if u.User == nil || u.User.Username() != "u" {
		t.Errorf("unexpected user: %v", u.User)
	}
	q := u.Query()
	if q.Get("connectTimeoutMS") != "5000" || q.Get("serverSelectionTimeoutMS") != "5000" {
		t.Errorf("unexpected query params: %v", q)
	}

	if got := mongoURI(connConfig{Host: "127.0.0.1", Port: 27017}); !strings.Contains(got, "/admin") {
		t.Errorf("expected admin database by default, got %s", got)
	}
	socket := "/tmp/mongo.sock"
	if got := mongoURI(connConfig{Socket: socket}); !strings.Contains(got, "mongo.sock") || strings.Contains(got, "//tmp/") {
		t.Errorf("expected percent-encoded socket path in %s", got)
	}
}

func TestMongoDialer(t *testing.T) {
	sentinel := errors.New("dial refused")
	d := mongoDialer{fn: func(_ context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" || addr != "127.0.0.1:1" {
			t.Errorf("unexpected dial target %s %s", network, addr)
		}
		return nil, sentinel
	}}
	if _, err := d.DialContext(context.Background(), "tcp", "127.0.0.1:1"); !errors.Is(err, sentinel) {
		t.Errorf("expected sentinel error, got %v", err)
	}
	// A nil function falls back to the standard dialer; a freshly released
	// loopback port yields an immediate connection error without real traffic.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()
	if _, err := (mongoDialer{}).DialContext(context.Background(), "tcp", closedAddr); err == nil {
		t.Error("expected a dial error for a closed port")
	}
}

func TestPublishedPortRegex(t *testing.T) {
	for _, s := range []string{
		"0.0.0.0:15432->5432/tcp",
		"127.0.0.1:13306->3306/tcp",
		"[::]:16379->6379/tcp",
	} {
		if m := rePublishedPort.FindStringSubmatch(s); len(m) != 3 {
			t.Errorf("expected %q to match, got %v", s, m)
		}
	}
	if rePublishedPort.MatchString("8080/tcp") {
		t.Error("expected an unpublished port not to match")
	}
}

func TestMongoCallPattern(t *testing.T) {
	cases := []struct {
		expr string
		op   string
		arg  string
	}{
		{`db.users.find({"a":1})`, "find", `{"a":1}`},
		{`db.users.countDocuments({})`, "countDocuments", `{}`},
		{`db.users.count();`, "count", ""},
		{`db.my-coll.find()`, "find", ""},
	}
	for _, tc := range cases {
		m := mongoCallPattern.FindStringSubmatch(tc.expr)
		if m == nil {
			t.Errorf("expected %q to match", tc.expr)
			continue
		}
		if m[2] != tc.op || m[3] != tc.arg {
			t.Errorf("mongoCallPattern(%q) = %v, want op=%q arg=%q", tc.expr, m, tc.op, tc.arg)
		}
	}
	if mongoCallPattern.FindStringSubmatch(`db.users.aggregate([])`) != nil {
		t.Error("expected aggregate not to match")
	}
}

func TestApplyContainerTarget(t *testing.T) {
	newCfg := func() *connConfig {
		return &connConfig{tunnel: &dialTarget{host: "127.0.0.1", port: 5432}}
	}
	assertUnchanged := func(t *testing.T, cfg *connConfig) {
		t.Helper()
		if cfg.tunnel.host != "127.0.0.1" || cfg.tunnel.port != 5432 {
			t.Errorf("tunnel changed unexpectedly: %+v", cfg.tunnel)
		}
	}

	applyContainerTarget(context.Background(), nil, "postgres", newCfg())
	applyContainerTarget(context.Background(), fakeRunner{}, "postgres", nil)
	noTunnel := &connConfig{}
	applyContainerTarget(context.Background(), fakeRunner{}, "postgres", noTunnel)
	if noTunnel.tunnel != nil {
		t.Error("expected no tunnel to stay nil")
	}

	cfg := newCfg()
	applyContainerTarget(context.Background(), fakeRunner{}, "mssql", cfg)
	assertUnchanged(t, cfg)

	cfg = newCfg()
	applyContainerTarget(context.Background(), fakeRunner{}, "postgres", cfg)
	assertUnchanged(t, cfg)

	// Published host port wins.
	cfg = newCfg()
	applyContainerTarget(context.Background(), containerRunner("test-postgres|postgres:16|0.0.0.0:15432->5432/tcp\n", "", nil, nil), "postgres", cfg)
	if cfg.tunnel.host != "127.0.0.1" || cfg.tunnel.port != 15432 {
		t.Errorf("expected published port target, got %+v", cfg.tunnel)
	}

	// No published port: fall back to the container bridge IP.
	cfg = newCfg()
	applyContainerTarget(context.Background(), containerRunner("test-postgres|postgres:16|5432/tcp\n", "172.17.0.5 172.17.0.6 ", nil, nil), "postgres", cfg)
	if cfg.tunnel.host != "172.17.0.5" || cfg.tunnel.port != 5432 {
		t.Errorf("expected bridge IP target, got %+v", cfg.tunnel)
	}

	// Inspect failure leaves the tunnel untouched.
	cfg = newCfg()
	applyContainerTarget(context.Background(), containerRunner("test-postgres|postgres:16|5432/tcp\n", "", nil, errors.New("inspect failed")), "postgres", cfg)
	assertUnchanged(t, cfg)

	// Only loopback addresses are ignored.
	cfg = newCfg()
	applyContainerTarget(context.Background(), containerRunner("test-postgres|postgres:16|5432/tcp\n", "127.0.0.1 ", nil, nil), "postgres", cfg)
	assertUnchanged(t, cfg)

	// An empty container name is ignored.
	cfg = newCfg()
	applyContainerTarget(context.Background(), containerRunner("|postgres:16|0.0.0.0:15432->5432/tcp\n", "", nil, nil), "postgres", cfg)
	assertUnchanged(t, cfg)
}

// containerRunner answers the container discovery commands used by
// applyContainerTarget, discoverContainerCredentials and discoverContainerPort.
func containerRunner(ps, inspect string, psErr, inspectErr error) fakeRunner {
	return fakeRunner{fn: func(cmd string) (string, error) {
		if strings.Contains(cmd, "Config.Env") || strings.Contains(cmd, "inspect") {
			return inspect, inspectErr
		}
		return ps, psErr
	}}
}

func TestDiscoverContainerCredentials(t *testing.T) {
	if u, p := discoverContainerCredentials(context.Background(), nil, "postgres"); u != "" || p != "" {
		t.Errorf("expected no credentials without a runner, got %q %q", u, p)
	}
	if u, p := discoverContainerCredentials(context.Background(), fakeRunner{}, "mssql"); u != "" || p != "" {
		t.Errorf("expected no credentials for unsupported engine, got %q %q", u, p)
	}
	if u, p := discoverContainerCredentials(context.Background(), containerRunner("", "", errors.New("no runtime"), nil), "postgres"); u != "" || p != "" {
		t.Errorf("expected no credentials on ps error, got %q %q", u, p)
	}
	if u, p := discoverContainerCredentials(context.Background(), containerRunner("", "", nil, nil), "postgres"); u != "" || p != "" {
		t.Errorf("expected no credentials for empty container name, got %q %q", u, p)
	}
	if u, p := discoverContainerCredentials(context.Background(), containerRunner("pg", "", nil, errors.New("inspect failed")), "postgres"); u != "" || p != "" {
		t.Errorf("expected no credentials on inspect error, got %q %q", u, p)
	}
	if u, p := discoverContainerCredentials(context.Background(), containerRunner("pg", "not-json", nil, nil), "postgres"); u != "" || p != "" {
		t.Errorf("expected no credentials for invalid env json, got %q %q", u, p)
	}

	cases := []struct {
		name     string
		engine   string
		env      string
		wantUser string
		wantPass string
	}{
		{"postgres explicit user", "postgres", `["POSTGRES_USER=alice","POSTGRES_PASSWORD=secret"]`, "alice", "secret"},
		{"postgres default user", "postgres", `["POSTGRES_PASSWORD=secret"]`, "postgres", "secret"},
		{"mariadb root", "mariadb", `["MARIADB_ROOT_PASSWORD=rootpw"]`, "root", "rootpw"},
		{"mariadb mysql fallback", "mariadb", `["MYSQL_ROOT_PASSWORD=mysqlpw"]`, "root", "mysqlpw"},
		{"redis password", "redis", `["REDIS_PASSWORD=redis pw"]`, "default", "redis pw"},
		{"redis host password", "redis", `["REDIS_HOST_PASSWORD=hp"]`, "default", "hp"},
		{"valkey password", "redis", `["VALKEY_PASSWORD=vp"]`, "default", "vp"},
		{"mongo explicit user", "mongodb", `["MONGO_INITDB_ROOT_USERNAME=bob","MONGO_INITDB_ROOT_PASSWORD=mp"]`, "bob", "mp"},
		{"mongo default user", "mongodb", `["MONGO_INITDB_ROOT_PASSWORD=mp"]`, "root", "mp"},
		{"no password", "mongodb", `["OTHER=x"]`, "", ""},
		{"entry without equals", "postgres", `["NOEQUALS","POSTGRES_PASSWORD=pw"]`, "postgres", "pw"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, p := discoverContainerCredentials(context.Background(), containerRunner("container", tc.env, nil, nil), tc.engine)
			if u != tc.wantUser || p != tc.wantPass {
				t.Errorf("got user=%q pass=%q, want user=%q pass=%q", u, p, tc.wantUser, tc.wantPass)
			}
		})
	}
}

func TestDiscoverContainerPort(t *testing.T) {
	if got := discoverContainerPort(context.Background(), nil, "postgres"); got != 0 {
		t.Errorf("expected 0 without a runner, got %d", got)
	}
	if got := discoverContainerPort(context.Background(), fakeRunner{}, "mssql"); got != 0 {
		t.Errorf("expected 0 for unsupported engine, got %d", got)
	}
	if got := discoverContainerPort(context.Background(), containerRunner("", "", errors.New("no runtime"), nil), "postgres"); got != 0 {
		t.Errorf("expected 0 on runner error, got %d", got)
	}
	if got := discoverContainerPort(context.Background(), containerRunner("  \n", "", nil, nil), "postgres"); got != 0 {
		t.Errorf("expected 0 on empty output, got %d", got)
	}
	if got := discoverContainerPort(context.Background(), containerRunner("garbage line\n", "", nil, nil), "postgres"); got != 0 {
		t.Errorf("expected 0 for unparsable lines, got %d", got)
	}
	if got := discoverContainerPort(context.Background(), containerRunner("a|img|0.0.0.0:13306->3306/tcp\n", "", nil, nil), "mariadb"); got != 13306 {
		t.Errorf("expected published port 13306, got %d", got)
	}
	if got := discoverContainerPort(context.Background(), containerRunner("[::]:16379->6379/tcp\n", "", nil, nil), "redis"); got != 16379 {
		t.Errorf("expected ipv6 published port 16379, got %d", got)
	}
	multi := "a|img|bogus\nb|img|0.0.0.0:0->3306/tcp\nc|img|127.0.0.1:15432->5432/tcp\n"
	if got := discoverContainerPort(context.Background(), containerRunner(multi, "", nil, nil), "postgres"); got != 15432 {
		t.Errorf("expected first valid published port 15432, got %d", got)
	}
}

func TestQueryRedisConnectError(t *testing.T) {
	// A canceled context short-circuits the ping and still exercises option
	// construction: unix socket target and numeric database index.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := queryRedis(ctx, connConfig{
		Engine:   "redis",
		Host:     "127.0.0.1",
		Port:     6379,
		Database: "2",
		Socket:   "/tmp/does-not-exist.sock",
	}, plugin.QueryRequest{Query: "PING"})
	if err == nil || !strings.Contains(err.Error(), "connect to redis at") {
		t.Errorf("expected a wrapped connect error, got %v", err)
	}

	// A failing custom dialer proves the DialFunc adapter is wired into the
	// redis options.
	dialed := false
	_, err = queryRedis(context.Background(), connConfig{
		Engine: "redis",
		Host:   "127.0.0.1",
		Port:   1,
		DialFunc: func(context.Context, string, string) (net.Conn, error) {
			dialed = true
			return nil, errors.New("dial refused")
		},
	}, plugin.QueryRequest{Query: "PING"})
	if err == nil || !strings.Contains(err.Error(), "connect to redis at") {
		t.Errorf("expected a wrapped connect error, got %v", err)
	}
	if !dialed {
		t.Error("expected the custom dialer to be used")
	}
}

func TestQueryMongoConnectError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := queryMongo(ctx, connConfig{
		Engine:   "mongodb",
		Host:     "127.0.0.1",
		Port:     27017,
		Database: "app",
	}, plugin.QueryRequest{Query: `db.users.find()`})
	if err == nil || !strings.Contains(err.Error(), "connect to mongodb at") {
		t.Errorf("expected a wrapped connect error, got %v", err)
	}
}

func TestQuerySQLOpenErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	failingDial := func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial refused")
	}
	cases := []struct {
		name string
		cfg  connConfig
	}{
		{"postgres", connConfig{Engine: "postgres", Host: "127.0.0.1", Port: 5432}},
		{"postgres custom dialer", connConfig{Engine: "postgres", Host: "127.0.0.1", Port: 5432, DialFunc: failingDial}},
		{"mariadb", connConfig{Engine: "mariadb", Host: "127.0.0.1", Port: 3306}},
		{"mariadb custom dialer", connConfig{Engine: "mariadb", Host: "127.0.0.1", Port: 3306, DialFunc: failingDial}},
		{"mssql", connConfig{Engine: "mssql", Host: "127.0.0.1", Port: 1433}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := querySQL(ctx, tc.cfg, plugin.QueryRequest{Query: "SELECT 1"})
			if err == nil || !strings.Contains(err.Error(), "connect to "+tc.cfg.Engine+" at") {
				t.Errorf("expected a wrapped connect error, got %v", err)
			}
		})
	}

	_, err := querySQL(ctx, connConfig{Engine: "redis", Host: "127.0.0.1", Port: 6379}, plugin.QueryRequest{Query: "PING"})
	if err == nil || !strings.Contains(err.Error(), "is not an SQL engine") {
		t.Errorf("expected an unsupported engine error, got %v", err)
	}
}

func TestPluginQuerySQLFallbackWithContainerDiscovery(t *testing.T) {
	// Reserve then release a loopback port so the dial is guaranteed to be
	// refused deterministically.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	runner := fakeRunner{fn: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "{{.Ports}}"):
			return "test-postgres|postgres:16|0.0.0.0:" + strconv.Itoa(closedPort) + "->5432/tcp\n", nil
		case strings.Contains(cmd, "Config.Env"):
			return `["POSTGRES_PASSWORD=secret"]`, nil
		case strings.Contains(cmd, "ps --format"):
			return "test-postgres|postgres:16", nil
		}
		return "", nil
	}}

	res, err := New().Query(context.Background(), runner, plugin.HostFacts{HostRoute: "127.0.0.1"}, plugin.QueryRequest{
		Engine: "postgres",
		Query:  "SELECT 1",
	})
	if err != nil {
		t.Fatalf("unexpected hard error: %v", err)
	}
	if res.Fallback != "cli" || res.Engine != "postgres" || res.Driver != DriverName {
		t.Errorf("unexpected result: %+v", res)
	}
	if !strings.Contains(res.Error, "connect to postgres at") {
		t.Errorf("expected connect error in %q", res.Error)
	}
	if res.DurationMs < 0 {
		t.Errorf("unexpected negative duration: %d", res.DurationMs)
	}
}

func TestPluginQueryRedisAndMongoFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		engine   string
		override string
		query    string
	}{
		{"redis", "redis_port", "PING"},
		{"mongodb", "mongodb_port", `db.users.find()`},
	}
	for _, tc := range cases {
		t.Run(tc.engine, func(t *testing.T) {
			res, err := New().Query(ctx, fakeRunner{}, plugin.HostFacts{
				HostRoute: "127.0.0.1",
				Overrides: map[string]string{tc.override: "1"},
			}, plugin.QueryRequest{Engine: tc.engine, Query: tc.query})
			if err != nil {
				t.Fatalf("unexpected hard error: %v", err)
			}
			if res.Fallback != "cli" || res.Engine != tc.engine || res.Error == "" {
				t.Errorf("unexpected result: %+v", res)
			}
		})
	}
}
