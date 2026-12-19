package unified

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// TestQuerySQLScanError covers the row scan error return: the server describes
// an int4 column but the wire value is not a valid int4, so scanning into the
// generic destination fails and querySQL must surface the error.
func TestQuerySQLScanError(t *testing.T) {
	srv := startFakePostgres(t, fakePostgres{
		columns:    []string{"n"},
		columnOIDs: []uint32{23}, // int4
		rows:       [][]any{{"not-an-int"}},
		tag:        "SELECT 1",
	})
	host, port := srv.hostPort(t)

	_, err := querySQL(context.Background(), connConfig{Engine: "postgres", Host: host, Port: port}, plugin.QueryRequest{Query: "SELECT n FROM t"})
	if err == nil || !strings.Contains(err.Error(), "Scan error") {
		t.Fatalf("expected a scan error, got %v", err)
	}
}
