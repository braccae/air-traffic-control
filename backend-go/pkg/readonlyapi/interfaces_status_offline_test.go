package readonlyapi

import (
	"net/http"
	"testing"
)

// TestInterfacesCarrierStatus pins the UP/NO-CARRIER branch: a link whose flags
// contain UP while operstate is DOWN is reported as up without carrier.
func TestInterfacesCarrierStatus(t *testing.T) {
	out := `[]
===LINK===
[{"ifname":"eth0","mtu":1500,"operstate":"UP","flags":["UP"]},` +
		`{"ifname":"eth1","mtu":1500,"operstate":"DOWN","flags":["UP"]},` +
		`{"ifname":"eth2","mtu":1500,"operstate":"DOWN","flags":[]}]`
	runner := &fakeRunner{fn: func(string) (string, error) { return out, nil }}
	api, _ := newHandlerAPI(t, runner)

	body := wantOK(t, doRequest(t, api, http.MethodGet, "/api/nodes/node-1/interfaces?refresh=true"))
	ifaces, _ := body["interfaces"].([]any)
	want := []string{"UP / CARRIER", "UP / NO-CARRIER", "DOWN"}
	if len(ifaces) != len(want) {
		t.Fatalf("interfaces = %v", ifaces)
	}
	for i, w := range want {
		if got := ifaces[i].(map[string]any)["status"]; got != w {
			t.Errorf("interface %d status = %v, want %s", i, got, w)
		}
	}
}
