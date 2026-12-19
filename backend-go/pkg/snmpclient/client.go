package snmpclient

import (
	"context"
	"fmt"
	"math/big"
	"net"
	"strconv"
	"strings"

	"github.com/gosnmp/gosnmp"
)

// PDU is one SNMP variable binding in a transport-independent shape so
// collectors and their offline tests never need a live gosnmp session.
type PDU struct {
	OID   string
	Type  gosnmp.Asn1BER
	Value any
}

// Client is the read-only SNMP session contract. It deliberately has no Set
// method: ATC is read-only on network devices in v1.
type Client interface {
	// Get requests one or more scalar OIDs.
	Get(oids []string) ([]PDU, error)
	// Walk retrieves a subtree (GETBULK on v2c/v3).
	Walk(root string) ([]PDU, error)
	// Close releases the UDP socket.
	Close() error
}

// Session is the gosnmp-backed Client.
type Session struct {
	g *gosnmp.GoSNMP
}

var _ Client = (*Session)(nil)

// authProtocolNames maps the canonical upper-case names operators configure to
// gosnmp's USM constants.
var authProtocolNames = map[string]gosnmp.SnmpV3AuthProtocol{
	"MD5":    gosnmp.MD5,
	"SHA":    gosnmp.SHA,
	"SHA224": gosnmp.SHA224,
	"SHA256": gosnmp.SHA256,
	"SHA384": gosnmp.SHA384,
	"SHA512": gosnmp.SHA512,
}

// privProtocolNames maps the canonical upper-case names operators configure to
// gosnmp's USM constants.
var privProtocolNames = map[string]gosnmp.SnmpV3PrivProtocol{
	"DES":     gosnmp.DES,
	"AES":     gosnmp.AES,
	"AES192":  gosnmp.AES192,
	"AES256":  gosnmp.AES256,
	"AES192C": gosnmp.AES192C,
	"AES256C": gosnmp.AES256C,
}

// NormalizeAuthProtocol canonicalizes and validates a USM auth protocol name.
func NormalizeAuthProtocol(raw string) (string, error) {
	name := strings.ToUpper(strings.TrimSpace(raw))
	if name == "" {
		name = "SHA"
	}
	if _, ok := authProtocolNames[name]; !ok {
		return "", fmt.Errorf("unsupported SNMPv3 auth protocol %q: use MD5, SHA, SHA224, SHA256, SHA384 or SHA512", raw)
	}
	return name, nil
}

// NormalizePrivProtocol canonicalizes and validates a USM privacy protocol name.
func NormalizePrivProtocol(raw string) (string, error) {
	name := strings.ToUpper(strings.TrimSpace(raw))
	if name == "" {
		name = "AES"
	}
	if _, ok := privProtocolNames[name]; !ok {
		return "", fmt.Errorf("unsupported SNMPv3 privacy protocol %q: use DES, AES, AES192, AES256, AES192C or AES256C", raw)
	}
	return name, nil
}

func msgFlags(level string) gosnmp.SnmpV3MsgFlags {
	switch level {
	case "authPriv":
		return gosnmp.AuthPriv
	case "authNoPriv":
		return gosnmp.AuthNoPriv
	default:
		return gosnmp.NoAuthNoPriv
	}
}

// usmProtocols returns the USM protocol constants for a security level.
// gosnmp validates any configured protocol even when the level does not use it
// (a SHA protocol with no passphrase fails at NoAuthNoPriv), so unused
// protocols must stay NoAuth/NoPriv.
func usmProtocols(level, authName, privName string) (gosnmp.SnmpV3AuthProtocol, gosnmp.SnmpV3PrivProtocol, error) {
	authProto, err := NormalizeAuthProtocol(authName)
	if err != nil {
		return gosnmp.NoAuth, gosnmp.NoPriv, err
	}
	privProto, err := NormalizePrivProtocol(privName)
	if err != nil {
		return gosnmp.NoAuth, gosnmp.NoPriv, err
	}
	switch level {
	case "authPriv":
		return authProtocolNames[authProto], privProtocolNames[privProto], nil
	case "authNoPriv":
		return authProtocolNames[authProto], gosnmp.NoPriv, nil
	default:
		return gosnmp.NoAuth, gosnmp.NoPriv, nil
	}
}

// Open dials the target over UDP and returns a read-only session. The context
// bounds the whole session (per-request timeouts are additionally applied by
// gosnmp).
func Open(ctx context.Context, cfg Config) (Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(cfg.Host) == "" {
		return nil, fmt.Errorf("SNMP host is required")
	}
	if cfg.Port == 0 {
		cfg.Port = DefaultPort
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.MaxRepetitions == 0 {
		cfg.MaxRepetitions = DefaultMaxRepetitions
	}

	g := &gosnmp.GoSNMP{
		Target:             cfg.Host,
		Port:               cfg.Port,
		Transport:          "udp",
		Context:            ctx,
		Timeout:            cfg.Timeout,
		Retries:            cfg.Retries,
		MaxOids:            gosnmp.MaxOids,
		MaxRepetitions:     cfg.MaxRepetitions,
		ExponentialTimeout: false,
	}

	switch cfg.Version {
	case Version2c:
		if cfg.Community == "" {
			return nil, fmt.Errorf("SNMP v2c community is empty")
		}
		g.Version = gosnmp.Version2c
		g.Community = cfg.Community
	case Version3:
		if cfg.V3.User == "" {
			return nil, fmt.Errorf("SNMPv3 user is required")
		}
		authProto, privProto, err := usmProtocols(cfg.V3.SecurityLevel, cfg.V3.AuthProtocol, cfg.V3.PrivProtocol)
		if err != nil {
			return nil, err
		}
		g.Version = gosnmp.Version3
		g.SecurityModel = gosnmp.UserSecurityModel
		g.MsgFlags = msgFlags(cfg.V3.SecurityLevel)
		g.ContextName = cfg.V3.ContextName
		g.SecurityParameters = &gosnmp.UsmSecurityParameters{
			UserName:                 cfg.V3.User,
			AuthenticationProtocol:   authProto,
			AuthenticationPassphrase: cfg.V3.AuthPassphrase,
			PrivacyProtocol:          privProto,
			PrivacyPassphrase:        cfg.V3.PrivPassphrase,
		}
	default:
		return nil, fmt.Errorf("unsupported SNMP version %q", cfg.Version)
	}

	if err := g.Connect(); err != nil {
		if g.Conn != nil {
			_ = g.Conn.Close()
		}
		return nil, fmt.Errorf("SNMP connect to %s:%d (v%s): %w", cfg.Host, cfg.Port, cfg.Version, err)
	}
	return &Session{g: g}, nil
}

// Get requests scalar OIDs and converts the response.
func (s *Session) Get(oids []string) ([]PDU, error) {
	if s == nil || s.g == nil {
		return nil, fmt.Errorf("SNMP session is not open")
	}
	if len(oids) == 0 {
		return nil, nil
	}
	pkt, err := s.g.Get(oids)
	if err != nil {
		return nil, err
	}
	if err := snmpResponseError(pkt); err != nil {
		return nil, err
	}
	return convertPDUs(pkt.Variables), nil
}

// Walk retrieves a subtree using GETBULK (v2c/v3; this package does not speak v1).
func (s *Session) Walk(root string) ([]PDU, error) {
	if s == nil || s.g == nil {
		return nil, fmt.Errorf("SNMP session is not open")
	}
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, fmt.Errorf("SNMP walk root OID is required")
	}
	pdus, err := s.g.BulkWalkAll(root)
	if err != nil {
		return nil, fmt.Errorf("SNMP walk %s: %w", root, err)
	}
	return convertPDUs(pdus), nil
}

// Close releases the socket; it is safe to call more than once.
func (s *Session) Close() error {
	if s == nil || s.g == nil {
		return nil
	}
	return s.g.Close()
}

func snmpResponseError(pkt *gosnmp.SnmpPacket) error {
	if pkt == nil {
		return fmt.Errorf("empty SNMP response")
	}
	if pkt.Error != gosnmp.NoError {
		return fmt.Errorf("SNMP error %s at index %d", pkt.Error, pkt.ErrorIndex)
	}
	return nil
}

func convertPDUs(in []gosnmp.SnmpPDU) []PDU {
	out := make([]PDU, 0, len(in))
	for _, p := range in {
		out = append(out, PDU{OID: strings.TrimPrefix(p.Name, "."), Type: p.Type, Value: p.Value})
	}
	return out
}

// PDUIndex returns the first index component after root for table walks, e.g.
// root "1.3.6.1.2.1.2.2.1.2" and OID "1.3.6.1.2.1.2.2.1.2.7" yield 7.
func PDUIndex(oid, root string) (int, bool) {
	parts, ok := PDUSuffix(oid, root)
	if !ok || len(parts) == 0 {
		return 0, false
	}
	return parts[0], true
}

// PDUSuffix returns every numeric index component after root.
func PDUSuffix(oid, root string) ([]int, bool) {
	oid = strings.TrimPrefix(strings.TrimSpace(oid), ".")
	root = strings.TrimPrefix(strings.TrimSpace(root), ".")
	if !strings.HasPrefix(oid, root+".") {
		return nil, false
	}
	rest := strings.TrimPrefix(oid, root+".")
	fields := strings.Split(rest, ".")
	out := make([]int, 0, len(fields))
	for _, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// StringValue renders an SNMP value as display text. Unsupported types render
// as the empty string rather than a fabricated value.
func StringValue(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(strings.TrimRight(val, "\x00"))
	case []byte:
		return strings.TrimSpace(strings.TrimRight(string(val), "\x00"))
	case net.IP:
		return val.String()
	case *big.Int:
		if val == nil {
			return ""
		}
		return val.String()
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case uint:
		return strconv.FormatUint(uint64(val), 10)
	case uint32:
		return strconv.FormatUint(uint64(val), 10)
	case uint64:
		return strconv.FormatUint(val, 10)
	default:
		return ""
	}
}

// UintValue renders an SNMP value as an unsigned integer. ok is false for
// non-numeric types so callers can distinguish "0" from "not reported".
func UintValue(v any) (uint64, bool) {
	switch val := v.(type) {
	case int:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case int32:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case int64:
		if val < 0 {
			return 0, false
		}
		return uint64(val), true
	case uint:
		return uint64(val), true
	case uint32:
		return uint64(val), true
	case uint64:
		return val, true
	case *big.Int:
		if val == nil || val.Sign() < 0 {
			return 0, false
		}
		return val.Uint64(), true
	default:
		return 0, false
	}
}

// MACValue renders a MAC address octet string as aa:bb:cc:dd:ee:ff. Values of
// another length are rendered as plain hex so nothing is silently dropped.
func MACValue(v any) string {
	var raw []byte
	switch val := v.(type) {
	case []byte:
		raw = val
	case string:
		raw = []byte(val)
	default:
		return ""
	}
	if len(raw) == 0 {
		return ""
	}
	parts := make([]string, len(raw))
	for i, b := range raw {
		parts[i] = fmt.Sprintf("%02x", b)
	}
	return strings.Join(parts, ":")
}

// IPValue renders an IP address value (index bytes, octet string or text).
func IPValue(v any) string {
	switch val := v.(type) {
	case net.IP:
		return val.String()
	case []byte:
		switch len(val) {
		case net.IPv4len, net.IPv6len:
			return net.IP(val).String()
		default:
			return ""
		}
	case string:
		return strings.TrimSpace(val)
	default:
		return ""
	}
}

// IPFromIndex renders the trailing index components as an IPv4 address, e.g.
// [4]int{192,168,1,10} -> "192.168.1.10".
func IPFromIndex(parts []int) string {
	if len(parts) != net.IPv4len {
		return ""
	}
	raw := make([]byte, net.IPv4len)
	for i, p := range parts {
		if p < 0 || p > 255 {
			return ""
		}
		raw[i] = byte(p)
	}
	return net.IP(raw).String()
}

// MACFromIndex renders six index components as a MAC address.
func MACFromIndex(parts []int) string {
	if len(parts) != 6 {
		return ""
	}
	raw := make([]byte, 6)
	for i, p := range parts {
		if p < 0 || p > 255 {
			return ""
		}
		raw[i] = byte(p)
	}
	return MACValue(raw)
}
