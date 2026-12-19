package snmp

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/gosnmp/gosnmp"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/snmpclient"
)

type fakeClient struct {
	getFn  func(oids []string) ([]snmpclient.PDU, error)
	closed bool
}

func (f *fakeClient) Get(oids []string) ([]snmpclient.PDU, error) { return f.getFn(oids) }
func (f *fakeClient) Walk(string) ([]snmpclient.PDU, error)       { return nil, nil }
func (f *fakeClient) Close() error                                { f.closed = true; return nil }

func testPlugin(client *fakeClient, openErr error) *Plugin {
	p := New()
	p.secretLookup = func(_ context.Context, name string) (string, error) {
		if name == "switch_community" {
			return "super-secret-community", nil
		}
		return "", fmt.Errorf("vault variable %q not found", name)
	}
	p.openSession = func(_ context.Context, _ snmpclient.Config) (snmpclient.Client, error) {
		if openErr != nil {
			return nil, openErr
		}
		return client, nil
	}
	return p
}

func snmpFacts(activeConnection string, overrides map[string]string) plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:           "switch-1",
		OSFamily:         "router_switch",
		HostRoute:        "192.168.1.2",
		ActiveConnection: activeConnection,
		Overrides:        overrides,
	}
}

func TestMeta(t *testing.T) {
	meta := New().Meta()
	if meta.ID != PluginID || meta.Kind != plugin.KindConnection || meta.Name != "snmp" {
		t.Errorf("meta = %+v", meta)
	}
}

func TestCompatible(t *testing.T) {
	p := New()
	cases := []struct {
		name string
		h    plugin.HostFacts
		want bool
	}{
		{"explicit snmp", snmpFacts(PluginID, nil), true},
		{"router switch auto", snmpFacts("", nil), true},
		{"ssh pinned", snmpFacts("connection/ssh", nil), false},
		{"linux host", plugin.HostFacts{OSFamily: "linux", ActiveConnection: "connection/ssh"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := p.Compatible(tc.h); got != tc.want {
				t.Errorf("Compatible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRunnerRefusesShellCommands(t *testing.T) {
	runner, err := New().NewRunner(snmpFacts(PluginID, nil))
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	out, err := runner.RunCommand(context.Background(), "ip link show")
	if err == nil {
		t.Fatal("expected an error: SNMP devices have no shell")
	}
	if out != "" {
		t.Errorf("output = %q, want empty", out)
	}
	for _, want := range []string{"192.168.1.2", "no shell", "ip link show"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestProbeMissingCredentials(t *testing.T) {
	t.Setenv(snmpclient.EnvCommunity, "")
	det, err := New().Probe(context.Background(), nil, snmpFacts(PluginID, nil))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, snmpclient.OverrideCommunityVaultVar) {
		t.Errorf("detection = %+v", det)
	}
}

func TestProbeSuccess(t *testing.T) {
	client := &fakeClient{getFn: func([]string) ([]snmpclient.PDU, error) {
		return []snmpclient.PDU{{OID: "1.3.6.1.2.1.1.1.0", Type: gosnmp.OctetString, Value: []byte("Edge Switch 48")}}, nil
	}}
	det, err := testPlugin(client, nil).Probe(context.Background(), nil, snmpFacts(PluginID, map[string]string{
		snmpclient.OverrideCommunityVaultVar: "switch_community",
	}))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" || !strings.Contains(det.Details, "Edge Switch 48") {
		t.Errorf("detection = %+v", det)
	}
	if !client.closed {
		t.Error("probe must close the session")
	}
}

func TestProbeOpenError(t *testing.T) {
	det, err := testPlugin(nil, fmt.Errorf("dial udp 192.168.1.2:161: network unreachable")).
		Probe(context.Background(), nil, snmpFacts(PluginID, map[string]string{
			snmpclient.OverrideCommunityVaultVar: "switch_community",
		}))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNREACHABLE" || !strings.Contains(det.Error, "network unreachable") {
		t.Errorf("detection = %+v", det)
	}
}

func TestReadMasksSecrets(t *testing.T) {
	client := &fakeClient{getFn: func([]string) ([]snmpclient.PDU, error) {
		return []snmpclient.PDU{
			{OID: "1.3.6.1.2.1.1.1.0", Type: gosnmp.OctetString, Value: []byte("Edge Switch 48")},
			{OID: "1.3.6.1.2.1.1.3.0", Type: gosnmp.TimeTicks, Value: uint32(12345)},
			{OID: "1.3.6.1.2.1.1.5.0", Type: gosnmp.OctetString, Value: []byte("edge-sw-1")},
		}, nil
	}}
	payload, err := testPlugin(client, nil).Read(context.Background(), nil, snmpFacts(PluginID, map[string]string{
		snmpclient.OverrideCommunityVaultVar: "switch_community",
	}))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	conn, ok := payload.(map[string]any)["connection"].(map[string]any)
	if !ok {
		t.Fatalf("payload = %#v", payload)
	}
	if conn["sysName"] != "edge-sw-1" || conn["sysDescr"] != "Edge Switch 48" {
		t.Errorf("connection = %#v", conn)
	}
	if conn["uptime"] != uint64(123) {
		t.Errorf("uptime = %v, want 123 seconds", conn["uptime"])
	}
	masked, ok := conn["config"].(snmpclient.MaskedConfig)
	if !ok {
		t.Fatalf("config type = %T", conn["config"])
	}
	if strings.Contains(masked.Community, "super-secret-community") {
		t.Errorf("config leaks the community: %+v", masked)
	}
	if !strings.Contains(masked.Community, "switch_community") {
		t.Errorf("config mask = %q, want it to name the vault variable", masked.Community)
	}
	if !client.closed {
		t.Error("read must close the session")
	}
}

func TestReadConfigError(t *testing.T) {
	t.Setenv(snmpclient.EnvCommunity, "")
	_, err := New().Read(context.Background(), nil, snmpFacts(PluginID, nil))
	if err == nil || !strings.Contains(err.Error(), snmpclient.OverrideCommunityVaultVar) {
		t.Fatalf("error = %v", err)
	}
}
