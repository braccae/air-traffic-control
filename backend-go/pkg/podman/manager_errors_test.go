package podman

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"air-traffic-control/backend/pkg/ssh"
)

// lockedRunner is a concurrency-safe fake CommandRunner.
type lockedRunner struct {
	mu      sync.Mutex
	handler func(cmd string) (string, error)
}

func (r *lockedRunner) RunCommand(cfg ssh.Config, cmd string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.handler(cmd)
}

// userWithContainerRunner exposes a single rootless user "deployer" (uid 1000)
// owning container "jellyfin" in pod "media-stack". Any root-level command
// fails, and the rootless command containing userFailSubstring fails too.
func userWithContainerRunner(userFailSubstring string) *mockRunner {
	return &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "ps -eo"):
			return "1000 deployer /usr/bin/conmon -c abc123\n", nil
		case strings.Contains(cmd, "/etc/passwd"):
			return "deployer:x:1000:1000::/home/deployer:/bin/bash\n", nil
		case strings.Contains(cmd, "/etc/subuid"), strings.Contains(cmd, "linger"), strings.Contains(cmd, "ls -1d /run/user"):
			return "", nil
		case strings.Contains(cmd, "-u deployer") && strings.Contains(cmd, userFailSubstring):
			return "", fmt.Errorf("rootless command failed")
		case strings.Contains(cmd, "-u deployer") && strings.Contains(cmd, "podman ps --format json") && !strings.Contains(cmd, "--all"):
			return `[{"Id":"abc123","Names":["jellyfin"]}]`, nil
		case strings.Contains(cmd, "-u deployer") && strings.Contains(cmd, "podman pod ps"):
			return `[{"Id":"pid1","Name":"media-stack"}]`, nil
		default:
			return "", fmt.Errorf("root command failed")
		}
	}}
}

func TestUserFallbackCommandErrors(t *testing.T) {
	cases := []struct {
		name string
		fail string
		run  func(*Manager) error
	}{
		{"container action", "podman restart jellyfin", func(m *Manager) error { return m.ContainerAction("jellyfin", "restart") }},
		{"pod restart", "podman pod restart media-stack", func(m *Manager) error { return m.RestartPod("media-stack") }},
		{"container logs", "podman logs --tail 50 jellyfin", func(m *Manager) error {
			_, err := m.GetContainerLogs("jellyfin", 50)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := NewManager(userWithContainerRunner(tc.fail), ssh.Config{})
			if err := tc.run(mgr); err == nil || !strings.Contains(err.Error(), "rootless command failed") {
				t.Fatalf("expected rootless command error, got %v", err)
			}
		})
	}
}

func TestRootErrorsReturnedWhenNoRootlessMatch(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		if strings.Contains(cmd, "ps -eo") {
			return "", nil
		}
		return "", fmt.Errorf("root command failed")
	}}
	mgr := NewManager(runner, ssh.Config{})

	if err := mgr.ContainerAction("missing", "restart"); err == nil || !strings.Contains(err.Error(), "root command failed") {
		t.Errorf("ContainerAction: expected root error, got %v", err)
	}
	if err := mgr.RestartPod("missing"); err == nil || !strings.Contains(err.Error(), "root command failed") {
		t.Errorf("RestartPod: expected root error, got %v", err)
	}
	if out, err := mgr.GetContainerLogs("missing", 10); err == nil || out != "" || !strings.Contains(err.Error(), "root command failed") {
		t.Errorf("GetContainerLogs: expected root error and empty output, got %q, %v", out, err)
	}
}

func TestProbeUnprivilegedUsers_ProcessTableError(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		return "", fmt.Errorf("ssh: connection refused")
	}}
	users, err := NewManager(runner, ssh.Config{}).ProbeUnprivilegedUsers()
	if err == nil || !strings.Contains(err.Error(), "failed to probe process table") {
		t.Fatalf("expected process table error, got %v", err)
	}
	if users != nil {
		t.Errorf("expected nil users on error, got %+v", users)
	}
}

func TestListAllContainers_ErrorWhenRootAndProbeFail(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		return "", fmt.Errorf("host unreachable")
	}}
	containers, err := NewManager(runner, ssh.Config{}).ListAllContainers()
	if err == nil || !strings.Contains(err.Error(), "failed to list root and rootless containers") {
		t.Fatalf("expected combined root/rootless error, got %v", err)
	}
	if containers != nil {
		t.Errorf("expected nil containers on error, got %+v", containers)
	}
}

func TestListPods_ErrorWhenRootAndProbeFail(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		return "", fmt.Errorf("host unreachable")
	}}
	pods, err := NewManager(runner, ssh.Config{}).ListPods()
	if err == nil || !strings.Contains(err.Error(), "failed to list pods") {
		t.Fatalf("expected list pods error, got %v", err)
	}
	if pods != nil {
		t.Errorf("expected nil pods on error, got %+v", pods)
	}
}

func TestListPods_InvalidRootPodsJSON(t *testing.T) {
	runner := &mockRunner{handler: func(cfg ssh.Config, cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "podman pod ps --format json"):
			return `[not-json`, nil
		case strings.Contains(cmd, "ps -eo"):
			return "", nil
		default:
			return `[]`, nil
		}
	}}
	_, err := NewManager(runner, ssh.Config{}).ListPods()
	if err == nil || !strings.Contains(err.Error(), "failed to parse pods json") {
		t.Fatalf("expected pods parse error, got %v", err)
	}
}

func TestManagerConcurrentReads(t *testing.T) {
	runner := &lockedRunner{handler: func(cmd string) (string, error) {
		switch {
		case strings.Contains(cmd, "ps -eo"):
			return "1000 deployer /usr/bin/conmon -c abc123\n", nil
		case strings.Contains(cmd, "/etc/passwd"):
			return "deployer:x:1000:1000::/home/deployer:/bin/bash\n", nil
		case strings.Contains(cmd, "podman stats"):
			return `[{"id":"abc123","name":"jellyfin","cpu_percent":"1.00%","mem_usage":"1MiB","mem_percent":"0.10%"}]`, nil
		case strings.Contains(cmd, "podman pod ps"):
			return `[{"Id":"pid1","Name":"media-stack"}]`, nil
		case strings.Contains(cmd, "podman ps"):
			return `[{"Id":"abc123","Names":["jellyfin"],"Pod":"pid1"}]`, nil
		default:
			return "", nil
		}
	}}
	mgr := NewManager(runner, ssh.Config{})

	ops := []func() error{
		func() error { _, err := mgr.ListAllContainers(); return err },
		func() error { _, err := mgr.ListPods(); return err },
		func() error { _, err := mgr.CollectStats("deployer", 1000); return err },
		func() error { _, err := mgr.ProbeUnprivilegedUsers(); return err },
	}

	var wg sync.WaitGroup
	errs := make(chan error, len(ops)*8)
	for i := 0; i < 8; i++ {
		for _, op := range ops {
			wg.Add(1)
			go func(op func() error) {
				defer wg.Done()
				if err := op(); err != nil {
					errs <- err
				}
			}(op)
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent operation failed: %v", err)
	}
}
