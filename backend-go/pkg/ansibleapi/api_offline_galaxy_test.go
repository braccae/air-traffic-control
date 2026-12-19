package ansibleapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/collections"
)

// TestGalaxyCatalogMethodGuard covers the non-GET guard on the catalog.
func TestGalaxyCatalogMethodGuard(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/catalog", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("POST catalog status = %d, want 405", status)
	}
}

func TestGalaxyInstallValidationBranches(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/ansible/collections/install", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("GET install status = %d, want 405", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/install", map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("empty install body status = %d, want 400", status)
	}
}

// TestGalaxyInstallSuccessAndFailure exercises both the install/store/broadcast
// path and the error payload, with a stub ansible-galaxy on PATH.
func TestGalaxyInstallSuccessAndFailure(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	mgr := wireCollectionManager(t, env)

	isolateGalaxy(t, writeFakeGalaxy(t, `if [ "$2" = "install" ]; then
  echo "installed $3"
  exit 0
fi
if [ "$2" = "list" ]; then
  printf '%s' '{"p":{"acme.widgets":{"version":"1.0.0"}}}'
  exit 0
fi
exit 1`))

	status, res := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/install", map[string]any{"collection": "acme.widgets"})
	if status != http.StatusOK || res["success"] != true {
		t.Fatalf("install: %d %v", status, res)
	}
	if _, ok := res["collections"]; !ok {
		t.Errorf("install response must include the refreshed collection list: %v", res)
	}
	if mgr.IsDisabled("acme.widgets") {
		t.Error("a manual install must clear a previous opt-out")
	}
	if got := countEvents(env.events, "task_started"); got == 0 {
		t.Error("install must broadcast a task_started event")
	}

	isolateGalaxy(t, writeFakeGalaxy(t, `echo "galaxy exploded" >&2
exit 2`))
	status, res = doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/install", map[string]any{"collection": "acme.widgets"})
	if status != http.StatusInternalServerError || res["success"] != false {
		t.Fatalf("failed install: %d %v", status, res)
	}
	if msg, _ := res["error"].(string); !strings.Contains(msg, "galaxy exploded") {
		t.Errorf("error = %q, want the galaxy output", msg)
	}
}

// TestGalaxyCollectionsListWarnsWithoutGalaxy covers the empty-list warning
// branch, the DELETE delegation and the default method guard.
func TestGalaxyCollectionsListWarnsWithoutGalaxy(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	isolateGalaxy(t, t.TempDir()) // no ansible-galaxy anywhere

	status, res := doJSON(t, env.server, http.MethodGet, "/api/ansible/collections", nil)
	if status != http.StatusOK || res["success"] != true {
		t.Fatalf("list: %d %v", status, res)
	}
	if warning, _ := res["warning"].(string); warning == "" {
		t.Errorf("expected a warning when ansible-galaxy is unavailable: %v", res)
	}
	if items, ok := res["collections"].([]any); !ok || len(items) != 0 {
		t.Errorf("collections = %v, want an empty array", res["collections"])
	}

	// DELETE /api/ansible/collections delegates to the remove handler; an
	// empty body is rejected there.
	if status, _ := doJSON(t, env.server, http.MethodDelete, "/api/ansible/collections", nil); status != http.StatusBadRequest {
		t.Fatalf("DELETE with an empty body status = %d, want 400", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPatch, "/api/ansible/collections", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("PATCH status = %d, want 405", status)
	}
}

// TestGalaxyCollectionsSubtreeRouting covers the install/remove aliases and the
// method guard. The aliases are invoked directly because the mux registers more
// specific patterns for the same paths.
func TestGalaxyCollectionsSubtreeRouting(t *testing.T) {
	env := setupAnsibleTestEnv(t)

	for _, tc := range []struct {
		name string
		body string
	}{
		{"install", `{}`},
		{"remove", `{}`},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/ansible/collections/"+tc.name, strings.NewReader(tc.body))
		env.api.handleGalaxyCollectionsSubtree(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("subtree %s status = %d, want 400", tc.name, rec.Code)
		}
	}

	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/ansible/collections/acme.widgets", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("GET subtree status = %d, want 405", status)
	}
}

// TestGalaxyRemoveHandlerOutcomes covers the method guard, the not-installed
// 404, the core-collection 400 and the successful removal with bookkeeping.
func TestGalaxyRemoveHandlerOutcomes(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	mgr := wireCollectionManager(t, env)
	t.Setenv("HOME", t.TempDir())
	venv := t.TempDir()
	t.Setenv("ANSIBLE_VENV_PATH", venv)
	t.Setenv("PATH", t.TempDir()) // no ansible-galaxy needed for removal

	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/ansible/collections/remove", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("GET remove status = %d, want 405", status)
	}

	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/remove", map[string]any{"collection": "acme.missing"}); status != http.StatusNotFound {
		t.Fatalf("removing a missing collection status = %d, want 404", status)
	}
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/remove", map[string]any{"collection": "ansible.builtin"}); status != http.StatusBadRequest {
		t.Fatalf("removing ansible.builtin status = %d, want 400", status)
	}

	target := filepath.Join(venv, "collections", "ansible_collections", "acme", "widgets")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	status, res := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/remove", map[string]any{"collection": "acme.widgets"})
	if status != http.StatusOK || res["success"] != true {
		t.Fatalf("remove: %d %v", status, res)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("collection directory still present: %v", err)
	}
	if !mgr.IsDisabled("acme.widgets") {
		t.Error("a successful removal must record the opt-out")
	}
	disabled, _ := res["disabled"].([]any)
	found := false
	for _, entry := range disabled {
		if entry == "acme.widgets" {
			found = true
		}
	}
	if !found {
		t.Errorf("disabled = %v, want acme.widgets", disabled)
	}
	if got := countEvents(env.events, "task_started"); got == 0 {
		t.Error("removal must broadcast a task_started event")
	}
}

// TestGalaxyUpdatesReportsAvailableUpdates primes the manager's version cache so
// the update-available counter is exercised without a network lookup.
func TestGalaxyUpdatesReportsAvailableUpdates(t *testing.T) {
	env := setupAnsibleTestEnv(t)
	if status, _ := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/updates", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("POST updates status = %d, want 405", status)
	}
	// No wired manager and no process-wide default in unit tests.
	if status, _ := doJSON(t, env.server, http.MethodGet, "/api/ansible/collections/updates", nil); status != http.StatusServiceUnavailable {
		t.Fatalf("updates without a manager status = %d, want 503", status)
	}

	mgr := collections.New(env.tempDir)
	state := &memoryState{values: map[string]string{}}
	primed := fmt.Sprintf(`{"latest":{"acme.widgets":{"version":"2.0.0","checkedAt":%d}}}`, time.Now().UnixMilli())
	if err := state.Save("ansible/collections", map[string]any{"state": primed}); err != nil {
		t.Fatalf("prime state: %v", err)
	}
	mgr.SetStateStore(state)
	mgr.SetGalaxyRunner(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[1] == "list" {
			return `{"p":{"acme.widgets":{"version":"1.0.0"}}}`, nil
		}
		return "ok", nil
	})
	env.api.SetCollectionsManager(mgr)

	status, res := doJSON(t, env.server, http.MethodGet, "/api/ansible/collections/updates", nil)
	if status != http.StatusOK || res["updatesAvailable"] != float64(1) {
		t.Fatalf("updates: %d %v", status, res)
	}
}

// TestGalaxyUpdateHandlerBranches covers malformed bodies, invalid names, the
// missing-manager guard and the failing-install status.
func TestGalaxyUpdateHandlerBranches(t *testing.T) {
	t.Run("validation and no manager", func(t *testing.T) {
		env := setupAnsibleTestEnv(t)
		if status, _ := doJSON(t, env.server, http.MethodGet, "/api/ansible/collections/update", nil); status != http.StatusMethodNotAllowed {
			t.Fatalf("GET update status = %d, want 405", status)
		}
		if status, _ := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/update", "{bad"); status != http.StatusBadRequest {
			t.Fatalf("malformed body status = %d, want 400", status)
		}
		if status, _ := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/update", map[string]any{"collection": "no-dot"}); status != http.StatusBadRequest {
			t.Fatalf("invalid name status = %d, want 400", status)
		}
		if status, _ := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/update", map[string]any{"collection": "acme.widgets"}); status != http.StatusServiceUnavailable {
			t.Fatalf("update without a manager status = %d, want 503", status)
		}
	})

	t.Run("install failure surfaces", func(t *testing.T) {
		env := setupAnsibleTestEnv(t)
		mgr := wireCollectionManager(t, env)
		mgr.SetGalaxyRunner(func(_ context.Context, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "list" {
				return `{}`, nil
			}
			return "boom", errors.New("install failed")
		})
		status, res := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/update", map[string]any{"collection": "acme.widgets"})
		if status != http.StatusInternalServerError || res["success"] != false {
			t.Fatalf("failing update: %d %v", status, res)
		}
		if msg, _ := res["error"].(string); msg == "" {
			t.Errorf("expected the install error in the response: %v", res)
		}
	})
}

// TestGalaxyLifecycleHandlerGuards covers the method/body/no-manager guards for
// enable, pin, unpin and auto-update, plus the pin lookup error.
func TestGalaxyLifecycleHandlerGuards(t *testing.T) {
	for _, path := range []string{
		"/api/ansible/collections/enable",
		"/api/ansible/collections/pin",
		"/api/ansible/collections/unpin",
		"/api/ansible/collections/auto-update",
	} {
		t.Run(path, func(t *testing.T) {
			env := setupAnsibleTestEnv(t)
			if status, _ := doJSON(t, env.server, http.MethodGet, path, nil); status != http.StatusMethodNotAllowed {
				t.Fatalf("GET %s status = %d, want 405", path, status)
			}
			if path != "/api/ansible/collections/auto-update" {
				if status, _ := doJSON(t, env.server, http.MethodPost, path, map[string]any{}); status != http.StatusBadRequest {
					t.Fatalf("POST %s with an empty body status = %d, want 400", path, status)
				}
			}
			body := map[string]any{"collection": "acme.widgets", "enabled": true}
			if status, _ := doJSON(t, env.server, http.MethodPost, path, body); status != http.StatusServiceUnavailable {
				t.Fatalf("POST %s without a manager status = %d, want 503", path, status)
			}
		})
	}

	t.Run("pin without an installed version", func(t *testing.T) {
		env := setupAnsibleTestEnv(t)
		wireCollectionManager(t, env)
		if status, res := doJSON(t, env.server, http.MethodPost, "/api/ansible/collections/pin", map[string]any{"collection": "acme.missing"}); status != http.StatusBadRequest {
			t.Fatalf("pin of a missing collection: %d %v", status, res)
		}
	})
}

func countEvents(events *eventCollector, kind string) int {
	count := 0
	for _, ev := range events.snapshot() {
		if ev["type"] == kind {
			count++
		}
	}
	return count
}
