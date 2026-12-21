package ipamapi

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDecodeNeighborsEnvelopeDecodesBothLists(t *testing.T) {
	raw := json.RawMessage(`{
		"neighbors":[{"ip":"192.168.1.50","mac":"aa:bb:cc:dd:ee:01","state":"reachable"}],
		"lldp":[{"localPort":"eth0","systemName":"switch-1","chassisId":"aa:bb:cc:dd:ee:99","portId":"Gi0/12","mgmtIps":["192.168.1.90","10.0.0.9"]}]
	}`)

	neighbors, lldp := decodeNeighbors("node-a", raw)
	if len(neighbors) != 1 || neighbors[0].IP != "192.168.1.50" || neighbors[0].NodeID != "node-a" {
		t.Fatalf("neighbors = %+v", neighbors)
	}
	if len(lldp) != 1 {
		t.Fatalf("lldp = %+v, want one row", lldp)
	}
	got := lldp[0]
	want := []string{"192.168.1.90", "10.0.0.9"}
	if got.NodeID != "node-a" || got.LocalPort != "eth0" || got.SystemName != "switch-1" ||
		got.ChassisID != "aa:bb:cc:dd:ee:99" || got.PortID != "Gi0/12" || !reflect.DeepEqual(got.MgmtIPs, want) {
		t.Fatalf("lldp row = %+v", got)
	}
}

func TestDecodeNeighborsDropsMalformedLLDPElement(t *testing.T) {
	raw := json.RawMessage(`{
		"neighbors":[],
		"lldp":[{"mgmtIps":"not-a-list"},{"chassisId":"aa:bb:cc:dd:ee:99","mgmtIps":["10.0.0.9"]}]
	}`)

	_, lldp := decodeNeighbors("node-a", raw)
	if len(lldp) != 1 || lldp[0].ChassisID != "aa:bb:cc:dd:ee:99" {
		t.Fatalf("lldp = %+v, want only the valid sibling", lldp)
	}
}

func TestDecodeNeighborsBareArrayHasNoLLDP(t *testing.T) {
	raw := json.RawMessage(`[{"ip":"192.168.1.50","mac":"aa:bb:cc:dd:ee:01"}]`)

	neighbors, lldp := decodeNeighbors("node-a", raw)
	if len(neighbors) != 1 || neighbors[0].NodeID != "node-a" {
		t.Fatalf("neighbors = %+v", neighbors)
	}
	if len(lldp) != 0 {
		t.Fatalf("lldp = %+v, want none for a bare array", lldp)
	}
}

func TestDecodeNeighborsMissingLLDPKey(t *testing.T) {
	raw := json.RawMessage(`{"neighbors":[{"ip":"192.168.1.50","mac":"aa:bb:cc:dd:ee:01"}]}`)

	_, lldp := decodeNeighbors("node-a", raw)
	if len(lldp) != 0 {
		t.Fatalf("lldp = %+v, want none when the key is missing", lldp)
	}
}
