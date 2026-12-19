package assistant_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/assistant"
)

func newTestRegistry(t *testing.T, ds assistant.DataSource) *assistant.Registry {
	t.Helper()
	r, err := assistant.NewReadOnlyRegistry(ds)
	if err != nil {
		t.Fatalf("new read-only registry: %v", err)
	}
	return r
}

func TestReadOnlyRegistryContainsOnlyReadTools(t *testing.T) {
	r := newTestRegistry(t, &fakeDataSource{})
	names := r.Names()
	if len(names) == 0 {
		t.Fatal("expected registered tools")
	}
	allowed := map[string]bool{
		"list_hosts": true, "get_host": true, "list_containers": true,
		"get_host_telemetry": true, "get_host_section": true,
		"list_tasks": true, "read_host_plugin": true,
	}
	for _, name := range names {
		if !allowed[name] {
			t.Errorf("unexpected tool %q: the assistant registry must stay read-only", name)
		}
		for _, marker := range []string{"shell", "exec", "command", "ansible", "http", "write", "delete", "restart", "mutat"} {
			if strings.Contains(name, marker) {
				t.Errorf("tool %q looks mutating or unrestricted", name)
			}
		}
	}
}

func TestUnknownToolNeverExecutes(t *testing.T) {
	ds := &fakeDataSource{}
	r := newTestRegistry(t, ds)
	for _, name := range []string{"run_shell", "ansible_playbook", "http_request", "exec", "delete_host"} {
		_, err := r.Execute(context.Background(), name, json.RawMessage(`{"command":"rm -rf /"}`))
		if !errors.Is(err, assistant.ErrUnknownTool) {
			t.Fatalf("Execute(%q) error = %v, want ErrUnknownTool", name, err)
		}
	}
	if len(ds.calls) != 0 {
		t.Fatalf("unknown tools touched the data source: %v", ds.calls)
	}
}

func TestListHostsToolFilters(t *testing.T) {
	ds := &fakeDataSource{hosts: []assistant.HostSummary{
		{ID: "node-1", Name: "web-01", Tags: []string{"tag:host"}},
		{ID: "node-2", Name: "db-01"},
		{ID: "node-3", Name: "web-02", IP: "100.64.0.20"},
	}}
	r := newTestRegistry(t, ds)
	got, err := r.Execute(context.Background(), "list_hosts", json.RawMessage(`{"query":"WEB"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	hosts, ok := got.([]assistant.HostSummary)
	if !ok {
		t.Fatalf("result type = %T", got)
	}
	if len(hosts) != 2 {
		t.Fatalf("filtered hosts = %+v", hosts)
	}

	// The address is searchable too.
	got, err = r.Execute(context.Background(), "list_hosts", json.RawMessage(`{"query":"100.64.0.20"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if hosts := got.([]assistant.HostSummary); len(hosts) != 1 || hosts[0].ID != "node-3" {
		t.Fatalf("address filter = %+v", hosts)
	}
}

func TestToolArgumentsRejectUnknownFields(t *testing.T) {
	r := newTestRegistry(t, &fakeDataSource{})
	_, err := r.Execute(context.Background(), "list_hosts", json.RawMessage(`{"queery":"web"}`))
	if err == nil || !strings.Contains(err.Error(), "invalid tool arguments") {
		t.Fatalf("error = %v", err)
	}
	_, err = r.Execute(context.Background(), "list_hosts", json.RawMessage(`not json`))
	if err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("error = %v", err)
	}
}

func TestHostSectionRejectsDisallowedSection(t *testing.T) {
	ds := &fakeDataSource{}
	r := newTestRegistry(t, ds)
	_, err := r.Execute(context.Background(), "get_host_section", json.RawMessage(`{"host":"web-01","section":"vault"}`))
	if err == nil || !strings.Contains(err.Error(), "not readable") {
		t.Fatalf("error = %v", err)
	}
	if len(ds.calls) != 0 {
		t.Fatalf("disallowed section reached the data source: %v", ds.calls)
	}

	ds.sections = map[string]any{"vms": map[string]any{"vms": []any{}}}
	if _, err := r.Execute(context.Background(), "get_host_section", json.RawMessage(`{"host":"web-01","section":"vms"}`)); err != nil {
		t.Fatalf("allowed section failed: %v", err)
	}
}

func TestToolSpecsAreValidSchemas(t *testing.T) {
	r := newTestRegistry(t, &fakeDataSource{})
	for _, spec := range r.Specs() {
		if spec.Name == "" || spec.Description == "" {
			t.Errorf("spec %+v missing name/description", spec)
		}
		var schema map[string]any
		if err := json.Unmarshal(spec.Parameters, &schema); err != nil {
			t.Errorf("tool %s parameters are not JSON: %v", spec.Name, err)
			continue
		}
		if schema["type"] != "object" {
			t.Errorf("tool %s schema type = %v, want object", spec.Name, schema["type"])
		}
	}
	// Sorted for deterministic prompts.
	specs := r.Specs()
	for i := 1; i < len(specs); i++ {
		if specs[i-1].Name > specs[i].Name {
			t.Errorf("specs are not sorted: %s before %s", specs[i-1].Name, specs[i].Name)
		}
	}
}

func TestRegistryRejectsDuplicateAndInvalidTools(t *testing.T) {
	r := assistant.NewRegistry()
	tool := assistant.Tool{
		Spec:    assistant.ToolSpec{Name: "read_state", Description: "read"},
		Handler: func(context.Context, json.RawMessage) (any, error) { return nil, nil },
	}
	if err := r.Register(tool); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := r.Register(tool); err == nil || !strings.Contains(err.Error(), "already registered") {
		t.Fatalf("duplicate error = %v", err)
	}
	bad := assistant.Tool{Spec: assistant.ToolSpec{Name: "Bad-Name", Description: "x"}, Handler: tool.Handler}
	if err := r.Register(bad); err == nil {
		t.Fatal("expected invalid name error")
	}
	noHandler := assistant.Tool{Spec: assistant.ToolSpec{Name: "no_handler", Description: "x"}}
	if err := r.Register(noHandler); err == nil {
		t.Fatal("expected missing handler error")
	}
}

func TestReadPluginToolRoutesArguments(t *testing.T) {
	ds := &fakeDataSource{pluginData: map[string]any{"units": []any{}}}
	r := newTestRegistry(t, ds)
	if _, err := r.Execute(context.Background(), "read_host_plugin", json.RawMessage(`{"host":"web-01","kind":"system","name":"service"}`)); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(ds.calls) != 1 || ds.calls[0] != "ReadPlugin:web-01:system/service" {
		t.Fatalf("calls = %v", ds.calls)
	}
	if _, err := r.Execute(context.Background(), "read_host_plugin", json.RawMessage(`{"host":"web-01"}`)); err == nil {
		t.Fatal("expected missing-argument error")
	}
}
