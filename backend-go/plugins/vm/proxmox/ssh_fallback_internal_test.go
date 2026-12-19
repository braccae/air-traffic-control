package proxmox

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// stubRunner answers SSH commands from a callback and records the calls.
type stubRunner struct {
	fn    func(cmd string) (string, error)
	calls []string
}

func (s *stubRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	s.calls = append(s.calls, cmd)
	if s.fn == nil {
		return "", fmt.Errorf("stubRunner: no response for %q", cmd)
	}
	return s.fn(cmd)
}

func TestReadViaSSHNilRunner(t *testing.T) {
	if _, err := readViaSSH(context.Background(), nil, Config{Host: "pve"}); err == nil {
		t.Error("expected an error without a runner")
	}
}

func TestReadViaSSHToleratesMalformedProbes(t *testing.T) {
	r := &stubRunner{fn: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "pvesh get /version"):
			return "not json", nil
		case strings.Contains(cmd, "pvesh get /nodes"):
			return "not json", nil
		case strings.Contains(cmd, "hostname -s"):
			return "pong\n", nil
		case strings.Contains(cmd, "pvesh get /cluster/resources"):
			return "not json", nil
		default:
			return "", fmt.Errorf("unexpected command %q", cmd)
		}
	}}

	data, err := readViaSSH(context.Background(), r, Config{Host: "pong"})
	if err != nil {
		t.Fatalf("readViaSSH: %v", err)
	}
	if data["version"] != "unknown" || data["release"] != "" {
		t.Errorf("malformed version should degrade to unknown, got %v/%v", data["version"], data["release"])
	}
	if data["node"] != "pong" {
		t.Errorf("expected the hostname identity, got %v", data["node"])
	}
	summary := data["summary"].(map[string]any)
	if summary["vms"] != 0 || summary["containers"] != 0 {
		t.Errorf("expected no guests, got %+v", summary)
	}
}

func TestReadViaSSHDeclaredNodeScopesTheListing(t *testing.T) {
	r := &stubRunner{fn: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "pvesh get /version"):
			return `{"version":"8.2.4","release":"8.2"}`, nil
		case strings.Contains(cmd, "pvesh get /nodes"):
			return `[{"node":"pong","status":"online","type":"node","maxcpu":8,"maxmem":1024,"mem":512,"uptime":10}]`, nil
		case strings.Contains(cmd, "pvesh get /cluster/resources"):
			return `[{"type":"qemu","node":"pong","vmid":102,"name":"b"},{"type":"qemu","node":"pong","vmid":101,"name":"a"},{"type":"lxc","node":"pong","vmid":201,"name":"ct"},{"type":"qemu","node":"noodle","vmid":103,"name":"other"}]`, nil
		default:
			return "", fmt.Errorf("unexpected command %q", cmd)
		}
	}}

	data, err := readViaSSH(context.Background(), r, Config{Host: "pong", NodeName: "pong"})
	if err != nil {
		t.Fatalf("readViaSSH: %v", err)
	}
	vms := data["vms"].([]guestSummary)
	if len(vms) != 2 || vms[0].VMID != 101 || vms[1].VMID != 102 {
		t.Errorf("expected VMs sorted by vmid, got %+v", vms)
	}
	if vms[0].Console == nil {
		t.Error("expected a static console descriptor")
	}
	containers := data["containers"].([]guestSummary)
	if len(containers) != 1 || containers[0].VMID != 201 {
		t.Errorf("unexpected containers: %+v", containers)
	}
	summary := data["summary"].(map[string]any)
	if summary["excluded"] != 1 || summary["filteredTo"] != "pong" {
		t.Errorf("unexpected summary: %+v", summary)
	}
}

func TestReadViaSSHRejectsForeignDeclaredNode(t *testing.T) {
	r := &stubRunner{fn: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "pvesh get /nodes"):
			return `[{"node":"pong"}]`, nil
		default:
			return "not json", nil
		}
	}}
	_, err := readViaSSH(context.Background(), r, Config{Host: "pong", NodeName: "banana"})
	if err == nil || !strings.Contains(err.Error(), "not a member of this cluster") {
		t.Errorf("expected a membership error, got %v", err)
	}
}

func TestReadViaSSHFailsWhenIdentityIsUnknown(t *testing.T) {
	r := &stubRunner{fn: func(cmd string) (string, error) {
		return "", fmt.Errorf("command failed")
	}}
	if _, err := readViaSSH(context.Background(), r, Config{Host: "pong"}); err == nil {
		t.Error("expected an identity resolution error")
	}
}
