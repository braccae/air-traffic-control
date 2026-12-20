package nodeapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/ansqueue"
)

// mustNodeObject parses a JSON node document for the pure-helper tables below.
func mustNodeObject(t *testing.T, doc string) *Object {
	t.Helper()
	obj, err := ParseObject([]byte(doc))
	if err != nil {
		t.Fatalf("ParseObject(%s): %v", doc, err)
	}
	return obj
}

// TestConnectionPluginForNode covers the connection selection precedence:
// explicit override, active connection, connection protocol, then platform.
func TestConnectionPluginForNode(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		node *Object
		want string
	}{
		{"nil node", "", nil, "connection/ssh"},
		{"pluginOverrides wins", `{"pluginOverrides":{"connection":"connection/winrm"}}`, nil, "connection/winrm"},
		{"overrides is trimmed", `{"overrides":{"connection":"  connection/tailscale  "}}`, nil, "connection/tailscale"},
		{"malformed pluginOverrides falls through", `{"pluginOverrides":"not-an-object","overrides":{"connection":"connection/local"}}`, nil, "connection/local"},
		{"null pluginOverrides is skipped", `{"pluginOverrides":null,"activeConnection":"connection/agent"}`, nil, "connection/agent"},
		{"blank override falls through", `{"pluginOverrides":{"connection":"   "},"activeConnection":" connection/ssh "}`, nil, "connection/ssh"},
		{"protocol winrm", `{"connectionProtocol":"WinRM"}`, nil, "connection/winrm"},
		{"protocol ssh", `{"connectionProtocol":"ssh"}`, nil, "connection/ssh"},
		{"protocol tailscale_ssh", `{"connectionProtocol":"tailscale_ssh"}`, nil, "connection/tailscale"},
		{"protocol tailscale", `{"connectionProtocol":"tailscale"}`, nil, "connection/tailscale"},
		{"windows node type", `{"nodeType":"Windows Server 2022"}`, nil, "connection/winrm"},
		{"linux default", `{"nodeType":"linux"}`, nil, "connection/ssh"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := tc.node
			if tc.doc != "" {
				node = mustNodeObject(t, tc.doc)
			}
			if got := connectionPluginForNode(node); got != tc.want {
				t.Errorf("connectionPluginForNode(%s) = %q, want %q", tc.doc, got, tc.want)
			}
		})
	}
}

func TestIsWinRMTransport(t *testing.T) {
	cases := map[string]bool{
		"ntlm":       true,
		"basic":      true,
		"kerberos":   true,
		"credssp":    true,
		" KERBEROS ": true,
		"":           false,
		"password":   false,
		"publickey":  false,
	}
	for auth, want := range cases {
		if got := isWinRMTransport(auth); got != want {
			t.Errorf("isWinRMTransport(%q) = %v, want %v", auth, got, want)
		}
	}
}

// TestNodeTargetPort covers WinRM listener selection and the SSH fallback.
func TestNodeTargetPort(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		node *Object
		want int
	}{
		{"winrm explicit winrmPort", `{"nodeType":"windows","winrmPort":5986}`, nil, 5986},
		{"winrm string winrmPort", `{"connectionProtocol":"winrm","winrmPort":"5990"}`, nil, 5990},
		{"winrm reuses ssh port", `{"nodeType":"windows","port":2222}`, nil, 2222},
		{"winrm ignores port 22", `{"nodeType":"windows","port":22}`, nil, 5985},
		{"winrm default", `{"nodeType":"windows"}`, nil, 5985},
		{"ssh explicit port", `{"nodeType":"linux","port":2200}`, nil, 2200},
		{"ssh default", `{"nodeType":"linux"}`, nil, 22},
		{"nil node", "", nil, 22},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := tc.node
			if tc.doc != "" {
				node = mustNodeObject(t, tc.doc)
			}
			if got := nodeTargetPort(node); got != tc.want {
				t.Errorf("nodeTargetPort(%s) = %d, want %d", tc.doc, got, tc.want)
			}
		})
	}
}

// TestHostFactsFromNodeOverrides asserts every node field forwarded into the
// plugin HostFacts overrides map.
func TestHostFactsFromNodeOverrides(t *testing.T) {
	node := mustNodeObject(t, `{
		"id": "n1",
		"sshUser": " apps ",
		"vaultSecretId": " vault/host ",
		"authMethod": "kerberos",
		"winrmPort": 5986,
		"connectionProtocol": "winrm"
	}`)
	facts := hostFactsFromNode(node)

	want := map[string]string{
		"user":                "apps",
		"vaultSecretId":       "vault/host",
		"authMethod":          "kerberos",
		"port":                "5986",
		"winrm_port":          "5986",
		"connection_protocol": "winrm",
	}
	if !reflect.DeepEqual(facts.Overrides, want) {
		t.Errorf("Overrides = %#v, want %#v", facts.Overrides, want)
	}
	if facts.ActiveConnection != "connection/winrm" {
		t.Errorf("ActiveConnection = %q, want connection/winrm", facts.ActiveConnection)
	}
}

// TestStagePluginTaskWinRMConnection covers the WinRM connection block: the
// NTLM default, the transport override and the HTTPS intent on port 5986.
func TestStagePluginTaskWinRMConnection(t *testing.T) {
	cases := []struct {
		name      string
		doc       string
		transport string
		port      int
		https     bool
	}{
		{
			name:      "kerberos over TLS",
			doc:       `{"id":"win-1","name":"win-host","shortName":"win-host","ip":"10.0.0.9","nodeType":"windows","winrmPort":5986,"authMethod":"kerberos"}`,
			transport: "kerberos",
			port:      5986,
			https:     true,
		},
		{
			name:      "ntlm default on the plain port",
			doc:       `{"id":"win-2","name":"win-host-2","ip":"10.0.0.10","nodeType":"windows","port":2222}`,
			transport: "ntlm",
			port:      2222,
			https:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, _, queue := newQueuedMutationAPI(t, &stubRunner{})
			node := mustNodeObject(t, tc.doc)

			taskID, err := api.stagePluginTaskID(node, "vm", "vm/hyperv", "start", map[string]any{"name": "vm1"},
				"Start VM vm1", "microsoft.hyperv.hv_vm_state", nil, false, nil)
			if err != nil {
				t.Fatalf("stagePluginTaskID: %v", err)
			}

			var staged *ansqueue.Task
			tasks := queue.Snapshot().Tasks
			for i := range tasks {
				if tasks[i].ID == taskID {
					staged = &tasks[i]
					break
				}
			}
			if staged == nil {
				t.Fatalf("staged task %q not found in queue", taskID)
			}
			conn := staged.Connection
			if conn == nil {
				t.Fatal("staged WinRM task has no connection block")
			}
			if conn.Plugin != "connection/winrm" || conn.Port != tc.port || conn.User != "core" {
				t.Errorf("connection = %+v, want winrm to core on port %d", conn, tc.port)
			}
			if conn.Transport != tc.transport {
				t.Errorf("Transport = %q, want %q", conn.Transport, tc.transport)
			}
			if tc.https {
				if conn.HTTPS == nil || !*conn.HTTPS {
					t.Errorf("HTTPS = %v, want true for port %d", conn.HTTPS, tc.port)
				}
			} else if conn.HTTPS != nil {
				t.Errorf("HTTPS = %v, want nil for port %d", *conn.HTTPS, tc.port)
			}
		})
	}
}

// TestVmActionWindowsHyperVStagesTask covers the Hyper-V branch of the VM
// action handler on its successful staging path.
func TestVmActionWindowsHyperVStagesTask(t *testing.T) {
	api, store, queue := newQueuedMutationAPI(t, &stubRunner{})
	node := mustNodeObject(t, `{
		"id": "win-1",
		"name": "win-host",
		"shortName": "win-host",
		"ip": "10.0.0.9",
		"nodeType": "windows",
		"winrmPort": 5986,
		"authMethod": "kerberos"
	}`)
	seedNodeObject(t, store, node)

	rec := httptest.NewRecorder()
	api.handleVmAction(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"action":"start"}`)), "win-1", "vm1")
	if rec.Code != http.StatusOK {
		t.Fatalf("vm action = %d: %s", rec.Code, rec.Body.String())
	}
	payload := decodeMutationResponse(t, rec)
	if payload["success"] != true || payload["queued"] != true {
		t.Errorf("payload = %+v, want a queued success", payload)
	}
	taskID, _ := payload["taskId"].(string)
	if taskID == "" {
		t.Fatalf("taskId missing: %+v", payload)
	}

	var staged *ansqueue.Task
	tasks := queue.Snapshot().Tasks
	for i := range tasks {
		if tasks[i].ID == taskID {
			staged = &tasks[i]
			break
		}
	}
	if staged == nil {
		t.Fatalf("Hyper-V task %q not staged", taskID)
	}
	if !strings.Contains(staged.Title, "Hyper-V") || staged.TargetNodeID != "win-1" {
		t.Errorf("staged task = %+v, want a Hyper-V task for win-1", staged)
	}
}

// TestVmActionWindowsHyperVStageError covers the staging failure arm: without a
// queue store the task cannot be staged and the handler reports it after
// invalidating the node cache.
func TestVmActionWindowsHyperVStageError(t *testing.T) {
	api, store := newMutationHandlerAPI(t, &stubRunner{})
	node := mustNodeObject(t, `{"id":"win-1","name":"win-host","nodeType":"windows"}`)
	seedNodeObject(t, store, node)

	rec := httptest.NewRecorder()
	api.handleVmAction(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"action":"start"}`)), "win-1", "vm1")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("vm action without queue = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	payload := decodeMutationResponse(t, rec)
	errText, _ := payload["error"].(string)
	if !strings.Contains(errText, "ansible queue is not configured") {
		t.Errorf("error = %q, want the queue configuration error", errText)
	}
}

// TestPackagesApplyManagerDetection covers each autodetection arm used when the
// caller names no package manager.
func TestPackagesApplyManagerDetection(t *testing.T) {
	cases := []struct {
		name  string
		probe string
	}{
		{"bootc", "/usr/bin/bootc"},
		{"rpm-ostree", "/usr/bin/rpm-ostree"},
		{"apt", "/usr/bin/apt-get"},
		{"apk", "/usr/sbin/apk"},
		{"dnf", "/usr/bin/dnf"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, _, queue := newQueuedMutationAPI(t, &stubRunner{runFn: func(_ context.Context, _ *Object, cmd string, _ time.Duration) (string, error) {
				if strings.Contains(cmd, "which ") {
					return tc.probe, nil
				}
				return "", fmt.Errorf("unexpected command: %s", cmd)
			}})

			rec := httptest.NewRecorder()
			api.handlePackagesApply(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)), "node-1")
			if rec.Code != http.StatusOK {
				t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
			}
			if payload := decodeMutationResponse(t, rec); payload["success"] != true {
				t.Errorf("payload = %+v, want success", payload)
			}
			if tasks := queue.Snapshot().Tasks; len(tasks) != 1 {
				t.Errorf("staged tasks = %d, want 1", len(tasks))
			}
		})
	}
}

// TestPackagesApplySkipsBlankPackageName covers the defensive blank-name skip
// in the package list loop.
func TestPackagesApplySkipsBlankPackageName(t *testing.T) {
	api, _, queue := newQueuedMutationAPI(t, &stubRunner{})

	rec := httptest.NewRecorder()
	api.handlePackagesApply(rec, httptest.NewRequest(http.MethodPost, "/",
		strings.NewReader(`{"manager":"dnf","packages":["","cowsay"]}`)), "node-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
	}
	tasks := queue.Snapshot().Tasks
	if len(tasks) != 1 {
		t.Fatalf("staged tasks = %d, want 1", len(tasks))
	}
	if !strings.Contains(tasks[0].Title, "cowsay") {
		t.Errorf("task title = %q, want the package named", tasks[0].Title)
	}
}

// Ceilings: blocks that no test input can reach, with the guard that makes the
// input impossible. They stay uncovered by design.
//
// ceiling: mutations.go:345 - ansNode.Port is nodeTargetPort(node), which never
// returns 0 (it falls back to 22 or 5985), so the `if sshPort == 0` default is
// unreachable.
// ceiling: mutations.go:663 - stagePluginTaskID returns enqueued.ID, and
// ansqueue.Enqueue always fills an empty ID with newTaskID(), so `id == ""` is
// impossible after a nil error.
// ceiling: mutations.go:672 - ExecuteNextTask only errors from claimNext (queue
// init error or a failed SQLite UPDATE); Enqueue already succeeded against the
// same store, so no handler input can make the execute fail.
// ceiling: mutations.go:790 - BuildFirewallDeleteCommand never returns a
// non-nil error: every branch formats a command and returns nil.
// ceiling: mutations.go:980 - the `!ok` body after plugin.Get("vm/hyperv"):
// plugins/all registers vm/hyperv, so the lookup always succeeds in this
// binary.
// ceiling: mutations.go:985 - the failed actor assertion body: the Hyper-V
// plugin implements plugin.Actor (`var _ plugin.Actor = (*Plugin)(nil)`), so
// the assertion always succeeds.
// ceiling: mutations.go:991 - every action the handler allows (start, shutdown,
// destroy, reboot, reset, resume, suspend) is in the Hyper-V actionStates and
// ManagementActions, and the name already passed the regex, so Compile cannot
// fail.
// ceiling: mutations.go:1473 - BuildUserCreateCommand runs SanitizeUsername on
// the same body.Username the handler already sanitized successfully, so its
// error arm is impossible.
// ceiling: mutations.go:2201 - no registered package reader returns a
// "success" key in its map, so the skip never fires.
// ceiling: mutations.go:2556 - flavour is restricted to nftables/iptables and
// plugins/all registers both firewall plugins.
// ceiling: mutations.go:2561 - both firewall plugins implement plugin.Reader.
// ceiling: mutations.go:2605 - both NAT readers always set Port ("all" is the
// fallback), so no adopted forward-port entry has an empty port.
