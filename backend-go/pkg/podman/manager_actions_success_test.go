package podman

import (
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

// TestRootActionsSucceed covers the early-success return paths of the three
// action methods: when the rootful command succeeds there is no fallback probe.
func TestRootActionsSucceed(t *testing.T) {
	var cmds []string
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		cmds = append(cmds, cmd)
		if strings.Contains(cmd, "podman logs") {
			return "root logs", nil
		}
		return "", nil
	}}
	mgr := NewManager(runner, ssh.Config{Host: "127.0.0.1", Port: 22, User: "root"})

	if err := mgr.RestartPod("media-stack"); err != nil {
		t.Fatalf("RestartPod: expected success, got %v", err)
	}
	if err := mgr.ContainerAction("jellyfin", "restart"); err != nil {
		t.Fatalf("ContainerAction: expected success, got %v", err)
	}
	logs, err := mgr.GetContainerLogs("jellyfin", 50)
	if err != nil || logs != "root logs" {
		t.Fatalf("GetContainerLogs: expected (\"root logs\", nil), got (%q, %v)", logs, err)
	}

	if len(cmds) != 3 {
		t.Fatalf("expected exactly one command per action (no fallback probe), got %d: %q", len(cmds), cmds)
	}
	if !strings.Contains(cmds[0], "podman pod restart media-stack") {
		t.Errorf("unexpected RestartPod command: %q", cmds[0])
	}
	if !strings.Contains(cmds[1], "podman restart jellyfin") {
		t.Errorf("unexpected ContainerAction command: %q", cmds[1])
	}
	if !strings.Contains(cmds[2], "podman logs --tail 50 jellyfin") {
		t.Errorf("unexpected GetContainerLogs command: %q", cmds[2])
	}
}
