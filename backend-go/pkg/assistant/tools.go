package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"
)

// ErrUnknownTool is returned when a model asks for a tool that is not in the
// registry. It is the enforcement point of the read-only boundary: an
// unregistered tool can never execute, no matter what the prompt says.
var ErrUnknownTool = errors.New("unknown tool")

var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`)

// ToolHandler executes one tool call. Handlers registered by this package only
// read state; the type itself grants nothing.
type ToolHandler func(ctx context.Context, args json.RawMessage) (any, error)

// Tool is one registry entry.
type Tool struct {
	Spec    ToolSpec
	Handler ToolHandler
}

// Registry is the closed set of tools the assistant may call.
type Registry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]Tool)}
}

// Register validates and adds a tool. Duplicate names are rejected so a later
// registration can never shadow a read-only tool with a different handler.
func (r *Registry) Register(t Tool) error {
	name := t.Spec.Name
	if !toolNamePattern.MatchString(name) {
		return fmt.Errorf("tool name %q must match %s", name, toolNamePattern)
	}
	if t.Handler == nil {
		return fmt.Errorf("tool %q has no handler", name)
	}
	if len(t.Spec.Parameters) > 0 && !json.Valid(t.Spec.Parameters) {
		return fmt.Errorf("tool %q parameters are not valid JSON", name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[name]; exists {
		return fmt.Errorf("tool %q is already registered", name)
	}
	r.tools[name] = t
	return nil
}

// Specs returns the advertised tool specs, sorted by name.
func (r *Registry) Specs() []ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ToolSpec, 0, len(r.tools))
	for _, t := range r.tools {
		out = append(out, t.Spec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Names returns the registered tool names, sorted.
func (r *Registry) Names() []string {
	specs := r.Specs()
	out := make([]string, len(specs))
	for i, s := range specs {
		out[i] = s.Name
	}
	return out
}

// Has reports whether name is registered.
func (r *Registry) Has(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.tools[name]
	return ok
}

// Execute dispatches one tool call. Unknown tools return ErrUnknownTool and
// nothing runs.
func (r *Registry) Execute(ctx context.Context, name string, args json.RawMessage) (any, error) {
	r.mu.RLock()
	t, ok := r.tools[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q is not a read-only ATC tool", ErrUnknownTool, name)
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if !json.Valid(args) {
		return nil, fmt.Errorf("tool %q arguments are not valid JSON", name)
	}
	return t.Handler(ctx, args)
}

// ---------------------------------------------------------------------------
// Read-only ATC tools
// ---------------------------------------------------------------------------

// AllowedSections is the fixed allowlist of cached host sections the assistant
// may read. It is an allowlist, not a blocklist, so a new cache section is not
// exposed by accident.
var AllowedSections = []string{
	"interfaces", "storage", "shares", "disks", "vms", "firewall",
	"users", "packages", "privilege", "tailscale", "systemd",
}

// IsAllowedSection reports whether section is in AllowedSections.
func IsAllowedSection(section string) bool {
	for _, s := range AllowedSections {
		if s == section {
			return true
		}
	}
	return false
}

func objectSchema(properties map[string]any, required ...string) json.RawMessage {
	if properties == nil {
		properties = map[string]any{}
	}
	schema := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	raw, _ := json.Marshal(schema)
	return raw
}

func stringProp(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

// NewReadOnlyRegistry builds the one and only assistant tool set. Every tool
// reads state through ds; there is deliberately no tool that executes a
// command, stages Ansible, writes a file or fetches an arbitrary URL.
func NewReadOnlyRegistry(ds DataSource) (*Registry, error) {
	if ds == nil {
		return nil, fmt.Errorf("assistant tool registry requires a data source")
	}
	r := NewRegistry()

	host := map[string]any{"host": stringProp("Host id, name, short name, IP or Tailscale address")}

	tools := []Tool{
		{
			Spec: ToolSpec{
				Name:        "list_hosts",
				Description: "List the hosts in the ATC inventory with their status and addressing. Optionally filter by a case-insensitive query.",
				Parameters: objectSchema(map[string]any{
					"query": stringProp("Optional case-insensitive filter over name, id, addresses, group and tags"),
				}),
			},
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					Query string `json:"query"`
				}
				if err := decodeToolArgs(args, &in); err != nil {
					return nil, err
				}
				hosts, err := ds.ListHosts(ctx)
				if err != nil {
					return nil, err
				}
				return filterHosts(hosts, in.Query), nil
			},
		},
		{
			Spec: ToolSpec{
				Name:        "get_host",
				Description: "Get one host's full inventory record (specs, OS, tags, plugin flags, connection details) by id, name or address.",
				Parameters:  objectSchema(host, "host"),
			},
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					Host string `json:"host"`
				}
				if err := decodeToolArgs(args, &in); err != nil {
					return nil, err
				}
				if in.Host == "" {
					return nil, fmt.Errorf("host is required")
				}
				return ds.GetHost(ctx, in.Host)
			},
		},
		{
			Spec: ToolSpec{
				Name:        "list_containers",
				Description: "List the Podman/Docker containers ATC has cached for a host, including pods and service users.",
				Parameters:  objectSchema(host, "host"),
			},
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					Host string `json:"host"`
				}
				if err := decodeToolArgs(args, &in); err != nil {
					return nil, err
				}
				if in.Host == "" {
					return nil, fmt.Errorf("host is required")
				}
				return ds.HostContainers(ctx, in.Host)
			},
		},
		{
			Spec: ToolSpec{
				Name:        "get_host_telemetry",
				Description: "Get the last cached CPU, memory, load and sensor telemetry for a host. It is never synthetic: absent means unmonitored.",
				Parameters:  objectSchema(host, "host"),
			},
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					Host string `json:"host"`
				}
				if err := decodeToolArgs(args, &in); err != nil {
					return nil, err
				}
				if in.Host == "" {
					return nil, fmt.Errorf("host is required")
				}
				return ds.HostTelemetry(ctx, in.Host)
			},
		},
		{
			Spec: ToolSpec{
				Name:        "get_host_section",
				Description: "Read one cached host section (VMs, storage, shares, disks, interfaces, firewall, users, packages, privilege, tailscale, systemd).",
				Parameters: objectSchema(map[string]any{
					"host":    stringProp("Host id, name, short name, IP or Tailscale address"),
					"section": map[string]any{"type": "string", "description": "Cached section name", "enum": AllowedSections},
				}, "host", "section"),
			},
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					Host    string `json:"host"`
					Section string `json:"section"`
				}
				if err := decodeToolArgs(args, &in); err != nil {
					return nil, err
				}
				if in.Host == "" || in.Section == "" {
					return nil, fmt.Errorf("host and section are required")
				}
				if !IsAllowedSection(in.Section) {
					return nil, fmt.Errorf("section %q is not readable; allowed: %v", in.Section, AllowedSections)
				}
				return ds.HostSection(ctx, in.Host, in.Section)
			},
		},
		{
			Spec: ToolSpec{
				Name:        "list_tasks",
				Description: "List recent ATC task history (playbook runs, probes, queue work) with status and node target.",
				Parameters: objectSchema(map[string]any{
					"limit": map[string]any{"type": "integer", "description": "How many recent tasks to return (1-100)", "minimum": 1, "maximum": 100},
				}),
			},
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					Limit int `json:"limit"`
				}
				if err := decodeToolArgs(args, &in); err != nil {
					return nil, err
				}
				if in.Limit <= 0 {
					in.Limit = 20
				}
				if in.Limit > 100 {
					in.Limit = 100
				}
				return ds.ListTasks(ctx, in.Limit)
			},
		},
		{
			Spec: ToolSpec{
				Name:        "read_host_plugin",
				Description: "Run a host plugin's read-only data collection (for example kind=system name=service or kind=container name=podman) and return its real output.",
				Parameters: objectSchema(map[string]any{
					"host": stringProp("Host id, name, short name, IP or Tailscale address"),
					"kind": stringProp("Plugin kind, e.g. system, container, storage, vm, telemetry"),
					"name": stringProp("Plugin name, e.g. service, podman, zfs"),
				}, "host", "kind", "name"),
			},
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					Host string `json:"host"`
					Kind string `json:"kind"`
					Name string `json:"name"`
				}
				if err := decodeToolArgs(args, &in); err != nil {
					return nil, err
				}
				if in.Host == "" || in.Kind == "" || in.Name == "" {
					return nil, fmt.Errorf("host, kind and name are required")
				}
				return ds.ReadPlugin(ctx, in.Host, in.Kind, in.Name)
			},
		},
	}
	for _, t := range tools {
		if err := r.Register(t); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// decodeToolArgs decodes arguments into out, rejecting unknown fields so a
// model cannot smuggle extra parameters into a handler.
func decodeToolArgs(args json.RawMessage, out any) error {
	dec := json.NewDecoder(bytesReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid tool arguments: %w", err)
	}
	return nil
}

func filterHosts(hosts []HostSummary, query string) []HostSummary {
	q := lowerTrim(query)
	if q == "" {
		return hosts
	}
	out := make([]HostSummary, 0, len(hosts))
	for _, h := range hosts {
		if hostMatches(h, q) {
			out = append(out, h)
		}
	}
	return out
}
