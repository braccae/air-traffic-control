package proxmox

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestReadViaSSHSortsMultipleContainers(t *testing.T) {
	r := &stubRunner{fn: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "pvesh get /version"):
			return `{"version":"8.2.4"}`, nil
		case strings.Contains(cmd, "pvesh get /nodes"):
			return `[{"node":"pong"}]`, nil
		case strings.Contains(cmd, "pvesh get /cluster/resources"):
			return `[{"type":"lxc","node":"pong","vmid":203,"name":"b"},{"type":"lxc","node":"pong","vmid":201,"name":"a"}]`, nil
		default:
			return "", fmt.Errorf("unexpected command %q", cmd)
		}
	}}

	data, err := readViaSSH(context.Background(), r, Config{Host: "pong", NodeName: "pong"})
	if err != nil {
		t.Fatalf("readViaSSH: %v", err)
	}
	containers := data["containers"].([]guestSummary)
	if len(containers) != 2 || containers[0].VMID != 201 || containers[1].VMID != 203 {
		t.Errorf("containers must be sorted by vmid, got %+v", containers)
	}
}
