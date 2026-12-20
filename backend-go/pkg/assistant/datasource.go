package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
)

// HostSummary is the compact host shape returned by list_hosts.
type HostSummary struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	ShortName     string   `json:"shortName,omitempty"`
	Status        string   `json:"status,omitempty"`
	Group         string   `json:"group,omitempty"`
	IP            string   `json:"ip,omitempty"`
	TailscaleIP   string   `json:"tailscaleIp,omitempty"`
	TailscaleHost string   `json:"tailscaleHost,omitempty"`
	OS            string   `json:"os,omitempty"`
	NodeType      string   `json:"nodeType,omitempty"`
	Tags          []string `json:"tags,omitempty"`
}

// TaskSummary is the compact task shape returned by list_tasks.
type TaskSummary struct {
	ID          string `json:"id"`
	StartTime   string `json:"startTime,omitempty"`
	NodeTarget  string `json:"nodeTarget,omitempty"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status,omitempty"`
	Category    string `json:"category,omitempty"`
	Progress    int    `json:"progress,omitempty"`
}

// DataSource is the read-only ATC state the tool handlers expose. Every method
// reads; there is no write method to wire by mistake.
type DataSource interface {
	ListHosts(ctx context.Context) ([]HostSummary, error)
	GetHost(ctx context.Context, query string) (any, error)
	HostContainers(ctx context.Context, host string) (any, error)
	HostTelemetry(ctx context.Context, host string) (any, error)
	HostSection(ctx context.Context, host, section string) (any, error)
	ListTasks(ctx context.Context, limit int) ([]TaskSummary, error)
	ReadPlugin(ctx context.Context, host, kind, name string) (any, error)
}

// CacheDataSource reads ATC's own persisted host cache and plugin readers. It
// never runs a mutation, never stages Ansible and never executes a shell
// command on its own; ReadPlugin only invokes plugin.Reader.Read.
type CacheDataSource struct {
	store          *hostcache.Store
	registry       *plugin.Registry
	nodeResolver   plugin.NodeResolver
	runnerResolver plugin.RunnerResolver
	timeout        time.Duration
}

// CacheDataSourceOptions wires a CacheDataSource.
type CacheDataSourceOptions struct {
	Store          *hostcache.Store
	Registry       *plugin.Registry
	NodeResolver   plugin.NodeResolver
	RunnerResolver plugin.RunnerResolver
	Timeout        time.Duration
}

// NewCacheDataSource validates dependencies and returns the reader.
func NewCacheDataSource(opts CacheDataSourceOptions) (*CacheDataSource, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("assistant data source requires a host cache store")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &CacheDataSource{
		store:          opts.Store,
		registry:       opts.Registry,
		nodeResolver:   opts.NodeResolver,
		runnerResolver: opts.RunnerResolver,
		timeout:        timeout,
	}, nil
}

// ListHosts returns every inventory host as a summary.
func (d *CacheDataSource) ListHosts(context.Context) ([]HostSummary, error) {
	records, err := d.store.GetAllHosts()
	if err != nil {
		return nil, fmt.Errorf("read host inventory: %w", err)
	}
	out := make([]HostSummary, 0, len(records))
	for _, rec := range records {
		out = append(out, summarizeHost(rec))
	}
	return out, nil
}

// GetHost returns the full node record for one host.
func (d *CacheDataSource) GetHost(_ context.Context, query string) (any, error) {
	rec, err := d.findHost(query)
	if err != nil {
		return nil, err
	}
	detail := nodeDetail(rec.NodeJSON)
	detail["id"] = rec.ID
	detail["name"] = rec.Name
	detail["status"] = rec.Status
	if rec.VaultSecretID != "" {
		detail["credentialReference"] = "vault secret configured"
	}
	return redactSecrets(detail), nil
}

// nodeDetail decodes a host's node_json into a detail map. A missing, malformed
// or JSON null blob leaves the map empty so callers can always assign into it.
func nodeDetail(raw json.RawMessage) map[string]any {
	detail := map[string]any{}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err == nil && decoded != nil {
		detail = decoded
	}
	return detail
}

// HostContainers returns the cached container probe for a host.
func (d *CacheDataSource) HostContainers(_ context.Context, host string) (any, error) {
	rec, err := d.findHost(host)
	if err != nil {
		return nil, err
	}
	entry, ok, err := d.store.GetHostContainers(rec.ID)
	if err != nil {
		return nil, fmt.Errorf("read cached containers for %s: %w", rec.Name, err)
	}
	if !ok {
		return nil, fmt.Errorf("no cached container data for host %s; open the host's Containers view once to populate the cache", rec.Name)
	}
	return map[string]any{
		"host":             rec.Name,
		"updatedAt":        entry.UpdatedAt,
		"hasDocker":        entry.HasDocker,
		"probedUsers":      decodeBlob(entry.ProbedUsersJSON),
		"identities":       decodeBlob(entry.IdentitiesJSON),
		"customIdentities": decodeBlob(entry.CustomIdentitiesJSON),
		"rootContainers":   decodeBlob(entry.RootContainersJSON),
		"rootPods":         decodeBlob(entry.RootPodsJSON),
		"dockerContainers": decodeBlob(entry.DockerContainersJSON),
	}, nil
}

// HostTelemetry returns the cached telemetry blob for a host.
func (d *CacheDataSource) HostTelemetry(_ context.Context, host string) (any, error) {
	rec, err := d.findHost(host)
	if err != nil {
		return nil, err
	}
	entry, ok, err := d.store.GetHostTelemetry(rec.ID)
	if err != nil {
		return nil, fmt.Errorf("read cached telemetry for %s: %w", rec.Name, err)
	}
	if !ok {
		return nil, fmt.Errorf("no cached telemetry for host %s; the host may be unmonitored or offline", rec.Name)
	}
	return map[string]any{
		"host":      rec.Name,
		"updatedAt": entry.UpdatedAt,
		"telemetry": decodeBlob(entry.TelemetryJSON),
	}, nil
}

// HostSection returns one allowlisted cached section for a host.
func (d *CacheDataSource) HostSection(_ context.Context, host, section string) (any, error) {
	if !IsAllowedSection(section) {
		return nil, fmt.Errorf("section %q is not readable; allowed: %v", section, AllowedSections)
	}
	rec, err := d.findHost(host)
	if err != nil {
		return nil, err
	}
	entry, ok, err := d.store.GetHostSection(rec.ID, section)
	if err != nil {
		return nil, fmt.Errorf("read cached %s for %s: %w", section, rec.Name, err)
	}
	if !ok {
		return nil, fmt.Errorf("no cached %s data for host %s; open that view once to populate the cache", section, rec.Name)
	}
	return map[string]any{
		"host":      rec.Name,
		"section":   section,
		"updatedAt": entry.UpdatedAt,
		"data":      decodeBlob(entry.DataJSON),
	}, nil
}

// ListTasks returns recent task history.
func (d *CacheDataSource) ListTasks(_ context.Context, limit int) ([]TaskSummary, error) {
	tasks, err := d.store.GetAllTasks(limit)
	if err != nil {
		return nil, fmt.Errorf("read task history: %w", err)
	}
	out := make([]TaskSummary, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, TaskSummary{
			ID:          t.ID,
			StartTime:   t.StartTime,
			NodeTarget:  t.NodeTarget,
			Description: t.Description,
			Status:      t.Status,
			Category:    t.Category,
			Progress:    t.Progress,
		})
	}
	return out, nil
}

// ReadPlugin resolves a host and invokes a registered plugin's Reader.Read. A
// plugin without a Reader (for example one that only compiles mutations) is
// rejected.
func (d *CacheDataSource) ReadPlugin(ctx context.Context, host, kind, name string) (any, error) {
	id := strings.TrimSpace(kind) + "/" + strings.TrimSpace(name)
	var p plugin.Plugin
	var ok bool
	if d.registry != nil {
		p, ok = d.registry.Get(id)
	} else {
		p, ok = plugin.Get(id)
	}
	if !ok {
		return nil, fmt.Errorf("plugin %q is not registered", id)
	}
	reader, ok := p.(plugin.Reader)
	if !ok {
		return nil, fmt.Errorf("plugin %q does not expose read-only data", id)
	}
	if d.nodeResolver == nil || d.runnerResolver == nil {
		return nil, fmt.Errorf("plugin reads are unavailable: node resolver not configured")
	}
	facts, found, err := d.nodeResolver.ResolveNode(host)
	if err != nil {
		return nil, fmt.Errorf("resolve host %q: %w", host, err)
	}
	if !found {
		return nil, fmt.Errorf("host %q was not found in the inventory", host)
	}
	runner, err := d.runnerResolver.ResolveRunner(ctx, facts)
	if err != nil {
		return nil, fmt.Errorf("connect to host %q: %w", host, err)
	}
	readCtx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	data, err := reader.Read(readCtx, runner, facts)
	if err != nil {
		return nil, fmt.Errorf("plugin %q read on %q failed: %w", id, host, err)
	}
	return redactSecrets(data), nil
}

// findHost matches a free-form host reference against the inventory.
func (d *CacheDataSource) findHost(query string) (hostcache.NodeRecord, error) {
	records, err := d.store.GetAllHosts()
	if err != nil {
		return hostcache.NodeRecord{}, fmt.Errorf("read host inventory: %w", err)
	}
	if len(records) == 0 {
		return hostcache.NodeRecord{}, fmt.Errorf("host inventory is empty")
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return hostcache.NodeRecord{}, fmt.Errorf("host is required")
	}
	for _, rec := range records {
		if strings.ToLower(rec.ID) == q ||
			strings.ToLower(rec.Name) == q ||
			strings.ToLower(rec.ShortName) == q ||
			strings.ToLower(rec.TailscaleHost) == q ||
			strings.ToLower(rec.TailscaleIP) == q ||
			strings.ToLower(rec.IP) == q {
			return rec, nil
		}
	}
	names := make([]string, 0, len(records))
	for i, rec := range records {
		if i == 20 {
			names = append(names, "…")
			break
		}
		names = append(names, rec.Name)
	}
	return hostcache.NodeRecord{}, fmt.Errorf("host %q was not found; known hosts: %s", query, strings.Join(names, ", "))
}

// summarizeHost extracts the compact summary from a node record.
func summarizeHost(rec hostcache.NodeRecord) HostSummary {
	summary := HostSummary{
		ID:            rec.ID,
		Name:          rec.Name,
		ShortName:     rec.ShortName,
		Status:        rec.Status,
		Group:         rec.Group,
		IP:            rec.IP,
		TailscaleIP:   rec.TailscaleIP,
		TailscaleHost: rec.TailscaleHost,
	}
	var node map[string]any
	if len(rec.NodeJSON) > 0 && json.Unmarshal(rec.NodeJSON, &node) == nil {
		summary.OS = stringField(node, "osDescription")
		summary.NodeType = stringField(node, "nodeType")
		summary.Tags = stringSliceField(node, "tags")
	}
	return summary
}

func stringField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func stringSliceField(m map[string]any, key string) []string {
	raw, ok := m[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// hostMatches applies the list_hosts query filter.
func hostMatches(h HostSummary, q string) bool {
	candidates := []string{h.ID, h.Name, h.ShortName, h.Group, h.IP, h.TailscaleIP, h.TailscaleHost, h.OS, h.NodeType}
	candidates = append(candidates, h.Tags...)
	for _, c := range candidates {
		if c != "" && strings.Contains(strings.ToLower(c), q) {
			return true
		}
	}
	return false
}

func lowerTrim(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

// decodeBlob turns a cached JSON blob into a value, preserving raw text when it
// is not valid JSON instead of hiding it.
func decodeBlob(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	return v
}

// sensitiveKeyPattern matches field names whose values must never reach a
// model (or anything that logs a tool result).
func sensitiveKey(key string) bool {
	k := strings.ToLower(strings.ReplaceAll(key, "_", ""))
	for _, marker := range []string{"password", "passwd", "secret", "token", "apikey", "privatekey", "passphrase", "credential"} {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}

// redactSecrets recursively masks sensitive map keys.
func redactSecrets(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			if sensitiveKey(key) {
				out[key] = "•••••••• (masked)"
				continue
			}
			out[key] = redactSecrets(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = redactSecrets(item)
		}
		return out
	default:
		return value
	}
}
