package readonlyapi

import (
	"errors"
	"net/http"
	"testing"
)

// TestSystemdRouteErrorBranches pins the failure path of every systemd route:
// resolver errors, runner errors and the input validation that short-circuits
// before the runner is touched.
func TestSystemdRouteErrorBranches(t *testing.T) {
	failing := &fakeRunner{fn: func(string) (string, error) { return "", errors.New("systemd unavailable") }}
	api, _ := newHandlerAPI(t, failing)

	api.resolver = fakeNodeResolver{err: errors.New("dial timeout")}
	if rr := doRequest(t, api, http.MethodGet, "/api/nodes/node-1/systemd/users"); rr.Code != http.StatusBadGateway {
		t.Errorf("users resolver error status = %d, want 502", rr.Code)
	}
	api.resolver = fakeNodeResolver{facts: pluginFacts("linux"), ok: true}

	cases := []struct {
		path string
		want int
	}{
		{"/api/nodes/node-1/systemd/units", http.StatusBadGateway},
		{"/api/nodes/node-1/systemd/units?scope=all", http.StatusBadGateway},
		{"/api/nodes/node-1/systemd/unit?unit=a.service&scope=bogus", http.StatusBadRequest},
		{"/api/nodes/node-1/systemd/unit?unit=a.service", http.StatusBadGateway},
		{"/api/nodes/node-1/systemd/journal?scope=bogus", http.StatusBadRequest},
		{"/api/nodes/node-1/systemd/journal?unit=bad%20unit", http.StatusBadRequest},
		{"/api/nodes/node-1/systemd/journal?unit=a.service", http.StatusBadGateway},
	}
	for _, tc := range cases {
		if rr := doRequest(t, api, http.MethodGet, tc.path); rr.Code != tc.want {
			t.Errorf("%s status = %d, want %d (body %s)", tc.path, rr.Code, tc.want, rr.Body.String())
		}
	}
}
