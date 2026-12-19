// Package cloudflaremesh is ATC's Cloudflare Mesh connection provider. Mesh
// runs as the Cloudflare One Client on the host and installs ordinary OS routes,
// so this plugin rides the host's Mesh route for SSH (delegating to the SSH
// transport) and adds Cloudflare-side status inspection plus declarative node,
// route and enrollment management.
package cloudflaremesh

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
)

var (
	_ plugin.Plugin                      = (*Plugin)(nil)
	_ plugin.Dialer                      = (*Plugin)(nil)
	_ plugin.Reader                      = (*Plugin)(nil)
	_ plugin.Actor                       = (*Plugin)(nil)
	_ plugin.SSHClientProvider           = (*Plugin)(nil)
	_ plugin.SettingsPageProvider        = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin        = (*Plugin)(nil)
	_ newapi.ManagementPlugin            = (*Plugin)(nil)
	_ newapi.CategorizedSettingsProvider = (*Plugin)(nil)
	_ newapi.ContextMenuProvider         = (*Plugin)(nil)
	_ newapi.TaskCompileProvider         = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// SettingsPageID is the route slug of the Cloudflare Mesh settings page and the
// plugin's registry ID.
const SettingsPageID = "connection/cloudflaremesh"

// Settings field names.
const (
	FieldAccountID = "cloudflare_account_id"
	FieldAPIToken  = "cloudflare_api_token"
	FieldTeamName  = "cloudflare_team_name"
	FieldNodeName  = "mesh_node_name"
)

// Environment variables. The API token and connector token are read from the
// environment by queued Ansible tasks too, so they are never persisted in the
// queue database.
const (
	EnvAPIToken       = "CLOUDFLARE_API_TOKEN"
	EnvAPITokenAlias  = "CF_API_TOKEN"
	EnvAccountID      = "CLOUDFLARE_ACCOUNT_ID"
	EnvTeamName       = "CLOUDFLARE_TEAM_NAME"
	EnvConnectorToken = "CLOUDFLARE_MESH_CONNECTOR_TOKEN"
)

// Host override keys understood by Compatible/effectiveSettings.
const (
	OverrideNodeName = "mesh_node_name"
	OverrideProvider = "mesh_provider"
	OverrideMesh     = "cloudflare_mesh"
)

// Plugin implements the Cloudflare Mesh connection provider.
type Plugin struct{}

// New returns a Cloudflare Mesh connection plugin.
func New() *Plugin { return &Plugin{} }

// Meta returns plugin metadata.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          SettingsPageID,
		Kind:        plugin.KindConnection,
		Name:        "cloudflaremesh",
		Label:       "Cloudflare Mesh",
		Icon:        "cloud_queue",
		Description: "Cloudflare Mesh private networking via the Cloudflare One Client, with node, route and enrollment management through the Ansible queue",
		Order:       6,
	}
}

// Compatible reports whether this plugin serves the host. Cloudflare Mesh IPs
// (100.96.0.0/12) sit inside Tailscale's CGNAT range, so an address alone can
// never prove which mesh a host belongs to: the node must select this plugin
// explicitly (connection override or mesh_provider=cloudflare).
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	if h.ActiveConnection == p.Meta().ID {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(h.Overrides[OverrideProvider])) {
	case "cloudflare", "cloudflare-mesh", "cloudflaremesh":
		return true
	}
	if strings.EqualFold(strings.TrimSpace(h.Overrides[OverrideMesh]), "true") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(h.Overrides["connection"]), p.Meta().ID)
}

// Requirements declares the Cloudflare One Client package. cloudflare-mesh is
// distributed only from Cloudflare's apt/dnf repositories; other package
// managers are reported unsupported rather than silently skipped.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{
		HostPackages: map[string][]string{
			"apt": {"cloudflare-mesh"},
			"dnf": {"cloudflare-mesh"},
		},
		ControllerCollections: []string{"ansible.builtin"},
	}
}

// CollectionSchedule returns the standard connection polling and cache TTL
// schedule (60s), matching the Tailscale connection plugin.
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(p.Meta().Kind)
}

// CollectionSchema documents the v2 payload structure emitted by Read.
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v2",
		RootKey:     "connection",
		Description: p.Meta().Description,
	}
}

// CategorizedSettingsPage declares the datacenter-wide Cloudflare Mesh settings.
// The API token is a write-only secret: the framework masks it in every
// response and it is only ever sent to api.cloudflare.com.
func (p *Plugin) CategorizedSettingsPage() newapi.CategorizedSettingsPage {
	return settingsframework.NewPageBuilder(SettingsPageID, "Cloudflare Mesh").
		WithIcon(p.Meta().Icon).
		WithCategory(string(p.Meta().Kind)).
		WithScope(newapi.SettingsScopeDatacenter).
		WithOrder(16).
		WithDescription("Cloudflare account, API token and Mesh node identity used to inspect and manage Cloudflare Mesh participants. "+
			"The API token is write-only and masked in every API response.").
		StringField(
			FieldAccountID,
			"Cloudflare Account ID",
			"",
			settingsframework.WithPlaceholder("023e105f4ecef8ad9ca31a8372d0c353"),
			settingsframework.WithDescription("Account that owns the Mesh network. Falls back to CLOUDFLARE_ACCOUNT_ID."),
		).
		SecretField(
			FieldAPIToken,
			"Cloudflare API Token",
			settingsframework.WithDescription("Used for read-only Mesh status, peer and route inspection. "+
				"Queued mutations resolve the token from the daemon environment (CLOUDFLARE_API_TOKEN) so it is never written to the queue database. Write-only and masked."),
		).
		StringField(
			FieldTeamName,
			"Zero Trust Team Name",
			"",
			settingsframework.WithPlaceholder("acme"),
			settingsframework.WithDescription("Optional. Renders the Mesh service identity warp_connector@<team>.cloudflareaccess.com. Falls back to CLOUDFLARE_TEAM_NAME."),
		).
		StringField(
			FieldNodeName,
			"Mesh Node Name",
			"",
			settingsframework.WithPlaceholder("web-server"),
			settingsframework.WithDescription("Cloudflare Mesh node name that maps this host to its API identity. Defaults to the host's short hostname. "+
				"A per-host mesh_node_name override wins."),
		).
		BuildCategorized()
}

// SettingsPage returns the legacy settings page view of the categorized page.
func (p *Plugin) SettingsPage() plugin.SettingsPage {
	return p.CategorizedSettingsPage().SettingsPage
}

// meshSettings is the effective Cloudflare configuration for one host.
type meshSettings struct {
	AccountID string
	APIToken  string
	TeamName  string
	NodeName  string
}

// effectiveSettings resolves settings with this precedence per field:
// explicit settings page value, then environment, then per-host override for
// the node name. Secrets are never logged.
func (p *Plugin) effectiveSettings(h plugin.HostFacts) meshSettings {
	adapter := settingsframework.NewStoreAdapter(nil)
	cfg := meshSettings{
		AccountID: adapter.StringOrDefault(SettingsPageID, FieldAccountID, envFirst(EnvAccountID)),
		TeamName:  adapter.StringOrDefault(SettingsPageID, FieldTeamName, envFirst(EnvTeamName)),
		NodeName:  adapter.StringOrDefault(SettingsPageID, FieldNodeName, ""),
	}
	if secret, ok := adapter.SecretValue(SettingsPageID, FieldAPIToken); ok {
		cfg.APIToken = strings.TrimSpace(secret)
	}
	if cfg.APIToken == "" {
		cfg.APIToken = envFirst(EnvAPIToken, EnvAPITokenAlias)
	}
	if h.Overrides != nil {
		if v := strings.TrimSpace(h.Overrides[OverrideNodeName]); v != "" {
			cfg.NodeName = v
		}
	}
	return cfg
}

// envFirst returns the first non-empty environment value among names.
func envFirst(names ...string) string {
	for _, name := range names {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

// Probe inspects the host's Cloudflare One Client. It is detected when the
// client answers; its status word (CONNECTED/DISCONNECTED/...) is reported
// verbatim rather than assumed.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		var err error
		r, err = p.NewRunner(h)
		if err != nil {
			return plugin.Detection{Detected: false, Status: "OFFLINE", Error: err.Error()}, nil
		}
	}

	out, err := r.RunCommand(ctx, warpStatusCommand)
	status := warpStatusFromCommandResult(out, err)
	if !status.Installed {
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    firstNonEmpty(status.Error, "warp-cli is not installed or the Cloudflare One Client daemon is unreachable"),
		}, nil
	}

	word := strings.ToUpper(strings.TrimSpace(status.Status))
	if word == "" {
		word = "UNKNOWN"
	}
	details := "Cloudflare One Client"
	if status.Version != "" {
		details += " " + status.Version
	}
	return plugin.Detection{
		Detected: true,
		Status:   word,
		Details:  details,
	}, nil
}

// Read reports the local client state and, when the Cloudflare API is
// configured, the node identity, replica connections, peers and routes.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		var err error
		r, err = p.NewRunner(h)
		if err != nil {
			return nil, err
		}
	}

	cfg := p.effectiveSettings(h)

	clientOut, clientErr := r.RunCommand(ctx, warpStatusCommand)
	client := warpStatusFromCommandResult(clientOut, clientErr)

	hostname := ""
	if out, err := r.RunCommand(ctx, hostnameCommand); err == nil {
		hostname = strings.TrimSpace(out)
	}

	nodeName := cfg.NodeName
	if nodeName == "" {
		nodeName = hostname
	}

	apiStatus := meshAPIStatus{
		NodeName: nodeName,
		TeamName: cfg.TeamName,
		Identity: meshIdentity(cfg.TeamName),
		Peers:    []MeshPeer{},
		Routes:   []MeshRouteView{},
	}
	var apiErr error
	if cfg.APIToken == "" || cfg.AccountID == "" {
		apiStatus.Error = "Cloudflare API token/account not configured; set them in Datacenter Settings -> Cloudflare Mesh or CLOUDFLARE_API_TOKEN/CLOUDFLARE_ACCOUNT_ID"
	} else {
		collector := newAPIClient(cfg.APIToken, cfg.AccountID)
		collected, err := collectMeshAPIStatus(ctx, collector, nodeName, cfg.TeamName)
		apiStatus = collected
		apiErr = err
		if err != nil {
			apiStatus.Error = err.Error()
		}
	}

	payload := map[string]any{
		"plugin":    p.Meta().ID,
		"provider":  "cloudflare-mesh",
		"hostRoute": h.HostRoute,
		"accountId": cfg.AccountID,
		"client":    client,
		"api":       apiStatus,
	}

	// Only a total failure is an error: when one source fails the other half is
	// still real data and the failure stays visible in its own error field.
	if clientErr != nil && apiErr != nil {
		return nil, fmt.Errorf("cloudflare mesh read failed: client: %v; api: %v", clientErr, apiErr)
	}
	return map[string]any{"connection": payload}, nil
}

// Dial opens the connection through the host's OS routing table. Cloudflare
// Mesh installs ordinary routes, so no userspace tunnel is needed here; ATC must
// itself run on a Mesh participant (or have a route to the Mesh range) for Mesh
// IPs to resolve. Dial failures surface the real network error.
func (p *Plugin) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, address)
}

// lookupConnectionPlugin is a test seam over the process-wide registry.
var lookupConnectionPlugin = plugin.Get

// sshTransport resolves the SSH connection plugin. Cloudflare Mesh is an
// OS-level route, so command and terminal transport is standard SSH over it.
func sshTransport() (plugin.Plugin, error) {
	base, ok := lookupConnectionPlugin("connection/ssh")
	if !ok {
		return nil, fmt.Errorf("connection/ssh plugin is not registered; cannot reach the host over Cloudflare Mesh")
	}
	return base, nil
}

// NewRunner creates a command runner over SSH, which rides the host's Mesh route.
func (p *Plugin) NewRunner(h plugin.HostFacts) (plugin.Runner, error) {
	base, err := sshTransport()
	if err != nil {
		return nil, err
	}
	factory, ok := base.(interface {
		NewRunner(plugin.HostFacts) (plugin.Runner, error)
	})
	if !ok {
		return nil, fmt.Errorf("connection/ssh plugin does not provide a command runner")
	}
	return factory.NewRunner(h)
}

// GetClient hands out the pooled interactive SSH client so terminal sessions
// take the same route as command runners.
func (p *Plugin) GetClient(h plugin.HostFacts) (*ssh.Client, error) {
	base, err := sshTransport()
	if err != nil {
		return nil, err
	}
	provider, ok := base.(plugin.SSHClientProvider)
	if !ok {
		return nil, fmt.Errorf("connection/ssh plugin cannot provide interactive ssh clients")
	}
	return provider.GetClient(h)
}

// EvictClient drops a cached SSH client for the host after a dead session.
func (p *Plugin) EvictClient(h plugin.HostFacts) {
	base, err := sshTransport()
	if err != nil {
		return
	}
	if evictor, ok := base.(interface{ EvictClient(plugin.HostFacts) }); ok {
		evictor.EvictClient(h)
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
