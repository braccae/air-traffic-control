package readonlyapi

import (
	"encoding/json"
	"testing"

	"air-traffic-control/backend/pkg/hostcache"
)

// TestStoreTelemetryTrimsSparkline pins the 20-sample history cap. The
// process-level state is saved and restored so repeated runs stay independent.
func TestStoreTelemetryTrimsSparkline(t *testing.T) {
	telemetryState.Lock()
	saved := telemetryState.values
	telemetryState.values = baseTelemetry()
	telemetryState.Unlock()
	t.Cleanup(func() {
		telemetryState.Lock()
		telemetryState.values = saved
		telemetryState.Unlock()
	})

	history := make([]float64, 0, 26)
	for i := 0; i < 25; i++ {
		history = append(history, float64(i))
	}
	merged := storeTelemetry(map[string]any{"sparkline": history, "cpuUsage": 42.0})

	got, _ := merged["sparkline"].([]float64)
	if len(got) != 20 {
		t.Fatalf("sparkline length = %d, want 20", len(got))
	}
	if got[len(got)-1] != 42.0 {
		t.Errorf("last sample = %v, want the new cpuUsage", got[len(got)-1])
	}
}

// TestUpdateNodeBlobErrors pins all three failure exits: an undecodable host
// blob, an unmarshalable field value, and a closed store on write.
func TestUpdateNodeBlobErrors(t *testing.T) {
	api := &API{}
	if _, err := api.updateNodeBlob(hostcache.NodeRecord{NodeJSON: json.RawMessage(`{bad`)}, map[string]any{"k": "v"}); err == nil {
		t.Fatal("invalid node blob must fail")
	}
	if _, err := api.updateNodeBlob(hostcache.NodeRecord{}, map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("unmarshalable field must fail")
	}

	store := openEmptyStore(t)
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	api = &API{store: store}
	if _, err := api.updateNodeBlob(hostcache.NodeRecord{ID: "node-1"}, map[string]any{"k": "v"}); err == nil {
		t.Fatal("closed store must fail the write")
	}
}

// TestParseFloatPrefixRejectsMalformedNumber pins the ParseFloat error exit:
// a digit/dot prefix that is not a number ("1.2.3") yields zero.
func TestParseFloatPrefixRejectsMalformedNumber(t *testing.T) {
	if got := parseFloatPrefix("1.2.3T"); got != 0 {
		t.Fatalf("parseFloatPrefix = %v, want 0", got)
	}
}
