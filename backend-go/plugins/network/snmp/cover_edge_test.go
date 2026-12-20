package snmp

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/gosnmp/gosnmp"

	"air-traffic-control/backend/pkg/snmpclient"
)

// walkClient builds an offline client that only answers table walks.
func walkClient(walks map[string][]snmpclient.PDU) *fakeClient {
	return &fakeClient{walks: walks}
}

func TestCapEntriesTruncationWarns(t *testing.T) {
	c := &collector{}
	items := make([]int, maxTableEntries+1)
	got := capEntries(c, "interface table", items)
	if len(got) != maxTableEntries {
		t.Errorf("capped length = %d, want %d", len(got), maxTableEntries)
	}
	if len(c.warnings) != 1 {
		t.Fatalf("warnings = %v, want one truncation warning", c.warnings)
	}
	want := "interface table truncated: 4097 entries exceeds the 4096 entry cap"
	if c.warnings[0] != want {
		t.Errorf("warning = %q, want %q", c.warnings[0], want)
	}
	// A table under the cap passes through untouched and does not warn again.
	if small := capEntries(c, "small table", []int{1, 2}); len(small) != 2 {
		t.Errorf("small table = %v", small)
	}
	if len(c.warnings) != 1 {
		t.Errorf("warnings = %v, want no extra warning", c.warnings)
	}
}

func TestCollectTruncatesOversizedInterfaceTable(t *testing.T) {
	descr := make([]snmpclient.PDU, 0, maxTableEntries+1)
	for i := 1; i <= maxTableEntries+1; i++ {
		descr = append(descr, pdu(fmt.Sprintf("%s.%d", OIDIfDescr, i), gosnmp.OctetString, []byte(fmt.Sprintf("eth%d", i))))
	}
	client := &fakeClient{
		getFn: func([]string) ([]snmpclient.PDU, error) {
			return pdus(pdu(OIDSysDescr, gosnmp.OctetString, []byte("big switch"))), nil
		},
		walks: map[string][]snmpclient.PDU{OIDIfDescr: descr},
	}
	result, err := Collect(client, testConfig())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(result.Interfaces) != maxTableEntries {
		t.Errorf("interfaces = %d, want the %d entry cap", len(result.Interfaces), maxTableEntries)
	}
	want := "interface table truncated: 4097 entries exceeds the 4096 entry cap"
	found := false
	for _, warning := range result.Warnings {
		if warning == want {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want %q", result.Warnings, want)
	}
}

func TestDecodeCapabilitiesStringAndShortInput(t *testing.T) {
	// The string arm converts the text to bytes before decoding the BITS field.
	if got := decodeCapabilities("\x28"); strings.Join(got, ",") != "bridge,router" {
		t.Errorf("string capabilities = %v, want bridge,router", got)
	}
	// An empty byte field stops the loop at the first name (break arm).
	if got := decodeCapabilities([]byte{}); len(got) != 0 {
		t.Errorf("empty byte capabilities = %v, want none", got)
	}
	if got := decodeCapabilities(""); len(got) != 0 {
		t.Errorf("empty string capabilities = %v, want none", got)
	}
}

func TestDisplayIDFallbacks(t *testing.T) {
	if got := displayID([]byte("Gi0/7")); got != "Gi0/7" {
		t.Errorf("non-6-byte octets = %q, want the generic string form", got)
	}
	if got := displayID("plain-id"); got != "plain-id" {
		t.Errorf("string = %q, want plain-id", got)
	}
	if got := displayID([]byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05}); got != "00:01:02:03:04:05" {
		t.Errorf("6-byte octets = %q, want a MAC", got)
	}
}

func TestIndexBytes(t *testing.T) {
	raw, ok := indexBytes([]int{1, 2, 255}, 3)
	if !ok || len(raw) != 3 || raw[0] != 1 || raw[2] != 255 {
		t.Errorf("indexBytes = %v, %v", raw, ok)
	}
	if _, ok := indexBytes([]int{1, 2}, 3); ok {
		t.Error("a short index must be refused")
	}
	if _, ok := indexBytes([]int{1, 256}, 2); ok {
		t.Error("an index component over 255 must be refused")
	}
	if _, ok := indexBytes([]int{1, -1}, 2); ok {
		t.Error("a negative index component must be refused")
	}
}

func TestBySuffixSkipsUnparseableOIDs(t *testing.T) {
	in := []snmpclient.PDU{
		pdu(OIDIfName+".7", gosnmp.OctetString, []byte("eth7")),
		pdu(OIDIfName+".bad", gosnmp.OctetString, []byte("bad index")),
		pdu("1.3.6.1.2.1.99.1", gosnmp.OctetString, []byte("other root")),
	}
	got := bySuffix(in, OIDIfName)
	if len(got) != 1 {
		t.Fatalf("bySuffix = %v, want only the numeric index under the root", got)
	}
	if _, ok := got["7"]; !ok {
		t.Errorf("bySuffix = %v, want key 7", got)
	}
}

func TestStatusNameEveryArm(t *testing.T) {
	admin := map[uint64]string{
		1: "up", 2: "down", 3: "testing", 9: "admin-9",
	}
	for v, want := range admin {
		if got := adminStatusName(v); got != want {
			t.Errorf("adminStatusName(%d) = %q, want %q", v, got, want)
		}
	}
	oper := map[uint64]string{
		1: "up", 2: "down", 3: "testing", 4: "unknown",
		5: "dormant", 6: "notPresent", 7: "lowerLayerDown", 99: "oper-99",
	}
	for v, want := range oper {
		if got := operStatusName(v); got != want {
			t.Errorf("operStatusName(%d) = %q, want %q", v, got, want)
		}
	}
	arp := map[uint64]string{
		1: "other", 2: "invalid", 3: "dynamic", 4: "static", 9: "type-9",
	}
	for v, want := range arp {
		if got := arpTypeName(v); got != want {
			t.Errorf("arpTypeName(%d) = %q, want %q", v, got, want)
		}
	}
	fdb := map[uint64]string{
		1: "other", 2: "invalid", 3: "learned", 4: "self", 5: "mgmt", 9: "status-9",
	}
	for v, want := range fdb {
		if got := fdbStatusName(v); got != want {
			t.Errorf("fdbStatusName(%d) = %q, want %q", v, got, want)
		}
	}
}

func TestFormatSpeedTbpsAndIntegralUnits(t *testing.T) {
	cases := map[uint64]string{
		999:               "999 bps",
		1_000_000:         "1 Mbps",
		1_000_000_000_000: "1 Tbps",
		2_500_000_000_000: "2.5 Tbps",
	}
	for bps, want := range cases {
		if got := FormatSpeed(bps); got != want {
			t.Errorf("FormatSpeed(%d) = %q, want %q", bps, got, want)
		}
	}
}

func TestCollectInterfacesFallbacks(t *testing.T) {
	client := walkClient(map[string][]snmpclient.PDU{
		OIDIfDescr: pdus(pdu(OIDIfDescr+".1", gosnmp.OctetString, []byte("1/1/1"))),
		// Index 2 exists only in ifName: the union branch adds it.
		OIDIfName: pdus(pdu(OIDIfName+".2", gosnmp.OctetString, []byte("eth2"))),
		OIDIfSpeed: pdus(
			pdu(OIDIfSpeed+".1", gosnmp.Gauge32, uint32(100_000_000)),
			pdu(OIDIfSpeed+".2", gosnmp.Gauge32, uint32(math.MaxUint32)),
		),
		// A zero ifHighSpeed must fall back to ifSpeed, not report 0.
		OIDIfHighSpeed:          pdus(pdu(OIDIfHighSpeed+".1", gosnmp.Gauge32, uint32(0))),
		OIDIfInOctets:           pdus(pdu(OIDIfInOctets+".1", gosnmp.Counter32, uint32(111))),
		OIDIfOutOctets:          pdus(pdu(OIDIfOutOctets+".1", gosnmp.Counter32, uint32(222))),
		OIDDot1dBasePortIfIndex: pdus(pdu(OIDDot1dBasePortIfIndex+".1", gosnmp.Integer, 1)),
		OIDDot1qPvid: pdus(
			pdu(OIDDot1qPvid+".1", gosnmp.Gauge32, uint32(10)),
			// Bridge port 5 has no dot1dBasePortIfIndex row: no PVID is mapped.
			pdu(OIDDot1qPvid+".5", gosnmp.Gauge32, uint32(20)),
		),
	})
	ifaces, ifNames, _, err := (&collector{client: client}).collectInterfaces()
	if err != nil {
		t.Fatalf("collectInterfaces: %v", err)
	}
	if len(ifaces) != 2 {
		t.Fatalf("interfaces = %+v, want 2", ifaces)
	}
	first := ifaces[0]
	if first.Index != 1 || first.Name != "1/1/1" || first.Descr != "1/1/1" {
		t.Errorf("index 1 = %+v, want Name falling back to Descr", first)
	}
	if first.SpeedBps != 100_000_000 || first.Speed != "100 Mbps" {
		t.Errorf("index 1 speed = %d %q, want the ifSpeed fallback", first.SpeedBps, first.Speed)
	}
	if first.InOctets != 111 || first.OutOctets != 222 {
		t.Errorf("index 1 counters = %d/%d, want the 32-bit fallback", first.InOctets, first.OutOctets)
	}
	if first.PVID != 10 {
		t.Errorf("index 1 PVID = %d, want 10", first.PVID)
	}
	second := ifaces[1]
	if second.Index != 2 || second.Name != "eth2" || second.Descr != "" {
		t.Errorf("index 2 = %+v, want the ifName-only row", second)
	}
	if second.SpeedBps != math.MaxUint32 || second.Speed != "≥4.29 Gbps (ifSpeed capped)" {
		t.Errorf("index 2 speed = %d %q, want the capped ifSpeed note", second.SpeedBps, second.Speed)
	}
	if second.PVID != 0 {
		t.Errorf("index 2 PVID = %d, want 0 (bridge port 5 has no ifIndex)", second.PVID)
	}
	if ifNames[1] != "1/1/1" || ifNames[2] != "eth2" {
		t.Errorf("ifNames = %v", ifNames)
	}
}

func TestCollectNeighboursManagementAddresses(t *testing.T) {
	client := walkClient(map[string][]snmpclient.PDU{
		OIDLLDPRemChassisID: pdus(
			pdu(OIDLLDPRemChassisID+".0.1.1", gosnmp.OctetString, []byte{0, 1, 2, 3, 4, 5}),
			pdu(OIDLLDPRemChassisID+".0.1.2", gosnmp.OctetString, []byte{0, 1, 2, 3, 4, 6}),
			pdu(OIDLLDPRemChassisID+".0.2.1", gosnmp.OctetString, []byte{0, 1, 2, 3, 4, 7}),
			// Too short to name a local port and remote index: skipped.
			pdu(OIDLLDPRemChassisID+".0.3", gosnmp.OctetString, []byte{0, 1, 2, 3, 4, 8}),
		),
		OIDLLDPRemManAddrIfID: pdus(
			// A suffix shorter than five parts cannot hold a subtype and address.
			pdu(OIDLLDPRemManAddrIfID+".0.1.1.1", gosnmp.Integer, 1),
			// First IPv4 management address for remote 0.1.1.
			pdu(OIDLLDPRemManAddrIfID+".0.1.1.1.192.168.1.1", gosnmp.Integer, 1),
			// A second address for the same remote is skipped once one is set.
			pdu(OIDLLDPRemManAddrIfID+".0.1.1.1.192.168.1.2", gosnmp.Integer, 1),
			// IPv6 (subtype 2) with 16 index components for remote 0.2.1.
			pdu(OIDLLDPRemManAddrIfID+".0.2.1.2.32.1.13.184.0.0.0.0.0.0.0.0.0.0.0.1", gosnmp.Integer, 1),
			// An IPv6 component over 255 is refused by indexBytes.
			pdu(OIDLLDPRemManAddrIfID+".0.3.1.2.32.1.13.184.0.0.0.0.0.0.0.0.0.0.0.300", gosnmp.Integer, 1),
		),
	})
	neighbours := (&collector{client: client}).collectNeighbours(map[int]string{1: "eth1"})
	if len(neighbours) != 3 {
		t.Fatalf("neighbours = %+v, want 3", neighbours)
	}
	// Sorted by local port, then remote index.
	wantPorts := []struct{ local, remote int }{{1, 1}, {1, 2}, {2, 1}}
	for i, want := range wantPorts {
		if neighbours[i].LocalPortIndex != want.local || neighbours[i].RemoteIndex != want.remote {
			t.Errorf("neighbour %d = local %d remote %d, want %d/%d",
				i, neighbours[i].LocalPortIndex, neighbours[i].RemoteIndex, want.local, want.remote)
		}
	}
	if neighbours[0].LocalPort != "eth1" {
		t.Errorf("local port = %q, want the ifName", neighbours[0].LocalPort)
	}
	if neighbours[0].ManagementAddress != "192.168.1.1" {
		t.Errorf("IPv4 management address = %q", neighbours[0].ManagementAddress)
	}
	if neighbours[1].ManagementAddress != "" {
		t.Errorf("remote 0.1.2 has no management address, got %q", neighbours[1].ManagementAddress)
	}
	if neighbours[2].LocalPort != "port 2" {
		t.Errorf("unknown local port = %q, want the numeric fallback", neighbours[2].LocalPort)
	}
	if neighbours[2].ManagementAddress != "2001:db8::1" {
		t.Errorf("IPv6 management address = %q", neighbours[2].ManagementAddress)
	}
}

func TestCollectVLANsNameFallbacks(t *testing.T) {
	client := walkClient(map[string][]snmpclient.PDU{
		OIDDot1qVlanStaticName: pdus(
			// An empty static name must fall back to the VTP name for the id.
			pdu(OIDDot1qVlanStaticName+".10", gosnmp.OctetString, []byte("")),
			pdu(OIDDot1qVlanStaticName+".20", gosnmp.OctetString, []byte("mgmt")),
		),
		OIDVTPVlanName: pdus(
			pdu(OIDVTPVlanName+".10", gosnmp.OctetString, []byte("office-vtp")),
			// Already present in the static table: must not be duplicated.
			pdu(OIDVTPVlanName+".20", gosnmp.OctetString, []byte("mgmt-vtp")),
			pdu(OIDVTPVlanName+".30", gosnmp.OctetString, []byte("voice")),
		),
	})
	vlans := (&collector{client: client}).collectVLANs()
	if len(vlans) != 3 {
		t.Fatalf("vlans = %+v, want 3", vlans)
	}
	if vlans[0].ID != 10 || vlans[0].Name != "office-vtp" || vlans[0].Source != "cisco-vtp" {
		t.Errorf("vlan 10 = %+v, want the VTP fallback", vlans[0])
	}
	if vlans[1].ID != 20 || vlans[1].Name != "mgmt" || vlans[1].Source != "q-bridge" {
		t.Errorf("vlan 20 = %+v, want the static name once", vlans[1])
	}
	if vlans[2].ID != 30 || vlans[2].Name != "voice" || vlans[2].Source != "cisco-vtp" {
		t.Errorf("vlan 30 = %+v", vlans[2])
	}
}

func TestCollectARPUnionAndSkips(t *testing.T) {
	client := walkClient(map[string][]snmpclient.PDU{
		OIDIpNetToMediaNetAddress: pdus(
			pdu(OIDIpNetToMediaNetAddress+".1.10.0.0.7", gosnmp.IPAddress, []byte{10, 0, 0, 7}),
			// An index octet over 255 cannot form an IP address: skipped.
			pdu(OIDIpNetToMediaNetAddress+".1.10.0.0.300", gosnmp.IPAddress, []byte{10, 0, 0, 1}),
			// Shorter than ifIndex plus four address octets: skipped.
			pdu(OIDIpNetToMediaNetAddress+".1.10.0.0", gosnmp.IPAddress, []byte{10, 0, 0, 0}),
		),
		OIDIpNetToMediaPhysAddress: pdus(
			pdu(OIDIpNetToMediaPhysAddress+".1.10.0.0.7", gosnmp.OctetString, []byte{0, 1, 2, 3, 4, 5}),
			// Present only in the phys table: the union key still yields a row.
			pdu(OIDIpNetToMediaPhysAddress+".2.10.0.0.8", gosnmp.OctetString, []byte{0, 1, 2, 3, 4, 6}),
		),
		// No media type for the phys-only row: Type stays empty.
		OIDIpNetToMediaType: pdus(pdu(OIDIpNetToMediaType+".1.10.0.0.7", gosnmp.Integer, 3)),
	})
	arp := (&collector{client: client}).collectARP(map[int]string{1: "eth1"})
	if len(arp) != 2 {
		t.Fatalf("arp = %+v, want 2", arp)
	}
	if arp[0].IfIndex != 1 || arp[0].IfName != "eth1" || arp[0].IP != "10.0.0.7" ||
		arp[0].MAC != "00:01:02:03:04:05" || arp[0].Type != "dynamic" {
		t.Errorf("arp[0] = %+v", arp[0])
	}
	if arp[1].IfIndex != 2 || arp[1].IP != "10.0.0.8" || arp[1].MAC != "00:01:02:03:04:06" {
		t.Errorf("arp[1] = %+v", arp[1])
	}
	if arp[1].Type != "" {
		t.Errorf("arp[1].Type = %q, want empty when the device reports no type", arp[1].Type)
	}
}

func TestCollectMACSkipsAndDefaults(t *testing.T) {
	client := walkClient(map[string][]snmpclient.PDU{
		OIDDot1dTpFdbPort: pdus(
			pdu(OIDDot1dTpFdbPort+".0.17.34.51.68.85", gosnmp.Integer, 1),
			// Five index parts are not a MAC address: skipped.
			pdu(OIDDot1dTpFdbPort+".0.17.34.51.68", gosnmp.Integer, 1),
			// Bridge port 9 has no base-port mapping: IfIndex stays 0.
			pdu(OIDDot1dTpFdbPort+".0.17.34.51.68.86", gosnmp.Integer, 9),
		),
		// Only the first row has a status: the second stays empty.
		OIDDot1dTpFdbStatus: pdus(pdu(OIDDot1dTpFdbStatus+".0.17.34.51.68.85", gosnmp.Integer, 3)),
	})
	basePortIf := byIndex(
		pdus(pdu(OIDDot1dBasePortIfIndex+".1", gosnmp.Integer, 1)),
		OIDDot1dBasePortIfIndex,
	)
	macs := (&collector{client: client}).collectMAC(map[int]string{1: "eth1"}, basePortIf)
	if len(macs) != 2 {
		t.Fatalf("mac = %+v, want 2", macs)
	}
	if macs[0].MAC != "00:11:22:33:44:55" || macs[0].BridgePort != 1 ||
		macs[0].IfIndex != 1 || macs[0].IfName != "eth1" || macs[0].Status != "learned" {
		t.Errorf("mac[0] = %+v", macs[0])
	}
	if macs[1].MAC != "00:11:22:33:44:56" || macs[1].BridgePort != 9 ||
		macs[1].IfIndex != 0 || macs[1].IfName != "" || macs[1].Status != "" {
		t.Errorf("mac[1] = %+v, want zeroed ifIndex/name/status defaults", macs[1])
	}
}

func TestPluginSurfaceArms(t *testing.T) {
	p := New()
	if req := p.Requirements(); len(req.HostPackages) != 0 || len(req.ControllerCollections) != 0 {
		t.Errorf("Requirements = %+v, want the zero value", req)
	}
	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "device" || schema.Description != p.Meta().Description {
		t.Errorf("CollectionSchema = %+v", schema)
	}
}

func TestNewOpenSessionValidatesBeforeDial(t *testing.T) {
	// An empty host fails inside snmpclient.Open before any UDP socket exists.
	client, err := New().openSession(context.Background(), snmpclient.Config{Host: "   "})
	if err == nil || !strings.Contains(err.Error(), "SNMP host is required") {
		t.Fatalf("error = %v, want the pre-socket host validation", err)
	}
	if client != nil {
		t.Errorf("client = %v, want nil", client)
	}
}

func TestProbeDetailsFallBackToDescr(t *testing.T) {
	t.Setenv(snmpclient.EnvCommunity, "public")
	client := &fakeClient{getFn: func([]string) ([]snmpclient.PDU, error) {
		return pdus(pdu(OIDSysDescr, gosnmp.OctetString, []byte("Edge Switch 48"))), nil
	}}
	det, err := testPlugin(client, nil).Probe(context.Background(), nil, snmpFacts(nil))
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "ONLINE" {
		t.Errorf("detection = %+v", det)
	}
	if det.Details != "Edge Switch 48" {
		t.Errorf("details = %q, want the sysDescr when sysName is empty", det.Details)
	}
}
