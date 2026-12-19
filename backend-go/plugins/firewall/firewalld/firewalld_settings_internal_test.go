package firewalld

import (
	"reflect"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestRequirements(t *testing.T) {
	req := New().Requirements()

	for _, manager := range []string{"dnf", "apt"} {
		want := []string{"firewalld", "python3-firewall"}
		if got := req.HostPackages[manager]; !reflect.DeepEqual(got, want) {
			t.Errorf("HostPackages[%q] = %v, want %v", manager, got, want)
		}
	}
	if want := []string{"ansible.posix"}; !reflect.DeepEqual(req.ControllerCollections, want) {
		t.Errorf("ControllerCollections = %v, want %v", req.ControllerCollections, want)
	}
}

func TestDefaultFirewallSettings(t *testing.T) {
	old := plugin.GlobalSettingsStore()
	t.Cleanup(func() { plugin.SetGlobalSettingsStore(old) })
	plugin.SetGlobalSettingsStore(nil)

	if got := defaultFirewallZone(); got != "public" {
		t.Errorf("defaultFirewallZone() without a store = %q, want public", got)
	}
	if got := defaultFirewallProto(); got != "tcp" {
		t.Errorf("defaultFirewallProto() without a store = %q, want tcp", got)
	}
}
