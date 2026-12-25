package vmtemplates

import (
	"errors"
	"net/netip"
	"strings"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

type CloudInitNetwork struct {
	Mode    string   `json:"mode"`
	CIDR    string   `json:"cidr,omitempty"`
	Gateway string   `json:"gateway,omitempty"`
	DNS     []string `json:"dns,omitempty"`
}
type CloudInitRequest struct {
	Hostname          string           `json:"hostname"`
	Username          string           `json:"username"`
	SSHAuthorizedKeys []string         `json:"sshAuthorizedKeys"`
	Packages          []string         `json:"packages,omitempty"`
	Network           CloudInitNetwork `json:"network"`
}
type CloudInit struct {
	UserData      string `json:"userData"`
	NetworkConfig string `json:"networkConfig"`
}

func RenderCloudInit(req CloudInitRequest) (CloudInit, error) {
	hostname, username := strings.TrimSpace(req.Hostname), strings.TrimSpace(req.Username)
	if hostname == "" || len(hostname) > 63 || !hostnameRe.MatchString(hostname) || !usernameRe.MatchString(username) || len(req.SSHAuthorizedKeys) == 0 || len(req.SSHAuthorizedKeys) > 32 {
		return CloudInit{}, invalid("hostname, username, or SSH authorized keys are invalid")
	}
	keys, kErr := normalizeAuthorizedKeys(req.SSHAuthorizedKeys)
	packages, pErr := normalizePackages(req.Packages)
	networkConfig, nErr := renderNetworkConfig(req.Network)
	if err := errors.Join(kErr, pErr, nErr); err != nil {
		return CloudInit{}, err
	}
	return CloudInit{UserData: renderUserData(hostname, username, keys, packages), NetworkConfig: networkConfig}, nil
}
func normalizeAuthorizedKeys(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		fields := strings.Fields(line)
		extra, _, _, _, extraErr := ssh.ParseAuthorizedKey([]byte(strings.Join(fields[min(len(fields), 2):], " ")))
		pub, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
		if line == "" || len(line) > 8192 || hasControlChar(line) || strings.ContainsAny(line, "\r\n") || line != strings.TrimSpace(line) || err != nil || pub == nil || len(options) > 0 || len(strings.TrimSpace(string(rest))) > 0 || (extraErr == nil && extra != nil) {
			return nil, invalid("SSH authorized key must be one valid OpenSSH public key without options")
		}
		out = append(out, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))))
	}
	return out, nil
}
func normalizePackages(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		name := strings.TrimSpace(item)
		if !packageRe.MatchString(name) {
			return nil, invalid("package names must match ^[a-z0-9][a-z0-9+.-]{0,127}$")
		}
		out = append(out, name)
	}
	return out, nil
}
func renderUserData(hostname, username string, keys, packages []string) string {
	doc := map[string]any{"hostname": hostname, "users": []map[string]any{{"name": username, "lock_passwd": true, "ssh_authorized_keys": keys}}, "package_update": len(packages) > 0, "packages": packages}
	raw, _ := yaml.Marshal(doc)
	return "#cloud-config\n" + string(raw)
}
func renderNetworkConfig(n CloudInitNetwork) (string, error) {
	var eth0 map[string]any
	switch strings.ToLower(strings.TrimSpace(n.Mode)) {
	case "", "dhcp":
		if strings.TrimSpace(n.CIDR) != "" || strings.TrimSpace(n.Gateway) != "" || len(n.DNS) > 0 {
			return "", invalid("dhcp network must not set cidr, gateway, or dns")
		}
		eth0 = map[string]any{"dhcp4": true}
	case "static":
		cidr, gateway, dns, err := validateStaticNetwork(n)
		if err != nil {
			return "", err
		}
		eth0 = map[string]any{"addresses": []string{cidr}, "routes": []map[string]any{{"to": "default", "via": gateway}}, "nameservers": map[string]any{"addresses": dns}}
	default:
		return "", invalid("network mode must be dhcp or static")
	}
	raw, _ := yaml.Marshal(map[string]any{"version": 2, "ethernets": map[string]any{"eth0": eth0}})
	return string(raw), nil
}
func validateStaticNetwork(n CloudInitNetwork) (string, string, []string, error) {
	prefix, pErr := netip.ParsePrefix(strings.TrimSpace(n.CIDR))
	gateway, gErr := netip.ParseAddr(strings.TrimSpace(n.Gateway))
	if pErr != nil || !prefix.Addr().Is4() || prefix.Bits() < 1 || prefix.Bits() > 32 || prefix.Addr().IsUnspecified() || gErr != nil || !gateway.Is4() || !prefix.Masked().Contains(gateway) || gateway == prefix.Addr() {
		return "", "", nil, invalid("cidr and gateway must be a valid IPv4 host address and gateway in the same subnet")
	}
	if len(n.DNS) == 0 || len(n.DNS) > 8 {
		return "", "", nil, invalid("dns must contain between 1 and 8 IPv4 addresses")
	}
	dns := make([]string, 0, len(n.DNS))
	for _, raw := range n.DNS {
		addr, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil || !addr.Is4() {
			return "", "", nil, invalid("dns entries must be valid IPv4 addresses")
		}
		dns = append(dns, addr.String())
	}
	return prefix.String(), gateway.String(), dns, nil
}
