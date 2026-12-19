package snmpclient

import (
	"context"
	"math/big"
	"net"
	"strings"
	"testing"

	"github.com/gosnmp/gosnmp"
)

func TestNormalizeProtocols(t *testing.T) {
	if got, err := NormalizeAuthProtocol(" sha256 "); err != nil || got != "SHA256" {
		t.Errorf("NormalizeAuthProtocol = %q, %v", got, err)
	}
	if got, err := NormalizeAuthProtocol(""); err != nil || got != "SHA" {
		t.Errorf("default auth protocol = %q, %v", got, err)
	}
	if _, err := NormalizeAuthProtocol("md4"); err == nil {
		t.Error("expected an error for an unsupported auth protocol")
	}
	if got, err := NormalizePrivProtocol("aes256c"); err != nil || got != "AES256C" {
		t.Errorf("NormalizePrivProtocol = %q, %v", got, err)
	}
	if got, err := NormalizePrivProtocol(""); err != nil || got != "AES" {
		t.Errorf("default priv protocol = %q, %v", got, err)
	}
	if _, err := NormalizePrivProtocol("rot13"); err == nil {
		t.Error("expected an error for an unsupported privacy protocol")
	}
}

func TestMsgFlags(t *testing.T) {
	cases := map[string]gosnmp.SnmpV3MsgFlags{
		"noAuthNoPriv": gosnmp.NoAuthNoPriv,
		"authNoPriv":   gosnmp.AuthNoPriv,
		"authPriv":     gosnmp.AuthPriv,
	}
	for level, want := range cases {
		if got := msgFlags(level); got != want {
			t.Errorf("msgFlags(%q) = %v, want %v", level, got, want)
		}
	}
}

func TestUSMProtocolsOnlyWiresUsedLevels(t *testing.T) {
	auth, priv, err := usmProtocols("noAuthNoPriv", "SHA", "AES")
	if err != nil {
		t.Fatalf("usmProtocols: %v", err)
	}
	if auth != gosnmp.NoAuth || priv != gosnmp.NoPriv {
		t.Errorf("noAuthNoPriv protocols = %v/%v, want NoAuth/NoPriv", auth, priv)
	}

	auth, priv, err = usmProtocols("authNoPriv", "SHA256", "AES")
	if err != nil {
		t.Fatalf("usmProtocols: %v", err)
	}
	if auth != gosnmp.SHA256 || priv != gosnmp.NoPriv {
		t.Errorf("authNoPriv protocols = %v/%v, want SHA256/NoPriv", auth, priv)
	}

	auth, priv, err = usmProtocols("authPriv", "SHA", "AES256")
	if err != nil {
		t.Fatalf("usmProtocols: %v", err)
	}
	if auth != gosnmp.SHA || priv != gosnmp.AES256 {
		t.Errorf("authPriv protocols = %v/%v, want SHA/AES256", auth, priv)
	}

	if _, _, err := usmProtocols("authPriv", "ROT13", "AES"); err == nil {
		t.Error("expected an error for an unsupported auth protocol")
	}
	if _, _, err := usmProtocols("authPriv", "SHA", "ROT13"); err == nil {
		t.Error("expected an error for an unsupported privacy protocol")
	}
}

func TestOpenRejectsInvalidConfigWithoutDialing(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"no host", Config{}, "host"},
		{"v2c no community", Config{Host: "127.0.0.1", Version: Version2c}, "community"},
		{"v3 no user", Config{Host: "127.0.0.1", Version: Version3}, "user"},
		{"v3 bad auth protocol", Config{Host: "127.0.0.1", Version: Version3, V3: V3Config{User: "u", AuthProtocol: "nope"}}, "auth protocol"},
		{"v3 bad priv protocol", Config{Host: "127.0.0.1", Version: Version3, V3: V3Config{User: "u", PrivProtocol: "nope"}}, "privacy protocol"},
		{"unknown version", Config{Host: "127.0.0.1", Version: "9"}, "unsupported SNMP version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, err := Open(context.Background(), tc.cfg)
			if err == nil {
				if client != nil {
					_ = client.Close()
				}
				t.Fatal("expected an error")
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.want)) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func TestPDUIndexAndSuffix(t *testing.T) {
	if idx, ok := PDUIndex("1.3.6.1.2.1.2.2.1.2.7", "1.3.6.1.2.1.2.2.1.2"); !ok || idx != 7 {
		t.Errorf("PDUIndex = %d, %v", idx, ok)
	}
	if _, ok := PDUIndex("1.3.6.1.2.1.2.2.1.2", "1.3.6.1.2.1.2.2.1.2"); ok {
		t.Error("an OID equal to the root has no index")
	}
	if _, ok := PDUIndex("1.3.6.1.2.1.4.22.1.2.10.1.2.3.4", "1.3.6.1.2.1.2.2.1.2"); ok {
		t.Error("a non-matching prefix must not parse")
	}
	parts, ok := PDUSuffix("1.3.6.1.2.1.4.22.1.2.10.192.168.1.5", "1.3.6.1.2.1.4.22.1.2")
	if !ok || len(parts) != 5 || parts[0] != 10 {
		t.Fatalf("PDUSuffix = %v, %v", parts, ok)
	}
	if got := IPFromIndex(parts[1:]); got != "192.168.1.5" {
		t.Errorf("IPFromIndex = %q", got)
	}
	if _, ok := PDUSuffix("1.3.6.1.bad", "1.3.6.1"); ok {
		t.Error("non-numeric index components must not parse")
	}
}

func TestValueHelpers(t *testing.T) {
	if got := StringValue([]byte("edge-switch\x00")); got != "edge-switch" {
		t.Errorf("StringValue = %q", got)
	}
	if got := StringValue("  hello  "); got != "hello" {
		t.Errorf("StringValue = %q", got)
	}
	if got := StringValue(nil); got != "" {
		t.Errorf("StringValue(nil) = %q", got)
	}
	if got := StringValue(struct{}{}); got != "" {
		t.Errorf("unsupported StringValue = %q, want empty", got)
	}

	if n, ok := UintValue(uint32(42)); !ok || n != 42 {
		t.Errorf("UintValue(uint32) = %d, %v", n, ok)
	}
	if n, ok := UintValue(big.NewInt(123456789)); !ok || n != 123456789 {
		t.Errorf("UintValue(big.Int) = %d, %v", n, ok)
	}
	if _, ok := UintValue(-1); ok {
		t.Error("negative integers must not render as unsigned")
	}
	if _, ok := UintValue("7"); ok {
		t.Error("strings must not be silently coerced to numbers")
	}

	if got := MACValue([]byte{0xaa, 0xbb, 0xcc, 0x00, 0x11, 0x22}); got != "aa:bb:cc:00:11:22" {
		t.Errorf("MACValue = %q", got)
	}
	if got := MACFromIndex([]int{0xaa, 0xbb, 0xcc, 0, 0x11, 0x22}); got != "aa:bb:cc:00:11:22" {
		t.Errorf("MACFromIndex = %q", got)
	}
	if got := MACFromIndex([]int{1, 2}); got != "" {
		t.Errorf("MACFromIndex(short) = %q, want empty", got)
	}

	if got := IPValue(net.IPv4(10, 0, 0, 1)); got != "10.0.0.1" {
		t.Errorf("IPValue = %q", got)
	}
	if got := IPValue([]byte{10, 0, 0, 1}); got != "10.0.0.1" {
		t.Errorf("IPValue(bytes) = %q", got)
	}
	if got := IPValue([]byte{1, 2, 3}); got != "" {
		t.Errorf("IPValue(short) = %q, want empty", got)
	}
}

func TestConvertPDUsStripsLeadingDot(t *testing.T) {
	in := []gosnmp.SnmpPDU{
		{Name: ".1.3.6.1.2.1.1.1.0", Type: gosnmp.OctetString, Value: []byte("router")},
		{Name: "1.3.6.1.2.1.1.3.0", Type: gosnmp.TimeTicks, Value: uint32(1234)},
	}
	out := convertPDUs(in)
	if len(out) != 2 {
		t.Fatalf("len = %d", len(out))
	}
	if out[0].OID != "1.3.6.1.2.1.1.1.0" || out[1].OID != "1.3.6.1.2.1.1.3.0" {
		t.Errorf("OIDs = %q, %q", out[0].OID, out[1].OID)
	}
	if StringValue(out[0].Value) != "router" {
		t.Errorf("value = %q", StringValue(out[0].Value))
	}
	if n, ok := UintValue(out[1].Value); !ok || n != 1234 {
		t.Errorf("uptime = %d, %v", n, ok)
	}
}
