package snmp

import (
	"fmt"
	"math"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/snmpclient"
)

// maxTableEntries caps every collected table so a misbehaving device cannot
// exhaust daemon memory. Truncation is always reported in Warnings.
const maxTableEntries = 4096

// DeviceInfo is the SNMP system group plus the masked polling configuration.
type DeviceInfo struct {
	SysDescr      string                  `json:"sysDescr"`
	SysName       string                  `json:"sysName"`
	SysObjectID   string                  `json:"sysObjectId"`
	SysContact    string                  `json:"sysContact"`
	SysLocation   string                  `json:"sysLocation"`
	UptimeSeconds uint64                  `json:"uptimeSeconds"`
	Uptime        string                  `json:"uptime"`
	Host          string                  `json:"host"`
	Port          uint16                  `json:"port"`
	Version       string                  `json:"version"`
	Config        snmpclient.MaskedConfig `json:"config"`
}

// Interface is one row of ifTable/ifXTable joined by ifIndex.
type Interface struct {
	Index      int    `json:"index"`
	Descr      string `json:"descr"`
	Name       string `json:"name"`
	Alias      string `json:"alias"`
	Type       int    `json:"type"`
	TypeName   string `json:"typeName"`
	AdminState string `json:"adminStatus"`
	OperState  string `json:"operStatus"`
	SpeedBps   uint64 `json:"speedBps"`
	Speed      string `json:"speed"`
	MAC        string `json:"mac"`
	MTU        int    `json:"mtu"`
	PVID       int    `json:"pvid,omitempty"`
	InOctets   uint64 `json:"inOctets"`
	OutOctets  uint64 `json:"outOctets"`
	InErrors   uint64 `json:"inErrors"`
	OutErrors  uint64 `json:"outErrors"`
	InDiscards uint64 `json:"inDiscards"`
}

// Neighbour is one LLDP remote-system entry.
type Neighbour struct {
	LocalPortIndex    int      `json:"localPortIndex"`
	LocalPort         string   `json:"localPort"`
	RemoteIndex       int      `json:"remoteIndex"`
	ChassisID         string   `json:"chassisId"`
	PortID            string   `json:"portId"`
	PortDesc          string   `json:"portDesc"`
	SysName           string   `json:"sysName"`
	SysDesc           string   `json:"sysDesc"`
	ManagementAddress string   `json:"managementAddress"`
	Capabilities      []string `json:"capabilities"`
}

// VLAN is one VLAN exposed by Q-BRIDGE-MIB or Cisco VTP.
type VLAN struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Source string `json:"source"`
}

// ARPEntry is one ipNetToMediaTable row.
type ARPEntry struct {
	IfIndex int    `json:"ifIndex"`
	IfName  string `json:"ifName"`
	IP      string `json:"ip"`
	MAC     string `json:"mac"`
	Type    string `json:"type"`
}

// MACEntry is one forwarding-database row joined to its bridge port.
type MACEntry struct {
	MAC        string `json:"mac"`
	BridgePort int    `json:"bridgePort"`
	IfIndex    int    `json:"ifIndex"`
	IfName     string `json:"ifName"`
	Status     string `json:"status"`
}

// Counts summarizes the read payload.
type Counts struct {
	Interfaces int `json:"interfaces"`
	Neighbours int `json:"neighbours"`
	VLANs      int `json:"vlans"`
	ARP        int `json:"arp"`
	MAC        int `json:"mac"`
	Warnings   int `json:"warnings"`
}

// ReadResult is the full v1 read-only device snapshot.
type ReadResult struct {
	Device      DeviceInfo  `json:"device"`
	Interfaces  []Interface `json:"interfaces"`
	Neighbours  []Neighbour `json:"neighbours"`
	VLANs       []VLAN      `json:"vlans"`
	ARP         []ARPEntry  `json:"arp"`
	MAC         []MACEntry  `json:"mac"`
	Warnings    []string    `json:"warnings"`
	Counts      Counts      `json:"counts"`
	CollectedAt string      `json:"collectedAt"`
	DurationMs  int64       `json:"durationMs"`
	ReadOnly    bool        `json:"readOnly"`
}

// collector carries the session and the fail-soft warning list.
type collector struct {
	client   snmpclient.Client
	warnings []string
}

func (c *collector) warn(format string, args ...any) {
	c.warnings = append(c.warnings, fmt.Sprintf(format, args...))
}

// getRequired is a fatal scalar read.
func (c *collector) getRequired(oids ...string) ([]snmpclient.PDU, error) {
	pdus, err := c.client.Get(oids)
	if err != nil {
		return nil, err
	}
	return pdus, nil
}

// walkRequired is a fatal table walk (the interface table is the identity of a
// network device; if it cannot be read the read fails loudly).
func (c *collector) walkRequired(root, label string) ([]snmpclient.PDU, error) {
	pdus, err := c.client.Walk(root)
	if err != nil {
		return nil, fmt.Errorf("%s (%s): %w", label, root, err)
	}
	return pdus, nil
}

// walkOptional is a fail-soft table walk: the table may legitimately not exist
// on a given device, so the real error is recorded as a warning.
func (c *collector) walkOptional(root, label string) []snmpclient.PDU {
	pdus, err := c.client.Walk(root)
	if err != nil {
		c.warn("%s (%s): %v", label, root, err)
		return nil
	}
	return pdus
}

// byIndex groups single-index table PDUs by their ifIndex-like index.
func byIndex(pdus []snmpclient.PDU, root string) map[int]snmpclient.PDU {
	out := make(map[int]snmpclient.PDU, len(pdus))
	for _, pdu := range pdus {
		if idx, ok := snmpclient.PDUIndex(pdu.OID, root); ok {
			out[idx] = pdu
		}
	}
	return out
}

// indexed is a PDU with its full numeric table index.
type indexed struct {
	Parts []int
	PDU   snmpclient.PDU
}

// bySuffix groups multi-index table PDUs by their full index.
func bySuffix(pdus []snmpclient.PDU, root string) map[string]indexed {
	out := make(map[string]indexed, len(pdus))
	for _, pdu := range pdus {
		parts, ok := snmpclient.PDUSuffix(pdu.OID, root)
		if !ok {
			continue
		}
		out[suffixKey(parts)] = indexed{Parts: parts, PDU: pdu}
	}
	return out
}

func suffixKey(parts []int) string {
	strs := make([]string, len(parts))
	for i, p := range parts {
		strs[i] = strconv.Itoa(p)
	}
	return strings.Join(strs, ".")
}

func sortedSuffixKeys(maps ...map[string]indexed) []string {
	seen := make(map[string]struct{})
	for _, m := range maps {
		for k := range m {
			seen[k] = struct{}{}
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func mapString(m map[int]snmpclient.PDU, idx int) string {
	pdu, ok := m[idx]
	if !ok {
		return ""
	}
	return snmpclient.StringValue(pdu.Value)
}

func mapUint(m map[int]snmpclient.PDU, idx int) (uint64, bool) {
	pdu, ok := m[idx]
	if !ok {
		return 0, false
	}
	return snmpclient.UintValue(pdu.Value)
}

func capEntries[T any](c *collector, label string, items []T) []T {
	if len(items) <= maxTableEntries {
		return items
	}
	c.warn("%s truncated: %d entries exceeds the %d entry cap", label, len(items), maxTableEntries)
	return items[:maxTableEntries]
}

// FormatUptime renders seconds as a compact human duration.
func FormatUptime(seconds uint64) string {
	days := seconds / 86400
	hours := (seconds % 86400) / 3600
	minutes := (seconds % 3600) / 60
	secs := seconds % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%dm %ds", minutes, secs)
	default:
		return fmt.Sprintf("%ds", secs)
	}
}

// FormatSpeed renders bits per second with binary-free SI units.
func FormatSpeed(bps uint64) string {
	if bps == 0 {
		return ""
	}
	units := []string{"bps", "Kbps", "Mbps", "Gbps", "Tbps"}
	value := float64(bps)
	unit := 0
	for value >= 1000 && unit < len(units)-1 {
		value /= 1000
		unit++
	}
	if value == math.Trunc(value) {
		return fmt.Sprintf("%.0f %s", value, units[unit])
	}
	return fmt.Sprintf("%.1f %s", value, units[unit])
}

// ifTypeName maps the common IANAifType values; unknown values stay numeric.
func ifTypeName(t uint64) string {
	names := map[uint64]string{
		1:   "other",
		6:   "ethernetCsmacd",
		23:  "ppp",
		24:  "softwareLoopback",
		53:  "propVirtual",
		71:  "ieee80211",
		131: "tunnel",
		135: "l2vlan",
		136: "l3ipvlan",
		161: "ieee80211",
		209: "bridge",
	}
	if name, ok := names[t]; ok {
		return name
	}
	return fmt.Sprintf("ifType-%d", t)
}

func adminStatusName(v uint64) string {
	switch v {
	case 1:
		return "up"
	case 2:
		return "down"
	case 3:
		return "testing"
	default:
		return fmt.Sprintf("admin-%d", v)
	}
}

func operStatusName(v uint64) string {
	switch v {
	case 1:
		return "up"
	case 2:
		return "down"
	case 3:
		return "testing"
	case 4:
		return "unknown"
	case 5:
		return "dormant"
	case 6:
		return "notPresent"
	case 7:
		return "lowerLayerDown"
	default:
		return fmt.Sprintf("oper-%d", v)
	}
}

func arpTypeName(v uint64) string {
	switch v {
	case 1:
		return "other"
	case 2:
		return "invalid"
	case 3:
		return "dynamic"
	case 4:
		return "static"
	default:
		return fmt.Sprintf("type-%d", v)
	}
}

func fdbStatusName(v uint64) string {
	switch v {
	case 1:
		return "other"
	case 2:
		return "invalid"
	case 3:
		return "learned"
	case 4:
		return "self"
	case 5:
		return "mgmt"
	default:
		return fmt.Sprintf("status-%d", v)
	}
}

// displayID renders an LLDP identifier: 6-byte octet strings are MAC addresses,
// everything else falls back to the generic string form.
func displayID(v any) string {
	if raw, ok := v.([]byte); ok && len(raw) == 6 {
		return snmpclient.MACValue(raw)
	}
	return snmpclient.StringValue(v)
}

// decodeCapabilities decodes the LLDP system capabilities BITS field.
func decodeCapabilities(v any) []string {
	var raw []byte
	switch val := v.(type) {
	case []byte:
		raw = val
	case string:
		raw = []byte(val)
	default:
		return []string{}
	}
	names := []string{"other", "repeater", "bridge", "wlanAccessPoint", "router", "telephone", "docsisCableDevice", "stationOnly"}
	out := make([]string, 0, len(names))
	for i, name := range names {
		byteIdx := i / 8
		if byteIdx >= len(raw) {
			break
		}
		if raw[byteIdx]&(0x80>>uint(i%8)) != 0 {
			out = append(out, name)
		}
	}
	return out
}

// Collect performs one read-only SNMP snapshot. The system group and the
// interface table are fatal when unavailable; VLAN, LLDP, ARP and MAC tables
// are optional and their real errors are recorded in Warnings.
func Collect(client snmpclient.Client, cfg snmpclient.Config) (*ReadResult, error) {
	if client == nil {
		return nil, fmt.Errorf("SNMP client is nil")
	}
	started := time.Now()
	c := &collector{client: client}

	sysPDUs, err := c.getRequired(
		OIDSysDescr, OIDSysObjectID, OIDSysUpTime,
		OIDSysContact, OIDSysName, OIDSysLocation,
	)
	if err != nil {
		return nil, fmt.Errorf("SNMP system group from %s:%d: %w", cfg.Host, cfg.Port, err)
	}
	byOID := make(map[string]snmpclient.PDU, len(sysPDUs))
	for _, pdu := range sysPDUs {
		byOID[pdu.OID] = pdu
	}
	uptimeTicks, _ := snmpclient.UintValue(byOID[OIDSysUpTime].Value)
	uptimeSeconds := uptimeTicks / 100

	device := DeviceInfo{
		SysDescr:      snmpclient.StringValue(byOID[OIDSysDescr].Value),
		SysObjectID:   snmpclient.StringValue(byOID[OIDSysObjectID].Value),
		SysName:       snmpclient.StringValue(byOID[OIDSysName].Value),
		SysContact:    snmpclient.StringValue(byOID[OIDSysContact].Value),
		SysLocation:   snmpclient.StringValue(byOID[OIDSysLocation].Value),
		UptimeSeconds: uptimeSeconds,
		Uptime:        FormatUptime(uptimeSeconds),
		Host:          cfg.Host,
		Port:          cfg.Port,
		Version:       string(cfg.Version),
		Config:        cfg.Masked(),
	}

	ifaces, ifNames, basePortIf, err := c.collectInterfaces()
	if err != nil {
		return nil, err
	}

	result := &ReadResult{
		Device:      device,
		Interfaces:  ifaces,
		Neighbours:  c.collectNeighbours(ifNames),
		VLANs:       c.collectVLANs(),
		ARP:         c.collectARP(ifNames),
		MAC:         c.collectMAC(ifNames, basePortIf),
		Warnings:    append([]string{}, c.warnings...),
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
		DurationMs:  time.Since(started).Milliseconds(),
		ReadOnly:    true,
	}
	result.Counts = Counts{
		Interfaces: len(result.Interfaces),
		Neighbours: len(result.Neighbours),
		VLANs:      len(result.VLANs),
		ARP:        len(result.ARP),
		MAC:        len(result.MAC),
		Warnings:   len(result.Warnings),
	}
	return result, nil
}

// collectInterfaces joins ifTable/ifXTable by ifIndex and returns the rows plus
// lookup maps reused by the neighbour/ARP/MAC collectors.
func (c *collector) collectInterfaces() ([]Interface, map[int]string, map[int]snmpclient.PDU, error) {
	descr, err := c.walkRequired(OIDIfDescr, "ifDescr")
	if err != nil {
		return nil, nil, nil, fmt.Errorf("SNMP interface table: %w", err)
	}
	descrByIndex := byIndex(descr, OIDIfDescr)

	name := byIndex(c.walkOptional(OIDIfName, "ifName"), OIDIfName)
	alias := byIndex(c.walkOptional(OIDIfAlias, "ifAlias"), OIDIfAlias)
	ifType := byIndex(c.walkOptional(OIDIfType, "ifType"), OIDIfType)
	mtu := byIndex(c.walkOptional(OIDIfMtu, "ifMtu"), OIDIfMtu)
	speed := byIndex(c.walkOptional(OIDIfSpeed, "ifSpeed"), OIDIfSpeed)
	highSpeed := byIndex(c.walkOptional(OIDIfHighSpeed, "ifHighSpeed"), OIDIfHighSpeed)
	phys := byIndex(c.walkOptional(OIDIfPhysAddress, "ifPhysAddress"), OIDIfPhysAddress)
	admin := byIndex(c.walkOptional(OIDIfAdminStatus, "ifAdminStatus"), OIDIfAdminStatus)
	oper := byIndex(c.walkOptional(OIDIfOperStatus, "ifOperStatus"), OIDIfOperStatus)
	inOct := byIndex(c.walkOptional(OIDIfInOctets, "ifInOctets"), OIDIfInOctets)
	outOct := byIndex(c.walkOptional(OIDIfOutOctets, "ifOutOctets"), OIDIfOutOctets)
	hcIn := byIndex(c.walkOptional(OIDIfHCInOctets, "ifHCInOctets"), OIDIfHCInOctets)
	hcOut := byIndex(c.walkOptional(OIDIfHCOutOctet, "ifHCOutOctets"), OIDIfHCOutOctet)
	inErr := byIndex(c.walkOptional(OIDIfInErrors, "ifInErrors"), OIDIfInErrors)
	outErr := byIndex(c.walkOptional(OIDIfOutErrors, "ifOutErrors"), OIDIfOutErrors)
	inDisc := byIndex(c.walkOptional(OIDIfInDiscards, "ifInDiscards"), OIDIfInDiscards)

	basePortIf := byIndex(c.walkOptional(OIDDot1dBasePortIfIndex, "dot1dBasePortIfIndex"), OIDDot1dBasePortIfIndex)
	pvidByBridgePort := byIndex(c.walkOptional(OIDDot1qPvid, "dot1qPvid"), OIDDot1qPvid)
	pvidByIfIndex := make(map[int]int, len(pvidByBridgePort))
	for bridgePort, pdu := range pvidByBridgePort {
		if ifIndex, ok := snmpclient.UintValue(basePortIf[bridgePort].Value); ok {
			if vid, ok := snmpclient.UintValue(pdu.Value); ok {
				pvidByIfIndex[int(ifIndex)] = int(vid)
			}
		}
	}

	indices := make([]int, 0, len(descrByIndex)+len(name))
	seen := make(map[int]struct{}, len(descrByIndex)+len(name))
	for idx := range descrByIndex {
		seen[idx] = struct{}{}
		indices = append(indices, idx)
	}
	for idx := range name {
		if _, ok := seen[idx]; !ok {
			indices = append(indices, idx)
		}
	}
	sort.Ints(indices)
	indices = capEntries(c, "interface table", indices)

	ifNames := make(map[int]string, len(indices))
	out := make([]Interface, 0, len(indices))
	for _, idx := range indices {
		iface := Interface{
			Index: idx,
			Descr: mapString(descrByIndex, idx),
			Name:  mapString(name, idx),
			Alias: mapString(alias, idx),
			MAC:   snmpclient.MACValue(phys[idx].Value),
			PVID:  pvidByIfIndex[idx],
		}
		if iface.Name == "" {
			iface.Name = iface.Descr
		}
		ifNames[idx] = iface.Name

		if t, ok := mapUint(ifType, idx); ok {
			iface.Type = int(t)
			iface.TypeName = ifTypeName(t)
		}
		if m, ok := mapUint(mtu, idx); ok {
			iface.MTU = int(m)
		}
		if a, ok := mapUint(admin, idx); ok {
			iface.AdminState = adminStatusName(a)
		}
		if o, ok := mapUint(oper, idx); ok {
			iface.OperState = operStatusName(o)
		}
		if hs, ok := mapUint(highSpeed, idx); ok && hs > 0 {
			iface.SpeedBps = hs * 1_000_000
			iface.Speed = FormatSpeed(iface.SpeedBps)
		} else if s, ok := mapUint(speed, idx); ok && s > 0 {
			iface.SpeedBps = s
			iface.Speed = FormatSpeed(s)
			if s == math.MaxUint32 {
				iface.Speed = "≥4.29 Gbps (ifSpeed capped)"
			}
		}
		if v, ok := mapUint(hcIn, idx); ok {
			iface.InOctets = v
		} else if v, ok := mapUint(inOct, idx); ok {
			iface.InOctets = v
		}
		if v, ok := mapUint(hcOut, idx); ok {
			iface.OutOctets = v
		} else if v, ok := mapUint(outOct, idx); ok {
			iface.OutOctets = v
		}
		iface.InErrors, _ = mapUint(inErr, idx)
		iface.OutErrors, _ = mapUint(outErr, idx)
		iface.InDiscards, _ = mapUint(inDisc, idx)

		out = append(out, iface)
	}
	return out, ifNames, basePortIf, nil
}

func (c *collector) collectNeighbours(ifNames map[int]string) []Neighbour {
	chassis := bySuffix(c.walkOptional(OIDLLDPRemChassisID, "lldpRemChassisId"), OIDLLDPRemChassisID)
	portID := bySuffix(c.walkOptional(OIDLLDPRemPortID, "lldpRemPortId"), OIDLLDPRemPortID)
	portDesc := bySuffix(c.walkOptional(OIDLLDPRemPortDesc, "lldpRemPortDesc"), OIDLLDPRemPortDesc)
	sysName := bySuffix(c.walkOptional(OIDLLDPRemSysName, "lldpRemSysName"), OIDLLDPRemSysName)
	sysDesc := bySuffix(c.walkOptional(OIDLLDPRemSysDesc, "lldpRemSysDesc"), OIDLLDPRemSysDesc)
	caps := bySuffix(c.walkOptional(OIDLLDPRemSysCapEnabled, "lldpRemSysCapEnabled"), OIDLLDPRemSysCapEnabled)
	manAddr := bySuffix(c.walkOptional(OIDLLDPRemManAddrIfID, "lldpRemManAddrIfId"), OIDLLDPRemManAddrIfID)

	// Management addresses live in the table index: timeMark.localPort.remIndex
	// .addrSubtype.addr... Keep the first IPv4 (else IPv6) address per remote.
	mgmt := make(map[string]string, len(manAddr))
	for _, key := range sortedSuffixKeys(manAddr) {
		parts := manAddr[key].Parts
		if len(parts) < 5 {
			continue
		}
		remoteKey := suffixKey(parts[:3])
		if mgmt[remoteKey] != "" {
			continue
		}
		subtype := parts[3]
		switch subtype {
		case 1: // IPv4
			if addr := snmpclient.IPFromIndex(parts[4:]); addr != "" {
				mgmt[remoteKey] = addr
			}
		case 2: // IPv6
			if raw, ok := indexBytes(parts[4:], net.IPv6len); ok {
				mgmt[remoteKey] = net.IP(raw).String()
			}
		}
	}

	out := make([]Neighbour, 0, len(chassis)+len(portID)+len(sysName))
	for _, key := range sortedSuffixKeys(chassis, portID, portDesc, sysName, sysDesc, caps) {
		var parts []int
		for _, m := range []map[string]indexed{chassis, portID, portDesc, sysName, sysDesc, caps} {
			if entry, ok := m[key]; ok {
				parts = entry.Parts
				break
			}
		}
		if len(parts) < 3 {
			continue
		}
		localPortIndex := parts[1]
		localPort := ifNames[localPortIndex]
		if localPort == "" {
			localPort = fmt.Sprintf("port %d", localPortIndex)
		}
		n := Neighbour{
			LocalPortIndex:    localPortIndex,
			LocalPort:         localPort,
			RemoteIndex:       parts[2],
			ChassisID:         displayID(chassis[key].PDU.Value),
			PortID:            displayID(portID[key].PDU.Value),
			PortDesc:          snmpclient.StringValue(portDesc[key].PDU.Value),
			SysName:           snmpclient.StringValue(sysName[key].PDU.Value),
			SysDesc:           snmpclient.StringValue(sysDesc[key].PDU.Value),
			ManagementAddress: mgmt[key],
			Capabilities:      decodeCapabilities(caps[key].PDU.Value),
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LocalPortIndex != out[j].LocalPortIndex {
			return out[i].LocalPortIndex < out[j].LocalPortIndex
		}
		return out[i].RemoteIndex < out[j].RemoteIndex
	})
	return capEntries(c, "LLDP neighbour table", out)
}

// indexBytes turns index components into an address-sized byte slice, refusing
// values that cannot be one octet.
func indexBytes(parts []int, want int) ([]byte, bool) {
	if len(parts) != want {
		return nil, false
	}
	raw := make([]byte, want)
	for i, p := range parts {
		if p < 0 || p > 255 {
			return nil, false
		}
		raw[i] = byte(p)
	}
	return raw, true
}

func (c *collector) collectVLANs() []VLAN {
	static := byIndex(c.walkOptional(OIDDot1qVlanStaticName, "dot1qVlanStaticName"), OIDDot1qVlanStaticName)
	vtp := byIndex(c.walkOptional(OIDVTPVlanName, "vtpVlanName"), OIDVTPVlanName)

	ids := make([]int, 0, len(static)+len(vtp))
	seen := make(map[int]struct{}, len(static)+len(vtp))
	for id := range static {
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for id := range vtp {
		if _, ok := seen[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Ints(ids)
	ids = capEntries(c, "VLAN table", ids)

	out := make([]VLAN, 0, len(ids))
	for _, id := range ids {
		v := VLAN{ID: id}
		if name := mapString(static, id); name != "" {
			v.Name = name
			v.Source = "q-bridge"
		} else if name := mapString(vtp, id); name != "" {
			v.Name = name
			v.Source = "cisco-vtp"
		}
		out = append(out, v)
	}
	return out
}

func (c *collector) collectARP(ifNames map[int]string) []ARPEntry {
	netAddr := bySuffix(c.walkOptional(OIDIpNetToMediaNetAddress, "ipNetToMediaNetAddress"), OIDIpNetToMediaNetAddress)
	phys := bySuffix(c.walkOptional(OIDIpNetToMediaPhysAddress, "ipNetToMediaPhysAddress"), OIDIpNetToMediaPhysAddress)
	mediaType := bySuffix(c.walkOptional(OIDIpNetToMediaType, "ipNetToMediaType"), OIDIpNetToMediaType)

	out := make([]ARPEntry, 0, len(netAddr))
	for _, key := range sortedSuffixKeys(netAddr, phys) {
		entry, ok := netAddr[key]
		if !ok {
			entry = phys[key]
		}
		if len(entry.Parts) < 5 {
			continue
		}
		ifIndex := entry.Parts[0]
		ip := snmpclient.IPFromIndex(entry.Parts[1:5])
		if ip == "" {
			continue
		}
		e := ARPEntry{
			IfIndex: ifIndex,
			IfName:  ifNames[ifIndex],
			IP:      ip,
			MAC:     snmpclient.MACValue(phys[key].PDU.Value),
		}
		if t, ok := snmpclient.UintValue(mediaType[key].PDU.Value); ok {
			e.Type = arpTypeName(t)
		}
		out = append(out, e)
	}
	return capEntries(c, "ARP table", out)
}

func (c *collector) collectMAC(ifNames map[int]string, basePortIf map[int]snmpclient.PDU) []MACEntry {
	fdbPort := bySuffix(c.walkOptional(OIDDot1dTpFdbPort, "dot1dTpFdbPort"), OIDDot1dTpFdbPort)
	fdbStatus := bySuffix(c.walkOptional(OIDDot1dTpFdbStatus, "dot1dTpFdbStatus"), OIDDot1dTpFdbStatus)

	out := make([]MACEntry, 0, len(fdbPort))
	for _, key := range sortedSuffixKeys(fdbPort) {
		entry := fdbPort[key]
		mac := snmpclient.MACFromIndex(entry.Parts)
		if mac == "" {
			continue
		}
		bridgePort, _ := snmpclient.UintValue(entry.PDU.Value)
		ifIndex := 0
		if v, ok := snmpclient.UintValue(basePortIf[int(bridgePort)].Value); ok {
			ifIndex = int(v)
		}
		m := MACEntry{
			MAC:        mac,
			BridgePort: int(bridgePort),
			IfIndex:    ifIndex,
			IfName:     ifNames[ifIndex],
		}
		if st, ok := snmpclient.UintValue(fdbStatus[key].PDU.Value); ok {
			m.Status = fdbStatusName(st)
		}
		out = append(out, m)
	}
	return capEntries(c, "MAC forwarding table", out)
}
