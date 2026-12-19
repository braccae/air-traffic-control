package nosql

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// scriptedRunner is an offline plugin.Runner driven by a command handler.
type scriptedRunner struct {
	handle func(cmd string) (string, error)
	calls  []string
}

func (r *scriptedRunner) RunCommand(ctx context.Context, cmd string) (string, error) {
	r.calls = append(r.calls, cmd)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if r.handle == nil {
		return "", nil
	}
	return r.handle(cmd)
}

// probeRunner answers the two probe commands plus the mongo/couch liveness curls.
func probeRunner(pgrep, probe, mongoCheck, couchCheck string) *scriptedRunner {
	return &scriptedRunner{handle: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "pgrep -l"):
			return pgrep, nil
		case strings.Contains(cmd, "===SS==="):
			return probe, nil
		case strings.Contains(cmd, "MONGO_ALIVE"):
			return mongoCheck, nil
		case strings.Contains(cmd, "COUCH_ALIVE"):
			return couchCheck, nil
		}
		return "", nil
	}}
}

func TestProbeNilRunnerAndErrors(t *testing.T) {
	p := New()

	det, err := p.Probe(context.Background(), nil, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || det.Error == "" {
		t.Errorf("unexpected detection for nil runner: %+v", det)
	}

	det, err = p.Probe(context.Background(), &scriptedRunner{handle: func(string) (string, error) {
		return "", errors.New("ssh: connection refused")
	}}, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Detected || det.Status != "ERROR" || !strings.Contains(det.Error, "connection refused") {
		t.Errorf("unexpected detection for failing runner: %+v", det)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	det, err = p.Probe(ctx, &scriptedRunner{}, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if det.Status != "ERROR" || !strings.Contains(det.Error, "context canceled") {
		t.Errorf("unexpected detection for canceled context: %+v", det)
	}
}

func TestProbeProcessAndSocketDetection(t *testing.T) {
	p := New()
	ctx := context.Background()

	det, err := p.Probe(ctx, probeRunner(
		"1024 redis-server\n2048 valkey-server\n4096 mongod\n8192 couchdb",
		"ROCKSDB_DIR:/var/lib/rocksdb\n===SS===\n", "", ""), plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !det.Detected {
		t.Fatalf("expected detection, got %+v", det)
	}
	for _, want := range []string{"couchdb", "mongodb", "redis", "rocksdb", "valkey"} {
		if !strings.Contains(det.Status, want) {
			t.Errorf("expected status to mention %q, got %q", want, det.Status)
		}
	}
	if !strings.Contains(det.Details, "Engines:") {
		t.Errorf("expected engine details, got %q", det.Details)
	}

	// Unix sockets are detected without any process match.
	det, _ = p.Probe(ctx, probeRunner("",
		"REDIS_SOCK:/run/redis/redis.sock\nVALKEY_SOCK:/run/valkey/valkey.sock\nMONGO_SOCK:/tmp/mongodb-27017.sock\nCOUCH_SOCK:/run/couchdb/couchdb.sock\n===SS===\n",
		"", ""), plugin.HostFacts{})
	for _, want := range []string{"couchdb", "mongodb", "redis", "valkey"} {
		if !strings.Contains(det.Status, want) {
			t.Errorf("expected socket detection of %q, got %q", want, det.Status)
		}
	}
	if strings.Contains(det.Status, "rocksdb") {
		t.Errorf("did not expect rocksdb, got %q", det.Status)
	}
}

func TestProbeListeningPorts(t *testing.T) {
	p := New()
	ctx := context.Background()

	// Explicit ports skip the liveness curl and are trusted when listening.
	facts := plugin.HostFacts{Overrides: map[string]string{
		"redis_port": "16379", "valkey_port": "16380", "mongodb_port": "37017", "couchdb_port": "15984",
	}}
	det, _ := p.Probe(ctx, probeRunner("", "===SS===\n"+
		"LISTEN 0 128 127.0.0.1:16379 0.0.0.0:*\n"+
		"LISTEN 0 128 127.0.0.1:16380 0.0.0.0:*\n"+
		"LISTEN 0 128 127.0.0.1:37017 0.0.0.0:*\n"+
		"LISTEN 0 128 127.0.0.1:15984 0.0.0.0:*\n", "", ""), facts)
	for _, want := range []string{"couchdb", "mongodb", "redis", "valkey"} {
		if !strings.Contains(det.Status, want) {
			t.Errorf("expected port detection of %q, got %q", want, det.Status)
		}
	}

	// Default ports that listen but fail the liveness check are treated as dead
	// port-forwards rather than live engines.
	ssOnly := "===SS===\nLISTEN 0 128 127.0.0.1:27017 0.0.0.0:*\nLISTEN 0 128 127.0.0.1:5984 0.0.0.0:*\n"
	det, _ = p.Probe(ctx, probeRunner("", ssOnly, "", ""), plugin.HostFacts{})
	if det.Detected {
		t.Errorf("expected no detection for dead port-forwards, got %+v", det)
	}

	// A live liveness check promotes the listener to a detected engine.
	det, _ = p.Probe(ctx, probeRunner("", ssOnly, "MONGO_ALIVE\n", "COUCH_ALIVE\n"), plugin.HostFacts{})
	if !strings.Contains(det.Status, "mongodb") || !strings.Contains(det.Status, "couchdb") {
		t.Errorf("expected liveness detection, got %q", det.Status)
	}
}

func TestProbeOverrideDetection(t *testing.T) {
	p := New()
	facts := plugin.HostFacts{Overrides: map[string]string{
		"nosql_engine":     "keydb",
		"redis_host":       "10.0.0.1",
		"valkey_user":      "valkey-user",
		"mongodb_uri":      "mongodb://mongo:27017",
		"couchdb_database": "app",
		"rocksdb_path":     "/srv/rocks",
	}}
	det, _ := p.Probe(context.Background(), probeRunner("", "===SS===\n", "", ""), facts)
	if !det.Detected {
		t.Fatalf("expected override detection, got %+v", det)
	}
	for _, want := range []string{"couchdb", "keydb", "mongodb", "redis", "rocksdb", "valkey"} {
		if !strings.Contains(det.Status, want) {
			t.Errorf("expected override detection of %q, got %q", want, det.Status)
		}
	}

	// Nothing running and no overrides: unavailable rather than online.
	det, _ = p.Probe(context.Background(), probeRunner("", "===SS===\n", "", ""), plugin.HostFacts{})
	if det.Detected || det.Status != "UNAVAILABLE" {
		t.Errorf("expected UNAVAILABLE detection, got %+v", det)
	}
}
