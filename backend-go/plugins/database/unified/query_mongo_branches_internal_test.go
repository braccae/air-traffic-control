package unified

import (
	"context"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"air-traffic-control/backend/pkg/plugin"
)

// mongoOpenCursorReply is a cursor reply with a live cursor id, so the driver
// issues a getMore after consuming the first batch.
func mongoOpenCursorReply(ns string, batch bson.A) bson.D {
	return bson.D{
		{Key: "cursor", Value: bson.D{
			{Key: "id", Value: int64(99)},
			{Key: "ns", Value: ns},
			{Key: "firstBatch", Value: batch},
		}},
		{Key: "ok", Value: int32(1)},
	}
}

// TestQueryMongoDefaultDatabase covers the empty-database fallback to admin.
func TestQueryMongoDefaultDatabase(t *testing.T) {
	srv := startFakeMongo(t, mongoScript(map[string]bson.D{
		"aggregate": mongoCursorReply("admin.users", bson.A{bson.D{{Key: "n", Value: int32(3)}}}),
	}))
	cfg := mongoConfig(t, srv)
	cfg.Database = ""

	res, err := queryMongo(context.Background(), cfg, plugin.QueryRequest{Query: `db.users.count()`})
	if err != nil {
		t.Fatalf("queryMongo with an empty database: %v", err)
	}
	if res.Raw != "3" {
		t.Errorf("Raw = %q, want 3", res.Raw)
	}
}

// TestQueryMongoFindCommandDefaultLimit covers the default row limit applied to
// a {"find": ...} command that does not carry its own limit.
func TestQueryMongoFindCommandDefaultLimit(t *testing.T) {
	srv := startFakeMongo(t, mongoScript(map[string]bson.D{
		"find": mongoCursorReply("app.users", bson.A{bson.D{{Key: "name", Value: "alice"}}}),
	}))

	res, err := queryMongo(context.Background(), mongoConfig(t, srv), plugin.QueryRequest{Query: `{"find": "users"}`})
	if err != nil {
		t.Fatalf("queryMongo find command: %v", err)
	}
	if !strings.Contains(res.Raw, "alice") {
		t.Errorf("expected the returned document, got %q", res.Raw)
	}
}

// TestQueryMongoFindCommandError covers the initial find failure of the
// {"find": ...} command path.
func TestQueryMongoFindCommandError(t *testing.T) {
	srv := startFakeMongo(t, mongoScript(map[string]bson.D{
		"find": mongoErrorReply("find failed"),
	}))

	_, err := queryMongo(context.Background(), mongoConfig(t, srv), plugin.QueryRequest{Query: `{"find": "users"}`})
	if err == nil || !strings.Contains(err.Error(), "find failed") {
		t.Fatalf("expected the find server error, got %v", err)
	}
}

// TestQueryMongoFindCommandCursorError covers a getMore failure while draining
// the cursor opened by a {"find": ...} command.
func TestQueryMongoFindCommandCursorError(t *testing.T) {
	srv := startFakeMongo(t, mongoScript(map[string]bson.D{
		"find":    mongoOpenCursorReply("app.users", bson.A{bson.D{{Key: "name", Value: "alice"}}}),
		"getMore": mongoErrorReply("getMore failed"),
	}))

	_, err := queryMongo(context.Background(), mongoConfig(t, srv), plugin.QueryRequest{Query: `{"find": "users"}`})
	if err == nil || !strings.Contains(err.Error(), "getMore failed") {
		t.Fatalf("expected the getMore server error, got %v", err)
	}
}

// TestQueryMongoFindExpressionCursorError covers a getMore failure while
// draining the cursor opened by a db.collection.find() expression.
func TestQueryMongoFindExpressionCursorError(t *testing.T) {
	srv := startFakeMongo(t, mongoScript(map[string]bson.D{
		"find":    mongoOpenCursorReply("app.users", bson.A{bson.D{{Key: "name", Value: "alice"}}}),
		"getMore": mongoErrorReply("getMore failed"),
	}))

	_, err := queryMongo(context.Background(), mongoConfig(t, srv), plugin.QueryRequest{Query: `db.users.find()`})
	if err == nil || !strings.Contains(err.Error(), "getMore failed") {
		t.Fatalf("expected the getMore server error, got %v", err)
	}
}
