package unified

import (
	"context"
	"net"
	"strconv"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestProbeReachableEngine(t *testing.T) {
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
	port := ln.Addr().(*net.TCPAddr).Port

	runner := mapRunner(map[string]string{"command -v psql": "/usr/bin/psql\n"})
	det, err := New().Probe(context.Background(), runner, plugin.HostFacts{
		HostRoute: "127.0.0.1",
		Overrides: map[string]string{
			"postgres_host": "127.0.0.1",
			"postgres_port": strconv.Itoa(port),
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "INTERNAL" {
		t.Errorf("unified must stay an internal, undetected driver: %+v", det)
	}
}
