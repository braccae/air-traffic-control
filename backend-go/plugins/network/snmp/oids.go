package snmp

// SNMP object identifiers polled by the device collector. Only standard MIB-2,
// Q-BRIDGE-MIB, BRIDGE-MIB and LLDP-MIB objects are used so the plugin works on
// any managed switch, AP or router without vendor MIBs. A missing table is
// reported as a warning, never fabricated.
const (
	// System group (SNMPv2-MIB).
	OIDSysDescr    = "1.3.6.1.2.1.1.1.0"
	OIDSysObjectID = "1.3.6.1.2.1.1.2.0"
	OIDSysUpTime   = "1.3.6.1.2.1.1.3.0"
	OIDSysContact  = "1.3.6.1.2.1.1.4.0"
	OIDSysName     = "1.3.6.1.2.1.1.5.0"
	OIDSysLocation = "1.3.6.1.2.1.1.6.0"

	// ifTable (IF-MIB), indexed by ifIndex.
	OIDIfIndex       = "1.3.6.1.2.1.2.2.1.1"
	OIDIfDescr       = "1.3.6.1.2.1.2.2.1.2"
	OIDIfType        = "1.3.6.1.2.1.2.2.1.3"
	OIDIfMtu         = "1.3.6.1.2.1.2.2.1.4"
	OIDIfSpeed       = "1.3.6.1.2.1.2.2.1.5"
	OIDIfPhysAddress = "1.3.6.1.2.1.2.2.1.6"
	OIDIfAdminStatus = "1.3.6.1.2.1.2.2.1.7"
	OIDIfOperStatus  = "1.3.6.1.2.1.2.2.1.8"
	OIDIfInOctets    = "1.3.6.1.2.1.2.2.1.10"
	OIDIfInUcastPkts = "1.3.6.1.2.1.2.2.1.11"
	OIDIfInDiscards  = "1.3.6.1.2.1.2.2.1.13"
	OIDIfInErrors    = "1.3.6.1.2.1.2.2.1.14"
	OIDIfOutOctets   = "1.3.6.1.2.1.2.2.1.16"
	OIDIfOutErrors   = "1.3.6.1.2.1.2.2.1.20"

	// ifXTable (IF-MIB), indexed by ifIndex.
	OIDIfName       = "1.3.6.1.2.1.31.1.1.1.1"
	OIDIfHCInOctets = "1.3.6.1.2.1.31.1.1.1.6"
	OIDIfHCOutOctet = "1.3.6.1.2.1.31.1.1.1.10"
	OIDIfHighSpeed  = "1.3.6.1.2.1.31.1.1.1.15"
	OIDIfAlias      = "1.3.6.1.2.1.31.1.1.1.18"

	// BRIDGE-MIB.
	OIDDot1dBasePortIfIndex = "1.3.6.1.2.1.17.1.4.1.2"
	OIDDot1dTpFdbPort       = "1.3.6.1.2.1.17.4.3.1.2"
	OIDDot1dTpFdbStatus     = "1.3.6.1.2.1.17.4.3.1.3"

	// Q-BRIDGE-MIB.
	OIDDot1qVlanStaticName = "1.3.6.1.2.1.17.7.1.4.3.1.1"
	OIDDot1qPvid           = "1.3.6.1.2.1.17.7.1.4.5.1.1"

	// Cisco VTP VLAN table (only used when the device exposes it).
	OIDVTPVlanName  = "1.3.6.1.4.1.9.9.46.1.3.1.1.2"
	OIDVTPVlanState = "1.3.6.1.4.1.9.9.46.1.3.1.1.3"

	// LLDP-MIB remote table. Index: timeMark.localPortNum.remIndex.
	OIDLLDPRemChassisIDSubtype = "1.0.8802.1.1.2.1.4.1.1.4"
	OIDLLDPRemChassisID        = "1.0.8802.1.1.2.1.4.1.1.5"
	OIDLLDPRemPortIDSubtype    = "1.0.8802.1.1.2.1.4.1.1.6"
	OIDLLDPRemPortID           = "1.0.8802.1.1.2.1.4.1.1.7"
	OIDLLDPRemPortDesc         = "1.0.8802.1.1.2.1.4.1.1.8"
	OIDLLDPRemSysName          = "1.0.8802.1.1.2.1.4.1.1.9"
	OIDLLDPRemSysDesc          = "1.0.8802.1.1.2.1.4.1.1.10"
	OIDLLDPRemSysCapEnabled    = "1.0.8802.1.1.2.1.4.1.1.12"
	OIDLLDPRemManAddrIfID      = "1.0.8802.1.1.2.1.4.2.1.3"

	// ipNetToMediaTable (IP-MIB). Index: ifIndex + 4 IPv4 octets.
	OIDIpNetToMediaIfIndex     = "1.3.6.1.2.1.4.22.1.1"
	OIDIpNetToMediaPhysAddress = "1.3.6.1.2.1.4.22.1.2"
	OIDIpNetToMediaNetAddress  = "1.3.6.1.2.1.4.22.1.3"
	OIDIpNetToMediaType        = "1.3.6.1.2.1.4.22.1.4"
)
