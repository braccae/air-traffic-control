package unified

import (
	"context"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"air-traffic-control/backend/pkg/plugin"
)

// Residual coverage for plugins/database/unified.
//
// After these tests the package sits at 98.0% (644/657). Every statement left
// uncovered is a documented ceiling: a defensive duplicate or an arm no input
// can reach with the pinned dependency versions. The list below is the full
// remainder, with the guarding condition that makes each one dead.
//
// query.go
//   - query.go:130:4-131:1 (rows.Columns error): database/sql only reports an
//     error from Rows.Columns when the Rows are already closed or the driver
//     rows are nil. The rows here were just returned by QueryContext, and no
//     driver-visible event can close them between the two calls. Cancelling
//     the context from the server side would race the rows' awaitDone
//     goroutine, so it cannot be made deterministic under -race.
//   - query.go:206:5-207:45 (inner net.Dialer fallback): the closure is only
//     installed when cfg.DialFunc != nil (query.go:184, query.go:202-208) and
//     cfg is captured by value, so the inner nil check can never be false.
//   - query.go:211:5-212:1 (mysql.NewConnector error): mc is either a
//     successful mysql.ParseDSN result (ParseDSN already normalizes its
//     output) or mysql.NewConfig() defaults, and mysqlDSN only emits fields
//     normalize accepts; NewConnector cannot fail for either input.
//   - query.go:223:3-224:17 and query.go:225:4-226:1 (db == nil fallback):
//     every branch above either assigns db or returns an error, and
//     sql.Open never returns (nil, nil).
//   - query.go:568:4-568:54 and query.go:569:5-571:1 (cursor unwrap of a
//     generic mongo command): the driver decodes nested documents into
//     bson.D by default; it only produces bson.M when the client is built
//     with BSONOptions.DefaultDocumentM, which queryMongo never sets. So
//     out["cursor"].(bson.M) never succeeds and the batch is never
//     unwrapped - the whole reply is returned instead (asserted below).
//
// unified.go
//   - unified.go:210:3-211:1 (no CLI packages): Compile rejects engine == ""
//     after normalizeEngine, and normalizeEngine only returns the six engines
//     for which cliPackages has a non-empty case.
//   - unified.go:297:3-298:1 (Host from HostRoute): resolveEngineConfig
//     already falls back to h.HostRoute (unified.go:360-362), so cfg.Host is
//     never empty here.
//   - unified.go:300:3-301:1 (loopback fallback): resolveEngineConfig ends
//     with the same loopback fallback (unified.go:363-365), so cfg.Host is
//     never empty here either.

// TestQueryMongoConnectOptionError covers the mongo.Connect error return: the
// driver validates its options before dialing, so an unparseable URI (a
// negative port) surfaces as an error instead of a client.
func TestQueryMongoConnectOptionError(t *testing.T) {
	_, err := queryMongo(context.Background(), connConfig{
		Engine: "mongodb",
		Kind:   "mongo",
		Host:   "127.0.0.1",
		Port:   -1,
	}, plugin.QueryRequest{Query: `{"ping": 1}`})
	if err == nil {
		t.Fatal("expected mongo.Connect to reject the invalid URI")
	}
	// The ping path wraps its failure with the address; a URI error does not.
	if strings.Contains(err.Error(), "connect to mongodb at") {
		t.Fatalf("expected the Connect option error, got a ping error: %v", err)
	}
}

// TestQueryMongoGenericCommandCursorReplyKeptWhole documents the ceiling at
// query.go:568-571: a cursor-shaped generic command reply is returned whole
// because the driver decodes the nested cursor document as bson.D. If the
// driver ever starts producing bson.M here, this test fails and the unwrap
// arm becomes coverable.
func TestQueryMongoGenericCommandCursorReplyKeptWhole(t *testing.T) {
	srv := startFakeMongo(t, func(cmd bson.D) bson.D {
		if len(cmd) > 0 && cmd[0].Key == "ping" {
			return mongoCursorReply("db.$cmd", bson.A{bson.M{"ok": 1.0}})
		}
		return nil
	})

	res, err := queryMongo(context.Background(), mongoConfig(t, srv), plugin.QueryRequest{Query: `{"ping": 1}`})
	if err != nil {
		t.Fatalf("queryMongo generic command: %v", err)
	}
	if !strings.Contains(res.Raw, `"cursor"`) || !strings.Contains(res.Raw, `"firstBatch"`) {
		t.Errorf("expected the whole cursor reply, got %q", res.Raw)
	}
}

// TestOpenSQLMSSQLInvalidDSN covers the post-branch error return in openSQL:
// the sqlserver driver parses the DSN eagerly in OpenConnector, so a negative
// port makes sql.Open fail before any connection is attempted.
func TestOpenSQLMSSQLInvalidDSN(t *testing.T) {
	_, err := openSQL(context.Background(), connConfig{
		Engine: "mssql",
		Host:   "127.0.0.1",
		Port:   -1,
	})
	if err == nil {
		t.Fatal("expected sql.Open to reject the invalid sqlserver DSN")
	}
}

// TestConfiguredEngineLoopbackDefaults documents the ceiling at
// unified.go:297-301: resolveEngineConfig already guarantees a non-empty Host,
// so configuredEngine's own HostRoute/loopback fallbacks are defensive
// duplicates. The observable result is still the loopback default.
func TestConfiguredEngineLoopbackDefaults(t *testing.T) {
	cfg, ok := configuredEngine(specFor("postgres"), plugin.HostFacts{})
	if ok {
		t.Error("expected an unconfigured engine without overrides")
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != 5432 || cfg.Engine != "postgres" || cfg.Kind != "sql" {
		t.Errorf("unexpected default config: %+v", cfg)
	}
}

// TestConfiguredEngineAlwaysHasHost is the invariant behind the ceilings at
// unified.go:297-301: for every engine spec and any facts, resolveEngineConfig
// already returns a non-empty Host, so configuredEngine's fallbacks never run.
// If this invariant ever breaks, those arms become live.
func TestConfiguredEngineAlwaysHasHost(t *testing.T) {
	blank := plugin.HostFacts{
		HostRoute: "   ",
		Overrides: map[string]string{
			"host":          "  ",
			"ip":            "\t",
			"postgres_host": " ",
		},
	}
	for _, spec := range engineSpecs {
		for name, h := range map[string]plugin.HostFacts{"empty": {}, "blank": blank} {
			cfg, ok := configuredEngine(spec, h)
			if ok {
				t.Errorf("%s/%s: expected an unconfigured engine", spec.Name, name)
			}
			if cfg.Host == "" {
				t.Errorf("%s/%s: Host is empty", spec.Name, name)
			}
			if cfg.Port == 0 && spec.DefaultPort != 0 {
				t.Errorf("%s/%s: Port = 0, want the default %d", spec.Name, name, spec.DefaultPort)
			}
		}
	}
}

// TestCompileAllEnginesProducePackages is the invariant behind the ceiling at
// unified.go:210-211: every engine normalizeEngine accepts has a CLI package
// case, so Compile cannot reach the empty-package error.
func TestCompileAllEnginesProducePackages(t *testing.T) {
	p := New()
	for _, spec := range engineSpecs {
		task, err := p.Compile(plugin.HostFacts{ActivePackage: "apt"}, "install_cli_client", map[string]any{"engine": spec.Name})
		if err != nil {
			t.Errorf("Compile(%q): %v", spec.Name, err)
			continue
		}
		if len(task.Steps) != 1 {
			t.Fatalf("Compile(%q) steps = %d, want 1", spec.Name, len(task.Steps))
		}
		pkgs, _ := task.Steps[0].Params["name"].([]string)
		if len(pkgs) == 0 {
			t.Errorf("Compile(%q) produced no packages", spec.Name)
		}
	}
}
