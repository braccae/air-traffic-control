package podman

import (
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestValidateActionUsesPodFallback(t *testing.T) {
	if err := New().ValidateAction(plugin.HostFacts{}, "restart_pod", map[string]any{"pod": "proxy-pod"}); err != nil {
		t.Errorf("expected pod option to satisfy required name, got: %v", err)
	}
}

func TestValidateActionNormalizesActionAndContainerAlias(t *testing.T) {
	if err := New().ValidateAction(plugin.HostFacts{}, "  START ", map[string]any{"container": " caddy "}); err != nil {
		t.Errorf("expected case-insensitive action with container alias to validate, got: %v", err)
	}
}

func TestValidateActionFillsBlankNameFromContainer(t *testing.T) {
	if err := New().ValidateAction(plugin.HostFacts{}, "restart", map[string]any{"name": "   ", "container": "caddy"}); err != nil {
		t.Errorf("expected container alias to fill a blank name, got: %v", err)
	}
}
