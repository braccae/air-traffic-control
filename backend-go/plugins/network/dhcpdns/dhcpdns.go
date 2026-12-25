// Package dhcpdns is the compile-time `network/dhcpdns` plugin. It reads DHCP
// leases and local DNS records from a dnsmasq leases file and/or the Pi-hole v6
// HTTP API, and applies guarded Pi-hole mutations (local DNS records and
// blocking state).
//
// Read policy: every configured source keeps its own real error in the payload
// and Read only fails when every configured source failed. Nothing is
// fabricated: a missing leases file or an unreachable API is reported as such.
//
// Secret policy: the Pi-hole API token is a write-only settings secret. It is
// sent once to /api/auth, kept only in memory for the session, and redacted
// from every error string.
package dhcpdns

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

const (
	// PluginID is the canonical identifier of the DHCP/DNS plugin.
	PluginID = "network/dhcpdns"

	// SettingsPageID is the datacenter settings page contributed by this
	// plugin. It is also the key the framework persists values under.
	SettingsPageID = PluginID

	// DefaultDnsmasqLeaseFile is the Debian/Ubuntu dnsmasq leases path. Fedora
	// uses /var/lib/dnsmasq/dnsmasq.leases and Pi-hole uses
	// /etc/pihole/dhcp.leases, so the field stays configurable.
	DefaultDnsmasqLeaseFile = "/var/lib/misc/dnsmasq.leases"
)

// Settings field keys for the DHCP & DNS datacenter page.
const (
	FieldDnsmasqLeaseFile = "dnsmasqLeaseFile"
	FieldPiHoleBaseURL    = "piholeBaseURL"
	FieldPiHoleAPIToken   = "piholeAPIToken"
)

var (
	_ plugin.Plugin                      = (*Plugin)(nil)
	_ plugin.Reader                      = (*Plugin)(nil)
	_ plugin.Actor                       = (*Plugin)(nil)
	_ plugin.SettingsPageProvider        = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin        = (*Plugin)(nil)
	_ newapi.ManagementPlugin            = (*Plugin)(nil)
	_ newapi.CategorizedSettingsProvider = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin implements DHCP/DNS visibility and guarded Pi-hole mutations.
type Plugin struct{}

// New creates the plugin instance registered at init time.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindNetwork,
		Name:        "dhcpdns",
		Label:       "DHCP & DNS",
		Icon:        "dns",
		Description: "DHCP leases, local DNS records and blocklist state from dnsmasq and Pi-hole, with guarded Pi-hole mutations",
		Order:       40,
	}
}

func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

// Requirements is empty: increment 1 only reads existing services and never
// installs dnsmasq or Pi-hole on a host.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{}
}

func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(p.Meta().Kind)
}

func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "leases",
		Description: p.Meta().Description,
	}
}

// CategorizedSettingsPage declares the datacenter-wide DHCP/DNS source
// configuration. The API token is a write-only secret field.
func (p *Plugin) CategorizedSettingsPage() newapi.CategorizedSettingsPage {
	meta := p.Meta()
	return settingsframework.NewPageBuilder(SettingsPageID, "DHCP & DNS Sources").
		WithIcon(meta.Icon).
		WithCategory(string(meta.Kind)).
		WithScope(newapi.SettingsScopeDatacenter).
		WithOrder(meta.Order).
		WithDescription("Where ATC reads DHCP leases and DNS records from. Leave a source empty to skip it.").
		StringField(
			FieldDnsmasqLeaseFile,
			"dnsmasq Lease File",
			DefaultDnsmasqLeaseFile,
			settingsframework.WithPlaceholder("/var/lib/misc/dnsmasq.leases"),
			settingsframework.WithDescription("Absolute path of the dnsmasq leases file read on each host. Missing files are reported per host, never invented."),
		).
		StringField(
			FieldPiHoleBaseURL,
			"Pi-hole Base URL",
			"",
			settingsframework.WithPlaceholder("http://pi.hole"),
			settingsframework.WithDescription("Absolute http(s) URL of the Pi-hole v6 web API. Leave empty to disable the HTTP source."),
		).
		SecretField(
			FieldPiHoleAPIToken,
			"Pi-hole API Token",
			settingsframework.WithPlaceholder("application password"),
			settingsframework.WithDescription("Pi-hole application password (Settings > API). Write-only: it is never returned by the API or written to logs."),
		).
		BuildCategorized()
}

func (p *Plugin) SettingsPage() plugin.SettingsPage {
	return p.CategorizedSettingsPage().SettingsPage
}

// settings is the resolved configuration used by Read and Compile.
type settings struct {
	dnsmasqLeaseFile string
	piholeBaseURL    string
	piholeToken      string
}

// resolveSettings merges persisted values with schema defaults. The token is
// read through SecretValue so a stored mask is never mistaken for a secret.
func resolveSettings(adapter *settingsframework.StoreAdapter) settings {
	cfg := settings{
		dnsmasqLeaseFile: adapter.StringOrDefault(SettingsPageID, FieldDnsmasqLeaseFile, DefaultDnsmasqLeaseFile),
		piholeBaseURL:    adapter.StringOrDefault(SettingsPageID, FieldPiHoleBaseURL, ""),
	}
	if token, ok := adapter.SecretValue(SettingsPageID, FieldPiHoleAPIToken); ok {
		cfg.piholeToken = token
	}
	return cfg
}

// newHTTPClient returns the bounded client used for Pi-hole API calls.
func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: piHoleAPITimeout,
		// Refuse redirects so a Pi-hole 3xx cannot forward the request (and its
		// session/CSRF headers) to an unintended target.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	cfg := resolveSettings(settingsframework.NewStoreAdapter(nil))
	if cfg.piholeBaseURL != "" {
		return plugin.Detection{
			Detected: true,
			Status:   "Pi-hole API configured",
			Details:  "HTTP source ready",
		}, nil
	}
	if r == nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: "runner is nil"}, nil
	}
	out, err := r.RunCommand(ctx, "test -f "+shellQuote(cfg.dnsmasqLeaseFile)+" && echo present || true")
	if err != nil {
		return plugin.Detection{Detected: false, Status: "OFFLINE", Error: err.Error()}, nil
	}
	if strings.TrimSpace(out) == "present" {
		return plugin.Detection{
			Detected: true,
			Status:   "dnsmasq leases present",
			Details:  cfg.dnsmasqLeaseFile,
		}, nil
	}
	return plugin.Detection{
		Detected: false,
		Status:   "UNAVAILABLE",
		Error:    fmt.Sprintf("no dnsmasq leases file at %s and no Pi-hole base URL configured", cfg.dnsmasqLeaseFile),
	}, nil
}

func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	return readSnapshot(ctx, r, resolveSettings(settingsframework.NewStoreAdapter(nil)), newHTTPClient())
}
