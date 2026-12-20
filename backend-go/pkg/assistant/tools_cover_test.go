package assistant_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/assistant"
)

// executeTool runs one tool call with string arguments against r.
func executeTool(t *testing.T, r *assistant.Registry, tool, args string) (any, error) {
	t.Helper()
	return r.Execute(context.Background(), tool, json.RawMessage(args))
}

func TestRegistryHasReportsRegisteredTools(t *testing.T) {
	r := newTestRegistry(t, &fakeDataSource{})
	if !r.Has("list_hosts") {
		t.Fatal(`Has("list_hosts") = false, want true`)
	}
	if r.Has("nope") {
		t.Fatal(`Has("nope") = true, want false`)
	}
	if assistant.NewRegistry().Has("list_hosts") {
		t.Fatal("an empty registry reported a registered tool")
	}
}

func TestRegisterRejectsInvalidParametersJSON(t *testing.T) {
	r := assistant.NewRegistry()
	err := r.Register(assistant.Tool{
		Spec:    assistant.ToolSpec{Name: "x_tool", Parameters: json.RawMessage("{invalid")},
		Handler: func(context.Context, json.RawMessage) (any, error) { return nil, nil },
	})
	if err == nil || !strings.Contains(err.Error(), "parameters are not valid JSON") {
		t.Fatalf("Register error = %v, want invalid parameters error", err)
	}
	if r.Has("x_tool") {
		t.Fatal("a tool with invalid parameters was registered")
	}
}

func TestExecuteDefaultsEmptyArgumentsToEmptyObject(t *testing.T) {
	ds := &fakeDataSource{}
	r := newTestRegistry(t, ds)
	for _, args := range []json.RawMessage{nil, {}} {
		ds.calls = nil
		if _, err := r.Execute(context.Background(), "list_tasks", args); err != nil {
			t.Fatalf("Execute with args %q: %v", args, err)
		}
		if len(ds.calls) != 1 || ds.calls[0] != "ListTasks:20" {
			t.Fatalf("calls for args %q = %v, want [ListTasks:20]", args, ds.calls)
		}
	}
}

func TestNewReadOnlyRegistryRequiresDataSource(t *testing.T) {
	r, err := assistant.NewReadOnlyRegistry(nil)
	if err == nil || !strings.Contains(err.Error(), "requires a data source") {
		t.Fatalf("NewReadOnlyRegistry(nil) error = %v, want a data source error", err)
	}
	if r != nil {
		t.Fatalf("NewReadOnlyRegistry(nil) registry = %v, want nil", r)
	}
}

// TestToolHandlersRejectMalformedArguments drives each handler's decode arm
// with valid JSON that cannot decode into its argument struct.
func TestToolHandlersRejectMalformedArguments(t *testing.T) {
	tests := []struct {
		tool string
		args string
	}{
		{tool: "get_host", args: `{"host":1}`},
		{tool: "list_containers", args: `{"host":true}`},
		{tool: "get_host_telemetry", args: `{"host":[]}`},
		{tool: "get_host_section", args: `{"host":"web-01","section":1}`},
		{tool: "list_tasks", args: `{"limit":"lots"}`},
		{tool: "read_host_plugin", args: `{"host":"web-01","kind":"system","name":7}`},
	}
	for _, tt := range tests {
		t.Run(tt.tool, func(t *testing.T) {
			ds := &fakeDataSource{}
			r := newTestRegistry(t, ds)
			_, err := executeTool(t, r, tt.tool, tt.args)
			if err == nil || !strings.Contains(err.Error(), "invalid tool arguments") {
				t.Fatalf("error = %v, want invalid tool arguments", err)
			}
			if len(ds.calls) != 0 {
				t.Fatalf("malformed arguments reached the data source: %v", ds.calls)
			}
		})
	}
}

// TestToolHandlersRequireArguments drives each handler's required-argument arm.
func TestToolHandlersRequireArguments(t *testing.T) {
	tests := []struct {
		tool    string
		args    string
		wantErr string
	}{
		{tool: "get_host", args: `{}`, wantErr: "host is required"},
		{tool: "list_containers", args: `{}`, wantErr: "host is required"},
		{tool: "get_host_telemetry", args: `{}`, wantErr: "host is required"},
		{tool: "get_host_section", args: `{"host":"web-01"}`, wantErr: "host and section are required"},
		{tool: "get_host_section", args: `{"section":"vms"}`, wantErr: "host and section are required"},
	}
	for _, tt := range tests {
		t.Run(tt.tool+"/"+tt.args, func(t *testing.T) {
			ds := &fakeDataSource{}
			r := newTestRegistry(t, ds)
			_, err := executeTool(t, r, tt.tool, tt.args)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if len(ds.calls) != 0 {
				t.Fatalf("missing arguments reached the data source: %v", ds.calls)
			}
		})
	}
}

// TestToolHandlersReturnDataSourceErrors proves read failures surface unchanged
// instead of being swallowed or replaced with synthetic data.
func TestToolHandlersReturnDataSourceErrors(t *testing.T) {
	sentinel := errors.New("host cache unavailable")
	tests := []struct {
		tool      string
		args      string
		wantCalls []string
	}{
		{tool: "list_hosts", args: `{}`, wantCalls: []string{"ListHosts"}},
		{tool: "get_host", args: `{"host":"web-01"}`, wantCalls: []string{"GetHost:web-01"}},
		{tool: "list_containers", args: `{"host":"web-01"}`, wantCalls: []string{"HostContainers:web-01"}},
		{tool: "get_host_telemetry", args: `{"host":"web-01"}`, wantCalls: []string{"HostTelemetry:web-01"}},
		{tool: "get_host_section", args: `{"host":"web-01","section":"vms"}`, wantCalls: []string{"HostSection:web-01:vms"}},
		{tool: "list_tasks", args: `{}`, wantCalls: []string{"ListTasks:20"}},
		{tool: "read_host_plugin", args: `{"host":"web-01","kind":"system","name":"service"}`, wantCalls: []string{"ReadPlugin:web-01:system/service"}},
	}
	for _, tt := range tests {
		t.Run(tt.tool, func(t *testing.T) {
			ds := &fakeDataSource{err: sentinel}
			r := newTestRegistry(t, ds)
			_, err := executeTool(t, r, tt.tool, tt.args)
			if !errors.Is(err, sentinel) {
				t.Fatalf("error = %v, want %v", err, sentinel)
			}
			if !reflect.DeepEqual(ds.calls, tt.wantCalls) {
				t.Fatalf("calls = %v, want %v", ds.calls, tt.wantCalls)
			}
		})
	}
}

// TestToolHandlersSucceed checks that each handler routes decoded arguments to
// the matching data-source method and returns its value.
func TestToolHandlersSucceed(t *testing.T) {
	tests := []struct {
		tool      string
		args      string
		ds        *fakeDataSource
		wantCalls []string
		want      any
	}{
		{
			tool: "get_host", args: `{"host":"web-01"}`,
			ds:        &fakeDataSource{host: map[string]any{"name": "web-01"}},
			wantCalls: []string{"GetHost:web-01"},
			want:      map[string]any{"name": "web-01"},
		},
		{
			tool: "list_containers", args: `{"host":"web-01"}`,
			ds:        &fakeDataSource{containers: []any{"podman"}},
			wantCalls: []string{"HostContainers:web-01"},
			want:      []any{"podman"},
		},
		{
			tool: "get_host_telemetry", args: `{"host":"web-01"}`,
			ds:        &fakeDataSource{telemetry: map[string]any{"cpu": 12.5}},
			wantCalls: []string{"HostTelemetry:web-01"},
			want:      map[string]any{"cpu": 12.5},
		},
		{
			tool: "list_tasks", args: `{"limit":5}`,
			ds:        &fakeDataSource{tasks: []assistant.TaskSummary{{ID: "t1"}}},
			wantCalls: []string{"ListTasks:5"},
			want:      []assistant.TaskSummary{{ID: "t1"}},
		},
		{
			tool: "list_tasks", args: `{"limit":500}`,
			ds:        &fakeDataSource{tasks: []assistant.TaskSummary{{ID: "t2"}}},
			wantCalls: []string{"ListTasks:100"},
			want:      []assistant.TaskSummary{{ID: "t2"}},
		},
		{
			tool: "read_host_plugin", args: `{"host":"web-01","kind":"storage","name":"zfs"}`,
			ds:        &fakeDataSource{pluginData: map[string]any{"pools": []any{}}},
			wantCalls: []string{"ReadPlugin:web-01:storage/zfs"},
			want:      map[string]any{"pools": []any{}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.tool+"/"+tt.args, func(t *testing.T) {
			r := newTestRegistry(t, tt.ds)
			got, err := executeTool(t, r, tt.tool, tt.args)
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("result = %#v, want %#v", got, tt.want)
			}
			if !reflect.DeepEqual(tt.ds.calls, tt.wantCalls) {
				t.Fatalf("calls = %v, want %v", tt.ds.calls, tt.wantCalls)
			}
		})
	}
}
