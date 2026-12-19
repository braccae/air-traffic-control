package snmp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gosnmp/gosnmp"

	"air-traffic-control/backend/pkg/snmpclient"
)

// fakeClient is an offline SNMP transport: scripted PDU responses and errors,
// no socket and no device.
type fakeClient struct {
	getFn   func(oids []string) ([]snmpclient.PDU, error)
	walks   map[string][]snmpclient.PDU
	walkErr map[string]error
	closed  bool
}

func (f *fakeClient) Get(oids []string) ([]snmpclient.PDU, error) {
	if f.getFn != nil {
		return f.getFn(oids)
	}
	return nil, nil
}

func (f *fakeClient) Walk(root string) ([]snmpclient.PDU, error) {
	if f.walkErr != nil {
		if err, ok := f.walkErr[root]; ok {
			return nil, err
		}
	}
	return f.walks[root], nil
}

func (f *fakeClient) Close() error {
	f.closed = true
	return nil
}

func pdu(oid string, typ gosnmp.Asn1BER, value any) snmpclient.PDU {
	return snmpclient.PDU{OID: oid, Type: typ, Value: value}
}

func pdus(entries ...snmpclient.PDU) []snmpclient.PDU { return entries }

// fixtureDevice builds a small switch: two ethernet ports, one LLDP neighbour,
// three VLANs, one ARP entry and one MAC entry.
func fixtureDevice() *fakeClient {
	mac := func(last byte) []byte { return []byte{0x00, 0x11, 0x22, 0x33, 0x44, last} }
	return &fakeClient{
		getFn: func(oids []string) ([]snmpclient.PDU, error) {
			return pdus(
				pdu(OIDSysDescr, gosnmp.OctetString, []byte("Edge Switch 48")),
				pdu(OIDSysObjectID, gosnmp.ObjectIdentifier, "1.3.6.1.4.1.9999.1"),
				pdu(OIDSysUpTime, gosnmp.TimeTicks, uint32(123456789)),
				pdu(OIDSysContact, gosnmp.OctetString, []byte("ops@example.net")),
				pdu(OIDSysName, gosnmp.OctetString, []byte("edge-sw-1")),
				pdu(OIDSysLocation, gosnmp.OctetString, []byte("rack 4")),
			), nil
		},
		walks: map[string][]snmpclient.PDU{
			OIDIfDescr: pdus(
				pdu(OIDIfDescr+".1", gosnmp.OctetString, []byte("1/1/1")),
				pdu(OIDIfDescr+".2", gosnmp.OctetString, []byte("1/1/2")),
				pdu(OIDIfDescr+".3", gosnmp.OctetString, []byte("management")),
			),
			OIDIfName: pdus(
				pdu(OIDIfName+".1", gosnmp.OctetString, []byte("eth1")),
				pdu(OIDIfName+".2", gosnmp.OctetString, []byte("eth2")),
				pdu(OIDIfName+".3", gosnmp.OctetString, []byte("mgmt0")),
			),
			OIDIfAlias:       pdus(pdu(OIDIfAlias+".1", gosnmp.OctetString, []byte("uplink"))),
			OIDIfType:        pdus(pdu(OIDIfType+".1", gosnmp.Integer, 6), pdu(OIDIfType+".2", gosnmp.Integer, 6)),
			OIDIfMtu:         pdus(pdu(OIDIfMtu+".1", gosnmp.Integer, 1500)),
			OIDIfSpeed:       pdus(pdu(OIDIfSpeed+".1", gosnmp.Gauge32, uint32(1000000000))),
			OIDIfHighSpeed:   pdus(pdu(OIDIfHighSpeed+".1", gosnmp.Gauge32, uint32(1000))),
			OIDIfPhysAddress: pdus(pdu(OIDIfPhysAddress+".1", gosnmp.OctetString, mac(0x01))),
			OIDIfAdminStatus: pdus(pdu(OIDIfAdminStatus+".1", gosnmp.Integer, 1)),
			OIDIfOperStatus:  pdus(pdu(OIDIfOperStatus+".1", gosnmp.Integer, 1), pdu(OIDIfOperStatus+".2", gosnmp.Integer, 2)),
			OIDIfInOctets:    pdus(pdu(OIDIfInOctets+".1", gosnmp.Counter32, uint32(1000))),
			OIDIfOutOctets:   pdus(pdu(OIDIfOutOctets+".1", gosnmp.Counter32, uint32(2000))),
			OIDIfHCInOctets:  pdus(pdu(OIDIfHCInOctets+".1", gosnmp.Counter64, uint64(5000))),
			OIDIfHCOutOctet:  pdus(pdu(OIDIfHCOutOctet+".1", gosnmp.Counter64, uint64(6000))),
			OIDIfInErrors:    pdus(pdu(OIDIfInErrors+".1", gosnmp.Counter32, uint32(3))),
			OIDIfOutErrors:   pdus(pdu(OIDIfOutErrors+".1", gosnmp.Counter32, uint32(4))),
			OIDIfInDiscards:  pdus(pdu(OIDIfInDiscards+".1", gosnmp.Counter32, uint32(5))),

			OIDDot1dBasePortIfIndex: pdus(pdu(OIDDot1dBasePortIfIndex+".1", gosnmp.Integer, 1)),
			OIDDot1qPvid:            pdus(pdu(OIDDot1qPvid+".1", gosnmp.Gauge32, uint32(10))),

			OIDLLDPRemChassisID:     pdus(pdu(OIDLLDPRemChassisID+".0.1.1", gosnmp.OctetString, mac(0x99))),
			OIDLLDPRemPortID:        pdus(pdu(OIDLLDPRemPortID+".0.1.1", gosnmp.OctetString, []byte("Gi0/7"))),
			OIDLLDPRemSysName:       pdus(pdu(OIDLLDPRemSysName+".0.1.1", gosnmp.OctetString, []byte("core-sw"))),
			OIDLLDPRemSysCapEnabled: pdus(pdu(OIDLLDPRemSysCapEnabled+".0.1.1", gosnmp.OctetString, []byte{0x28})),
			OIDLLDPRemManAddrIfID:   pdus(pdu(OIDLLDPRemManAddrIfID+".0.1.1.1.192.168.1.1", gosnmp.Integer, 1)),

			OIDDot1qVlanStaticName: pdus(
				pdu(OIDDot1qVlanStaticName+".10", gosnmp.OctetString, []byte("office")),
				pdu(OIDDot1qVlanStaticName+".20", gosnmp.OctetString, []byte("mgmt")),
			),
			OIDVTPVlanName: pdus(pdu(OIDVTPVlanName+".30", gosnmp.OctetString, []byte("voice"))),

			OIDIpNetToMediaNetAddress:  pdus(pdu(OIDIpNetToMediaNetAddress+".1.10.0.0.7", gosnmp.IPAddress, []byte{10, 0, 0, 7})),
			OIDIpNetToMediaPhysAddress: pdus(pdu(OIDIpNetToMediaPhysAddress+".1.10.0.0.7", gosnmp.OctetString, mac(0x07))),
			OIDIpNetToMediaType:        pdus(pdu(OIDIpNetToMediaType+".1.10.0.0.7", gosnmp.Integer, 3)),

			OIDDot1dTpFdbPort:   pdus(pdu(OIDDot1dTpFdbPort+".0.17.34.51.68.85", gosnmp.Integer, 1)),
			OIDDot1dTpFdbStatus: pdus(pdu(OIDDot1dTpFdbStatus+".0.17.34.51.68.85", gosnmp.Integer, 3)),
		},
		walkErr: map[string]error{
			OIDLLDPRemSysDesc: fmt.Errorf("request timeout"),
		},
	}
}

func testConfig() snmpclient.Config {
	return snmpclient.Config{
		Host:    "192.168.1.2",
		Port:    161,
		Version: snmpclient.Version2c,
		Timeout: snmpclient.DefaultTimeout,
	}
}

func TestCollectFullSnapshot(t *testing.T) {
	result, err := Collect(fixtureDevice(), testConfig())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	// Identity.
	if result.Device.SysName != "edge-sw-1" || result.Device.SysDescr != "Edge Switch 48" {
		t.Errorf("device identity = %+v", result.Device)
	}
	if result.Device.UptimeSeconds != 1234567 || result.Device.Uptime != "14d 6h 56m" {
		t.Errorf("uptime = %d %q", result.Device.UptimeSeconds, result.Device.Uptime)
	}
	if result.Device.Host != "192.168.1.2" || result.Device.Port != 161 || result.Device.Version != "2c" {
		t.Errorf("device target = %+v", result.Device)
	}
	if !result.ReadOnly {
		t.Error("v1 must be read-only")
	}

	// Interfaces joined by ifIndex.
	if len(result.Interfaces) != 3 {
		t.Fatalf("interfaces = %d, want 3", len(result.Interfaces))
	}
	eth1 := result.Interfaces[0]
	if eth1.Index != 1 || eth1.Name != "eth1" || eth1.Descr != "1/1/1" || eth1.Alias != "uplink" {
		t.Errorf("eth1 = %+v", eth1)
	}
	if eth1.TypeName != "ethernetCsmacd" || eth1.OperState != "up" || eth1.AdminState != "up" {
		t.Errorf("eth1 state = %+v", eth1)
	}
	if eth1.SpeedBps != 1_000_000_000 || eth1.Speed != "1 Gbps" {
		t.Errorf("eth1 speed = %d %q", eth1.SpeedBps, eth1.Speed)
	}
	if eth1.MAC != "00:11:22:33:44:01" || eth1.MTU != 1500 || eth1.PVID != 10 {
		t.Errorf("eth1 hardware = %+v", eth1)
	}
	if eth1.InOctets != 5000 || eth1.OutOctets != 6000 {
		t.Errorf("eth1 counters = %d/%d, want the HC counters", eth1.InOctets, eth1.OutOctets)
	}
	if eth1.InErrors != 3 || eth1.OutErrors != 4 || eth1.InDiscards != 5 {
		t.Errorf("eth1 error counters = %+v", eth1)
	}
	if result.Interfaces[1].OperState != "down" {
		t.Errorf("eth2 oper = %q, want down", result.Interfaces[1].OperState)
	}

	// LLDP neighbour.
	if len(result.Neighbours) != 1 {
		t.Fatalf("neighbours = %d, want 1", len(result.Neighbours))
	}
	n := result.Neighbours[0]
	if n.LocalPort != "eth1" || n.SysName != "core-sw" || n.PortID != "Gi0/7" || n.ChassisID != "00:11:22:33:44:99" {
		t.Errorf("neighbour = %+v", n)
	}
	if n.ManagementAddress != "192.168.1.1" {
		t.Errorf("neighbour management address = %q", n.ManagementAddress)
	}
	if strings.Join(n.Capabilities, ",") != "bridge,router" {
		t.Errorf("capabilities = %v", n.Capabilities)
	}

	// VLANs from both sources.
	if len(result.VLANs) != 3 {
		t.Fatalf("vlans = %+v", result.VLANs)
	}
	if result.VLANs[0].ID != 10 || result.VLANs[0].Name != "office" || result.VLANs[0].Source != "q-bridge" {
		t.Errorf("vlan 10 = %+v", result.VLANs[0])
	}
	if result.VLANs[2].ID != 30 || result.VLANs[2].Source != "cisco-vtp" {
		t.Errorf("vlan 30 = %+v", result.VLANs[2])
	}

	// ARP and MAC joins.
	if len(result.ARP) != 1 || result.ARP[0].IP != "10.0.0.7" || result.ARP[0].IfName != "eth1" || result.ARP[0].Type != "dynamic" {
		t.Errorf("arp = %+v", result.ARP)
	}
	if len(result.MAC) != 1 {
		t.Fatalf("mac = %+v", result.MAC)
	}
	if result.MAC[0].MAC != "00:11:22:33:44:55" || result.MAC[0].IfName != "eth1" || result.MAC[0].Status != "learned" {
		t.Errorf("mac = %+v", result.MAC[0])
	}

	// Fail-soft warning for the table the device did not answer.
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "lldpRemSysDesc") || !strings.Contains(result.Warnings[0], "request timeout") {
		t.Errorf("warnings = %v", result.Warnings)
	}
	if result.Counts.Interfaces != 3 || result.Counts.Warnings != 1 {
		t.Errorf("counts = %+v", result.Counts)
	}
	if result.CollectedAt == "" {
		t.Error("collectedAt must be set")
	}
}

func TestCollectFailsLoudWhenSystemGroupUnavailable(t *testing.T) {
	client := &fakeClient{getFn: func([]string) ([]snmpclient.PDU, error) {
		return nil, fmt.Errorf("request timeout")
	}}
	_, err := Collect(client, testConfig())
	if err == nil || !strings.Contains(err.Error(), "request timeout") {
		t.Fatalf("error = %v, want the real transport error", err)
	}
}

func TestCollectFailsLoudWhenInterfaceTableUnavailable(t *testing.T) {
	client := fixtureDevice()
	client.walkErr[OIDIfDescr] = fmt.Errorf("no such object")
	_, err := Collect(client, testConfig())
	if err == nil || !strings.Contains(err.Error(), "ifDescr") {
		t.Fatalf("error = %v, want an ifDescr failure", err)
	}
}

func TestCollectNilClient(t *testing.T) {
	if _, err := Collect(nil, testConfig()); err == nil {
		t.Fatal("expected an error for a nil client")
	}
}

func TestCollectEmptyDevice(t *testing.T) {
	client := &fakeClient{
		getFn: func([]string) ([]snmpclient.PDU, error) {
			return pdus(pdu(OIDSysDescr, gosnmp.OctetString, []byte("printer"))), nil
		},
		walks: map[string][]snmpclient.PDU{},
	}
	result, err := Collect(client, testConfig())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(result.Interfaces) != 0 || len(result.Neighbours) != 0 || len(result.VLANs) != 0 {
		t.Errorf("expected empty tables, got %+v", result)
	}
	if result.Warnings == nil {
		t.Error("warnings must serialize as [] rather than null")
	}
	if result.Device.SysName != "" {
		t.Errorf("sysName = %q, want empty (not fabricated)", result.Device.SysName)
	}
}

func TestFormatUptime(t *testing.T) {
	cases := map[uint64]string{
		0:         "0s",
		45:        "45s",
		125:       "2m 5s",
		3661:      "1h 1m",
		1234567:   "14d 6h 56m",
		86400 * 2: "2d 0h 0m",
	}
	for seconds, want := range cases {
		if got := FormatUptime(seconds); got != want {
			t.Errorf("FormatUptime(%d) = %q, want %q", seconds, got, want)
		}
	}
}

func TestFormatSpeed(t *testing.T) {
	cases := map[uint64]string{
		0:             "",
		10_000_000:    "10 Mbps",
		1_000_000_000: "1 Gbps",
		2_500_000_000: "2.5 Gbps",
		100_000:       "100 Kbps",
	}
	for bps, want := range cases {
		if got := FormatSpeed(bps); got != want {
			t.Errorf("FormatSpeed(%d) = %q, want %q", bps, got, want)
		}
	}
}

func TestIfTypeNameFallback(t *testing.T) {
	if got := ifTypeName(6); got != "ethernetCsmacd" {
		t.Errorf("ifTypeName(6) = %q", got)
	}
	if got := ifTypeName(12345); got != "ifType-12345" {
		t.Errorf("ifTypeName(12345) = %q", got)
	}
}

func TestStatusNames(t *testing.T) {
	if got := operStatusName(7); got != "lowerLayerDown" {
		t.Errorf("operStatusName(7) = %q", got)
	}
	if got := operStatusName(99); got != "oper-99" {
		t.Errorf("operStatusName(99) = %q", got)
	}
	if got := adminStatusName(3); got != "testing" {
		t.Errorf("adminStatusName(3) = %q", got)
	}
	if got := arpTypeName(4); got != "static" {
		t.Errorf("arpTypeName(4) = %q", got)
	}
	if got := fdbStatusName(3); got != "learned" {
		t.Errorf("fdbStatusName(3) = %q", got)
	}
}

func TestDecodeCapabilities(t *testing.T) {
	if got := decodeCapabilities([]byte{0x28}); strings.Join(got, ",") != "bridge,router" {
		t.Errorf("capabilities = %v", got)
	}
	if got := decodeCapabilities([]byte{0x80}); strings.Join(got, ",") != "other" {
		t.Errorf("capabilities = %v", got)
	}
	if got := decodeCapabilities(42); len(got) != 0 {
		t.Errorf("capabilities = %v, want none for a non-bytes value", got)
	}
}
