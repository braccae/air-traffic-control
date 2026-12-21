package nodeapi_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/nodeapi"
	pkgpodman "air-traffic-control/backend/pkg/podman"
	"air-traffic-control/backend/pkg/types"
)

const (
	pruneTestIDOne = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pruneTestIDTwo = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// pruneTestPlanHash recomputes the plan hash the daemon will derive from one
// dangling rootful image of the given size.
func pruneTestPlanHash(id string, size int64) string {
	return pkgpodman.BuildPrunePlan([]pkgpodman.ImageUsage{{
		Image: types.PodmanImage{ID: id, Size: size, Dangling: true, User: "root", UID: 0},
	}}).PlanHash
}

func doRawRequest(t *testing.T, url, body string) (*http.Response, map[string]any) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return resp, parsed
}

func TestPodmanPruneHandler(t *testing.T) {
	h := setupMutationTestHarness(t)
	var mu sync.Mutex
	var commands []string
	h.runner.setRunFn(func(_ context.Context, _ *nodeapi.Object, cmd string, _ time.Duration) (string, error) {
		mu.Lock()
		commands = append(commands, cmd)
		mu.Unlock()
		switch {
		case strings.Contains(cmd, "libpod/images/json"):
			return `[{"Id":"` + pruneTestIDOne + `","Size":100}]`, nil
		case strings.Contains(cmd, "containers/json?all=true"):
			return "[]", nil
		default:
			return "", nil
		}
	})
	reset := func() {
		mu.Lock()
		commands = nil
		mu.Unlock()
	}
	rmiRan := func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, cmd := range commands {
			if strings.Contains(cmd, "podman rmi") {
				return true
			}
		}
		return false
	}
	url := h.ts.URL + "/api/podman/prune"
	currentHash := pruneTestPlanHash(pruneTestIDOne, 100)

	t.Run("malformed body is 400", func(t *testing.T) {
		reset()
		resp, data := doRawRequest(t, url, "{")
		if resp.StatusCode != http.StatusBadRequest || data["success"] != false {
			t.Fatalf("expected 400, got %d %+v", resp.StatusCode, data)
		}
		if len(commands) != 0 {
			t.Errorf("a malformed body must not reach the host: %v", commands)
		}
	})

	t.Run("missing host and bad hash are 400 before host access", func(t *testing.T) {
		for _, body := range []string{
			`{"planHash":"` + currentHash + `"}`,
			`{"host":"node-1"}`,
			`{"host":"node-1","planHash":"ABC"}`,
			`{"host":"node-1","planHash":"` + strings.ToUpper(currentHash) + `"}`,
			`{"host":"node-1","planHash":"short"}`,
		} {
			reset()
			resp, data := doRawRequest(t, url, body)
			if resp.StatusCode != http.StatusBadRequest || data["success"] != false {
				t.Errorf("body %q: expected 400, got %d %+v", body, resp.StatusCode, data)
			}
			if len(commands) != 0 {
				t.Errorf("body %q must be rejected before any command: %v", body, commands)
			}
		}
	})

	t.Run("plan mismatch is 409 with the current hash and runs nothing", func(t *testing.T) {
		reset()
		resp, data := doJSONRequest(t, url, http.MethodPost, map[string]any{"host": "node-1", "planHash": "0000000000000000"})
		if resp.StatusCode != http.StatusConflict || data["success"] != false {
			t.Fatalf("expected 409, got %d %+v", resp.StatusCode, data)
		}
		if data["planHash"] != currentHash {
			t.Errorf("planHash = %v, want the current %q", data["planHash"], currentHash)
		}
		if !strings.Contains(data["error"].(string), "prune plan changed") {
			t.Errorf("error must explain the changed plan: %v", data["error"])
		}
		if rmiRan() {
			t.Errorf("a mismatch must run no removal: %v", commands)
		}
	})

	t.Run("matching hash is 200 with the report", func(t *testing.T) {
		reset()
		resp, data := doJSONRequest(t, url, http.MethodPost, map[string]any{"host": "node-1", "planHash": currentHash})
		if resp.StatusCode != http.StatusOK || data["success"] != true {
			t.Fatalf("expected 200, got %d %+v", resp.StatusCode, data)
		}
		report, ok := data["report"].(map[string]any)
		if !ok {
			t.Fatalf("missing report: %+v", data)
		}
		if report["planHash"] != currentHash || report["freedBytes"] != float64(100) {
			t.Errorf("report = %+v", report)
		}
		removed, _ := report["removed"].([]any)
		if len(removed) != 1 || !rmiRan() {
			t.Errorf("expected one executed removal, removed=%v commands=%v", removed, commands)
		}
	})

	t.Run("GET is 404", func(t *testing.T) {
		resp, err := http.Get(url)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", resp.StatusCode)
		}
	})
}
