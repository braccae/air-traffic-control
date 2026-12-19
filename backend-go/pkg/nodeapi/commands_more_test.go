package nodeapi

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestNatForwardCommandRejectsBadInput(t *testing.T) {
	cases := []FirewallRuleInput{
		{Port: "not-a-port", Toport: "80"},
		{Port: "8080", Toport: "not-a-port"},
		{Port: "8000-8010", Toport: "80"},
		{Port: "8080", Toport: "80", Protocol: "bogus"},
		{Port: "8080", Toport: "80", Protocol: "icmp"},
		{Port: "8080", Toport: "80", Toaddr: "not-an-ip"},
	}
	for _, rule := range cases {
		if _, err := natForwardCommand("nftables", rule); err == nil {
			t.Errorf("natForwardCommand(%+v) returned no error", rule)
		}
	}

	cmd, err := natForwardCommand("iptables", FirewallRuleInput{Port: "8080", Toport: "80", Toaddr: "10.0.0.5", Protocol: "udp"})
	if err != nil {
		t.Fatalf("iptables forward: %v", err)
	}
	if !strings.Contains(cmd, "-j DNAT --to-destination 10.0.0.5:80") || !strings.Contains(cmd, "-d 10.0.0.5") {
		t.Errorf("iptables forward command = %q", cmd)
	}
}

func TestBuildFirewallAddCommandBranches(t *testing.T) {
	if _, err := BuildFirewallAddCommand(FirewallRuleInput{Plugin: "nftables"}); err == nil {
		t.Error("raw flavour without toport must be rejected")
	}
	if _, err := BuildFirewallAddCommand(FirewallRuleInput{Plugin: "nftables", Port: "8080", Toport: "80"}); err != nil {
		t.Errorf("raw forward: %v", err)
	}
	if _, err := BuildFirewallAddCommand(FirewallRuleInput{Protocol: "bogus"}); err == nil {
		t.Error("invalid protocol must be rejected")
	}
	if _, err := BuildFirewallAddCommand(FirewallRuleInput{Port: "bad", Toport: "80"}); err == nil {
		t.Error("invalid forward port must be rejected")
	}
	if _, err := BuildFirewallAddCommand(FirewallRuleInput{Port: "8080", Toport: "bad"}); err == nil {
		t.Error("invalid forward toport must be rejected")
	}

	cmd, err := BuildFirewallAddCommand(FirewallRuleInput{Port: "8080", Toport: "80", Toaddr: "10.0.0.5"})
	if err != nil || !strings.Contains(cmd, "toaddr=10.0.0.5") {
		t.Errorf("forward with toaddr = %q, %v", cmd, err)
	}

	cmd, err = BuildFirewallAddCommand(FirewallRuleInput{Service: "http"})
	if err != nil || !strings.Contains(cmd, "--add-service=http") {
		t.Errorf("service rule = %q, %v", cmd, err)
	}

	// ICMP rich rule.
	cmd, err = BuildFirewallAddCommand(FirewallRuleInput{Protocol: "icmp", Port: "8080"})
	if err != nil || !strings.Contains(cmd, "protocol value=") {
		t.Errorf("icmp rich rule = %q, %v", cmd, err)
	}

	// A malformed port inside a rich rule falls back to the raw value.
	cmd, err = BuildFirewallAddCommand(FirewallRuleInput{Source: "10.0.0.0/8", Port: "not-a-port"})
	if err != nil || !strings.Contains(cmd, `port port="not-a-port"`) {
		t.Errorf("rich rule with raw port = %q, %v", cmd, err)
	}

	// Rich rule with an inbound interface appends an interface clause.
	cmd, err = BuildFirewallAddCommand(FirewallRuleInput{Source: "10.0.0.1", InInterface: "eth0"})
	if err != nil || !strings.Contains(cmd, "--add-interface=eth0") {
		t.Errorf("rich rule with interface = %q, %v", cmd, err)
	}

	// Legacy rule with a malformed port keeps the raw value.
	cmd, err = BuildFirewallAddCommand(FirewallRuleInput{Port: "not-a-port"})
	if err != nil || !strings.Contains(cmd, "not-a-port/tcp") {
		t.Errorf("legacy raw port = %q, %v", cmd, err)
	}
	// Empty port defaults to 80 and an interface is appended.
	cmd, err = BuildFirewallAddCommand(FirewallRuleInput{InInterface: "eth0"})
	if err != nil || !strings.Contains(cmd, "--add-port=80/tcp") || !strings.Contains(cmd, "--add-interface=eth0") {
		t.Errorf("legacy defaults = %q, %v", cmd, err)
	}
}

func TestBuildFirewallDeleteCommandBranches(t *testing.T) {
	rich := `rule family="ipv4" port port="8080" protocol="tcp" accept`
	encoded := base64.StdEncoding.EncodeToString([]byte(rich))

	cases := []struct {
		in   FirewallDeleteInput
		want string
	}{
		{FirewallDeleteInput{RawRule: rich}, "--remove-rich-rule='" + rich + "'"},
		{FirewallDeleteInput{RuleID: "rich:" + encoded}, "--remove-rich-rule='" + rich + "'"},
		{FirewallDeleteInput{RuleID: "svc:http"}, "--remove-service=http"},
		{FirewallDeleteInput{Service: "https"}, "--remove-service=https"},
		{FirewallDeleteInput{RuleID: "8080", Protocol: "udp"}, "--remove-port=8080/udp"},
	}
	for _, tc := range cases {
		cmd, err := BuildFirewallDeleteCommand(tc.in)
		if err != nil {
			t.Errorf("BuildFirewallDeleteCommand(%+v): %v", tc.in, err)
			continue
		}
		if !strings.Contains(cmd, tc.want) {
			t.Errorf("BuildFirewallDeleteCommand(%+v) = %q, want %q", tc.in, cmd, tc.want)
		}
	}
}

func TestShareSanitizersAndBuilders(t *testing.T) {
	if _, err := SanitizePath(""); err == nil {
		t.Error("empty path must be rejected")
	}
	if _, err := SanitizePath("relative/path"); err == nil {
		t.Error("relative path must be rejected")
	}
	if _, err := SanitizePath("/srv/a;rm -rf"); err == nil {
		t.Error("shell metacharacters must be rejected")
	}
	if got, err := SanitizePath("/srv//data/"); err != nil || got != "/srv/data/" {
		t.Errorf("SanitizePath normalization = %q, %v", got, err)
	}

	for _, name := range []string{"", strings.Repeat("a", 81), "global", "bad*name"} {
		if _, err := SanitizeShareName(name); err == nil {
			t.Errorf("SanitizeShareName(%q) returned no error", name)
		}
	}
	if got, err := SanitizeShareName(" media "); err != nil || got != "media" {
		t.Errorf("SanitizeShareName(media) = %q, %v", got, err)
	}

	if got, err := SanitizeNfsClient(""); err != nil || got != "*" {
		t.Errorf("empty NFS client = %q, %v", got, err)
	}
	if got, err := SanitizeNfsClient("10.0.0.0/8 host"); err != nil || got != "10.0.0.0/8 host" {
		t.Errorf("multi NFS client = %q, %v", got, err)
	}
	if _, err := SanitizeNfsClient("bad client!"); err == nil {
		t.Error("invalid NFS client must be rejected")
	}

	if got, err := SanitizeNfsOptions(""); err != nil || !strings.Contains(got, "no_root_squash") {
		t.Errorf("default NFS options = %q, %v", got, err)
	}
	if got, err := SanitizeNfsOptions("rw, ,sync"); err != nil || got != "rw,sync" {
		t.Errorf("NFS options trimming = %q, %v", got, err)
	}
	if _, err := SanitizeNfsOptions("rw;bad"); err == nil {
		t.Error("invalid NFS option must be rejected")
	}

	if _, err := GenerateNfsExportLine(NfsShareConfig{Path: "relative", Client: "*"}); err == nil {
		t.Error("bad path must fail export line generation")
	}
	if _, err := GenerateNfsExportLine(NfsShareConfig{Path: "/srv", Client: "bad client!"}); err == nil {
		t.Error("bad client must fail export line generation")
	}
	if _, err := GenerateNfsExportLine(NfsShareConfig{Path: "/srv", Options: "rw;bad"}); err == nil {
		t.Error("bad options must fail export line generation")
	}

	if _, err := GenerateSmbShareBlock(SmbShareConfig{Name: "bad*name", Path: "/srv"}); err == nil {
		t.Error("bad share name must fail SMB block generation")
	}
	if _, err := GenerateSmbShareBlock(SmbShareConfig{Name: "media", Path: "relative"}); err == nil {
		t.Error("bad path must fail SMB block generation")
	}
	noBrowse := false
	block, err := GenerateSmbShareBlock(SmbShareConfig{
		Name: "media", Path: "/srv/media", Comment: "line1\nline2",
		ReadOnly: true, GuestOk: true, Browseable: &noBrowse, ValidUsers: "@admins bob",
	})
	if err != nil {
		t.Fatalf("GenerateSmbShareBlock: %v", err)
	}
	for _, want := range []string{"read only = yes", "guest ok = yes", "browseable = no", "valid users = @admins bob", "comment = line1 line2"} {
		if !strings.Contains(block, want) {
			t.Errorf("SMB block missing %q:\n%s", want, block)
		}
	}
	if _, err := GenerateSmbShareBlock(SmbShareConfig{Name: "media", Path: "/srv", ValidUsers: "@bad user!"}); err == nil {
		t.Error("invalid group member must fail SMB block generation")
	}
	if _, err := GenerateSmbShareBlock(SmbShareConfig{Name: "media", Path: "/srv", ValidUsers: "bad user!"}); err == nil {
		t.Error("invalid user member must fail SMB block generation")
	}

	if _, err := BuildNfsSaveCommand(NfsShareConfig{Path: "relative"}, ""); err == nil {
		t.Error("bad NFS config must fail save command")
	}
	if cmd, err := BuildNfsSaveCommand(NfsShareConfig{Path: "/", Client: "*"}, ""); err != nil || !strings.Contains(cmd, "cockpit-share.exports") {
		t.Errorf("root path save command = %q, %v", cmd, err)
	}
	if _, err := BuildSmbSaveCommand(SmbShareConfig{Name: "media", Path: "/srv"}); err != nil {
		t.Errorf("valid SMB save command: %v", err)
	}
	if _, err := BuildSmbSaveCommand(SmbShareConfig{Name: "", Path: "/srv"}); err == nil {
		t.Error("bad SMB config must fail save command")
	}

	if _, err := BuildUserCreateCommand("bad user"); err == nil {
		t.Error("invalid username must fail useradd")
	}
	if _, err := BuildUserPasswdCommand("bad user", "pw"); err == nil {
		t.Error("invalid username must fail chpasswd")
	}
	if _, err := BuildUserPasswdCommand("bob", ""); err == nil {
		t.Error("empty password must fail chpasswd")
	}
	if _, err := BuildUserPasswdCommand("bob", "line\nbreak"); err == nil {
		t.Error("control characters must fail chpasswd")
	}
	if cmd, err := BuildUserPasswdCommand("bob", "pa'ss"); err != nil || !strings.Contains(cmd, "chpasswd") {
		t.Errorf("quoted password = %q, %v", cmd, err)
	}
	if _, err := BuildSmbPasswdCommand("bad user", "pw"); err == nil {
		t.Error("invalid username must fail smbpasswd")
	}
	if _, err := BuildSmbPasswdCommand("bob", ""); err == nil {
		t.Error("empty password must fail smbpasswd")
	}
	if _, err := BuildSmbPasswdCommand("bob", "line\nbreak"); err == nil {
		t.Error("control characters must fail smbpasswd")
	}
}
