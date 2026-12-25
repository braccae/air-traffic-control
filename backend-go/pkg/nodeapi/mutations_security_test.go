package nodeapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func assertRunnerNeverCalled(t *testing.T) (*API, *int) {
	t.Helper()
	calls := 0
	api, _ := newMutationHandlerAPI(t, &stubRunner{
		runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
			calls++
			t.Errorf("command runner must not be invoked for rejected input")
			return "", nil
		},
	})
	return api, &calls
}

func TestHandlePodmanActionRejectsInjectionAndOversizedBody(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{"unknown action", `{"host":"node-1","container":"web","action":"rm"}`, http.StatusBadRequest},
		{"action injection", `{"host":"node-1","container":"web","action":"start; id"}`, http.StatusBadRequest},
		{"empty action", `{"host":"node-1","container":"web","action":""}`, http.StatusBadRequest},
		{"container semicolon", `{"host":"node-1","container":"web; id","action":"restart"}`, http.StatusBadRequest},
		{"container subshell", `{"host":"node-1","container":"$(whoami)","action":"restart"}`, http.StatusBadRequest},
		{"container backtick", "{\"host\":\"node-1\",\"container\":\"`id`\",\"action\":\"restart\"}", http.StatusBadRequest},
		{"container pipe", `{"host":"node-1","container":"web|cat /etc/passwd","action":"restart"}`, http.StatusBadRequest},
		{"container traversal", `{"host":"node-1","container":"../etc/passwd","action":"restart"}`, http.StatusBadRequest},
		{"container flag", `{"host":"node-1","container":"-flag","action":"restart"}`, http.StatusBadRequest},
		{"user injection", `{"host":"node-1","container":"web","action":"start","user":"core; id"}`, http.StatusBadRequest},
		{"user flag", `{"host":"node-1","container":"web","action":"start","user":"-flag"}`, http.StatusBadRequest},
		{"negative uid", `{"host":"node-1","container":"web","action":"start","user":"core","uid":-1}`, http.StatusBadRequest},
		{"overflow uid", `{"host":"node-1","container":"web","action":"start","user":"core","uid":4294967295}`, http.StatusBadRequest},
		{"oversized body", `{"host":"node-1","container":"` + strings.Repeat("a", maxJSONBodyBytes+1) + `","action":"start"}`, http.StatusRequestEntityTooLarge},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, calls := assertRunnerNeverCalled(t)
			rec := httptest.NewRecorder()
			api.HandlePodmanAction(rec, httptest.NewRequest(http.MethodPost, "/api/podman/action", strings.NewReader(tc.body)))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if payload := decodeMutationResponse(t, rec); payload["success"] != false {
				t.Fatalf("payload = %+v, want success=false", payload)
			}
			if *calls != 0 {
				t.Fatalf("runner calls = %d, want 0", *calls)
			}
		})
	}
}

func TestHandleInterfaceToggleRejectsInjectionAndOversizedBody(t *testing.T) {
	badIfaces := []string{
		"", "any", "ANY", "eth0; id", "$(whoami)", "`id`",
		"eth0|cat /etc/passwd", "../etc/passwd", "-flag", "verylonginterfacename0",
	}
	for _, iface := range badIfaces {
		t.Run("iface/"+iface, func(t *testing.T) {
			api, calls := assertRunnerNeverCalled(t)
			rec := httptest.NewRecorder()
			api.handleInterfaceToggle(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"state":"down"}`)), "node-1", iface)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
			}
			if *calls != 0 {
				t.Fatalf("runner calls = %d, want 0", *calls)
			}
		})
	}

	t.Run("oversized body", func(t *testing.T) {
		api, calls := assertRunnerNeverCalled(t)
		rec := httptest.NewRecorder()
		body := `{"state":"` + strings.Repeat("a", maxJSONBodyBytes+1) + `"}`
		api.handleInterfaceToggle(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), "node-1", "eth0")
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413; body = %s", rec.Code, rec.Body.String())
		}
		if *calls != 0 {
			t.Fatalf("runner calls = %d, want 0", *calls)
		}
	})
}

func TestHandleDiskSmartTestRejectsInjection(t *testing.T) {
	badDisks := []string{
		"", "/dev/", "sda; id", "$(whoami)", "`id`",
		"sda|cat /etc/passwd", "../etc/passwd", "/dev/../etc/passwd", "sda..sdb", "-flag",
	}
	for _, disk := range badDisks {
		t.Run(disk, func(t *testing.T) {
			api, calls := assertRunnerNeverCalled(t)
			rec := httptest.NewRecorder()
			api.handleDiskSmartTest(rec, httptest.NewRequest(http.MethodPost, "/", nil), "node-1", disk)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
			}
			if *calls != 0 {
				t.Fatalf("runner calls = %d, want 0", *calls)
			}
		})
	}
}

func TestHandleZfsScrubRejectsInjection(t *testing.T) {
	badPools := []string{
		"", "tank; id", "$(whoami)", "`id`",
		"tank|cat /etc/passwd", "../etc/passwd", "-flag", "1pool",
	}
	for _, pool := range badPools {
		t.Run(pool, func(t *testing.T) {
			api, calls := assertRunnerNeverCalled(t)
			rec := httptest.NewRecorder()
			api.handleZfsScrub(rec, httptest.NewRequest(http.MethodPost, "/", nil), "node-1", pool)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
			}
			if *calls != 0 {
				t.Fatalf("runner calls = %d, want 0", *calls)
			}
		})
	}
}

func TestHandleVmActionRejectsLeadingDashOptionInjection(t *testing.T) {
	badVMs := []string{
		"-flag", "--destroy", "vm; id", "$(whoami)", "`id`",
		"vm|cat /etc/passwd", "../etc/passwd", "",
	}
	for _, vm := range badVMs {
		t.Run(vm, func(t *testing.T) {
			api, calls := assertRunnerNeverCalled(t)
			rec := httptest.NewRecorder()
			api.handleVmAction(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"action":"start"}`)), "node-1", vm)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
			}
			if *calls != 0 {
				t.Fatalf("runner calls = %d, want 0", *calls)
			}
		})
	}
}
