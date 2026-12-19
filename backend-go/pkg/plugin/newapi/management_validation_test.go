package newapi_test

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func managementSpec() newapi.ManagementActionSpec {
	return newapi.ManagementActionSpec{
		ActionSpec: plugin.ActionSpec{
			Name: "scrub_pool",
			Options: []plugin.OptionSchema{
				{Name: "pool", Type: "string", Required: true},
				{Name: "state", Type: "select", Required: true, Enum: []string{"started", "stopped"}},
				{Name: "mode", Type: "select", Enum: []string{"fast", "deep"}},
			},
		},
		Category: newapi.ActionCategoryMaintenance,
	}
}

func TestValidateManagementOptions(t *testing.T) {
	spec := managementSpec()

	tests := []struct {
		name    string
		opts    map[string]any
		wantErr string
	}{
		{
			name: "all required options valid",
			opts: map[string]any{"pool": "tank", "state": "started"},
		},
		{
			name:    "nil options map",
			opts:    nil,
			wantErr: `missing required option "pool"`,
		},
		{
			name:    "required option nil value",
			opts:    map[string]any{"pool": nil, "state": "started"},
			wantErr: `missing required option "pool"`,
		},
		{
			name:    "required option empty string",
			opts:    map[string]any{"pool": "", "state": "started"},
			wantErr: `missing required option "pool"`,
		},
		{
			name:    "required option invalid enum",
			opts:    map[string]any{"pool": "tank", "state": "paused"},
			wantErr: `option "state" value "paused" is not in allowed enum [started stopped]`,
		},
		{
			name: "optional option absent",
			opts: map[string]any{"pool": "tank", "state": "started"},
		},
		{
			name: "optional option empty string is skipped",
			opts: map[string]any{"pool": "tank", "state": "started", "mode": ""},
		},
		{
			name: "optional option valid enum",
			opts: map[string]any{"pool": "tank", "state": "started", "mode": "deep"},
		},
		{
			name:    "optional option invalid enum",
			opts:    map[string]any{"pool": "tank", "state": "started", "mode": "slow"},
			wantErr: `option "mode" value "slow" is not in allowed enum [fast deep]`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := newapi.ValidateManagementOptions(spec, tt.opts)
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

func TestValidateManagementOptions_NonStringEnumValue(t *testing.T) {
	spec := newapi.ManagementActionSpec{
		ActionSpec: plugin.ActionSpec{
			Name: "set_level",
			Options: []plugin.OptionSchema{
				{Name: "level", Enum: []string{"1", "2"}},
			},
		},
	}
	if err := newapi.ValidateManagementOptions(spec, map[string]any{"level": 2}); err != nil {
		t.Fatalf("expected numeric enum value to match via fmt.Sprint, got %v", err)
	}
	if err := newapi.ValidateManagementOptions(spec, map[string]any{"level": 3}); err == nil {
		t.Fatal("expected error for numeric value outside enum")
	}
}

func TestValidateManagementOptions_NoOptions(t *testing.T) {
	spec := newapi.ManagementActionSpec{ActionSpec: plugin.ActionSpec{Name: "noop"}}
	if err := newapi.ValidateManagementOptions(spec, map[string]any{"ignored": true}); err != nil {
		t.Fatalf("expected no error for spec without options, got %v", err)
	}
}
