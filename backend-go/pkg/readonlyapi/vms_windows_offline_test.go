package readonlyapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	_ "air-traffic-control/backend/plugins/all"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/winshell"
)

// windowsRunner is an offline runner that speaks PowerShell natively, like the
// WinRM connection plugin.
type windowsRunner struct {
	stdout string
	err    error
}

func (r *windowsRunner) RunCommand(_ context.Context, _ string) (string, error) {
	return r.stdout, r.err
}

func (r *windowsRunner) RunPowerShell(_ context.Context, _ string) (winshell.Result, error) {
	return winshell.Result{Stdout: r.stdout}, r.err
}

func windowsHandlerAPI(t *testing.T, runner plugin.Runner) *API {
	t.Helper()
	api, _ := newHandlerAPI(t, runner)
	api.resolver = fakeNodeResolver{facts: pluginFacts("windows"), ok: true}
	return api
}

func TestVMsWindowsHyperVBranch(t *testing.T) {
	runner := &windowsRunner{stdout: `{"vmmsStatus":"Running","vms":[
	  {"name":"DC01","id":"9f0d","state":"Running","generation":2,"version":"10.0","vcpus":4,"memoryAssignedBytes":8589934592,"uptimeSeconds":120}
	]}`}
	api := windowsHandlerAPI(t, runner)

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/vms"))
	if body["success"] != true {
		t.Fatalf("success = %v (%v)", body["success"], body["error"])
	}
	if !strings.Contains(body["hypervisor"].(string), "Hyper-V") {
		t.Errorf("hypervisor = %v", body["hypervisor"])
	}
	vms, ok := body["vms"].([]any)
	if !ok || len(vms) != 1 {
		t.Fatalf("vms = %+v", body["vms"])
	}
	first := vms[0].(map[string]any)
	if first["name"] != "DC01" || first["status"] != "RUNNING" || first["ramGiB"] != float64(8) {
		t.Errorf("unexpected vm projection: %+v", first)
	}
}

func TestVMsWindowsHyperVError(t *testing.T) {
	api := windowsHandlerAPI(t, &windowsRunner{err: errors.New("winrm handshake failed")})

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/vms"))
	if body["success"] != false {
		t.Fatalf("expected an honest failure, got %+v", body)
	}
	if !strings.Contains(body["error"].(string), "winrm handshake failed") {
		t.Fatalf("error = %v", body["error"])
	}
}
