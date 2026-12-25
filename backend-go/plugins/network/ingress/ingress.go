// Package ingress is the compile-time `network/ingress` plugin. It inventories
// ACME/X.509 certificate expiries and reverse-proxy routes (nginx, Caddy,
// Traefik) for one host.
//
// Read policy: every file is read through the plugin Runner with an explicit
// program and a validated absolute path. Discovery is limited to fixed
// allowlisted roots, every path is resolved on the host and re-checked against
// the allowlist before it is read, file sizes and counts are capped, and a
// missing or unreadable file becomes a warning instead of a failure. Private-key
// blocks are never parsed, logged or returned: only public certificate metadata,
// route targets and the paths they came from leave the host.
//
// Read discovery remains read-only with no live proxy API queries. Management
// actions in actions.go (`validate_config`, `reload_proxy`, `renew_cert`) only
// compile declarative Ansible tasks for the operator to stage and confirm in
// the mutation queue.
package ingress

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	atcingress "air-traffic-control/backend/pkg/ingress"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

// PluginID is the registry identifier of the certificate and ingress plugin.
const PluginID = "network/ingress"

// AllowedRoots is the closed set of directories this collector may read. A
// path is only read when it is absolute, clean and inside one of them.
var AllowedRoots = []string{
	"/etc/nginx",
	"/etc/caddy",
	"/etc/traefik",
	"/etc/letsencrypt",
	"/var/lib/caddy",
}

// discoveryNames is the constant find(1) name filter; roots are constants too,
// so no host-provided text ever reaches the command.
const discoveryNames = `\( -type f -o -type l \) \( -name '*.conf' -o -name 'Caddyfile' -o -name '*.caddyfile' -o -name '*.yaml' -o -name '*.yml' -o -name '*.pem' -o -name '*.crt' -o -name '*.cer' \)`

// maxDiscoveryDepth bounds find(1) so a deep tree cannot flood the result.
const maxDiscoveryDepth = 4

var (
	_ plugin.Plugin               = (*Plugin)(nil)
	_ plugin.Reader               = (*Plugin)(nil)
	_ plugin.Actor                = (*Plugin)(nil)
	_ newapi.DataCollectionPlugin = (*Plugin)(nil)
	_ newapi.ManagementPlugin     = (*Plugin)(nil)
)

func init() {
	_ = plugin.Register(New())
}

// Plugin implements read-only certificate and ingress inventory.
type Plugin struct{}

// New creates the plugin instance registered at init time.
func New() *Plugin { return &Plugin{} }

// Meta returns metadata for the certificate and ingress plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Kind:        plugin.KindNetwork,
		Name:        "ingress",
		Label:       "Certificates & Ingress",
		Icon:        "security",
		Description: "Read-only ACME certificate expiry and reverse-proxy route inventory for nginx, Caddy and Traefik",
		Order:       45,
	}
}

// Compatible reports whether the node is a Linux host this collector can read.
func (p *Plugin) Compatible(h plugin.HostFacts) bool {
	return h.OSFamily != "windows" && h.OSFamily != "router_switch"
}

// Requirements is empty: increment 1 only reads existing configuration.
func (p *Plugin) Requirements() plugin.Requirements {
	return plugin.Requirements{}
}

// CollectionSchedule shares the network tier (30s interval and cache TTL).
func (p *Plugin) CollectionSchedule() newapi.CollectionSchedule {
	return newapi.DefaultScheduleForKind(plugin.KindNetwork)
}

// CollectionSchema documents the Snapshot payload stored under "ingress".
func (p *Plugin) CollectionSchema() newapi.CollectionSchema {
	return newapi.CollectionSchema{
		Version:     "v1",
		RootKey:     "ingress",
		Description: p.Meta().Description,
	}
}

// probeTarget is one reverse proxy the probe looks for.
type probeTarget struct {
	name string
	dir  string
	bin  string
}

var probeTargets = []probeTarget{
	{name: "nginx", dir: "/etc/nginx", bin: "nginx"},
	{name: "Caddy", dir: "/etc/caddy", bin: "caddy"},
	{name: "Traefik", dir: "/etc/traefik", bin: "traefik"},
}

// Probe detects nginx, Caddy and Traefik by their configuration directory or
// binary. Every command is a constant with the caller's context, and a nil
// runner is reported without a panic or an error.
func (p *Plugin) Probe(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (plugin.Detection, error) {
	if r == nil {
		return plugin.Detection{Detected: false, Status: "UNAVAILABLE", Error: "no runner available"}, nil
	}

	found := []string{}
	for _, target := range probeTargets {
		if dirExists(ctx, r, target.dir) || binaryExists(ctx, r, target.bin) {
			found = append(found, target.name)
		}
	}

	switch len(found) {
	case len(probeTargets):
		return plugin.Detection{Detected: true, Status: "ONLINE", Details: "nginx, Caddy and Traefik detected"}, nil
	case 0:
		return plugin.Detection{
			Detected: false,
			Status:   "UNAVAILABLE",
			Error:    "no nginx, Caddy or Traefik configuration directory or binary found",
		}, nil
	default:
		return plugin.Detection{Detected: true, Status: "LIMITED", Details: "detected: " + strings.Join(found, ", ")}, nil
	}
}

func dirExists(ctx context.Context, r plugin.Runner, dir string) bool {
	_, err := r.RunCommand(ctx, "test -d "+dir)
	return err == nil
}

func binaryExists(ctx context.Context, r plugin.Runner, bin string) bool {
	out, err := r.RunCommand(ctx, "command -v "+bin)
	return err == nil && strings.TrimSpace(out) != ""
}

// Read collects the host's certificate and route inventory.
func (p *Plugin) Read(ctx context.Context, r plugin.Runner, h plugin.HostFacts) (any, error) {
	if r == nil {
		return nil, fmt.Errorf("ingress: no runner available")
	}
	return Collect(ctx, r, time.Now()), nil
}

// Collect reads allowlisted configuration and certificate files through r and
// parses them into one normalized Snapshot. It is exported so tests can drive
// it with a fixed clock.
func Collect(ctx context.Context, r plugin.Runner, now time.Time) atcingress.Snapshot {
	snapshot := atcingress.Snapshot{
		Certificates: []atcingress.Certificate{},
		Routes:       []atcingress.Route{},
		Warnings:     []string{},
	}

	files := discover(ctx, r)
	if len(files) == 0 {
		snapshot.Warnings = append(snapshot.Warnings, "no ingress configuration files found in allowlisted roots")
	}
	if len(files) > atcingress.MaxFiles {
		snapshot.Warnings = append(snapshot.Warnings, fmt.Sprintf("file cap reached (%d); some files were skipped", atcingress.MaxFiles))
		files = files[:atcingress.MaxFiles]
	}

	read := map[string]bool{}
	referenced := []string{}
	for _, file := range files {
		target, warning := ResolveAllowedPath(ctx, r, file)
		if warning != "" {
			snapshot.Warnings = append(snapshot.Warnings, warning)
		}
		if target == "" {
			continue
		}
		data, warning := readFile(ctx, r, target)
		if warning != "" {
			snapshot.Warnings = append(snapshot.Warnings, warning)
			continue
		}
		read[target] = true
		parseFile(target, data, now, &snapshot, &referenced)
	}

	// Certificate paths referenced by parsed configs are read too, but only
	// when they are absolute, clean, inside an allowlist root and a cert file.
	for _, file := range atcingress.NormalizeStrings(referenced) {
		if read[file] || len(read) >= atcingress.MaxFiles {
			continue
		}
		target, warning := ResolveAllowedPath(ctx, r, file)
		if warning != "" {
			snapshot.Warnings = append(snapshot.Warnings, warning)
		}
		if target == "" {
			continue
		}
		data, warning := readFile(ctx, r, target)
		if warning != "" {
			snapshot.Warnings = append(snapshot.Warnings, warning)
			continue
		}
		certs, warnings := atcingress.ParseCertificates(target, data, now)
		snapshot.Certificates = append(snapshot.Certificates, certs...)
		snapshot.Warnings = append(snapshot.Warnings, warnings...)
	}

	snapshot.Certificates = atcingress.DedupeCertificates(snapshot.Certificates)
	snapshot.Routes = atcingress.SortRoutes(snapshot.Routes)
	snapshot.Warnings = atcingress.NormalizeWarnings(snapshot.Warnings)
	capEntries(&snapshot)
	return snapshot
}

// discover lists candidate files under every allowlisted root with one
// bounded find(1) per root. A missing root is silence, not a warning.
func discover(ctx context.Context, r plugin.Runner) []string {
	files := []string{}
	for _, root := range AllowedRoots {
		cmd := fmt.Sprintf("find %s -maxdepth %d %s", root, maxDiscoveryDepth, discoveryNames)
		out, err := r.RunCommand(ctx, cmd)
		if err != nil && strings.TrimSpace(out) == "" {
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			if clean, ok := AllowedPath(strings.TrimSpace(line)); ok {
				files = append(files, clean)
			}
		}
	}
	return atcingress.NormalizeStrings(files)
}

// AllowedPath validates and normalizes a host path: absolute, cleaned, and
// inside one of AllowedRoots. Anything else is refused before it is read.
func AllowedPath(p string) (string, bool) {
	if p == "" || !path.IsAbs(p) {
		return "", false
	}
	clean := path.Clean(p)
	for _, root := range AllowedRoots {
		if clean == root || strings.HasPrefix(clean, root+"/") {
			return clean, true
		}
	}
	return "", false
}

// ResolveAllowedPath validates p lexically, resolves it on the host with
// readlink -f, and validates the target again. It returns the path the caller
// may read plus an optional warning.
//
//   - A path that is not absolute, clean and inside a root is refused with no
//     command at all.
//   - A resolved target outside every root is refused with one warning naming
//     the original path; the target is never read or reported.
//   - A readlink failure (missing file, dangling link, permission) falls back
//     to the lexical path so the caller's read still reports it as unreadable.
//   - A resolved target inside a root is returned so the read never follows a
//     link the allowlist check did not see.
func ResolveAllowedPath(ctx context.Context, r plugin.Runner, p string) (string, string) {
	clean, ok := AllowedPath(p)
	if !ok {
		return "", ""
	}
	out, err := r.RunCommand(ctx, "readlink -f -- "+shellQuote(clean))
	if err != nil {
		return clean, ""
	}
	resolved := strings.TrimSpace(out)
	if resolved == "" {
		return clean, ""
	}
	target, ok := AllowedPath(resolved)
	if !ok {
		return "", fmt.Sprintf("%s: resolves outside the allowlist", clean)
	}
	return target, ""
}

// readFile reads one file with a hard byte cap. Only the path and an error
// class are reported; file bodies never appear in a warning.
func readFile(ctx context.Context, r plugin.Runner, file string) ([]byte, string) {
	out, err := r.RunCommand(ctx, fmt.Sprintf("head -c %d -- %s", atcingress.MaxFileBytes+1, shellQuote(file)))
	if err != nil {
		return nil, fmt.Sprintf("%s: unreadable (%v)", file, err)
	}
	data := []byte(out)
	if len(data) > atcingress.MaxFileBytes {
		return nil, fmt.Sprintf("%s: exceeds the %d byte cap", file, atcingress.MaxFileBytes)
	}
	return data, ""
}

// parseFile classifies one file by its allowlisted path and feeds the matching
// parser. Unrecognized files are ignored silently.
func parseFile(file string, data []byte, now time.Time, snapshot *atcingress.Snapshot, referenced *[]string) {
	ext := strings.ToLower(path.Ext(file))
	routes := []atcingress.Route{}

	if isCertExt(ext) {
		certs, warnings := atcingress.ParseCertificates(file, data, now)
		snapshot.Certificates = append(snapshot.Certificates, certs...)
		snapshot.Warnings = append(snapshot.Warnings, warnings...)
		return
	}

	switch {
	case inRoot(file, "/etc/nginx"):
		parsed, warnings := atcingress.ParseNginx(file, string(data))
		routes = append(routes, parsed...)
		snapshot.Warnings = append(snapshot.Warnings, warnings...)
		for _, include := range atcingress.Includes(string(data)) {
			resolved := include
			if !path.IsAbs(resolved) {
				resolved = path.Join("/etc/nginx", resolved)
			}
			if _, ok := AllowedPath(resolved); !ok {
				snapshot.Warnings = append(snapshot.Warnings, fmt.Sprintf("%s: include outside allowlist ignored", file))
			}
		}
	case inRoot(file, "/etc/caddy"):
		parsed, warnings := atcingress.ParseCaddyfile(file, string(data))
		routes = append(routes, parsed...)
		snapshot.Warnings = append(snapshot.Warnings, warnings...)
	case inRoot(file, "/etc/traefik"):
		if ext != ".yaml" && ext != ".yml" {
			return
		}
		parsed, warnings := atcingress.ParseTraefikDynamic(file, data)
		routes = append(routes, parsed...)
		snapshot.Warnings = append(snapshot.Warnings, warnings...)
		if strings.HasPrefix(path.Base(file), "traefik") {
			static, staticWarnings := atcingress.ParseTraefikStatic(file, data)
			snapshot.Warnings = append(snapshot.Warnings, staticWarnings...)
			if static.DynamicDir != "" {
				if _, ok := AllowedPath(static.DynamicDir); !ok {
					snapshot.Warnings = append(snapshot.Warnings, fmt.Sprintf("%s: providers.file.directory is outside the allowlist", file))
				}
			}
		}
	}

	snapshot.Routes = append(snapshot.Routes, routes...)
	for _, route := range routes {
		if route.CertPath == "" || !isCertExt(strings.ToLower(path.Ext(route.CertPath))) {
			continue
		}
		if clean, ok := AllowedPath(route.CertPath); ok {
			*referenced = append(*referenced, clean)
		}
	}
}

func inRoot(file, root string) bool {
	return file == root || strings.HasPrefix(file, root+"/")
}

func isCertExt(ext string) bool {
	return ext == ".pem" || ext == ".crt" || ext == ".cer"
}

// capEntries enforces MaxEntries across certificates plus routes.
func capEntries(snapshot *atcingress.Snapshot) {
	remaining := atcingress.MaxEntries
	if len(snapshot.Certificates) > remaining {
		snapshot.Certificates = snapshot.Certificates[:remaining]
		snapshot.Warnings = append(snapshot.Warnings, fmt.Sprintf("entry cap reached (%d); some certificates were skipped", atcingress.MaxEntries))
		remaining = 0
	} else {
		remaining -= len(snapshot.Certificates)
	}
	if len(snapshot.Routes) > remaining {
		snapshot.Routes = snapshot.Routes[:remaining]
		snapshot.Warnings = append(snapshot.Warnings, fmt.Sprintf("entry cap reached (%d); some routes were skipped", atcingress.MaxEntries))
	}
}

// shellQuote wraps s in single quotes for the host shell so a validated path
// can never break out of its argument.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
