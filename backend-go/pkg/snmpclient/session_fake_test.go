package snmpclient

import (
	"context"
	"errors"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
)

// fakeAgent is an in-process SNMP v2c responder on a localhost UDP port. It
// decodes each request, lets the test build the reply and writes it back, so
// Get/Walk run offline against the real gosnmp transport with no device and no
// sleeps.
type fakeAgent struct {
	port uint16

	mu       sync.Mutex
	requests []*gosnmp.SnmpPacket
	errs     []error
}

// Requests returns a copy of the decoded requests received so far.
func (a *fakeAgent) Requests() []*gosnmp.SnmpPacket {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*gosnmp.SnmpPacket(nil), a.requests...)
}

func startFakeAgent(t *testing.T, respond func(*gosnmp.SnmpPacket) *gosnmp.SnmpPacket) *fakeAgent {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	agent := &fakeAgent{port: uint16(conn.LocalAddr().(*net.UDPAddr).Port)}
	t.Cleanup(func() { _ = conn.Close() })
	// Cleanups are LIFO: report responder failures before the socket closes.
	t.Cleanup(func() {
		agent.mu.Lock()
		errs := append([]error(nil), agent.errs...)
		agent.mu.Unlock()
		for _, err := range errs {
			t.Errorf("fake agent: %v", err)
		}
	})
	decoder := &gosnmp.GoSNMP{
		Version: gosnmp.Version2c, Community: "public", Transport: "udp",
		Target: "127.0.0.1", Port: 161, Timeout: time.Second,
	}
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			req, err := decoder.SnmpDecodePacket(buf[:n])
			if err != nil {
				agent.recordErr(err)
				continue
			}
			agent.mu.Lock()
			agent.requests = append(agent.requests, req)
			agent.mu.Unlock()
			if respond == nil {
				continue
			}
			resp := respond(req)
			if resp == nil {
				continue
			}
			resp.Version, resp.Community, resp.RequestID = req.Version, req.Community, req.RequestID
			if resp.PDUType == 0 {
				resp.PDUType = gosnmp.GetResponse
			}
			out, err := resp.MarshalMsg()
			if err != nil {
				agent.recordErr(err)
				continue
			}
			if _, err := conn.WriteToUDP(out, from); err != nil {
				agent.recordErr(err)
			}
		}
	}()
	return agent
}

func (a *fakeAgent) recordErr(err error) {
	a.mu.Lock()
	a.errs = append(a.errs, err)
	a.mu.Unlock()
}

// newAgentSession opens a real v2c Session against a fakeAgent. A zero timeout
// or no responder still costs milliseconds, never seconds.
func newAgentSession(t *testing.T, timeout time.Duration, retries int, maxReps uint32, respond func(*gosnmp.SnmpPacket) *gosnmp.SnmpPacket) (*Session, *fakeAgent) {
	t.Helper()
	agent := startFakeAgent(t, respond)
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	client, err := Open(context.Background(), Config{
		Host: "127.0.0.1", Port: agent.port, Version: Version2c, Community: "public",
		Timeout: timeout, Retries: retries, MaxRepetitions: maxReps,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client.(*Session), agent
}

func TestSessionGetConvertsResponse(t *testing.T) {
	sess, agent := newAgentSession(t, 0, 0, 20, func(*gosnmp.SnmpPacket) *gosnmp.SnmpPacket {
		return &gosnmp.SnmpPacket{Variables: []gosnmp.SnmpPDU{
			{Name: ".1.3.6.1.2.1.1.1.0", Type: gosnmp.OctetString, Value: []byte("edge-router")},
			{Name: "1.3.6.1.2.1.1.3.0", Type: gosnmp.TimeTicks, Value: uint32(4321)},
		}}
	})
	pdus, err := sess.Get([]string{"1.3.6.1.2.1.1.1.0", "1.3.6.1.2.1.1.3.0"})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(pdus) != 2 || pdus[0].OID != "1.3.6.1.2.1.1.1.0" || pdus[1].OID != "1.3.6.1.2.1.1.3.0" {
		t.Fatalf("PDUs = %+v", pdus)
	}
	if reqs := agent.Requests(); len(reqs) != 1 || reqs[0].PDUType != gosnmp.GetRequest {
		t.Errorf("requests = %+v, want one GetRequest", reqs)
	}
}

func TestSessionGetEmptyListDoesNotSend(t *testing.T) {
	sess, agent := newAgentSession(t, 0, 0, 20, nil)
	if pdus, err := sess.Get(nil); err != nil || pdus != nil {
		t.Errorf("Get(nil) = %v, %v; want nil, nil", pdus, err)
	}
	if reqs := agent.Requests(); len(reqs) != 0 {
		t.Errorf("Get(nil) sent %d requests", len(reqs))
	}
}

func TestSessionGetSurfacesErrorStatus(t *testing.T) {
	sess, _ := newAgentSession(t, 0, 0, 20, func(*gosnmp.SnmpPacket) *gosnmp.SnmpPacket {
		return &gosnmp.SnmpPacket{Error: gosnmp.GenErr, ErrorIndex: 2,
			Variables: []gosnmp.SnmpPDU{{Name: "1.3.6.1.2.1.1.1.0", Type: gosnmp.OctetString, Value: []byte("x")}}}
	})
	if _, err := sess.Get([]string{"1.3.6.1.2.1.1.1.0"}); err == nil || !strings.Contains(err.Error(), "at index 2") {
		t.Fatalf("Get error = %v, want the SNMP error index", err)
	}
}

func TestSessionGetTimeoutUsesRetryBudget(t *testing.T) {
	sess, _ := newAgentSession(t, 5*time.Millisecond, 0, 20, func(*gosnmp.SnmpPacket) *gosnmp.SnmpPacket { return nil })
	if _, err := sess.Get([]string{"1.3.6.1.2.1.1.1.0"}); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("Get error = %v, want a timeout", err)
	}
}

func TestSessionGetHonorsContextCancellation(t *testing.T) {
	agent := startFakeAgent(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	client, err := Open(ctx, Config{Host: "127.0.0.1", Port: agent.port, Version: Version2c, Community: "public"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer client.Close()
	cancel()
	if _, err := client.Get([]string{"1.3.6.1.2.1.1.1.0"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get error = %v, want context.Canceled", err)
	}
}

func TestSessionWalkTerminatesOnEndOfMibView(t *testing.T) {
	const root = "1.3.6.1.2.1.2.2.1.2"
	sess, agent := newAgentSession(t, 0, 0, 7, func(req *gosnmp.SnmpPacket) *gosnmp.SnmpPacket {
		switch req.Variables[0].Name {
		case "." + root:
			return &gosnmp.SnmpPacket{Variables: []gosnmp.SnmpPDU{
				{Name: "." + root + ".1", Type: gosnmp.Integer, Value: 1},
				{Name: "." + root + ".2", Type: gosnmp.Integer, Value: 2},
			}}
		case "." + root + ".2":
			return &gosnmp.SnmpPacket{Variables: []gosnmp.SnmpPDU{
				{Name: "." + root + ".3", Type: gosnmp.Integer, Value: 3},
				{Name: "." + root + ".4", Type: gosnmp.EndOfMibView},
			}}
		default:
			return nil
		}
	})
	pdus, err := sess.Walk(root)
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(pdus) != 3 {
		t.Fatalf("walk returned %d PDUs, want 3: %+v", len(pdus), pdus)
	}
	if reqs := agent.Requests(); len(reqs) != 2 || reqs[0].PDUType != gosnmp.GetBulkRequest || reqs[0].MaxRepetitions != 7 {
		t.Errorf("requests = %+v, want two GetBulk requests with max-repetitions 7", reqs)
	}
}

func TestSessionWalkTerminatesOutsideRoot(t *testing.T) {
	const root = "1.3.6.1.2.1.4.20.1.1"
	sess, _ := newAgentSession(t, 0, 0, 20, func(*gosnmp.SnmpPacket) *gosnmp.SnmpPacket {
		return &gosnmp.SnmpPacket{Variables: []gosnmp.SnmpPDU{
			{Name: "." + root + ".10", Type: gosnmp.IPAddress, Value: []byte{10, 0, 0, 1}},
			{Name: ".1.3.6.1.2.1.99.0", Type: gosnmp.Integer, Value: 1},
		}}
	})
	pdus, err := sess.Walk(root)
	if err != nil || len(pdus) != 1 {
		t.Fatalf("Walk = %+v, %v; want only the in-root PDU", pdus, err)
	}
}

func TestSessionWalkWrapsTransportError(t *testing.T) {
	sess, _ := newAgentSession(t, 5*time.Millisecond, 0, 20, func(*gosnmp.SnmpPacket) *gosnmp.SnmpPacket { return nil })
	_, err := sess.Walk("1.3.6.1.2.1.2.2.1.2")
	if err == nil || !strings.Contains(err.Error(), "SNMP walk 1.3.6.1.2.1.2.2.1.2") {
		t.Fatalf("Walk error = %v, want the root OID in the message", err)
	}
}

func TestSessionWalkRejectsEmptyRoot(t *testing.T) {
	sess, agent := newAgentSession(t, 0, 0, 20, nil)
	if _, err := sess.Walk("   "); err == nil || !strings.Contains(err.Error(), "root OID") {
		t.Fatalf("Walk(blank) error = %v", err)
	}
	if reqs := agent.Requests(); len(reqs) != 0 {
		t.Errorf("Walk(blank) sent %d requests", len(reqs))
	}
}

func TestSessionMethodsOnNilSession(t *testing.T) {
	var nilSession *Session
	if _, err := nilSession.Get(nil); err == nil || !strings.Contains(err.Error(), "not open") {
		t.Errorf("nil Get error = %v", err)
	}
	if _, err := nilSession.Walk("1.3.6.1"); err == nil || !strings.Contains(err.Error(), "not open") {
		t.Errorf("nil Walk error = %v", err)
	}
	if err := nilSession.Close(); err != nil {
		t.Errorf("nil Close = %v", err)
	}
	empty := &Session{}
	if _, err := empty.Get([]string{"1.3.6.1"}); err == nil {
		t.Error("Get on an empty session should fail")
	}
	if _, err := empty.Walk("1.3.6.1"); err == nil {
		t.Error("Walk on an empty session should fail")
	}
	if err := empty.Close(); err != nil {
		t.Errorf("empty Close = %v", err)
	}
}

func TestOpenAppliesDefaultsAndCloses(t *testing.T) {
	client, err := Open(nil, Config{Host: "127.0.0.1", Version: Version2c, Community: "public"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	sess := client.(*Session)
	if sess.g.Port != DefaultPort || sess.g.Timeout != DefaultTimeout || sess.g.MaxRepetitions != DefaultMaxRepetitions {
		t.Errorf("defaults = port %d timeout %v reps %d", sess.g.Port, sess.g.Timeout, sess.g.MaxRepetitions)
	}
	if err := client.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
	if err := client.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}
}

func TestOpenV3SessionConstruction(t *testing.T) {
	cfg := V3Config{
		User: "u", SecurityLevel: "authPriv", AuthProtocol: "MD5", PrivProtocol: "DES",
		AuthPassphrase: "auth", PrivPassphrase: "priv", ContextName: "ctx",
	}
	client, err := Open(context.Background(), Config{Host: "127.0.0.1", Version: Version3, V3: cfg})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer client.Close()
	sess := client.(*Session)
	// gosnmp adds the Reportable bit when it validates the session.
	if got := sess.g.MsgFlags &^ gosnmp.Reportable; got != gosnmp.AuthPriv {
		t.Errorf("MsgFlags = %v, want AuthPriv", got)
	}
	usm, ok := sess.g.SecurityParameters.(*gosnmp.UsmSecurityParameters)
	if !ok || usm.AuthenticationProtocol != gosnmp.MD5 || usm.PrivacyProtocol != gosnmp.DES {
		t.Errorf("USM parameters = %+v", sess.g.SecurityParameters)
	}
	if sess.g.ContextName != "ctx" {
		t.Errorf("ContextName = %q", sess.g.ContextName)
	}
}

func TestOpenConnectFailure(t *testing.T) {
	// Ceiling: client.go:183-185 (closing g.Conn after a failed Connect) cannot
	// be reached: gosnmp's Connect assigns Conn from dialer.DialContext, which
	// is nil on every error path, so the `if g.Conn != nil` guard never fires.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Open(ctx, Config{Host: "127.0.0.1", Version: Version2c, Community: "public"})
	if err == nil || !strings.Contains(err.Error(), "SNMP connect") {
		t.Fatalf("Open error = %v, want a connect error", err)
	}
}

func TestSNMPResponseError(t *testing.T) {
	if err := snmpResponseError(nil); err == nil || !strings.Contains(err.Error(), "empty SNMP response") {
		t.Errorf("nil packet = %v", err)
	}
	if err := snmpResponseError(&gosnmp.SnmpPacket{}); err != nil {
		t.Errorf("no error = %v", err)
	}
	if err := snmpResponseError(&gosnmp.SnmpPacket{Error: gosnmp.TooBig, ErrorIndex: 3}); err == nil || !strings.Contains(err.Error(), "at index 3") {
		t.Errorf("error packet = %v", err)
	}
}

func TestStringValueRemainingTypes(t *testing.T) {
	var nilBig *big.Int
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"net.IP", net.IPv4(192, 168, 1, 1), "192.168.1.1"},
		{"big.Int", big.NewInt(9876543210), "9876543210"},
		{"nil big.Int", nilBig, ""},
		{"int", -7, "-7"},
		{"int64", int64(1 << 40), "1099511627776"},
		{"uint", uint(9), "9"},
		{"uint32", uint32(11), "11"},
		{"uint64", uint64(1 << 50), "1125899906842624"},
	}
	for _, tc := range cases {
		if got := StringValue(tc.in); got != tc.want {
			t.Errorf("StringValue(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestUintValueRemainingTypes(t *testing.T) {
	var nilBig *big.Int
	cases := []struct {
		name string
		in   any
		want uint64
		ok   bool
	}{
		{"int", int(12), 12, true},
		{"int32", int32(13), 13, true},
		{"int64", int64(14), 14, true},
		{"uint", uint(15), 15, true},
		{"uint64", uint64(16), 16, true},
		{"negative int32", int32(-2), 0, false},
		{"negative int64", int64(-3), 0, false},
		{"nil big.Int", nilBig, 0, false},
		{"negative big.Int", big.NewInt(-1), 0, false},
	}
	for _, tc := range cases {
		if n, ok := UintValue(tc.in); n != tc.want || ok != tc.ok {
			t.Errorf("UintValue(%s) = %d, %v; want %d, %v", tc.name, n, ok, tc.want, tc.ok)
		}
	}
}

func TestMACAndIPValueRemainingInputs(t *testing.T) {
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"MAC string", MACValue("ab\x00cd"), "61:62:00:63:64"},
		{"MAC empty", MACValue([]byte{}), ""},
		{"MAC int", MACValue(12), ""},
		{"IP string", IPValue(" 10.1.2.3 "), "10.1.2.3"},
		{"IP IPv6", IPValue(net.ParseIP("2001:db8::1")), "2001:db8::1"},
		{"IP IPv6 bytes", IPValue([]byte(net.ParseIP("2001:db8::1"))), "2001:db8::1"},
		{"IP int", IPValue(42), ""},
		{"IP index short", IPFromIndex([]int{10, 0, 0}), ""},
		{"IP index 256", IPFromIndex([]int{10, 0, 0, 256}), ""},
		{"IP index negative", IPFromIndex([]int{10, 0, 0, -1}), ""},
		{"MAC index 256", MACFromIndex([]int{1, 2, 3, 4, 5, 256}), ""},
		{"MAC index negative", MACFromIndex([]int{1, 2, 3, 4, 5, -1}), ""},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}
