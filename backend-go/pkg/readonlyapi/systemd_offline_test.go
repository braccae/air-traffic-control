package readonlyapi

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

// TestSystemdRoutesOffline exercises every systemd route through the mux with a
// fake runner instead of the local systemctl, so the JSON parsing and envelope
// branches run without touching the host's systemd.
func TestSystemdRoutesOffline(t *testing.T) {
	runner := &fakeRunner{fn: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "list-units"):
			if strings.Contains(cmd, "--user") {
				return `[{"unit":"u.service","load":"loaded","active":"active","sub":"running","description":"U"}]`, nil
			}
			return `[{"unit":"a.service","load":"loaded","active":"active","sub":"running","description":"A"}]`, nil
		case strings.Contains(cmd, "list-unit-files"):
			return `[{"unit_file":"a.service","state":"enabled"}]`, nil
		case strings.Contains(cmd, "systemctl") && strings.Contains(cmd, "show"):
			return "Id=a.service\nDescription=A\nLoadState=loaded\nActiveState=active\nSubState=running\n" +
				"UnitFileState=enabled\nMainPID=42\nNRestarts=1\nDropInPaths=/etc/a.conf /etc/b.conf\n", nil
		case strings.Contains(cmd, "journalctl"):
			return `{"__REALTIME_TIMESTAMP":"1700000000000000","PRIORITY":"3","MESSAGE":"boom","_SYSTEMD_UNIT":"a.service","_PID":"42"}` + "\n", nil
		}
		return "", nil
	}}
	api, _ := newHandlerAPI(t, runner)

	// Per-user manager discovery.
	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/systemd/users"))
	if body["nodeId"] != "node-1" {
		t.Fatalf("users envelope = %v", body)
	}

	// System unit list with the unit-file state merged in.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/systemd/units"))
	units, _ := body["units"].([]any)
	if body["manager"] != "systemd" || body["scope"] != "system" || len(units) != 1 {
		t.Fatalf("units envelope = %v", body)
	}
	if u, _ := units[0].(map[string]any); u["enabled"] != true || u["unitFileState"] != "enabled" {
		t.Fatalf("unit = %v", u)
	}

	// scope=all merges both managers.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/systemd/units?scope=all"))
	if body["scope"] != "all" {
		t.Fatalf("scope=all envelope = %v", body)
	}
	if units, _ := body["units"].([]any); len(units) != 2 {
		t.Fatalf("scope=all units = %v", body["units"])
	}

	// User scope with an explicit uid wraps the runner in runuser.
	wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/systemd/units?scope=user&uid=1000"))
	cmds := runner.commands()
	if last := cmds[len(cmds)-1]; !strings.Contains(last, "runuser -u") || !strings.Contains(last, "XDG_RUNTIME_DIR=/run/user/1000") {
		t.Fatalf("selected-user command = %q", last)
	}

	// Single-unit property read.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/systemd/unit?unit=a.service"))
	state, _ := body["state"].(map[string]any)
	if state["unit"] != "a.service" || state["enabled"] != true || state["mainPid"] != float64(42) {
		t.Fatalf("unit state = %v", state)
	}

	// Journal read for one unit with a priority filter.
	body = wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/systemd/journal?unit=a.service&priority=err&lines=10"))
	if body["count"] != float64(1) || body["unit"] != "a.service" {
		t.Fatalf("journal envelope = %v", body)
	}
	entries, _ := body["entries"].([]any)
	if entry, _ := entries[0].(map[string]any); entry["message"] != "boom" || entry["level"] != "err" {
		t.Fatalf("journal entry = %v", entry)
	}

	// Bad input branches: missing/invalid unit, invalid scope, invalid lines.
	for _, path := range []string{
		"/api/nodes/node-1/systemd/unit",
		"/api/nodes/node-1/systemd/unit?unit=sshd.service%3B%20reboot",
		"/api/nodes/node-1/systemd/units?scope=everything",
		"/api/nodes/node-1/systemd/journal?lines=0",
	} {
		if rr := doRequest(t, api, http.MethodGet, path); rr.Code != http.StatusBadRequest {
			t.Errorf("%s status = %d, want 400", path, rr.Code)
		}
	}

	// Resolver error and non-Linux target are reported distinctly.
	api.resolver = fakeNodeResolver{err: errors.New("dial timeout")}
	if rr := doRequest(t, api, http.MethodGet, "/api/nodes/node-1/systemd/units"); rr.Code != http.StatusBadGateway {
		t.Errorf("resolver error status = %d, want 502", rr.Code)
	}
	api.resolver = fakeNodeResolver{facts: pluginFacts("windows"), ok: true}
	if rr := doRequest(t, api, http.MethodGet, "/api/nodes/node-1/systemd/units"); rr.Code != http.StatusBadRequest {
		t.Errorf("windows status = %d, want 400", rr.Code)
	}
}
