package proxmox

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestFloatAnyCoercionArms covers every type-switch arm of floatAny, the
// converter nodeInfoFromStatus uses for /nodes/{node}/status values. The
// helpers are unexported and take any, so arms a JSON decode never produces
// (int, int64, float32, json.Number) are exercised directly, asserting the
// converted value rather than just that the line ran.
func TestFloatAnyCoercionArms(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want float64
	}{
		{"float64", float64(1.25), 1.25},
		{"float32", float32(2.5), 2.5},
		{"int", int(3), 3},
		{"int64", int64(4), 4},
		{"json.Number integer", json.Number("5"), 5},
		{"json.Number fraction", json.Number("5.5"), 5.5},
		{"json.Number malformed", json.Number("not-a-number"), 0},
		{"string numeric", " 6.25 ", 6.25},
		{"string malformed", "not-a-number", 0},
		{"nil falls through", nil, 0},
		{"bool falls through", true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := floatAny(tc.in); got != tc.want {
				t.Errorf("floatAny(%#v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// TestInt64AnyCoercionArms covers every type-switch arm of int64Any and asserts
// the exact conversion (including truncation and parse-failure zeros).
func TestInt64AnyCoercionArms(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want int64
	}{
		{"float64 truncates", float64(1.9), 1},
		{"int64", int64(2), 2},
		{"int", int(3), 3},
		{"json.Number", json.Number("4"), 4},
		{"json.Number malformed", json.Number("not-a-number"), 0},
		{"string numeric", " 5 ", 5},
		{"string fraction", "6.5", 0},
		{"nil falls through", nil, 0},
		{"bool falls through", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := int64Any(tc.in); got != tc.want {
				t.Errorf("int64Any(%#v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

// TestFloatSliceAnyConversion covers the []any arm with mixed members (each
// delegated to floatAny), the []float64 passthrough and the unsupported type.
func TestFloatSliceAnyConversion(t *testing.T) {
	got := floatSliceAny([]any{float64(1), int(2), int64(3), json.Number("4.5"), "5", true})
	want := []float64{1, 2, 3, 4.5, 5, 0}
	if len(got) != len(want) {
		t.Fatalf("floatSliceAny mixed = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("floatSliceAny mixed[%d] = %v, want %v (full: %v)", i, got[i], want[i], got)
		}
	}

	direct := []float64{1.5, 2.5}
	if got := floatSliceAny(direct); len(got) != 2 || got[0] != 1.5 || got[1] != 2.5 {
		t.Errorf("floatSliceAny([]float64) = %v, want %v", got, direct)
	}

	if got := floatSliceAny("not-a-slice"); got != nil {
		t.Errorf("floatSliceAny(unsupported) = %v, want nil", got)
	}
}

// TestClusterTasksSurfacesDecodeError covers the cluster-tasks decode error arm:
// a 2xx envelope whose data is not a task list must surface as an error naming
// the endpoint, never as silently dropped rows.
func TestClusterTasksSurfacesDecodeError(t *testing.T) {
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api2/json/cluster/tasks" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"unexpected":"object"}}`))
	}), Config{})

	tasks, err := c.ClusterTasks(context.Background(), 5)
	if err == nil {
		t.Fatalf("expected a decode error, got tasks %+v", tasks)
	}
	if tasks != nil {
		t.Errorf("expected no tasks alongside the error, got %+v", tasks)
	}
	if !strings.Contains(err.Error(), "/cluster/tasks") {
		t.Errorf("error should name the cluster-tasks endpoint, got %v", err)
	}
}

// Residual ceilings - zero blocks verified unreachable from the source:
//
//   - proxmox.go:417 (Read) is the filterGuestsForNode error return.
//     filterGuestsForNode (node_identity.go:32-36) fails only when
//     normalizeNodeName(nodeName) == "", i.e. the name is empty after trimming.
//     Read passes the nodeName returned by resolveNodeName, and every nil-error
//     return of resolveNodeName (node_identity.go:179-221) yields a non-empty
//     trimmed name: the declared override (:180-182), localNodeName or
//     nodeNameByIP (both only collect trimmed non-empty names, :54-56 and
//     :85-87), the single /nodes member (:203-206), or the SSH identity probe
//     (:211-217, whose localNodeName/hostname paths are also non-empty).
//     An empty nodeName can therefore only arrive together with a
//     resolveNodeName error, which Read returns at :402-404 before the filter.
//
//   - ssh_fallback.go:91 is the same filterGuestsForNode error return on the
//     SSH path. nodeName comes from the same resolveNodeName call
//     (ssh_fallback.go:75), whose error is returned at :76-78, so :89-92 is
//     only reached with a non-empty name. No input can make it fire.
