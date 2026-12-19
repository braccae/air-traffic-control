package readonlyapi

import (
	"net/http"
	"testing"
)

// TestVMsKVMDetection pins the three KVM module labels chosen from the lsmod
// section of the VM probe.
func TestVMsKVMDetection(t *testing.T) {
	runner := &fakeRunner{fn: func(string) (string, error) {
		return "===VIRSH_LIST===\n===SERVICES===\n===KVM===\nkvm_intel 123 0", nil
	}}
	api, _ := newHandlerAPI(t, runner)

	if body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/vms")); body["kvmModule"] != "kvm_intel (VT-x)" {
		t.Errorf("intel kvmModule = %v", body["kvmModule"])
	}

	runner.fn = func(string) (string, error) { return "===VIRSH_LIST===\n===SERVICES===\n===KVM===\nkvm 123 0", nil }
	if body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/vms?refresh=true")); body["kvmModule"] != "kvm" {
		t.Errorf("generic kvmModule = %v", body["kvmModule"])
	}
}
