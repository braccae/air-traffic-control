package nodeapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestPackagesCheckReaderTimeoutMarksOffline covers the plugin-reader timeout
// branch: manager detection succeeds but the reader itself outlives the
// request deadline.
func TestPackagesCheckReaderTimeoutMarksOffline(t *testing.T) {
	runner := &stubRunner{runFn: func(ctx context.Context, _ *Object, cmd string, _ time.Duration) (string, error) {
		if strings.Contains(cmd, "which bootc") {
			return "dnf", nil
		}
		<-ctx.Done()
		return "", ctx.Err()
	}}
	api, _ := newMutationHandlerAPI(t, runner)

	rec := httptest.NewRecorder()
	api.handlePackagesCheck(rec, httptest.NewRequest(http.MethodGet, "/?timeout=1", nil), "node-1")
	payload := decodeMutationResponse(t, rec)
	if payload["offline"] != true || payload["unmonitored"] != true {
		t.Fatalf("payload = %+v, want offline/unmonitored markers", payload)
	}
}

// TestPackagesApplyDefaultsSSHUser covers the "core" fallback for a node that
// carries no sshUser.
func TestPackagesApplyDefaultsSSHUser(t *testing.T) {
	api, store := newMutationHandlerAPI(t, &stubRunner{})
	node := NewObject()
	node.SetString("id", "node-pkg")
	node.SetString("name", "pkg-host")
	node.SetString("ip", "192.168.1.80")
	seedNodeObject(t, store, node)

	rec := httptest.NewRecorder()
	api.handlePackagesApply(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"manager":"dnf"}`)), "node-pkg")
	payload := decodeMutationResponse(t, rec)
	task, _ := payload["task"].(map[string]any)
	if task["user"] != "core@ssh-agent" {
		t.Errorf("task user = %v, want the core default", task["user"])
	}
	waitForBackgroundTasks(t, store)
}

// TestVmCreateFallsBackToNameAndCoreUser covers the node target and ssh user
// defaults used when the node has no tailscaleHost/sshUser.
func TestVmCreateFallsBackToNameAndCoreUser(t *testing.T) {
	api, store := newMutationHandlerAPI(t, &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
		return "domain defined", nil
	}})
	node := NewObject()
	node.SetString("id", "node-vm-fallback")
	node.SetString("name", "vm-fallback-host")
	node.SetString("ip", "192.168.1.81")
	seedNodeObject(t, store, node)

	rec := httptest.NewRecorder()
	api.handleVmCreate(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"vm-fallback"}`)), "node-vm-fallback")
	if rec.Code != http.StatusOK {
		t.Fatalf("vm create = %d: %s", rec.Code, rec.Body.String())
	}

	tasks, err := store.GetAllTasks(20)
	if err != nil {
		t.Fatalf("GetAllTasks: %v", err)
	}
	found := false
	for _, task := range tasks {
		if !strings.Contains(task.Description, "vm-fallback") {
			continue
		}
		found = true
		if task.NodeTarget != "vm-fallback-host" {
			t.Errorf("NodeTarget = %q, want the node name fallback", task.NodeTarget)
		}
		if task.User != "core@ssh-agent" {
			t.Errorf("User = %q, want the core default", task.User)
		}
	}
	if !found {
		t.Fatalf("no VM task recorded: %+v", tasks)
	}
}

// TestFirewallAddServiceRuleMapsServiceParam covers the allow_service mapping
// in firewallRuleParams for a raw firewall flavour.
func TestFirewallAddServiceRuleMapsServiceParam(t *testing.T) {
	api, _ := newMutationHandlerAPI(t, &stubRunner{})

	rec := httptest.NewRecorder()
	api.handleFirewallAddRule(rec, httptest.NewRequest(http.MethodPost, "/",
		strings.NewReader(`{"port":"8080","service":"http","plugin":"nftables"}`)), "node-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("add service rule = %d: %s", rec.Code, rec.Body.String())
	}
}

// TestUsersSmbPasswordRejectsInvalidUser covers the SanitizeUsername failure in
// the Samba password handler.
func TestUsersSmbPasswordRejectsInvalidUser(t *testing.T) {
	api, _ := newMutationHandlerAPI(t, &stubRunner{})

	rec := httptest.NewRecorder()
	api.handleUsersSmbPassword(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"password":"secret"}`)), "node-1", "bad!user")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Invalid username") {
		t.Errorf("body = %s, want the username validation error", rec.Body.String())
	}
}
