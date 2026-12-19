package newapi_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func taskTypeSpec() newapi.TaskTypeSpec {
	return newapi.TaskTypeSpec{
		Type:           newapi.TaskTypeStorageOp,
		Label:          "Storage Operation",
		SupportsDryRun: true,
		Parameters: []plugin.OptionSchema{
			{Name: "pool", Type: "string", Required: true},
			{Name: "op", Type: "select", Enum: []string{"scrub", "trim"}},
			{Name: "level", Type: "select", Enum: []string{"1", "2"}},
			{Name: "flags", Type: "string"},
		},
	}
}

func validTaskRequest() newapi.TaskRequest {
	return newapi.TaskRequest{
		ID:     "req-1",
		Type:   newapi.TaskTypeStorageOp,
		NodeID: "node-1",
		Params: map[string]any{"pool": "tank", "op": "scrub"},
	}
}

func TestValidateTaskRequest(t *testing.T) {
	spec := taskTypeSpec()

	tests := []struct {
		name    string
		spec    newapi.TaskTypeSpec
		mutate  func(*newapi.TaskRequest)
		wantErr string
	}{
		{
			name: "valid request",
		},
		{
			name:    "empty type",
			mutate:  func(r *newapi.TaskRequest) { r.Type = "" },
			wantErr: "task request type cannot be empty",
		},
		{
			name:    "whitespace type",
			mutate:  func(r *newapi.TaskRequest) { r.Type = "   " },
			wantErr: "task request type cannot be empty",
		},
		{
			name:    "type mismatch with spec",
			mutate:  func(r *newapi.TaskRequest) { r.Type = newapi.TaskTypeHostProbe },
			wantErr: `task request type "host_probe" does not match spec type "storage_op"`,
		},
		{
			name:    "empty node ID",
			mutate:  func(r *newapi.TaskRequest) { r.NodeID = "" },
			wantErr: "task request nodeId cannot be empty",
		},
		{
			name:    "whitespace node ID",
			mutate:  func(r *newapi.TaskRequest) { r.NodeID = "  " },
			wantErr: "task request nodeId cannot be empty",
		},
		{
			name:    "dry run unsupported",
			spec:    newapi.TaskTypeSpec{Type: newapi.TaskTypeStorageOp},
			mutate:  func(r *newapi.TaskRequest) { r.DryRun = true },
			wantErr: `task type "storage_op" does not support dry-run execution`,
		},
		{
			name:    "required parameter missing",
			mutate:  func(r *newapi.TaskRequest) { r.Params = map[string]any{"op": "scrub"} },
			wantErr: `missing required parameter "pool" for task type "storage_op"`,
		},
		{
			name:    "required parameter nil",
			mutate:  func(r *newapi.TaskRequest) { r.Params = map[string]any{"pool": nil} },
			wantErr: `missing required parameter "pool" for task type "storage_op"`,
		},
		{
			name:    "required parameter empty string",
			mutate:  func(r *newapi.TaskRequest) { r.Params = map[string]any{"pool": ""} },
			wantErr: `missing required parameter "pool" for task type "storage_op"`,
		},
		{
			name:    "optional parameter invalid enum",
			mutate:  func(r *newapi.TaskRequest) { r.Params["op"] = "unknown" },
			wantErr: `parameter "op" value "unknown" is not in allowed enum [scrub trim]`,
		},
		{
			name:   "optional parameter with numeric enum value",
			mutate: func(r *newapi.TaskRequest) { r.Params["level"] = 2 },
		},
		{
			name:    "optional parameter with numeric enum mismatch",
			mutate:  func(r *newapi.TaskRequest) { r.Params["level"] = 3 },
			wantErr: `parameter "level" value "3" is not in allowed enum [1 2]`,
		},
		{
			name:   "parameter without enum accepts any value",
			mutate: func(r *newapi.TaskRequest) { r.Params["flags"] = "anything" },
		},
		{
			name:   "optional parameter explicitly empty is skipped",
			mutate: func(r *newapi.TaskRequest) { r.Params["op"] = "" },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := validTaskRequest()
			if tt.mutate != nil {
				tt.mutate(&req)
			}
			s := spec
			if tt.spec.Type != "" {
				s = tt.spec
			}
			err := newapi.ValidateTaskRequest(s, req)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tt.wantErr, err.Error())
			}
		})
	}
}

func TestValidateTaskRequest_EmptySpecTypeSkipsTypeMatch(t *testing.T) {
	spec := newapi.TaskTypeSpec{SupportsDryRun: true}
	req := newapi.TaskRequest{Type: newapi.TaskTypeCustom, NodeID: "node-1"}
	if err := newapi.ValidateTaskRequest(spec, req); err != nil {
		t.Fatalf("expected empty spec type to skip type matching, got %v", err)
	}
}
