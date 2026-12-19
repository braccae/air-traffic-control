package nodeapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFindNodeInSlice(t *testing.T) {
	if got := FindNodeInSlice(nil, "anything"); got != nil {
		t.Fatalf("empty slice = %+v, want nil", got)
	}

	first := NewObject()
	first.SetString("id", "node-first")
	second := NewObject()
	second.SetString("id", "node-second")
	second.SetString("name", "Second Host")
	second.SetString("shortName", "second")
	second.SetString("tailscaleHost", "second.example.ts.net")
	second.SetString("tailscaleIp", "100.64.0.2")
	second.SetString("ip", "192.168.1.2")
	nodes := []*Object{first, nil, second}

	if got := FindNodeInSlice(nodes, ""); got != first {
		t.Errorf("empty query = %+v, want the first node", got)
	}
	for _, query := range []string{"node-second", "Second Host", "second", "second.example.ts.net", "100.64.0.2", "192.168.1.2"} {
		if got := FindNodeInSlice(nodes, query); got != second {
			t.Errorf("query %q = %+v, want the second node", query, got)
		}
	}
	if got := FindNodeInSlice(nodes, "does-not-exist"); got != nil {
		t.Errorf("unknown query = %+v, want nil", got)
	}
}

func TestGroupNodesCriteriaAndDefaults(t *testing.T) {
	nodes := []NodeMetadata{
		{ID: "n1", Name: "alpha", Group: "Core", Datacenter: "dc1", NodeType: NodeTypeLinux, Status: "online", OSFamily: "linux", Tags: []string{"tag:web", " "}},
		{ID: "n2", Name: "beta", Status: "warning"},
		{ID: "n3", Name: "gamma", Status: "offline", OSFamily: "windows", Tags: []string{}},
	}

	byStatus := GroupNodes(nodes, "status")
	if len(byStatus) != 3 {
		t.Fatalf("status buckets = %d, want 3: %+v", len(byStatus), byStatus)
	}
	for _, grp := range byStatus {
		switch grp.Name {
		case "online":
			if grp.OnlineCount != 1 {
				t.Errorf("online count = %d", grp.OnlineCount)
			}
		case "warning":
			if grp.DegradedCount != 1 {
				t.Errorf("warning degraded count = %d", grp.DegradedCount)
			}
		case "offline":
			if grp.OfflineCount != 1 {
				t.Errorf("offline count = %d", grp.OfflineCount)
			}
		default:
			t.Errorf("unexpected status bucket %q", grp.Name)
		}
	}

	byOS := GroupNodes(nodes, "os_family")
	if len(byOS) != 2 || byOS[0].Name != "linux" || byOS[1].Name != "windows" {
		t.Errorf("os family buckets = %+v, want linux and windows", byOS)
	}

	byTag := GroupNodes(nodes, "tags")
	names := map[string]bool{}
	for _, grp := range byTag {
		names[grp.Name] = true
	}
	if !names["tag:web"] || !names["untagged"] {
		t.Errorf("tag buckets = %v, want tag:web and untagged", names)
	}

	byType := GroupNodes(nodes, "type")
	if len(byType) != 1 || byType[0].Name != string(NodeTypeLinux) {
		t.Errorf("node type buckets = %+v, want a single linux bucket", byType)
	}

	// Unknown criteria and empty fields fall back to the defaults.
	unknown := GroupNodes(nodes, "not-a-criterion")
	if len(unknown) != 2 { // Core and Ungrouped
		t.Errorf("unknown criterion buckets = %+v", unknown)
	}
	emptyDC := GroupNodes([]NodeMetadata{{ID: "n4"}}, "")
	if len(emptyDC) != 1 || emptyDC[0].Name != "Ungrouped" {
		t.Errorf("default grouping = %+v", emptyDC)
	}
	if dc := GroupNodes([]NodeMetadata{{ID: "n5"}}, "dc"); len(dc) != 1 || dc[0].Name != "default" {
		t.Errorf("datacenter default = %+v", dc)
	}
	if st := GroupNodes([]NodeMetadata{{ID: "n6"}}, "health"); len(st) != 1 || st[0].Name != "offline" {
		t.Errorf("status default = %+v", st)
	}
	if len(GroupNodes(nil, "group")) != 0 {
		t.Error("nil nodes should produce no groups")
	}
}

func TestBuildConnectNetworkCommandValidation(t *testing.T) {
	vlanID := 5000
	cases := []struct {
		name string
		in   ConnectNetworkInput
	}{
		{"invalid interface name", ConnectNetworkInput{Type: "dhcp", Name: "bad name!"}},
		{"invalid wireguard cidr", ConnectNetworkInput{Type: "wireguard", Name: "wg0", Cidr: "not-a-cidr"}},
		{"invalid wireguard gateway", ConnectNetworkInput{Type: "wireguard", Name: "wg0", Gateway: "not-a-cidr"}},
		{"invalid bridge parent", ConnectNetworkInput{Type: "bridge", Name: "br0", Parent: "bad name!"}},
		{"invalid bridge cidr", ConnectNetworkInput{Type: "bridge", Name: "br0", Cidr: "not-a-cidr"}},
		{"vlan without parent", ConnectNetworkInput{Type: "vlan", Name: "vlan10"}},
		{"vlan invalid parent", ConnectNetworkInput{Type: "vlan", Name: "vlan10", Parent: "bad name!"}},
		{"vlan out of range", ConnectNetworkInput{Type: "vlan", Name: "vlan10", Parent: "eth0", VlanID: &vlanID}},
		{"vlan invalid cidr", ConnectNetworkInput{Type: "vlan", Name: "vlan10", Parent: "eth0", Cidr: "nope"}},
		{"static without cidr", ConnectNetworkInput{Type: "static", Name: "eth0"}},
		{"static invalid cidr", ConnectNetworkInput{Type: "static", Name: "eth0", Cidr: "nope"}},
		{"static invalid gateway", ConnectNetworkInput{Type: "static", Name: "eth0", Cidr: "10.0.0.2/24", Gateway: "nope"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildConnectNetworkCommand(tc.in); err == nil {
				t.Fatalf("expected an error for %+v", tc.in)
			}
		})
	}

	cmd, err := BuildConnectNetworkCommand(ConnectNetworkInput{
		Type: "static", Name: "eth0", Cidr: "10.0.0.2/24",
		DNS: []string{"1.1.1.1", "not-an-ip", " "},
	})
	if err != nil {
		t.Fatalf("static with DNS: %v", err)
	}
	if !strings.Contains(cmd, "resolvectl dns eth0 1.1.1.1") {
		t.Errorf("DNS command missing from %q", cmd)
	}

	// A vlan without an explicit id defaults to 10.
	cmd, err = BuildConnectNetworkCommand(ConnectNetworkInput{Type: "vlan", Name: "vlan10", Parent: "eth0"})
	if err != nil {
		t.Fatalf("vlan default id: %v", err)
	}
	if !strings.Contains(cmd, "type vlan id 10") {
		t.Errorf("vlan command = %q, want default id 10", cmd)
	}
}

func TestObjectUnmarshalJSON(t *testing.T) {
	var obj Object
	if err := json.Unmarshal([]byte(`{"a":1,"b":"two"}`), &obj); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	if a, _ := obj.GetString("a"); a != "" {
		t.Errorf("a = %q, want empty for a number", a)
	}
	if b, _ := obj.GetString("b"); b != "two" {
		t.Errorf("b = %q", b)
	}
	if err := json.Unmarshal([]byte(`[1]`), &obj); err == nil {
		t.Error("expected an error when unmarshalling a non-object")
	}
}

func TestBuiltinNodeTypeSpecsAndNewSSHRunner(t *testing.T) {
	specs := BuiltinNodeTypeSpecs()
	if len(specs) == 0 {
		t.Fatal("expected built-in node type specs")
	}
	for i := 1; i < len(specs); i++ {
		if specs[i-1].Order > specs[i].Order {
			t.Errorf("specs are not sorted by order at %d: %+v", i, specs)
		}
	}
	if runner := NewSSHRunner(nil); runner == nil {
		t.Fatal("NewSSHRunner returned nil")
	}
}

func TestValidateVaultSecretRef(t *testing.T) {
	if err := validateVaultSecretRef(""); err != nil {
		t.Errorf("empty ref = %v", err)
	}
	if err := validateVaultSecretRef("anything"); err != nil {
		t.Errorf("with no resolver installed = %v", err)
	}
}
