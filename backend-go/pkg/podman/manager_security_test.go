package podman

import (
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

func TestPodmanManagerRejectsInjectionWithoutRunningCommands(t *testing.T) {
	badNames := []string{
		"", "web; id", "$(whoami)", "`id`",
		"web|cat /etc/passwd", "../etc/passwd", "-flag",
		strings.Repeat("a", 129),
	}
	badActions := []string{"", "rm", "exec", "start; id", "$(whoami)", "-f"}
	badUsers := []string{
		"", "alice; id", "$(whoami)", "`id`",
		"alice|cat /etc/passwd", "../etc/passwd", "-flag",
		strings.Repeat("u", 65),
	}
	badUIDs := []int{-1, -1000, 4294967295}

	newZeroCallMgr := func(t *testing.T) (*Manager, *mockRunner) {
		t.Helper()
		runner := &mockRunner{handler: func(_ ssh.Config, cmd string) (string, error) {
			t.Errorf("command runner must not be called, got %q", cmd)
			return "", nil
		}}
		return NewManager(runner, ssh.Config{}), runner
	}

	for _, name := range badNames {
		t.Run("RestartPod/"+name, func(t *testing.T) {
			mgr, r := newZeroCallMgr(t)
			if err := mgr.RestartPod(name); err == nil {
				t.Fatalf("expected error for pod %q", name)
			}
			if len(r.calls) != 0 {
				t.Fatalf("expected 0 calls, got %v", r.calls)
			}
		})
		t.Run("ContainerAction/name/"+name, func(t *testing.T) {
			mgr, r := newZeroCallMgr(t)
			if err := mgr.ContainerAction(name, "restart"); err == nil {
				t.Fatalf("expected error for container %q", name)
			}
			if len(r.calls) != 0 {
				t.Fatalf("expected 0 calls, got %v", r.calls)
			}
		})
		t.Run("GetContainerLogs/name/"+name, func(t *testing.T) {
			mgr, r := newZeroCallMgr(t)
			if _, err := mgr.GetContainerLogs(name, 50); err == nil {
				t.Fatalf("expected error for container %q", name)
			}
			if len(r.calls) != 0 {
				t.Fatalf("expected 0 calls, got %v", r.calls)
			}
		})
	}

	for _, action := range badActions {
		t.Run("ContainerAction/action/"+action, func(t *testing.T) {
			mgr, r := newZeroCallMgr(t)
			if err := mgr.ContainerAction("web", action); err == nil {
				t.Fatalf("expected error for action %q", action)
			}
			if len(r.calls) != 0 {
				t.Fatalf("expected 0 calls, got %v", r.calls)
			}
		})
	}

	t.Run("GetContainerLogs/negative_tail", func(t *testing.T) {
		mgr, r := newZeroCallMgr(t)
		if _, err := mgr.GetContainerLogs("web", -1); err == nil {
			t.Fatal("expected error for negative tail")
		}
		if len(r.calls) != 0 {
			t.Fatalf("expected 0 calls, got %v", r.calls)
		}
	})

	t.Run("GetContainerLogs/zero_tail_allowed", func(t *testing.T) {
		runner := &mockRunner{handler: func(_ ssh.Config, cmd string) (string, error) {
			if !strings.Contains(cmd, "podman logs --tail 0 web") {
				return "", fmt.Errorf("unexpected cmd: %s", cmd)
			}
			return "ok", nil
		}}
		out, err := NewManager(runner, ssh.Config{}).GetContainerLogs("web", 0)
		if err != nil || out != "ok" {
			t.Fatalf("tail=0 got (%q, %v), want (\"ok\", nil)", out, err)
		}
	})

	for _, user := range badUsers {
		t.Run("userMethods/user/"+user, func(t *testing.T) {
			mgr, r := newZeroCallMgr(t)
			if _, err := mgr.listUserContainers(user, 1000); err == nil {
				t.Errorf("listUserContainers accepted %q", user)
			}
			if _, err := mgr.listUserPods(user, 1000); err == nil {
				t.Errorf("listUserPods accepted %q", user)
			}
			if _, err := mgr.listUserImages(user, 1000); err == nil {
				t.Errorf("listUserImages accepted %q", user)
			}
			if _, err := mgr.listUserImageHistory(user, 1000, historyImageID); err == nil {
				t.Errorf("listUserImageHistory accepted %q", user)
			}
			if len(r.calls) != 0 {
				t.Fatalf("expected 0 calls, got %v", r.calls)
			}
		})
	}

	for _, uid := range badUIDs {
		t.Run(fmt.Sprintf("userMethods/uid/%d", uid), func(t *testing.T) {
			mgr, r := newZeroCallMgr(t)
			if _, err := mgr.listUserContainers("alice", uid); err == nil {
				t.Errorf("listUserContainers accepted uid %d", uid)
			}
			if _, err := mgr.listUserPods("alice", uid); err == nil {
				t.Errorf("listUserPods accepted uid %d", uid)
			}
			if _, err := mgr.listUserImages("alice", uid); err == nil {
				t.Errorf("listUserImages accepted uid %d", uid)
			}
			if _, err := mgr.listUserImageHistory("alice", uid, historyImageID); err == nil {
				t.Errorf("listUserImageHistory accepted uid %d", uid)
			}
			if len(r.calls) != 0 {
				t.Fatalf("expected 0 calls, got %v", r.calls)
			}
		})
	}
}

func TestRootlessFallbackRejectsMaliciousProbedUser(t *testing.T) {
	runner := &mockRunner{handler: func(_ ssh.Config, cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "bad;id"):
			t.Errorf("malicious probed user reached command runner: %q", cmd)
			return "", nil
		case strings.Contains(cmd, "ps -eo"):
			return "1000 bad;id /usr/bin/conmon -c cid1 -n jellyfin\n", nil
		case strings.Contains(cmd, "/etc/passwd"), strings.Contains(cmd, "/etc/subuid"),
			strings.Contains(cmd, "linger"), strings.Contains(cmd, "ls -1d /run/user"):
			return "", nil
		default:
			return "", fmt.Errorf("root command failed")
		}
	}}
	mgr := NewManager(runner, ssh.Config{})

	if err := mgr.ContainerAction("jellyfin", "restart"); err == nil {
		t.Error("ContainerAction unexpectedly succeeded for malicious probed user")
	}
	if _, err := mgr.GetContainerLogs("jellyfin", 10); err == nil {
		t.Error("GetContainerLogs unexpectedly succeeded for malicious probed user")
	}
	if err := mgr.RestartPod("media-stack"); err == nil {
		t.Error("RestartPod unexpectedly succeeded for malicious probed user")
	}
}
