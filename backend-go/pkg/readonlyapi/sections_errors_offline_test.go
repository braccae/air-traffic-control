package readonlyapi

import (
	"errors"
	"net/http"
	"testing"
)

// TestCachedSectionErrorBranches drives every cached-section handler through
// its three failure paths: no inventory, a failing probe with no cache, and a
// failing probe/resolver with a cached section to fall back to.
func TestCachedSectionErrorBranches(t *testing.T) {
	sections := []struct {
		name    string
		path    string
		fixture string
	}{
		{"storage", "/api/nodes/node-1/storage", ""},
		{"shares", "/api/nodes/node-1/shares", ""},
		{"disks", "/api/nodes/node-1/disks", `{"blockdevices":[]}`},
		{"vms", "/api/nodes/node-1/vms", ""},
		{"firewall", "/api/nodes/node-1/firewall", ""},
		{"interfaces", "/api/nodes/node-1/interfaces", "[]"},
	}

	for _, sec := range sections {
		t.Run(sec.name, func(t *testing.T) {
			if body := wantOK(t, doRequest(t, &API{store: openEmptyStore(t)}, http.MethodGet, sec.path)); body["success"] != false {
				t.Fatalf("no-inventory envelope = %v", body)
			}

			runner := &fakeRunner{fn: func(string) (string, error) { return "", errors.New("ssh: connection refused") }}
			api, _ := newHandlerAPI(t, runner)
			if body := wantOK(t, doRequest(t, api, http.MethodGet, sec.path)); body["success"] != false {
				t.Fatalf("probe-error envelope = %v", body)
			}

			// Prime the cache, then fail the probe with refresh=true.
			runner.fn = func(string) (string, error) { return sec.fixture, nil }
			wantOK(t, doRequest(t, api, http.MethodGet, sec.path))
			runner.fn = func(string) (string, error) { return "", errors.New("ssh: connection refused") }
			if body := wantOK(t, doRequest(t, api, http.MethodGet, sec.path+"?refresh=true")); body["fromCache"] != true {
				t.Fatalf("cached fallback = %v", body)
			}

			// A resolver failure also serves the cached section.
			api.resolver = fakeNodeResolver{err: errors.New("dial 100.64.0.10:22: connection refused")}
			if body := wantOK(t, doRequest(t, api, http.MethodGet, sec.path+"?refresh=true")); body["fromCache"] != true {
				t.Fatalf("resolver cached fallback = %v", body)
			}
		})
	}
}

// TestNonSectionRouteErrors covers the remaining handlers' method and host
// failure branches that the cached-section table does not reach.
func TestNonSectionRouteErrors(t *testing.T) {
	api, _ := newHandlerAPI(t, &fakeRunner{fn: func(string) (string, error) {
		return "", errors.New("ssh: connection refused")
	}})

	if rr := doRequest(t, &API{store: openEmptyStore(t)}, http.MethodGet, "/api/nodes/node-1/users"); rr.Code != http.StatusInternalServerError {
		t.Errorf("users no-inventory status = %d, want 500", rr.Code)
	} else if body := decodeBody(t, rr); body["success"] != false {
		t.Errorf("users no-inventory envelope = %v", body)
	}
	if rr := doRequest(t, api, http.MethodGet, "/api/nodes/node-1/users"); rr.Code != http.StatusInternalServerError {
		t.Errorf("users probe-error status = %d, want 500", rr.Code)
	} else if body := decodeBody(t, rr); body["success"] != false {
		t.Errorf("users probe-error envelope = %v", body)
	}

	if rr := doRequest(t, api, http.MethodPost, "/api/podman/logs"); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("podman logs POST status = %d, want 405", rr.Code)
	}
	// No target query parameter defaults to "system".
	if body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/podman/logs")); body["success"] != false {
		t.Errorf("podman logs default target = %v", body)
	}
	api.resolver = fakeNodeResolver{err: errors.New("dial refused")}
	if body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/podman/logs?target=web")); body["success"] != false {
		t.Errorf("podman logs resolver error = %v", body)
	}

	api.resolver = fakeNodeResolver{facts: pluginFacts("linux"), ok: true}
	if rr := doRequest(t, api, http.MethodPost, "/api/telemetry"); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("telemetry POST status = %d, want 405", rr.Code)
	}
	api.resolver = fakeNodeResolver{err: errors.New("dial refused")}
	if rr := doRequest(t, api, http.MethodGet, "/api/telemetry?host=node-1"); rr.Code != http.StatusBadGateway {
		t.Errorf("telemetry resolver error status = %d, want 502", rr.Code)
	}
}
