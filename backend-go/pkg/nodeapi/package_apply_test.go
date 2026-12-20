package nodeapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/hostcache"
)

// newQueuedMutationAPI is newMutationHandlerAPI plus a real Ansible queue, so
// mutation handlers that must stage (never shell out) can be exercised.
func newQueuedMutationAPI(t *testing.T, runner CommandRunner) (*API, *hostcache.Store, *ansqueue.Store) {
	t.Helper()
	api, store := newMutationHandlerAPI(t, runner)
	queue := ansqueue.New(store.SQLDB())
	api.queueStore = queue
	return api, store, queue
}

func applyPackages(t *testing.T, api *API, nodeID, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	api.handlePackagesApply(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), nodeID)
	return rec
}

// queuedPackageNames decodes the name parameter of a staged package step,
// which is a string for one package and a list for several.
func queuedPackageNames(t *testing.T, params map[string]any) []string {
	t.Helper()
	switch v := params["name"].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, _ := item.(string)
			out = append(out, s)
		}
		return out
	case string:
		return []string{v}
	}
	t.Fatalf("name parameter missing or unsupported: %#v", params["name"])
	return nil
}

func TestPackagesApplyStagesRequestedPackagesInQueue(t *testing.T) {
	var commands []string
	api, _, queue := newQueuedMutationAPI(t, &stubRunner{runFn: func(_ context.Context, _ *Object, cmd string, _ time.Duration) (string, error) {
		commands = append(commands, cmd)
		return "must-not-run", errors.New("apply must not shell out")
	}})

	rec := applyPackages(t, api, "node-1", `{"manager":"apt","packages":["cowsay","sl"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
	}
	payload := decodeMutationResponse(t, rec)
	if payload["success"] != true {
		t.Fatalf("payload = %+v", payload)
	}
	if taskID, _ := payload["taskId"].(string); taskID == "" {
		t.Fatalf("taskId missing: %+v", payload)
	}
	if len(commands) != 0 {
		t.Fatalf("handler ran commands directly: %v", commands)
	}

	snapshot := queue.Snapshot()
	if len(snapshot.Tasks) != 1 {
		t.Fatalf("queued tasks = %d, want 1", len(snapshot.Tasks))
	}
	task := snapshot.Tasks[0]
	if task.Status != ansqueue.StatusStaged {
		t.Errorf("status = %q, want staged (never auto-executed)", task.Status)
	}
	if len(task.Steps) != 1 {
		t.Fatalf("steps = %+v", task.Steps)
	}
	step := task.Steps[0]
	if step.Module != "ansible.builtin.apt" || step.Parameters["state"] != "present" {
		t.Fatalf("step = %+v", step)
	}
	if got := queuedPackageNames(t, step.Parameters); strings.Join(got, ",") != "cowsay,sl" {
		t.Errorf("packages = %v, want exactly the requested list", got)
	}
}

func TestPackagesApplyUpdateAllPerManager(t *testing.T) {
	cases := []struct {
		manager string
		module  string
		check   func(t *testing.T, params map[string]any)
	}{
		{"apt", "ansible.builtin.apt", func(t *testing.T, params map[string]any) {
			if params["state"] != "latest" || params["upgrade"] != "dist" {
				t.Errorf("apt params = %+v", params)
			}
		}},
		{"dnf", "ansible.builtin.dnf", func(t *testing.T, params map[string]any) {
			if params["state"] != "latest" {
				t.Errorf("dnf params = %+v", params)
			}
		}},
		{"apk", "community.general.apk", func(t *testing.T, params map[string]any) {
			if params["state"] != "latest" || params["upgrade"] != true {
				t.Errorf("apk params = %+v", params)
			}
		}},
		{"bootc", "ansible.builtin.command", func(t *testing.T, params map[string]any) {
			if params["cmd"] != "bootc upgrade" {
				t.Errorf("bootc params = %+v", params)
			}
		}},
		{"rpm-ostree", "ansible.builtin.command", func(t *testing.T, params map[string]any) {
			if params["cmd"] != "rpm-ostree upgrade" {
				t.Errorf("rpm-ostree params = %+v", params)
			}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.manager, func(t *testing.T) {
			api, _, queue := newQueuedMutationAPI(t, &stubRunner{})
			rec := applyPackages(t, api, "node-1", `{"manager":"`+tc.manager+`"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
			}
			tasks := queue.Snapshot().Tasks
			if len(tasks) != 1 || len(tasks[0].Steps) != 1 {
				t.Fatalf("queued = %+v", tasks)
			}
			if tasks[0].Steps[0].Module != tc.module {
				t.Errorf("module = %q, want %q", tasks[0].Steps[0].Module, tc.module)
			}
			tc.check(t, tasks[0].Steps[0].Parameters)
		})
	}
}

func TestPackagesApplyAutodetectsManagerWithoutMutating(t *testing.T) {
	api, _, queue := newQueuedMutationAPI(t, &stubRunner{runFn: func(_ context.Context, _ *Object, cmd string, _ time.Duration) (string, error) {
		if !strings.Contains(cmd, "which ") {
			return "", errors.New("only the read-only probe may run")
		}
		return "/usr/bin/apt-get", nil
	}})

	rec := applyPackages(t, api, "node-1", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
	}
	tasks := queue.Snapshot().Tasks
	if len(tasks) != 1 || tasks[0].Steps[0].Module != "ansible.builtin.apt" {
		t.Fatalf("queued = %+v", tasks)
	}
}

func TestPackagesApplyRejectsUnknownManager(t *testing.T) {
	api, _, queue := newQueuedMutationAPI(t, &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
		return "", nil
	}})

	rec := applyPackages(t, api, "node-1", `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
	}
	if len(queue.Snapshot().Tasks) != 0 {
		t.Error("nothing may be queued when no manager can be determined")
	}
}

func TestPackagesApplyWithoutQueueFailsLoudly(t *testing.T) {
	api, _ := newMutationHandlerAPI(t, &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
		return "", errors.New("must not run")
	}})

	rec := applyPackages(t, api, "node-1", `{"manager":"apt","packages":["cowsay"]}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPackagesApplyRejectsInvalidRequests(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"bootc cannot install packages", `{"manager":"bootc","packages":["cowsay"]}`},
		{"unsafe package name", `{"manager":"apt","packages":["cowsay; rm -rf /"]}`},
		{"unsupported manager", `{"manager":"pacman"}`},
		{"malformed json", `{"manager":`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, _, queue := newQueuedMutationAPI(t, &stubRunner{})
			rec := applyPackages(t, api, "node-1", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
			}
			if len(queue.Snapshot().Tasks) != 0 {
				t.Error("a rejected request must not queue anything")
			}
		})
	}
}

func TestPackagesApplyRpmOstreeMultiplePackages(t *testing.T) {
	api, _, queue := newQueuedMutationAPI(t, &stubRunner{})
	rec := applyPackages(t, api, "node-1", `{"manager":"rpm-ostree","packages":["cowsay","sl"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
	}
	tasks := queue.Snapshot().Tasks
	if len(tasks) != 1 {
		t.Fatalf("queued = %+v", tasks)
	}
	cmd, _ := tasks[0].Steps[0].Parameters["cmd"].(string)
	if cmd != "rpm-ostree install --idempotent cowsay sl" {
		t.Errorf("cmd = %q, want both packages", cmd)
	}
}

func TestPackagesApplyDefaultsSSHUser(t *testing.T) {
	api, store, queue := newQueuedMutationAPI(t, &stubRunner{})
	node := NewObject()
	node.SetString("id", "node-pkg")
	node.SetString("name", "pkg-host")
	node.SetString("ip", "192.168.1.80")
	seedNodeObject(t, store, node)

	rec := applyPackages(t, api, "node-pkg", `{"manager":"dnf"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
	}
	tasks := queue.Snapshot().Tasks
	if len(tasks) != 1 || tasks[0].TargetSSHUser != "core" {
		t.Fatalf("queued = %+v, want the core ssh user default", tasks)
	}
}
