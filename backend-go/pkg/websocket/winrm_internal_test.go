package websocket

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/terminal"
)

func TestIsWindowsNode(t *testing.T) {
	withOverrides := nodeapi.NewObject()
	_ = withOverrides.SetJSON("pluginOverrides", map[string]string{"connection": "connection/winrm"})
	invalidOverrides := nodeapi.NewObject()
	_ = invalidOverrides.SetJSON("pluginOverrides", "not-an-object")

	sshPluginOverride := objectWith(map[string]string{"nodeType": "windows"})
	_ = sshPluginOverride.SetJSON("pluginOverrides", map[string]string{"connection": "connection/ssh"})
	sshLegacyOverride := objectWith(map[string]string{"nodeType": "windows"})
	_ = sshLegacyOverride.SetJSON("overrides", map[string]string{"connection": " SSH "})
	sshBeatsWinRM := objectWith(map[string]string{"nodeType": "windows", "connectionProtocol": "winrm"})
	_ = sshBeatsWinRM.SetJSON("pluginOverrides", map[string]string{"connection": "ssh"})

	tests := []struct {
		name string
		node *nodeapi.Object
		want bool
	}{
		{"nil", nil, false},
		{"windows node type", objectWith(map[string]string{"nodeType": "windows"}), true},
		{"winrm connection protocol", objectWith(map[string]string{"connectionProtocol": "WinRM"}), true},
		{"winrm active connection", objectWith(map[string]string{"activeConnection": "connection/winrm"}), true},
		{"winrm plugin override", withOverrides, true},
		{"linux node", objectWith(map[string]string{"nodeType": "linux", "connectionProtocol": "ssh"}), false},
		{"invalid overrides fall through", invalidOverrides, false},
		{"ssh connection protocol wins over windows node type", objectWith(map[string]string{"nodeType": "windows", "connectionProtocol": " SSH "}), false},
		{"ssh active connection wins over windows node type", objectWith(map[string]string{"nodeType": "windows", "activeConnection": "connection/ssh"}), false},
		{"ssh plugin override wins over windows node type", sshPluginOverride, false},
		{"ssh legacy override wins over windows node type", sshLegacyOverride, false},
		{"ssh selection wins over winrm selection", sshBeatsWinRM, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isWindowsNode(tt.node); got != tt.want {
				t.Fatalf("isWindowsNode = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestOpenPTYWindowsNodeUsesInjectedShell(t *testing.T) {
	node := objectWith(map[string]string{"id": "win1", "nodeType": "windows", "ip": "192.0.2.50"})
	fake := newStubPTY()
	var gotFacts plugin.HostFacts
	hub := NewHubWithOptions(HubOptions{
		Resolver: &stubTerminalResolver{node: node},
		FactsResolver: stubFactsResolver{
			facts: plugin.HostFacts{NodeID: "win1", HostRoute: "192.0.2.50", OSFamily: "windows"},
			found: true,
		},
		WindowsShell: func(_ context.Context, facts plugin.HostFacts) (terminal.PTYSession, error) {
			gotFacts = facts
			return fake, nil
		},
	})
	c := newClientForTest(hub)

	res := c.openPTY(context.Background(), "s", "win1", 80, 24)
	if res.err != nil {
		t.Fatalf("openPTY: %v", res.err)
	}
	if res.session != fake {
		t.Fatalf("openPTY session = %T, want the injected WinRM shell", res.session)
	}
	if gotFacts.NodeID != "win1" || gotFacts.HostRoute != "192.0.2.50" {
		t.Fatalf("Windows shell factory received %+v, want the node's facts", gotFacts)
	}
}

func TestOpenPTYWindowsNodeByConnectionProtocol(t *testing.T) {
	node := objectWith(map[string]string{"id": "win2", "connectionProtocol": "winrm", "ip": "192.0.2.51"})
	fake := newStubPTY()
	hub := NewHubWithOptions(HubOptions{
		Resolver:      &stubTerminalResolver{node: node},
		FactsResolver: stubFactsResolver{facts: plugin.HostFacts{NodeID: "win2"}, found: true},
		WindowsShell: func(context.Context, plugin.HostFacts) (terminal.PTYSession, error) {
			return fake, nil
		},
	})
	c := newClientForTest(hub)

	res := c.openPTY(context.Background(), "s", "win2", 80, 24)
	if res.err != nil || res.session != fake {
		t.Fatalf("openPTY = (%T, %v), want the injected WinRM shell", res.session, res.err)
	}
}

func TestOpenPTYWindowsLoopbackNodeNeverGetsLocalShell(t *testing.T) {
	node := objectWith(map[string]string{"id": "winloop", "nodeType": "windows", "ip": "127.0.0.1", "shortName": "winloop"})
	hub := NewHubWithOptions(HubOptions{Resolver: &stubTerminalResolver{node: node}})
	c := newClientForTest(hub)

	res := c.openPTY(context.Background(), "s", "winloop", 80, 24)
	if res.err == nil || !strings.Contains(res.err.Error(), "no interactive WinRM shell") {
		t.Fatalf("openPTY error = %v, want a missing WinRM shell error", res.err)
	}
	if res.session != nil {
		t.Fatal("a Windows node without a WinRM factory was given a session")
	}
}

func TestTerminalStartWindowsNodeWithoutFactorySendsErrorFrames(t *testing.T) {
	node := objectWith(map[string]string{"id": "win1", "nodeType": "windows", "ip": "192.0.2.50"})
	hub := NewHubWithOptions(HubOptions{Resolver: &stubTerminalResolver{node: node}})
	c := newClientForTest(hub)
	c.ctx = context.Background()

	c.handleTerminalStart(ClientWSMessage{SessionID: "s1", Host: "win1"})

	data := nextFrame(t, c)
	if data["type"] != "terminal_data" || !strings.Contains(data["data"].(string), "no interactive WinRM shell") {
		t.Fatalf("first frame = %+v, want terminal_data with the WinRM error", data)
	}
	output := nextFrame(t, c)
	if output["type"] != "terminal_output" {
		t.Fatalf("second frame = %+v, want terminal_output", output)
	}
	exit := nextFrame(t, c)
	if exit["type"] != "terminal_exit" || exit["code"].(float64) != 1 {
		t.Fatalf("third frame = %+v, want terminal_exit with code 1", exit)
	}
}

func TestOpenPTYWindowsNodeExplicitSSHDoesNotUseWindowsShell(t *testing.T) {
	sshOverrideNode := objectWith(map[string]string{"id": "winssh-override", "nodeType": "windows", "ip": "192.0.2.71"})
	_ = sshOverrideNode.SetJSON("pluginOverrides", map[string]string{"connection": "connection/ssh"})

	tests := []struct {
		name string
		node *nodeapi.Object
	}{
		{"connection protocol ssh", objectWith(map[string]string{"id": "winssh-proto", "nodeType": "windows", "ip": "192.0.2.70", "connectionProtocol": "ssh"})},
		{"plugin override ssh", sshOverrideNode},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, _ := tt.node.GetString("id")
			hub := NewHubWithOptions(HubOptions{
				Resolver:      &stubTerminalResolver{node: tt.node},
				FactsResolver: stubFactsResolver{facts: plugin.HostFacts{HostRoute: "127.0.0.1"}, found: true},
				WindowsShell: func(context.Context, plugin.HostFacts) (terminal.PTYSession, error) {
					t.Fatal("Windows shell factory called for a node explicitly on SSH")
					return nil, nil
				},
			})
			c := newClientForTest(hub)

			res := c.openPTY(context.Background(), "s", id, 80, 24)
			if res.err == nil || !strings.Contains(res.err.Error(), "no ssh transport") {
				t.Fatalf("openPTY error = %v, want the existing local-route ssh error", res.err)
			}
			if res.session != nil {
				t.Fatal("openPTY returned a session, want none")
			}
		})
	}
}

func TestOpenPTYWindowsNodeWithoutConnectionSelectionUsesInjectedShell(t *testing.T) {
	node := objectWith(map[string]string{"id": "win-plain", "nodeType": "windows", "ip": "192.0.2.72"})
	fake := newStubPTY()
	called := false
	hub := NewHubWithOptions(HubOptions{
		Resolver:      &stubTerminalResolver{node: node},
		FactsResolver: stubFactsResolver{facts: plugin.HostFacts{NodeID: "win-plain", HostRoute: "192.0.2.72", OSFamily: "windows"}, found: true},
		WindowsShell: func(context.Context, plugin.HostFacts) (terminal.PTYSession, error) {
			called = true
			return fake, nil
		},
	})
	c := newClientForTest(hub)

	res := c.openPTY(context.Background(), "s", "win-plain", 80, 24)
	if res.err != nil || res.session != fake || !called {
		t.Fatalf("openPTY = (%T, %v), want the injected Windows shell", res.session, res.err)
	}
}

func TestOpenPTYLinuxNodeDoesNotUseWindowsShell(t *testing.T) {
	node := objectWith(map[string]string{"id": "lin1", "nodeType": "linux", "ip": "192.0.2.60"})
	hub := NewHubWithOptions(HubOptions{
		Resolver:      &stubTerminalResolver{node: node},
		FactsResolver: stubFactsResolver{facts: plugin.HostFacts{HostRoute: "127.0.0.1"}, found: true},
		WindowsShell: func(context.Context, plugin.HostFacts) (terminal.PTYSession, error) {
			t.Fatal("Windows shell factory called for a Linux node")
			return nil, nil
		},
	})
	c := newClientForTest(hub)

	res := c.openPTY(context.Background(), "s", "lin1", 80, 24)
	if res.err == nil || !strings.Contains(res.err.Error(), "no ssh transport") {
		t.Fatalf("openPTY error = %v, want the existing local-route ssh error", res.err)
	}
}
