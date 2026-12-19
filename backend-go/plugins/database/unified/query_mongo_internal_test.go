package unified

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"air-traffic-control/backend/pkg/plugin"
)

// mongoFacts points the plugin at the in-process fake server.
func mongoFacts(t *testing.T, srv *fakeMongo) plugin.HostFacts {
	t.Helper()
	host, port := srv.hostPort(t)
	return plugin.HostFacts{
		HostRoute: host,
		Overrides: map[string]string{
			"mongodb_host":     host,
			"mongodb_port":     strconv.Itoa(port),
			"mongodb_database": "app",
		},
	}
}

// mongoConfig builds a direct connection config for the fake server.
func mongoConfig(t *testing.T, srv *fakeMongo) connConfig {
	t.Helper()
	host, port := srv.hostPort(t)
	return connConfig{Engine: "mongodb", Kind: "mongo", Host: host, Port: port, Database: "app"}
}

// mongoScript routes commands to scripted replies; unhandled commands fall
// back to the handshake/bookkeeping replies.
func mongoScript(routes map[string]bson.D) func(cmd bson.D) bson.D {
	return func(cmd bson.D) bson.D {
		if len(cmd) == 0 {
			return nil
		}
		if reply, ok := routes[cmd[0].Key]; ok {
			return reply
		}
		return nil
	}
}

func decodeMongoJSON(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return out
}

func TestQueryMongoFindCommand(t *testing.T) {
	docs := bson.A{
		bson.D{{Key: "name", Value: "alice"}, {Key: "age", Value: int32(30)}},
		bson.D{{Key: "name", Value: "bob"}, {Key: "age", Value: int32(40)}},
	}
	var (
		mu   sync.Mutex
		seen bson.D
	)
	srv := startFakeMongo(t, func(cmd bson.D) bson.D {
		if len(cmd) > 0 && cmd[0].Key == "find" {
			mu.Lock()
			seen = cmd
			mu.Unlock()
			return mongoCursorReply("app.users", docs)
		}
		return nil
	})

	res, err := queryMongo(context.Background(), mongoConfig(t, srv), plugin.QueryRequest{
		Query: `{"find": "users", "filter": {"age": {"$gte": 30}}, "limit": 2}`,
	})
	if err != nil {
		t.Fatalf("queryMongo find command: %v", err)
	}
	got := decodeMongoJSON(t, res.Raw)
	if len(got) != 2 || got[0]["name"] != "alice" || got[1]["name"] != "bob" {
		t.Errorf("unexpected documents: %v", got)
	}

	mu.Lock()
	cmd := seen
	mu.Unlock()
	if len(cmd) == 0 {
		t.Fatal("expected the fake server to receive a find command")
	}
	fields := map[string]any{}
	for _, elem := range cmd {
		fields[elem.Key] = elem.Value
	}
	if fields["find"] != "users" {
		t.Errorf("find collection = %v, want users", fields["find"])
	}
	if limit, ok := fields["limit"].(int64); !ok || limit != 2 {
		t.Errorf("limit = %v, want 2", fields["limit"])
	}
	if filter, ok := fields["filter"]; !ok || filter == nil {
		t.Errorf("filter = %v, want the decoded filter", fields["filter"])
	} else {
		raw, _ := bson.Marshal(filter)
		var decoded map[string]any
		if err := bson.Unmarshal(raw, &decoded); err != nil || decoded["age"] == nil {
			t.Errorf("filter = %v, want an age predicate", fields["filter"])
		}
	}
}

func TestQueryMongoFindExpression(t *testing.T) {
	docs := bson.A{
		bson.D{{Key: "_id", Value: int32(1)}},
		bson.D{{Key: "_id", Value: int32(2)}},
	}
	srv := startFakeMongo(t, mongoScript(map[string]bson.D{
		"find": mongoCursorReply("app.users", docs),
	}))
	cfg := mongoConfig(t, srv)

	res, err := queryMongo(context.Background(), cfg, plugin.QueryRequest{Query: `db.users.find({"active": true})`})
	if err != nil {
		t.Fatalf("queryMongo find expression: %v", err)
	}
	if got := decodeMongoJSON(t, res.Raw); len(got) != 2 {
		t.Errorf("unexpected documents: %v", got)
	}
	if res.Truncated {
		t.Error("did not expect truncation below the default limit")
	}

	// A request limit equal to the returned document count marks the result
	// as possibly truncated.
	res, err = queryMongo(context.Background(), cfg, plugin.QueryRequest{Query: `db.users.find()`, Limit: 2})
	if err != nil {
		t.Fatalf("queryMongo find expression with limit: %v", err)
	}
	if !res.Truncated {
		t.Error("expected truncation at the requested limit")
	}
}

func TestQueryMongoCountAndCollectionNames(t *testing.T) {
	srv := startFakeMongo(t, mongoScript(map[string]bson.D{
		"aggregate":       mongoCursorReply("app.users", bson.A{bson.D{{Key: "n", Value: int32(7)}}}),
		"listCollections": mongoCursorReply("app.$cmd.listCollections", bson.A{bson.D{{Key: "name", Value: "users"}}, bson.D{{Key: "name", Value: "orders"}}}),
	}))
	cfg := mongoConfig(t, srv)

	for _, query := range []string{`db.users.countDocuments({})`, `db.users.count()`} {
		res, err := queryMongo(context.Background(), cfg, plugin.QueryRequest{Query: query})
		if err != nil {
			t.Fatalf("queryMongo(%q): %v", query, err)
		}
		if res.Raw != "7" {
			t.Errorf("queryMongo(%q).Raw = %q, want 7", query, res.Raw)
		}
	}

	res, err := queryMongo(context.Background(), cfg, plugin.QueryRequest{Query: `db.getCollectionNames()`})
	if err != nil {
		t.Fatalf("queryMongo getCollectionNames: %v", err)
	}
	if res.Raw != `["users","orders"]` {
		t.Errorf("collection names = %q", res.Raw)
	}
}

func TestQueryMongoGenericCommand(t *testing.T) {
	srv := startFakeMongo(t, mongoScript(map[string]bson.D{
		"serverStatus":    bson.D{{Key: "ok", Value: int32(1)}, {Key: "host", Value: "fake-host"}},
		"listCollections": mongoCursorReply("app.$cmd.listCollections", bson.A{bson.D{{Key: "name", Value: "users"}}}),
	}))
	cfg := mongoConfig(t, srv)

	res, err := queryMongo(context.Background(), cfg, plugin.QueryRequest{Query: `{"serverStatus": 1}`})
	if err != nil {
		t.Fatalf("queryMongo generic command: %v", err)
	}
	if !strings.Contains(res.Raw, "fake-host") {
		t.Errorf("expected the full reply document, got %q", res.Raw)
	}

	// A cursor-shaped reply that does not decode into the expected map type is
	// returned whole rather than unwrapped.
	res, err = queryMongo(context.Background(), cfg, plugin.QueryRequest{Query: `{"listCollections": 1}`})
	if err != nil {
		t.Fatalf("queryMongo cursor command: %v", err)
	}
	if !strings.Contains(res.Raw, "firstBatch") || !strings.Contains(res.Raw, "users") {
		t.Errorf("expected the full cursor reply, got %q", res.Raw)
	}
}

func TestQueryMongoErrors(t *testing.T) {
	srv := startFakeMongo(t, mongoScript(map[string]bson.D{
		"find":            mongoErrorReply("find failed"),
		"aggregate":       mongoErrorReply("aggregate failed"),
		"listCollections": mongoErrorReply("listCollections failed"),
		"serverStatus":    mongoErrorReply("serverStatus failed"),
	}))
	cfg := mongoConfig(t, srv)

	cases := []struct {
		name  string
		query string
		want  string
	}{
		{"malformed command json", `{"find": `, "invalid mongo command JSON"},
		{"malformed find filter", `db.users.find({bad})`, "invalid mongo find filter"},
		{"unsupported expression", `db.users.aggregate([])`, "mongo expression not supported"},
		{"find server error", `db.users.find()`, "find failed"},
		{"count server error", `db.users.countDocuments({})`, "aggregate failed"},
		{"collections server error", `db.getCollectionNames()`, "listCollections failed"},
		{"command server error", `{"serverStatus": 1}`, "serverStatus failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := queryMongo(context.Background(), cfg, plugin.QueryRequest{Query: tc.query})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("queryMongo(%q) error = %v, want containing %q", tc.query, err, tc.want)
			}
		})
	}
}
