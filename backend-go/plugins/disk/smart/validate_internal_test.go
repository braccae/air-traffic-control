package smart

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestValidateAction(t *testing.T) {
	facts := plugin.HostFacts{NodeID: "node1", OSFamily: "linux"}

	cases := []struct {
		name    string
		action  string
		opts    map[string]any
		wantErr bool
	}{
		{"disk option", "smart_test", map[string]any{"disk": "sda"}, false},
		{"device alias", "short_test", map[string]any{"device": "/dev/nvme0n1"}, false},
		{"name alias", "smart-test", map[string]any{"name": "vda"}, false},
		{"disk wins over aliases", "smart_test", map[string]any{"disk": "sda", "device": "sdb", "name": "sdc"}, false},
		{"nil options", "smart_test", nil, true},
		{"empty disk with empty aliases", "smart_test", map[string]any{"disk": "", "device": "", "name": ""}, true},
		{"unknown action", "unknown_action", map[string]any{"disk": "sda"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := New().ValidateAction(facts, tc.action, tc.opts)
			if tc.wantErr && err == nil {
				t.Fatal("expected an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
