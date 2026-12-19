package libvirt_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestLibvirtPlugin_Read(t *testing.T) {
	p, ok := plugin.Get("vm/libvirt")
	if !ok {
		t.Fatalf("vm/libvirt not registered")
	}
	reader, ok := p.(plugin.Reader)
	if !ok {
		t.Fatalf("vm/libvirt does not implement plugin.Reader")
	}
	ctx := context.Background()
	facts := plugin.HostFacts{OSFamily: "linux"}

	t.Run("nil runner", func(t *testing.T) {
		if _, err := reader.Read(ctx, nil, facts); err == nil {
			t.Fatal("expected an error for a nil runner")
		}
	})

	t.Run("runner error", func(t *testing.T) {
		r := scriptedRunner{run: func(context.Context, string) (string, error) {
			return "", errors.New("ssh: no route to host")
		}}
		_, err := reader.Read(ctx, r, facts)
		if err == nil || !strings.Contains(err.Error(), "no route to host") {
			t.Fatalf("expected runner error to propagate, got %v", err)
		}
	})

	full := func(list, services, kvm string) string {
		return "/usr/bin/virsh\n===VIRSH_LIST===\n" + list +
			"\n===SERVICES===\n" + services +
			"\n===KVM===\n" + kvm
	}

	cases := []struct {
		name            string
		out             string
		wantHasVirsh    bool
		wantHasKvm      bool
		wantService     string
		wantKVMModule   string
		wantVMs         int
		wantFirstVMID   int
		wantFirstName   string
		wantFirstStatus string
	}{
		{
			name:          "no section markers",
			out:           "unexpected output",
			wantService:   "inactive",
			wantKVMModule: "software emulation",
		},
		{
			name:            "list only",
			out:             "/usr/bin/virsh\n===VIRSH_LIST===\n Id Name State\n 1 vm1 running",
			wantHasVirsh:    true,
			wantService:     "inactive",
			wantKVMModule:   "software emulation",
			wantVMs:         1,
			wantFirstVMID:   1,
			wantFirstName:   "1 (vm1)",
			wantFirstStatus: "RUNNING",
		},
		{
			name:          "services only",
			out:           "/usr/bin/virsh\n===VIRSH_LIST===\n===SERVICES===\nactive",
			wantHasVirsh:  true,
			wantService:   "active",
			wantKVMModule: "software emulation",
		},
		{
			name:          "virsh missing",
			out:           "NO_VIRSH\n===VIRSH_LIST===\n 1 vm1 running",
			wantHasVirsh:  false,
			wantService:   "inactive",
			wantKVMModule: "software emulation",
		},
		{
			name:          "no guests",
			out:           full("NO_GUESTS", "dead", ""),
			wantHasVirsh:  true,
			wantService:   "inactive",
			wantKVMModule: "software emulation",
		},
		{
			name:          "list error",
			out:           full("error: failed to connect to hypervisor", "dead", ""),
			wantHasVirsh:  true,
			wantService:   "inactive",
			wantKVMModule: "software emulation",
		},
		{
			name:            "amd kvm",
			out:             full(" 1 vm1 running", "active", "kvm_amd 1234 0"),
			wantHasVirsh:    true,
			wantHasKvm:      true,
			wantService:     "active",
			wantKVMModule:   "kvm_amd (AMD-V)",
			wantVMs:         1,
			wantFirstVMID:   1,
			wantFirstName:   "1 (vm1)",
			wantFirstStatus: "RUNNING",
		},
		{
			name:          "intel kvm",
			out:           full("", "active", "kvm_intel 1234 0"),
			wantHasVirsh:  true,
			wantHasKvm:    true,
			wantService:   "active",
			wantKVMModule: "kvm_intel (VT-x)",
		},
		{
			name:          "generic kvm",
			out:           full("", "dead", "kvm 1234 0"),
			wantHasVirsh:  true,
			wantHasKvm:    true,
			wantService:   "inactive",
			wantKVMModule: "kvm",
		},
		{
			name:            "non numeric id falls back",
			out:             full(" Id Name State\n foo mydomain running", "dead", ""),
			wantHasVirsh:    true,
			wantService:     "inactive",
			wantKVMModule:   "software emulation",
			wantVMs:         1,
			wantFirstVMID:   100,
			wantFirstName:   "100 (mydomain)",
			wantFirstStatus: "RUNNING",
		},
		{
			name:            "multi word stopped state",
			out:             full(" 2 ubuntu shut off", "dead", ""),
			wantHasVirsh:    true,
			wantService:     "inactive",
			wantKVMModule:   "software emulation",
			wantVMs:         1,
			wantFirstVMID:   2,
			wantFirstName:   "2 (ubuntu)",
			wantFirstStatus: "STOPPED",
		},
		{
			name:          "header separator and short lines ignored",
			out:           full(" Id Name State\n-------------\n 3 short", "dead", ""),
			wantHasVirsh:  true,
			wantService:   "inactive",
			wantKVMModule: "software emulation",
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			r := scriptedRunner{run: func(context.Context, string) (string, error) {
				return tt.out, nil
			}}
			data, err := reader.Read(ctx, r, facts)
			if err != nil {
				t.Fatalf("Read returned error: %v", err)
			}
			m, ok := data.(map[string]any)
			if !ok {
				t.Fatalf("Read returned %T, want map[string]any", data)
			}
			if got := m["hasVirsh"].(bool); got != tt.wantHasVirsh {
				t.Errorf("hasVirsh = %v, want %v", got, tt.wantHasVirsh)
			}
			if got := m["hasKvm"].(bool); got != tt.wantHasKvm {
				t.Errorf("hasKvm = %v, want %v", got, tt.wantHasKvm)
			}
			if got := m["serviceStatus"].(string); got != tt.wantService {
				t.Errorf("serviceStatus = %q, want %q", got, tt.wantService)
			}
			if got := m["kvmModule"].(string); got != tt.wantKVMModule {
				t.Errorf("kvmModule = %q, want %q", got, tt.wantKVMModule)
			}
			vms := m["vms"].([]map[string]any)
			if len(vms) != tt.wantVMs {
				t.Fatalf("vms = %d, want %d (%+v)", len(vms), tt.wantVMs, vms)
			}
			if tt.wantVMs == 0 {
				return
			}
			if got := vms[0]["vmid"].(int); got != tt.wantFirstVMID {
				t.Errorf("first vmid = %d, want %d", got, tt.wantFirstVMID)
			}
			if got := vms[0]["name"].(string); got != tt.wantFirstName {
				t.Errorf("first name = %q, want %q", got, tt.wantFirstName)
			}
			if got := vms[0]["status"].(string); got != tt.wantFirstStatus {
				t.Errorf("first status = %q, want %q", got, tt.wantFirstStatus)
			}
		})
	}
}
