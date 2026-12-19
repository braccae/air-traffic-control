package nodeapi

import (
	"strings"
	"testing"
)

// TestBuildConnectNetworkVlanWithCidr covers the VLAN address-assignment step
// that only runs when a CIDR is supplied.
func TestBuildConnectNetworkVlanWithCidr(t *testing.T) {
	vlanID := 42
	cmd, err := BuildConnectNetworkCommand(ConnectNetworkInput{
		Type:   "vlan",
		Name:   "eth0.42",
		Parent: "eth0",
		Cidr:   "10.20.30.40/24",
		VlanID: &vlanID,
	})
	if err != nil {
		t.Fatalf("BuildConnectNetworkCommand: %v", err)
	}
	if !strings.Contains(cmd, "ip addr add 10.20.30.40/24 dev eth0.42") {
		t.Errorf("command = %q, want the VLAN address assignment", cmd)
	}
}

// TestBuildFirewallAddCommandFirewalldDefaults covers the "any" defaults for
// source and in-interface in the firewalld rich-rule builder.
func TestBuildFirewallAddCommandFirewalldDefaults(t *testing.T) {
	cmd, err := BuildFirewallAddCommand(FirewallRuleInput{
		Plugin:   "firewalld",
		Zone:     "public",
		Port:     "8080",
		Protocol: "tcp",
		Policy:   "ACCEPT",
	})
	if err != nil {
		t.Fatalf("BuildFirewallAddCommand: %v", err)
	}
	if !strings.Contains(cmd, "firewall-cmd") {
		t.Errorf("command = %q, want a firewalld command", cmd)
	}

	// A non-ACCEPT policy forces the rich-rule branch, which renders both
	// defaults explicitly.
	rich, err := BuildFirewallAddCommand(FirewallRuleInput{
		Plugin:   "firewalld",
		Zone:     "public",
		Port:     "8080",
		Protocol: "tcp",
		Policy:   "DROP",
	})
	if err != nil {
		t.Fatalf("BuildFirewallAddCommand(rich): %v", err)
	}
	if !strings.Contains(rich, "drop") {
		t.Errorf("rich command = %q, want the policy", rich)
	}
}

// TestGenerateSmbShareBlockRejectsUnsafeAtUser covers the SanitizeUsername
// failure for @group entries in valid users.
func TestGenerateSmbShareBlockRejectsUnsafeAtUser(t *testing.T) {
	_, err := GenerateSmbShareBlock(SmbShareConfig{
		Name:       "data",
		Path:       "/srv/data",
		ValidUsers: "@bad!user",
	})
	if err == nil || !strings.Contains(err.Error(), "Invalid username") {
		t.Fatalf("error = %v, want the username validation failure", err)
	}
}

// TestGenerateSmbShareBlockSkipsEmptyValidUserToken covers the empty token a
// leading separator produces in the valid-users list.
func TestGenerateSmbShareBlockSkipsEmptyValidUserToken(t *testing.T) {
	block, err := GenerateSmbShareBlock(SmbShareConfig{
		Name:       "data",
		Path:       "/srv/data",
		ValidUsers: ",alice",
	})
	if err != nil {
		t.Fatalf("GenerateSmbShareBlock: %v", err)
	}
	if !strings.Contains(block, "valid users = alice") {
		t.Errorf("block = %q, want only the non-empty user", block)
	}
}
