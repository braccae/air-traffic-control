package snmp

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/snmpclient"
)

func lookup(values map[string]string) snmpclient.SecretLookup {
	return func(_ context.Context, name string) (string, error) {
		if v, ok := values[name]; ok {
			return v, nil
		}
		return "", fmt.Errorf("vault variable %q not found", name)
	}
}

func snmpFacts(overrides map[string]string) plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:           "switch-1",
		OSFamily:         "router_switch",
		HostRoute:        "192.168.1.2",
		ActiveConnection: "connection/snmp",
		Overrides:        overrides,
	}
}

func testPlugin(client *fakeClient, openErr error) *Plugin {
	p := New()
	p.secretLookup = lookup(map[string]string{"switch_community": "public"})
	p.openSession = func(_ context.Context, _ snmpclient.Config) (snmpclient.Client, error) {
		if openErr != nil {
			return nil, openErr
		}
		return client, nil
	}
	return p
}

// panicRunner proves that SNMP reads never fall back to shell execution.
type panicRunner struct{}

func (panicRunner) RunCommand(context.Context, string) (string, error) {
	panic("SNMP plugin must not execute shell commands")
}

func TestMeta(t *testing.T) {
	meta := New().Meta()
	if meta.ID != "network/snmp" || meta.Kind != plugin.KindNetwork || meta.Name != "snmp" {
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
		{"router switch", plugin.HostFacts{OSFamily: "router_switch"}, true},
		{"explicit snmp connection on linux", plugin.HostFacts{OSFamily: "linux", ActiveConnection: "connection/snmp"}, true},
		// SNMP polling is independent of how the node is otherwise managed:
		// a VyOS router reached over SSH can still be polled over SNMP.
		{"ssh managed router", plugin.HostFacts{OSFamily: "router_switch", ActiveConnection: "connection/ssh"}, true},
		{"plain linux host", plugin.HostFacts{OSFamily: "linux", ActiveConnection: "connection/ssh"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := p.Compatible(tc.h); got != tc.want {
				t.Errorf("Compatible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCollectionScheduleUsesNetworkTTL(t *testing.T) {
	sched := New().CollectionSchedule()
	if sched.TTL != 30*time.Second || sched.Interval != 30*time.Second {
		t.Errorf("schedule = %+v, want the 30s network TTL tier", sched)
	}
}

func TestProbeMissingCredentials(t *testing.T) {
	t.Setenv(snmpclient.EnvCommunity, "")
	p := New()
	det, err := p.Probe(context.Background(), nil, snmpFacts(nil))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNAVAILABLE" || !strings.Contains(det.Error, snmpclient.OverrideCommunityVaultVar) {
		t.Errorf("detection = %+v", det)
	}
}

func TestProbeSuccess(t *testing.T) {
	t.Setenv(snmpclient.EnvCommunity, "public")
	client := &fakeClient{getFn: func([]string) ([]snmpclient.PDU, error) {
		return pdus(
			pdu(OIDSysDescr, gosnmp.OctetString, []byte("Edge Switch 48")),
			pdu(OIDSysName, gosnmp.OctetString, []byte("edge-sw-1")),
			pdu(OIDSysUpTime, gosnmp.TimeTicks, uint32(100)),
		), nil
	}}
	det, err := testPlugin(client, nil).Probe(context.Background(), nil, snmpFacts(nil))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" {
		t.Errorf("detection = %+v", det)
	}
	if !strings.Contains(det.Details, "edge-sw-1") || !strings.Contains(det.Details, "Edge Switch 48") {
		t.Errorf("details = %q", det.Details)
	}
	if !client.closed {
		t.Error("probe must close the SNMP session")
	}
}

func TestProbeOpenError(t *testing.T) {
	t.Setenv(snmpclient.EnvCommunity, "public")
	det, err := testPlugin(nil, fmt.Errorf("dial udp 192.168.1.2:161: no route to host")).
		Probe(context.Background(), nil, snmpFacts(nil))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNREACHABLE" || !strings.Contains(det.Error, "no route to host") {
		t.Errorf("detection = %+v", det)
	}
}

func TestProbeGetError(t *testing.T) {
	t.Setenv(snmpclient.EnvCommunity, "public")
	client := &fakeClient{getFn: func([]string) ([]snmpclient.PDU, error) {
		return nil, fmt.Errorf("request timeout")
	}}
	det, err := testPlugin(client, nil).Probe(context.Background(), nil, snmpFacts(nil))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "UNREACHABLE" || !strings.Contains(det.Error, "192.168.1.2:161") {
		t.Errorf("detection = %+v", det)
	}
	if !client.closed {
		t.Error("probe must close the SNMP session")
	}
}

func TestReadSuccessDoesNotUseShell(t *testing.T) {
	t.Setenv(snmpclient.EnvCommunity, "public")
	client := fixtureDevice()
	payload, err := testPlugin(client, nil).Read(context.Background(), panicRunner{}, snmpFacts(nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	result, ok := payload.(*ReadResult)
	if !ok {
		t.Fatalf("payload type = %T", payload)
	}
	if result.Device.SysName != "edge-sw-1" || len(result.Interfaces) != 3 {
		t.Errorf("result = %+v", result)
	}
	if !client.closed {
		t.Error("read must close the SNMP session")
	}
}

func TestReadConfigError(t *testing.T) {
	t.Setenv(snmpclient.EnvCommunity, "")
	_, err := New().Read(context.Background(), nil, snmpFacts(nil))
	if err == nil || !strings.Contains(err.Error(), snmpclient.OverrideCommunityVaultVar) {
		t.Fatalf("error = %v, want a missing-community error", err)
	}
}

func TestReadOpenError(t *testing.T) {
	t.Setenv(snmpclient.EnvCommunity, "public")
	_, err := testPlugin(nil, fmt.Errorf("network unreachable")).Read(context.Background(), nil, snmpFacts(nil))
	if err == nil || !strings.Contains(err.Error(), "network unreachable") {
		t.Fatalf("error = %v", err)
	}
}
