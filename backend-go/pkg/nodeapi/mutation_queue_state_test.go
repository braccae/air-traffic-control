package nodeapi_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/hostcache"
)

// startBlockingQueueTask stages and starts a harmless local Ansible task that
// sleeps, so the queue reports IsRunning while the test drives a handler that
// stages another task. The returned function cancels the run and waits for it.
func startBlockingQueueTask(t *testing.T, h *testHarness) func() {
	t.Helper()

	// ansible.cfg points at a vault password file that is absent from a fresh
	// worktree; give the child process a real one so the play actually runs.
	vaultFile := filepath.Join(t.TempDir(), "vault-password")
	if err := os.WriteFile(vaultFile, []byte("test-vault-password\n"), 0o600); err != nil {
		t.Fatalf("write vault password: %v", err)
	}
	t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", vaultFile)

	enqueued, err := h.qStore.Enqueue(ansqueue.Task{
		Title:           "hold the queue",
		TargetNodeID:    "node-blocker",
		TargetNodeName:  "node-blocker",
		TargetHostRoute: "127.0.0.1",
		TargetSSHUser:   "core",
		TargetSSHPort:   22,
		Category:        "system",
		PrimaryModule:   "ansible.builtin.command",
		Steps: []ansqueue.Step{{
			Name:       "hold",
			Module:     "ansible.builtin.command",
			Parameters: map[string]any{"cmd": "sleep 10"},
		}},
		Connection: &ansqueue.Connection{Plugin: "connection/local", Host: "127.0.0.1", Port: 22, User: "core"},
		Become:     ansqueue.BoolPtr(false),
		Status:     ansqueue.StatusStaged,
	})
	if err != nil {
		t.Fatalf("enqueue blocking task: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = h.qStore.ExecuteNextTask(ctx, ansqueue.Options{
			WorkDir:   ansqueue.ResolveWorkDir(),
			TaskID:    enqueued.ID,
			TaskStore: h.store,
		})
	}()

	deadline := time.Now().Add(15 * time.Second)
	for !h.qStore.Snapshot().IsRunning {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("blocking queue task did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}

	return func() {
		cancel()
		<-done
	}
}

// TestFirewallMutationWhileQueueBusyReportsApplied covers the success branches
// of applyFirewallTask consumers when the queue cannot run the staged task
// because another run is already in flight: the task is staged, nothing runs,
// and the handler still reports the applied write.
func TestFirewallMutationWhileQueueBusyReportsApplied(t *testing.T) {
	h := setupMutationTestHarness(t)
	h.runner.setRunFn(firewallRunner("", nil))
	release := startBlockingQueueTask(t, h)
	defer release()

	resp, data := doJSONRequest(t, h.ts.URL+"/api/nodes/node-1/firewall/rules", http.MethodPost, map[string]any{
		"port": "8080", "protocol": "tcp", "plugin": "nftables",
	})
	if resp.StatusCode != http.StatusOK || data["applied"] != true {
		t.Fatalf("add rule while queue busy = %d %+v", resp.StatusCode, data)
	}
}

// TestFirewallDeleteManagedRuleWhileQueueBusyReportsApplied covers the same
// busy-queue success branch on the managed-rule delete path.
func TestFirewallDeleteManagedRuleWhileQueueBusyReportsApplied(t *testing.T) {
	h := setupMutationTestHarness(t)
	h.runner.setRunFn(firewallRunner("", nil))
	// Two managed rules: deleting the 8080 forward leaves the masquerade rule,
	// so the handler re-renders the drop-in through the queue.
	for _, rule := range []hostcache.FirewallRule{
		{
			ID:        "fw-node-1-nftables-forward-8080-tcp",
			HostID:    "node-1",
			Plugin:    "nftables",
			Kind:      "forward_port",
			Params:    map[string]string{"port": "8080", "proto": "tcp", "toport": "80"},
			Permanent: true,
		},
		{
			ID:        "fw-node-1-nftables-masquerade",
			HostID:    "node-1",
			Plugin:    "nftables",
			Kind:      "masquerade",
			Params:    map[string]string{},
			Permanent: true,
		},
	} {
		if err := h.store.UpsertFirewallRule(rule); err != nil {
			t.Fatalf("UpsertFirewallRule(%s): %v", rule.ID, err)
		}
	}
	release := startBlockingQueueTask(t, h)
	defer release()

	resp, data := doJSONRequest(t, h.ts.URL+"/api/nodes/node-1/firewall/rules/8080/tcp", http.MethodDelete, nil)
	if resp.StatusCode != http.StatusOK || data["applied"] != true {
		t.Fatalf("delete managed rule while queue busy = %d %+v", resp.StatusCode, data)
	}
}
