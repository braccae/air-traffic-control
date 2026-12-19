package nosql

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestReadNilRunner(t *testing.T) {
	if _, err := New().Read(context.Background(), nil, plugin.HostFacts{}); err == nil {
		t.Fatal("expected error for nil runner")
	}
}

func TestReadAllEngines(t *testing.T) {
	r := &scriptedRunner{handle: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "pgrep -l"):
			return "1 redis-server\n2 valkey-server\n3 mongod\n4 couchdb", nil
		case strings.Contains(cmd, "===SS==="):
			return "ROCKSDB_DIR:/var/lib/rocksdb\n===SS===\n", nil
		case strings.Contains(cmd, "command -v redis-cli"):
			return "/usr/bin/redis-cli\n", nil
		case strings.Contains(cmd, "INFO"):
			return "redis_version:7.2.4\n# Server\nconnected_clients:3\ndb0:keys=1\ndb1:keys=2\n", nil
		case strings.Contains(cmd, "ACL LIST"):
			return "user default on ~* +@all\nuser app on ~app:* +@read\n", nil
		case strings.Contains(cmd, "command -v mongosh"):
			return "/usr/bin/mongosh\n", nil
		case strings.Contains(cmd, "listDatabases"):
			return `{"databases":[{"name":"admin"},{"name":"app"}],"ok":1}`, nil
		case strings.Contains(cmd, "getUsers"):
			return `[{"user":"admin","db":"admin","roles":[{"role":"root","db":"admin"}]}]`, nil
		case strings.Contains(cmd, "db.version()"):
			return "7.0.5\n", nil
		case strings.Contains(cmd, "command -v couchdb"):
			return "/usr/bin/couchdb\n", nil
		case strings.Contains(cmd, "_all_dbs"):
			return `["_users","app"]`, nil
		case strings.Contains(cmd, "http://127.0.0.1:5984/"):
			return `{"version":"3.3.2"}`, nil
		case strings.Contains(cmd, "command -v ldb"):
			return "/usr/bin/ldb\n", nil
		}
		return "", nil
	}}

	res, err := New().Read(context.Background(), r, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	data, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", res)
	}
	if data["count"] != 4 {
		t.Errorf("expected 4 engines, got %v", data["count"])
	}
	engines, ok := data["engines"].([]EngineStatus)
	if !ok || len(engines) != 4 {
		t.Fatalf("unexpected engines payload: %+v", data["engines"])
	}
	seen := map[string]EngineStatus{}
	for _, e := range engines {
		seen[e.Engine] = e
	}
	if e := seen["redis"]; e.Version != "7.2.4" || len(e.Databases) != 2 || len(e.Users) != 2 {
		t.Errorf("unexpected redis status: %+v", e)
	}
	if e := seen["mongodb"]; e.Version != "7.0.5" || len(e.Databases) != 2 || len(e.Users) != 1 {
		t.Errorf("unexpected mongodb status: %+v", e)
	}
	if e := seen["couchdb"]; e.Version != "3.3.2" || len(e.Databases) != 2 {
		t.Errorf("unexpected couchdb status: %+v", e)
	}
	if e := seen["rocksdb"]; e.Databases[0] != "/var/lib/rocksdb" {
		t.Errorf("unexpected rocksdb status: %+v", e)
	}
}

func TestInspectRedis(t *testing.T) {
	ctx := context.Background()

	// No CLI and no container fallback output: inactive with defaults.
	st := inspectRedis(ctx, &scriptedRunner{}, "", plugin.HostFacts{}, false)
	if st == nil || st.Status != "inactive" || st.Version != "" {
		t.Fatalf("unexpected inactive redis status: %+v", st)
	}
	if len(st.Databases) != 0 || len(st.Users) != 0 {
		t.Errorf("expected empty databases/users while inactive: %+v", st)
	}

	// Detected earlier but no CLI: reported active.
	st = inspectRedis(ctx, &scriptedRunner{}, "", plugin.HostFacts{}, true)
	if st.Status != "active" {
		t.Errorf("expected active status when detected, got %q", st.Status)
	}

	// Full connection overrides, INFO + ACL parsing through the socket path.
	facts := plugin.HostFacts{Overrides: map[string]string{
		"redis_host": "10.1.2.3", "redis_port": "6380", "redis_user": "ops",
		"redis_password": "s3cret", "redis_database": "db2", "redis_socket": "/run/redis/custom.sock",
	}}
	r := &scriptedRunner{handle: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "-s '/run/redis/custom.sock'") && strings.Contains(cmd, "INFO"):
			return "redis_version:7.4.0\nused_memory_human:1M\nuptime_in_days:3\ntotal_commands_processed:42\n", nil
		case strings.Contains(cmd, "ACL LIST"):
			return "user default on nopass ~* +@all\nuser app on ~app:* +@read\n", nil
		}
		return "", nil
	}}
	st = inspectRedis(ctx, r, "redis-cli", facts, false)
	if st.Status != "active" || st.Version != "7.4.0" {
		t.Errorf("unexpected redis status: %+v", st)
	}
	if st.Metrics["socket"] != "/run/redis/custom.sock" || st.Metrics["host"] != "10.1.2.3" ||
		st.Metrics["user"] != "ops" || st.Metrics["database"] != "db2" || st.Metrics["port"] != "6380" {
		t.Errorf("unexpected redis metrics: %+v", st.Metrics)
	}
	if len(st.Users) != 2 || st.Users[1].Username != "app" {
		t.Errorf("unexpected redis users: %+v", st.Users)
	}

	// No socket override: falls back to the well-known Unix socket list.
	r = &scriptedRunner{handle: func(cmd string) (string, error) {
		if strings.Contains(cmd, "[ -S '/var/run/redis/redis.sock' ]") && strings.Contains(cmd, "INFO") {
			return "redis_version:6.2.0\ndb0:keys=3\n", nil
		}
		if strings.Contains(cmd, "ACL LIST") {
			return "", nil
		}
		return "", nil
	}}
	st = inspectRedis(ctx, r, "redis-cli", plugin.HostFacts{}, false)
	if st.Version != "6.2.0" || st.Metrics["socket"] != "/var/run/redis/redis.sock" {
		t.Errorf("expected common socket fallback, got %+v", st)
	}
	// No ACL output falls back to the synthetic default user.
	if len(st.Users) != 1 || st.Users[0].Username != "default" {
		t.Errorf("unexpected default redis users: %+v", st.Users)
	}

	// Container exec fallback when no CLI is installed.
	r = &scriptedRunner{handle: func(cmd string) (string, error) {
		if strings.Contains(cmd, "for rt in") && strings.Contains(cmd, "INFO") {
			return "redis_version:5.0.0\n", nil
		}
		return "", nil
	}}
	st = inspectRedis(ctx, r, "", plugin.HostFacts{}, false)
	if st.Version != "5.0.0" || st.Status != "active" {
		t.Errorf("expected container fallback result, got %+v", st)
	}
}

func TestInspectMongo(t *testing.T) {
	ctx := context.Background()

	st := inspectMongo(ctx, &scriptedRunner{}, "", plugin.HostFacts{}, false)
	if st == nil || st.Status != "inactive" {
		t.Fatalf("unexpected inactive mongo status: %+v", st)
	}
	if st.Metrics["uri"] != "mongodb://127.0.0.1:27017" || st.Metrics["port"] != "27017" {
		t.Errorf("unexpected mongo metrics: %+v", st.Metrics)
	}
	if st = inspectMongo(ctx, &scriptedRunner{}, "", plugin.HostFacts{}, true); st.Status != "active" {
		t.Errorf("expected active status when detected, got %q", st.Status)
	}

	facts := plugin.HostFacts{Overrides: map[string]string{
		"mongodb_uri": "mongodb://db.example:27017/app", "mongodb_user": "admin",
		"mongodb_password": "pw", "mongodb_socket": "/run/mongo.sock", "mongodb_database": "app",
	}}
	r := &scriptedRunner{handle: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "listDatabases"):
			return `{"databases":[{"name":"admin"},{"name":"app"}],"ok":1}`, nil
		case strings.Contains(cmd, "getUsers"):
			return `[{"user":"admin","db":"admin","roles":[{"role":"root","db":"admin"},{"role":"read","db":"app"}]}]`, nil
		case strings.Contains(cmd, "db.version()"):
			return "6.0.12", nil
		}
		return "", nil
	}}
	st = inspectMongo(ctx, r, "mongosh", facts, false)
	if st.Status != "active" || st.Version != "6.0.12" {
		t.Errorf("unexpected mongo status: %+v", st)
	}
	if len(st.Databases) != 2 || st.Databases[0] != "admin" {
		t.Errorf("unexpected mongo databases: %+v", st.Databases)
	}
	if len(st.Users) != 1 || len(st.Users[0].Roles) != 2 || st.Users[0].Roles[0] != "root@admin" {
		t.Errorf("unexpected mongo users: %+v", st.Users)
	}
	if st.Metrics["uri"] != facts.Overrides["mongodb_uri"] || st.Metrics["user"] != "admin" ||
		st.Metrics["database"] != "app" || st.Metrics["socket"] != "/run/mongo.sock" {
		t.Errorf("unexpected mongo metrics: %+v", st.Metrics)
	}

	// Plain-text listDatabases output falls back to line parsing.
	r = &scriptedRunner{handle: func(cmd string) (string, error) {
		if strings.Contains(cmd, "listDatabases") {
			return "admin\nconfig\nlocal\n", nil
		}
		return "", nil
	}}
	st = inspectMongo(ctx, r, "mongo", plugin.HostFacts{}, false)
	if len(st.Databases) != 3 || st.Databases[1] != "config" {
		t.Errorf("expected fallback line parsing, got %+v", st.Databases)
	}

	// Empty JSON database list falls back to the standard databases.
	r = &scriptedRunner{handle: func(cmd string) (string, error) {
		if strings.Contains(cmd, "listDatabases") {
			return `{"databases":[],"ok":1}`, nil
		}
		return "", nil
	}}
	st = inspectMongo(ctx, r, "mongosh", plugin.HostFacts{}, false)
	if len(st.Databases) != 3 || st.Databases[0] != "admin" {
		t.Errorf("expected standard database fallback, got %+v", st.Databases)
	}

	// Socket override without a URI retargets the CLI at the socket + database.
	var cmds []string
	r = &scriptedRunner{handle: func(cmd string) (string, error) {
		cmds = append(cmds, cmd)
		return "", nil
	}}
	inspectMongo(ctx, r, "mongosh", plugin.HostFacts{Overrides: map[string]string{
		"mongodb_socket": "/run/mongo.sock", "mongodb_database": "app",
	}}, false)
	if len(cmds) == 0 || !strings.Contains(cmds[0], "--host '/run/mongo.sock' 'app'") {
		t.Errorf("expected socket/database target in command, got %q", cmds)
	}
}

func TestInspectCouchDB(t *testing.T) {
	ctx := context.Background()

	r := &scriptedRunner{handle: func(cmd string) (string, error) {
		if strings.Contains(cmd, "_all_dbs") {
			return `["_users","app"]`, nil
		}
		return `{"version":"3.3.2"}`, nil
	}}
	st := inspectCouchDB(ctx, r, plugin.HostFacts{}, false)
	if st == nil || st.Status != "active" || st.Version != "3.3.2" || len(st.Databases) != 2 {
		t.Fatalf("unexpected couchdb status: %+v", st)
	}
	if len(st.Users) != 1 || st.Users[0].Username != "admin" {
		t.Errorf("unexpected couchdb users: %+v", st.Users)
	}

	// Nothing answers and nothing was detected: inactive.
	if st = inspectCouchDB(ctx, &scriptedRunner{}, plugin.HostFacts{}, false); st.Status != "inactive" {
		t.Errorf("expected inactive couchdb, got %+v", st)
	}
	// Detected earlier: active even without a response.
	if st = inspectCouchDB(ctx, &scriptedRunner{}, plugin.HostFacts{}, true); st.Status != "active" {
		t.Errorf("expected active couchdb when detected, got %+v", st)
	}

	// Overrides shape both the curl commands and the metrics.
	var cmds []string
	r = &scriptedRunner{handle: func(cmd string) (string, error) {
		cmds = append(cmds, cmd)
		return "", nil
	}}
	facts := plugin.HostFacts{Overrides: map[string]string{
		"couchdb_host": "couch.local", "couchdb_port": "15984",
		"couchdb_socket": "/run/couch.sock", "couchdb_user": "admin",
		"couchdb_password": "pw", "couchdb_database": "app",
	}}
	st = inspectCouchDB(ctx, r, facts, false)
	if st.Metrics["host"] != "couch.local" || st.Metrics["port"] != "15984" ||
		st.Metrics["socket"] != "/run/couch.sock" || st.Metrics["user"] != "admin" ||
		st.Metrics["database"] != "app" {
		t.Errorf("unexpected couchdb metrics: %+v", st.Metrics)
	}
	if len(cmds) != 2 {
		t.Fatalf("expected 2 couchdb curl calls, got %d", len(cmds))
	}
	for _, cmd := range cmds {
		if !strings.Contains(cmd, "--unix-socket '/run/couch.sock'") || !strings.Contains(cmd, "-u 'admin:pw'") {
			t.Errorf("expected auth/socket flags in %q", cmd)
		}
	}

	// Non-JSON responses are tolerated.
	r = &scriptedRunner{handle: func(string) (string, error) { return "not-json", nil }}
	st = inspectCouchDB(ctx, r, plugin.HostFacts{}, false)
	if st.Version != "" || len(st.Databases) != 0 {
		t.Errorf("expected empty couchdb payload for invalid JSON, got %+v", st)
	}
}

func TestInspectRocksDB(t *testing.T) {
	st := inspectRocksDB(context.Background(), nil, "", plugin.HostFacts{})
	if st == nil || st.Engine != "rocksdb" || st.Databases[0] != "/var/lib/rocksdb" || st.Version != "embedded" {
		t.Fatalf("unexpected rocksdb status: %+v", st)
	}

	st = inspectRocksDB(context.Background(), nil, "ldb", plugin.HostFacts{Overrides: map[string]string{
		"rocksdb_database": "/data/db", "rocksdb_user": "rocks",
	}})
	if st.Databases[0] != "/data/db" || st.Metrics["cli"] != "ldb" || st.Metrics["user"] != "rocks" {
		t.Errorf("unexpected rocksdb status: %+v", st)
	}

	// rocksdb_path takes precedence over rocksdb_database.
	st = inspectRocksDB(context.Background(), nil, "", plugin.HostFacts{Overrides: map[string]string{
		"rocksdb_path": "/srv/x", "rocksdb_database": "/data/db",
	}})
	if st.Databases[0] != "/srv/x" {
		t.Errorf("expected rocksdb_path to win, got %+v", st.Databases)
	}
}
