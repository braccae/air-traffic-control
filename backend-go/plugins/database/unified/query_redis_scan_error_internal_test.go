package unified

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// TestQueryRedisScanError covers the SCAN loop error return: the server answers
// the ping but rejects the scan, so queryRedis must surface the server error.
func TestQueryRedisScanError(t *testing.T) {
	srv := startRESPServer(t, "tcp", "127.0.0.1:0", func(args []string) string {
		if len(args) > 0 && strings.EqualFold(args[0], "SCAN") {
			return "-ERR scan failed\r\n"
		}
		return redisCommandHandler(args)
	})
	host, port := srv.tcpAddr(t)

	_, err := queryRedis(context.Background(), connConfig{Engine: "redis", Host: host, Port: port}, plugin.QueryRequest{Query: "SCAN 0"})
	if err == nil || !strings.Contains(err.Error(), "scan failed") {
		t.Fatalf("expected the scan server error, got %v", err)
	}
}
