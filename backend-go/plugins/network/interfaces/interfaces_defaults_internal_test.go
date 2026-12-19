package interfaces

import "testing"

func TestDefaultInterfaceSettingsFallBackToSchemaDefaults(t *testing.T) {
	if got := defaultInterfaceName(); got != "eth0" {
		t.Errorf("defaultInterfaceName() = %q, want %q", got, "eth0")
	}
	if got := defaultInterfaceType(); got != "wireguard" {
		t.Errorf("defaultInterfaceType() = %q, want %q", got, "wireguard")
	}
	if got := defaultMTU(); got != 1500 {
		t.Errorf("defaultMTU() = %d, want %d", got, 1500)
	}
}
