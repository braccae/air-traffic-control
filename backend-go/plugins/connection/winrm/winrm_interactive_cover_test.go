package winrm

// Ceiling: statements in winrm.go this file cannot reach, even with the
// fake-server tests below.
//
//   winrm.go:518-519 - the NewClientWithParameters error return is guarded by
//     the transport's Transport(endpoint) failing. buildExecutor builds the
//     endpoint with nil CA certificate, certificate and key, and the only
//     failing input in clientRequest.Transport is a non-empty CACert that is
//     not valid PEM; the NTLM, CredSSP and Kerberos decorators add no other
//     failure. Reaching it would need a production change.
//   winrm.go:739-740 - the interactivePowerShellCommand error return (the
//     call and check on 737-738 do run) is guarded by winshell.EncodedCommand
//     failing, which needs an empty script or a UTF-16 encode error. The script
//     is the non-empty interactivePowerShellScript constant (valid UTF-8), so
//     neither happens.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	winrmlib "github.com/masterzen/winrm"

	"air-traffic-control/backend/pkg/plugin"
)

// WS-Management action URIs the WinRM client puts in the SOAP header of each
// request; the fake server switches on them.
const (
	wsActionCreate  = "http://schemas.xmlsoap.org/ws/2004/09/transfer/Create"
	wsActionCommand = "http://schemas.microsoft.com/wbem/wsman/1/windows/shell/Command"
	wsActionReceive = "http://schemas.microsoft.com/wbem/wsman/1/windows/shell/Receive"
	wsActionSend    = "http://schemas.microsoft.com/wbem/wsman/1/windows/shell/Send"
	wsActionSignal  = "http://schemas.microsoft.com/wbem/wsman/1/windows/shell/Signal"
	wsActionDelete  = "http://schemas.xmlsoap.org/ws/2004/09/transfer/Delete"
)

// wsReply is the canned SOAP answer for one request action.
type wsReply struct {
	action string
	body   string
}

const soapEnvelopeTemplate = `<?xml version="1.0" encoding="utf-8"?>
<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:rsp="http://schemas.microsoft.com/wbem/wsman/1/windows/shell" xmlns:w="http://schemas.dmtf.org/wbem/wsman/1/wsman.xsd">
  <s:Header><a:Action>%s</a:Action></s:Header>
  <s:Body>%s</s:Body>
</s:Envelope>`

func soapReply(action, body string) string {
	return fmt.Sprintf(soapEnvelopeTemplate, action, body)
}

// wsReplies answers the shell lifecycle: open, execute, poll output (done on
// the first poll with one stdout chunk), send stdin, signal and delete.
var wsReplies = map[string]wsReply{
	wsActionCreate: {
		action: "http://schemas.xmlsoap.org/ws/2004/09/transfer/CreateResponse",
		body:   `<rsp:Shell><rsp:ShellId>shell-cover-1</rsp:ShellId></rsp:Shell>`,
	},
	wsActionCommand: {
		action: "http://schemas.microsoft.com/wbem/wsman/1/windows/shell/CommandResponse",
		body:   `<rsp:CommandResponse><rsp:CommandId>command-cover-1</rsp:CommandId></rsp:CommandResponse>`,
	},
	wsActionReceive: {
		action: "http://schemas.microsoft.com/wbem/wsman/1/windows/shell/ReceiveResponse",
		body: `<rsp:ReceiveResponse>` +
			`<rsp:Stream Name="stdout" CommandId="command-cover-1">aW50ZXJhY3RpdmUgb3V0cHV0Cg==</rsp:Stream>` +
			`<rsp:CommandState CommandId="command-cover-1" State="http://schemas.microsoft.com/wbem/wsman/1/windows/shell/CommandState/Done"><rsp:ExitCode>0</rsp:ExitCode></rsp:CommandState>` +
			`</rsp:ReceiveResponse>`,
	},
	wsActionSend: {
		action: "http://schemas.microsoft.com/wbem/wsman/1/windows/shell/SendResponse",
		body:   `<rsp:SendResponse/>`,
	},
	wsActionSignal: {
		action: "http://schemas.microsoft.com/wbem/wsman/1/windows/shell/SignalResponse",
		body:   `<rsp:SignalResponse/>`,
	},
	wsActionDelete: {
		action: "http://schemas.xmlsoap.org/ws/2004/09/transfer/DeleteResponse",
		body:   "",
	},
}

// wsActionOf finds which WS-Management action a SOAP request carries.
func wsActionOf(body string) string {
	for _, action := range []string{wsActionCreate, wsActionCommand, wsActionReceive, wsActionSend, wsActionSignal, wsActionDelete} {
		if strings.Contains(body, action) {
			return action
		}
	}
	return ""
}

// winrmFakeServer is a minimal offline WinRM SOAP endpoint: it answers the
// shell actions the Go client sends, records them, and can be told to fail
// selected actions with an HTTP 500 fault.
type winrmFakeServer struct {
	ts   *httptest.Server
	mu   sync.Mutex
	got  []string
	fail map[string]bool
}

func newWinRMFakeServer(t *testing.T, fail ...string) *winrmFakeServer {
	t.Helper()
	f := &winrmFakeServer{fail: map[string]bool{}}
	for _, action := range fail {
		f.fail[action] = true
	}
	f.ts = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.ts.Close)
	return f
}

// hostFacts points the WinRM plugin at the fake server over plain HTTP.
func (f *winrmFakeServer) hostFacts(t *testing.T) plugin.HostFacts {
	t.Helper()
	u, err := url.Parse(f.ts.URL)
	if err != nil {
		t.Fatalf("parse fake server URL %q: %v", f.ts.URL, err)
	}
	return plugin.HostFacts{
		HostRoute: "127.0.0.1",
		OSFamily:  "windows",
		Overrides: map[string]string{
			OverrideWinRMPort:  u.Port(),
			OverridePassword:   "pw",
			OverrideAuthMethod: AuthBasic,
		},
	}
}

func (f *winrmFakeServer) count(action string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, got := range f.got {
		if got == action {
			n++
		}
	}
	return n
}

func (f *winrmFakeServer) handle(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	action := wsActionOf(string(raw))
	f.mu.Lock()
	f.got = append(f.got, action)
	fail := f.fail[action]
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/soap+xml;charset=UTF-8")
	reply, ok := wsReplies[action]
	if !ok || fail {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, soapReply(
			"http://schemas.dmtf.org/wbem/wsman/1/wsman/fault",
			`<s:Fault><s:Code><s:Value>s:Receiver</s:Value></s:Code><s:Reason><s:Text xml:lang="en-US">fake WinRM fault</s:Text></s:Reason></s:Fault>`,
		))
		return
	}
	_, _ = io.WriteString(w, soapReply(reply.action, reply.body))
}

// TestBuildExecutorDialClosureReachesFakeServer covers winrm.go:513-514: the
// params.Dial closure only runs when the client actually dials, so CreateShell
// is driven through the injected HTTP transport to the local server.
func TestBuildExecutorDialClosureReachesFakeServer(t *testing.T) {
	srv := newWinRMFakeServer(t)
	p := New()
	exec, err := p.buildExecutor(srv.hostFacts(t))
	if err != nil {
		t.Fatalf("buildExecutor: %v", err)
	}
	client, ok := exec.(*winrmlib.Client)
	if !ok {
		t.Fatalf("buildExecutor returned %T, want *winrm.Client", exec)
	}
	shell, err := client.CreateShell()
	if err != nil {
		t.Fatalf("CreateShell through params.Dial: %v", err)
	}
	if err := shell.Close(); err != nil {
		t.Fatalf("shell.Close: %v", err)
	}
	if got := srv.count(wsActionCreate); got != 1 {
		t.Fatalf("Create requests = %d, want 1", got)
	}
	if got := srv.count(wsActionDelete); got != 1 {
		t.Fatalf("Delete requests = %d, want 1", got)
	}
}

// TestWinRMShellAndCommandAdapters covers winrmCommand's Stdin/Stdout/Stderr/
// Close (winrm.go:659-662) and winrmShell's ExecuteWithContext success arm and
// Close (winrm.go:668-675) against a real library command backed by the fake
// server.
func TestWinRMShellAndCommandAdapters(t *testing.T) {
	srv := newWinRMFakeServer(t)
	p := New()
	exec, err := p.buildExecutor(srv.hostFacts(t))
	if err != nil {
		t.Fatalf("buildExecutor: %v", err)
	}
	shell, err := exec.(*winrmlib.Client).CreateShell()
	if err != nil {
		t.Fatalf("CreateShell: %v", err)
	}
	adapter := &winrmShell{shell: shell}

	cmd, err := adapter.ExecuteWithContext(context.Background(), "powershell -EncodedCommand AAAA")
	if err != nil {
		t.Fatalf("ExecuteWithContext: %v", err)
	}
	if cmd.Stdin() == nil || cmd.Stdout() == nil || cmd.Stderr() == nil {
		t.Fatal("adapter returned a command with a nil stream")
	}
	if _, err := cmd.Stdin().Write([]byte("Get-Date\r")); err != nil {
		t.Fatalf("stdin write: %v", err)
	}
	out, err := io.ReadAll(cmd.Stdout())
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	if string(out) != "interactive output\n" {
		t.Fatalf("stdout = %q, want %q", out, "interactive output\n")
	}
	if err := cmd.Close(); err != nil {
		t.Fatalf("command Close: %v", err)
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("shell Close: %v", err)
	}

	if got := srv.count(wsActionSend); got == 0 {
		t.Fatal("stdin was not forwarded to the server")
	}
	if got := srv.count(wsActionSignal); got != 1 {
		t.Fatalf("Signal requests = %d, want 1", got)
	}
	if got := srv.count(wsActionDelete); got != 1 {
		t.Fatalf("Delete requests = %d, want 1", got)
	}
}

// TestOpenWinRMShellAgainstFakeServer covers the success arm of openWinRMShell
// (winrm.go:741-751): a real client creates the shell, starts the encoded
// interactive command and hands both adapters back.
func TestOpenWinRMShellAgainstFakeServer(t *testing.T) {
	srv := newWinRMFakeServer(t)
	p := New()
	session, err := p.openWinRMShell(context.Background(), srv.hostFacts(t))
	if err != nil {
		t.Fatalf("openWinRMShell: %v", err)
	}
	if session.cmd == nil || session.shell == nil {
		t.Fatalf("openWinRMShell returned an incomplete session: %+v", session)
	}
	if _, err := io.ReadAll(session.cmd.Stdout()); err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	if err := session.cmd.Close(); err != nil {
		t.Fatalf("command Close: %v", err)
	}
	if err := session.shell.Close(); err != nil {
		t.Fatalf("shell Close: %v", err)
	}
	if got := srv.count(wsActionCommand); got != 1 {
		t.Fatalf("Command requests = %d, want 1", got)
	}
	if got := srv.count(wsActionDelete); got != 1 {
		t.Fatalf("Delete requests = %d, want 1", got)
	}
}

// TestOpenWinRMShellCreateShellError covers winrm.go:743-744: a shell-open
// fault surfaces as a "create shell" error.
func TestOpenWinRMShellCreateShellError(t *testing.T) {
	srv := newWinRMFakeServer(t, wsActionCreate)
	p := New()
	if _, err := p.openWinRMShell(context.Background(), srv.hostFacts(t)); err == nil || !strings.Contains(err.Error(), "create shell") {
		t.Fatalf("openWinRMShell = %v, want a create shell error", err)
	}
}

// TestOpenWinRMShellExecuteError covers winrm.go:748-750: when the command
// cannot start, the freshly created shell is deleted before the error returns.
func TestOpenWinRMShellExecuteError(t *testing.T) {
	srv := newWinRMFakeServer(t, wsActionCommand)
	p := New()
	if _, err := p.openWinRMShell(context.Background(), srv.hostFacts(t)); err == nil || !strings.Contains(err.Error(), "start PowerShell") {
		t.Fatalf("openWinRMShell = %v, want a start PowerShell error", err)
	}
	if got := srv.count(wsActionDelete); got != 1 {
		t.Fatalf("Delete requests = %d, want 1 (the shell must be closed on failure)", got)
	}
}
