package lxc_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/vm/lxc"
)

func TestLXCPlugin_ReadBranches(t *testing.T) {
	p, ok := plugin.Get("vm/lxc")
	if !ok {
		t.Fatalf("vm/lxc not registered")
	}
	reader := p.(plugin.Reader)
	ctx := context.Background()
	facts := plugin.HostFacts{OSFamily: "linux"}

	t.Run("nil runner", func(t *testing.T) {
		if _, err := reader.Read(ctx, nil, facts); err == nil {
			t.Fatal("expected an error for a nil runner")
		}
	})

	t.Run("virsh missing", func(t *testing.T) {
		r := scriptedRunner{run: func(context.Context, string) (string, error) {
			return "NO_VIRSH", nil
		}}
		data, err := reader.Read(ctx, r, facts)
		if err != nil {
			t.Fatalf("Read returned error: %v", err)
		}
		res := data.(lxc.ReadResult)
		if res.HasLibvirt {
			t.Errorf("HasLibvirt = true, want false: %+v", res)
		}
		if !strings.Contains(res.LibvirtError, "virsh binary not found") {
			t.Errorf("LibvirtError = %q, want it to mention the missing virsh binary", res.LibvirtError)
		}
		if len(res.Containers) != 0 {
			t.Errorf("no containers may be fabricated, got %+v", res.Containers)
		}
	})

	t.Run("list command error", func(t *testing.T) {
		r := scriptedRunner{run: func(_ context.Context, cmd string) (string, error) {
			if strings.Contains(cmd, "command -v virsh") {
				return "/usr/bin/virsh", nil
			}
			return "", errors.New("ssh: broken pipe")
		}}
		data, err := reader.Read(ctx, r, facts)
		if err != nil {
			t.Fatalf("Read returned error: %v", err)
		}
		res := data.(lxc.ReadResult)
		if res.HasLibvirt {
			t.Errorf("HasLibvirt = true, want false: %+v", res)
		}
		if !strings.Contains(res.LibvirtError, "failed to execute virsh list: ssh: broken pipe") {
			t.Errorf("LibvirtError = %q, want the list execution error", res.LibvirtError)
		}
	})

	t.Run("dumpxml error keeps container with unknown specs", func(t *testing.T) {
		r := scriptedRunner{run: func(_ context.Context, cmd string) (string, error) {
			switch {
			case strings.Contains(cmd, "command -v virsh"):
				return "/usr/bin/virsh", nil
			case strings.Contains(cmd, "list --all"):
				return " Id   Name    State\n--------------------\n 1234 web-01  running\n", nil
			case strings.Contains(cmd, "dumpxml"):
				return "", errors.New("virsh: domain is not defined")
			default:
				return "", nil
			}
		}}
		data, err := reader.Read(ctx, r, facts)
		if err != nil {
			t.Fatalf("Read returned error: %v", err)
		}
		res := data.(lxc.ReadResult)
		if !res.HasLibvirt {
			t.Fatalf("HasLibvirt = false, want true: %+v", res)
		}
		if len(res.Containers) != 1 {
			t.Fatalf("expected the container to be kept despite the dumpxml error, got %+v", res.Containers)
		}
		c := res.Containers[0]
		if c.Name != "web-01" || c.Status != "RUNNING" {
			t.Errorf("unexpected container: %+v", c)
		}
		if c.VCPUs != -1 || c.RAMMiB != -1 || c.RAMGiB != -1 {
			t.Errorf("specs must stay unknown (-1) when dumpxml fails, got %+v", c)
		}
	})
}
