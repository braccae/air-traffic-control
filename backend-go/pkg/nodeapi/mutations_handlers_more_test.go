package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/hostcache"
)

type mutationHandlerCase struct {
	name    string
	method  string
	body    string
	guarded bool
	call    func(*API, http.ResponseWriter, *http.Request)
}

func mutationHandlerCases() []mutationHandlerCase {
	return []mutationHandlerCase{
		{"interface toggle", http.MethodPost, `{"state":"down"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleInterfaceToggle(w, r, "node-1", "eth0") }},
		{"interface connect", http.MethodPost, `{"type":"dhcp","name":"eth0"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleInterfaceConnect(w, r, "node-1") }},
		{"firewall add", http.MethodPost, `{"port":"8080","protocol":"tcp","plugin":"nftables"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleFirewallAddRule(w, r, "node-1") }},
		{"firewall delete", http.MethodDelete, "", true, func(a *API, w http.ResponseWriter, r *http.Request) {
			a.handleFirewallDeleteRule(w, r, "node-1", "8080/tcp")
		}},
		{"disk smart", http.MethodPost, "", true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleDiskSmartTest(w, r, "node-1", "sda") }},
		{"zfs scrub", http.MethodPost, "", true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleZfsScrub(w, r, "node-1", "tank") }},
		{"vm action", http.MethodPost, `{}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleVmAction(w, r, "node-1", "vm1") }},
		{"vm create", http.MethodPost, `{"name":"vm1"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleVmCreate(w, r, "node-1") }},
		{"shares reload", http.MethodPost, "", true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleSharesReload(w, r, "node-1") }},
		{"shares nfs", http.MethodPost, `{"path":"/srv/nfs"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleSharesNfs(w, r, "node-1") }},
		{"shares smb", http.MethodPost, `{"name":"media","path":"/srv/media"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleSharesSmb(w, r, "node-1") }},
		{"users create", http.MethodPost, `{"username":"alice"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleUsersCreate(w, r, "node-1") }},
		{"users password", http.MethodPost, `{"password":"secret"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleUsersPassword(w, r, "node-1", "alice") }},
		{"users smbpassword", http.MethodPost, `{"password":"secret"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) {
			a.handleUsersSmbPassword(w, r, "node-1", "alice")
		}},
		{"reboot", http.MethodPost, "", true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleReboot(w, r, "node-1") }},
		{"podman action", http.MethodPost, `{"host":"node-1","container":"c1","action":"start"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.HandlePodmanAction(w, r) }},
		{"identities", http.MethodPost, `{}`, false, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleIdentities(w, r, "node-1") }},
		{"privilege get", http.MethodGet, "", false, func(a *API, w http.ResponseWriter, r *http.Request) { a.handlePrivilegeGet(w, r, "node-1") }},
		{"privilege test", http.MethodPost, `{}`, false, func(a *API, w http.ResponseWriter, r *http.Request) { a.handlePrivilegeTest(w, r, "node-1") }},
		{"packages check", http.MethodGet, "", false, func(a *API, w http.ResponseWriter, r *http.Request) { a.handlePackagesCheck(w, r, "node-1") }},
		{"packages apply", http.MethodPost, `{"manager":"dnf"}`, false, func(a *API, w http.ResponseWriter, r *http.Request) { a.handlePackagesApply(w, r, "node-1") }},
		{"firewall masquerade", http.MethodPost, `{"enabled":true,"plugin":"nftables"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleFirewallMasquerade(w, r, "node-1") }},
		{"firewall adopt", http.MethodPost, `{"plugin":"nftables"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleFirewallAdopt(w, r, "node-1") }},
	}
}

func newMutationHandlerAPI(t *testing.T, runner CommandRunner) (*API, *hostcache.Store) {
	t.Helper()
	store := openRefreshStore(t)
	node := NewObject()
	node.SetString("id", "node-1")
	node.SetString("name", "test-host")
	node.SetString("shortName", "test-host")
	node.SetString("ip", "192.168.1.100")
	node.SetString("tailscaleIp", "100.64.0.1")
	node.SetString("tailscaleHost", "test-host.leo-banjo.ts.net")
	node.SetString("sshUser", "core")
	_ = node.SetJSON("port", 22)
	node.SetString("privilegeMethod", "run0")
	seedNodeObject(t, store, node)

	api, err := New(Options{Store: store, Runner: runner, Now: fixedNow})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api, store
}

func doMutation(t *testing.T, api *API, tc mutationHandlerCase, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	if method == "" {
		method = tc.method
	}
	if body == "" {
		body = tc.body
	}
	rec := httptest.NewRecorder()
	tc.call(api, rec, httptest.NewRequest(method, "/", strings.NewReader(body)))
	return rec
}

func decodeMutationResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response %q is not a JSON object: %v", rec.Body.String(), err)
	}
	return payload
}

// waitForBackgroundTasks blocks until every goroutine the handlers started has
// flipped its RUNNING task to a terminal status. Without it a goroutine could
// outlive the test and write to a closed database.
func waitForBackgroundTasks(t *testing.T, store *hostcache.Store) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tasks, err := store.GetAllTasks(100)
		if err != nil {
			return
		}
		pending := false
		for _, task := range tasks {
			if task.Status == "RUNNING" {
				pending = true
				break
			}
		}
		if !pending {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("background task did not finish")
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func TestMutationHandlersRejectWrongMethod(t *testing.T) {
	api, _ := newMutationHandlerAPI(t, &stubRunner{})
	for _, tc := range mutationHandlerCases() {
		if !tc.guarded {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			rec := doMutation(t, api, tc, http.MethodPatch, tc.body)
			if rec.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404", rec.Code)
			}
		})
	}
}

func TestMutationHandlersReportInventoryFailure(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{
		store:  &failingHostStore{Store: store, getAllErr: errors.New("db down")},
		runner: &stubRunner{},
		now:    fixedNow,
	}
	for _, tc := range mutationHandlerCases() {
		t.Run(tc.name, func(t *testing.T) {
			rec := doMutation(t, api, tc, tc.method, tc.body)
			payload := decodeMutationResponse(t, rec)
			// Podman action reports inventory failures as 200 + success:false,
			// matching the Express endpoint; everything else fails loudly.
			okStatus := rec.Code == http.StatusInternalServerError || rec.Code == http.StatusNotFound
			if !okStatus && !(rec.Code == http.StatusOK && payload["success"] == false) {
				t.Errorf("status = %d, want 500, 404 or 200 with success=false", rec.Code)
			}
		})
	}
}

func TestMutationHandlersReportCommandFailure(t *testing.T) {
	api, store := newMutationHandlerAPI(t, &stubRunner{})
	for _, tc := range mutationHandlerCases() {
		t.Run(tc.name, func(t *testing.T) {
			rec := doMutation(t, api, tc, tc.method, tc.body)
			if rec.Body.Len() == 0 {
				t.Error("handler wrote no response body")
			}
			waitForBackgroundTasks(t, store)
		})
	}
}

func TestMutationHandlersReportDecodeErrors(t *testing.T) {
	api, store := newMutationHandlerAPI(t, &stubRunner{})
	for _, tc := range mutationHandlerCases() {
		if !strings.HasPrefix(tc.body, `{`) || tc.body == `{}` {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			rec := doMutation(t, api, tc, tc.method, "{")
			if rec.Body.Len() == 0 {
				t.Error("handler wrote no response body")
			}
			waitForBackgroundTasks(t, store)
		})
	}
}

func TestMutationHandlersRejectPveManagedFirewall(t *testing.T) {
	api, _ := newMutationHandlerAPI(t, &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
		return "PVE", nil
	}})
	cases := []mutationHandlerCase{
		{"add rule", http.MethodPost, `{"port":"8080"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleFirewallAddRule(w, r, "node-1") }},
		{"delete rule", http.MethodDelete, "", true, func(a *API, w http.ResponseWriter, r *http.Request) {
			a.handleFirewallDeleteRule(w, r, "node-1", "8080/tcp")
		}},
		{"masquerade", http.MethodPost, `{"enabled":true,"plugin":"nftables"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleFirewallMasquerade(w, r, "node-1") }},
		{"adopt", http.MethodPost, `{"plugin":"nftables"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleFirewallAdopt(w, r, "node-1") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doMutation(t, api, tc, tc.method, tc.body)
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
			}
			payload := decodeMutationResponse(t, rec)
			if payload["viewOnly"] != true {
				t.Errorf("viewOnly = %v, want true", payload["viewOnly"])
			}
		})
	}
}

func TestMutationFirewallRawPersistenceAndManagedDelete(t *testing.T) {
	api, store := newMutationHandlerAPI(t, &stubRunner{})
	if err := store.UpsertFirewallRule(hostcache.FirewallRule{
		ID: "fw-node-1-nftables-forward-8080-tcp", HostID: "node-1", Plugin: "nftables",
		Kind: "forward_port", Params: map[string]string{"port": "8080", "proto": "tcp", "toport": "80"}, Permanent: true,
	}); err != nil {
		t.Fatalf("UpsertFirewallRule: %v", err)
	}
	if err := store.UpsertFirewallRule(hostcache.FirewallRule{
		ID: "fw-node-1-nftables-masquerade", HostID: "node-1", Plugin: "nftables",
		Kind: "masquerade", Params: map[string]string{}, Permanent: true,
	}); err != nil {
		t.Fatalf("UpsertFirewallRule: %v", err)
	}

	// Deleting a managed rule re-renders the drop-in; the queue is absent, so
	// the play is staged but not applied.
	tc := mutationHandlerCase{"delete", http.MethodDelete, "", true, func(a *API, w http.ResponseWriter, r *http.Request) {
		a.handleFirewallDeleteRule(w, r, "node-1", "8080/tcp")
	}}
	rec := doMutation(t, api, tc, tc.method, tc.body)
	payload := decodeMutationResponse(t, rec)
	if payload["staged"] != true || payload["applied"] != false {
		t.Errorf("managed delete = %+v, want staged and not applied", payload)
	}
	if rules, _ := store.ListFirewallRules("node-1"); len(rules) != 1 || rules[0].Kind != "masquerade" {
		t.Errorf("managed rules after delete = %+v", rules)
	}

	// Adding a raw-flavour rule persists it in the model before staging.
	tc = mutationHandlerCase{"add", http.MethodPost, `{"port":"9090","protocol":"tcp","toport":"90","plugin":"iptables"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) {
		a.handleFirewallAddRule(w, r, "node-1")
	}}
	rec = doMutation(t, api, tc, tc.method, tc.body)
	payload = decodeMutationResponse(t, rec)
	if payload["staged"] != true {
		t.Errorf("raw add = %+v, want staged", payload)
	}
	rules, _ := store.ListFirewallRules("node-1")
	found := false
	for _, rule := range rules {
		if rule.Kind == "forward_port" && rule.Params["port"] == "9090" {
			found = true
		}
	}
	if !found {
		t.Errorf("raw rule was not persisted: %+v", rules)
	}

	// firewalld service and forward-port variants exercise the option mapping.
	for _, body := range []string{
		`{"port":"8080","service":"http"}`,
		`{"port":"8081","toport":"81","toaddr":"10.0.0.5"}`,
	} {
		tc := mutationHandlerCase{"firewalld", http.MethodPost, body, true, func(a *API, w http.ResponseWriter, r *http.Request) {
			a.handleFirewallAddRule(w, r, "node-1")
		}}
		if rec := doMutation(t, api, tc, tc.method, tc.body); rec.Code != http.StatusOK {
			t.Errorf("firewalld add %s = %d", body, rec.Code)
		}
	}
}

type failingFirewallStore struct {
	*hostcache.Store
	upsertFirewallErr error
	listFirewallErr   error
}

func (s *failingFirewallStore) UpsertFirewallRule(rule hostcache.FirewallRule) error {
	if s.upsertFirewallErr != nil {
		return s.upsertFirewallErr
	}
	return s.Store.UpsertFirewallRule(rule)
}

func (s *failingFirewallStore) ListFirewallRules(hostID string) ([]hostcache.FirewallRule, error) {
	if s.listFirewallErr != nil {
		return nil, s.listFirewallErr
	}
	return s.Store.ListFirewallRules(hostID)
}

func TestMutationFirewallStoreErrors(t *testing.T) {
	store := openRefreshStore(t)
	seed := NewObject()
	seed.SetString("id", "node-1")
	seed.SetString("name", "test-host")
	seed.SetString("shortName", "test-host")
	seed.SetString("ip", "192.168.1.100")
	seedNodeObject(t, store, seed)

	apiWith := func(wrapped Store) *API {
		return &API{store: wrapped, runner: &stubRunner{}, now: fixedNow}
	}
	addRule := func(a *API) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		a.handleFirewallAddRule(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"port":"8080","plugin":"nftables"}`)), "node-1")
		return rec
	}

	if rec := addRule(apiWith(&failingFirewallStore{Store: store, upsertFirewallErr: errors.New("write failed")})); rec.Code != http.StatusInternalServerError {
		t.Errorf("add upsert error = %d, want 500", rec.Code)
	}
	if rec := addRule(apiWith(&failingFirewallStore{Store: store, listFirewallErr: errors.New("read failed")})); rec.Code != http.StatusInternalServerError {
		t.Errorf("add list error = %d, want 500", rec.Code)
	}

	masq := func(a *API, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		a.handleFirewallMasquerade(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), "node-1")
		return rec
	}
	if rec := masq(apiWith(&failingFirewallStore{Store: store, upsertFirewallErr: errors.New("write failed")}), `{"enabled":true,"plugin":"nftables"}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("masquerade upsert error = %d, want 500", rec.Code)
	}
	if rec := masq(apiWith(&failingFirewallStore{Store: store, listFirewallErr: errors.New("read failed")}), `{"enabled":false,"plugin":"nftables"}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("masquerade disable list error = %d, want 500", rec.Code)
	}
	if rec := masq(apiWith(&failingFirewallStore{Store: store, listFirewallErr: errors.New("read failed")}), `{"enabled":true,"plugin":"nftables"}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("masquerade enable list error = %d, want 500", rec.Code)
	}
}

func TestMutationSharesAndUsersBuilderErrors(t *testing.T) {
	api, _ := newMutationHandlerAPI(t, &stubRunner{})
	cases := []mutationHandlerCase{
		{"nfs relative path", http.MethodPost, `{"path":"relative"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleSharesNfs(w, r, "node-1") }},
		{"smb relative path", http.MethodPost, `{"name":"media","path":"relative"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleSharesSmb(w, r, "node-1") }},
		{"create bad username", http.MethodPost, `{"username":"bad user"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleUsersCreate(w, r, "node-1") }},
		{"password bad path user", http.MethodPost, `{"password":"secret"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) {
			a.handleUsersPassword(w, r, "node-1", "bad$user")
		}},
		{"password control chars", http.MethodPost, `{"password":"line\nbreak"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleUsersPassword(w, r, "node-1", "alice") }},
		{"smbpassword control chars", http.MethodPost, `{"password":"line\nbreak"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) {
			a.handleUsersSmbPassword(w, r, "node-1", "alice")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := doMutation(t, api, tc, tc.method, tc.body); rec.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestMutationInterfaceConnectWithDNS(t *testing.T) {
	api, _ := newMutationHandlerAPI(t, &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
		return "connected", nil
	}})
	tc := mutationHandlerCase{"connect", http.MethodPost, `{"type":"static","name":"eth0","cidr":"10.0.0.2/24","gateway":"10.0.0.1","dns":["1.1.1.1","8.8.8.8"]}`, true, func(a *API, w http.ResponseWriter, r *http.Request) {
		a.handleInterfaceConnect(w, r, "node-1")
	}}
	rec := doMutation(t, api, tc, tc.method, tc.body)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Errorf("connect = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMutationVmCreateFullOptions(t *testing.T) {
	api, _ := newMutationHandlerAPI(t, &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
		return "domain defined", nil
	}})
	tc := mutationHandlerCase{"vm create", http.MethodPost,
		`{"name":"win vm","osTemplate":"Windows 11","bridge":"br1","vcpus":4,"ramGiB":8,"diskGb":50,"autostart":true}`, true,
		func(a *API, w http.ResponseWriter, r *http.Request) { a.handleVmCreate(w, r, "node-1") }}
	rec := doMutation(t, api, tc, tc.method, tc.body)
	if rec.Code != http.StatusOK {
		t.Fatalf("vm create = %d: %s", rec.Code, rec.Body.String())
	}
	payload := decodeMutationResponse(t, rec)
	vm, _ := payload["vm"].(map[string]any)
	if vm["type"] != "windows" || vm["name"] != "win-vm" {
		t.Errorf("vm = %+v", vm)
	}
}

func TestMutationPodmanRootlessDefaultsUID(t *testing.T) {
	var captured string
	api, _ := newMutationHandlerAPI(t, &stubRunner{runFn: func(_ context.Context, _ *Object, cmd string, _ time.Duration) (string, error) {
		captured = cmd
		return "stopped", nil
	}})
	tc := mutationHandlerCase{"podman", http.MethodPost, `{"host":"node-1","container":"app-box","action":"stop","user":"apps"}`, true,
		func(a *API, w http.ResponseWriter, r *http.Request) { a.HandlePodmanAction(w, r) }}
	if rec := doMutation(t, api, tc, tc.method, tc.body); rec.Code != http.StatusOK {
		t.Fatalf("podman = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(captured, "/run/user/1000/podman/podman.sock") {
		t.Errorf("rootless command = %q, want the 1000 default uid", captured)
	}
}

func TestMutationEmptyRunnerErrorMessages(t *testing.T) {
	api, store := newMutationHandlerAPI(t, &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
		return "", errors.New("")
	}})

	tc := mutationHandlerCase{"toggle", http.MethodPost, `{}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleInterfaceToggle(w, r, "node-1", "eth0") }}
	rec := doMutation(t, api, tc, tc.method, tc.body)
	if !strings.Contains(rec.Body.String(), "Failed to set interface eth0 up") {
		t.Errorf("toggle empty error = %s", rec.Body.String())
	}

	tc = mutationHandlerCase{"podman", http.MethodPost, `{"host":"node-1","container":"c1","action":"start"}`, true, func(a *API, w http.ResponseWriter, r *http.Request) { a.HandlePodmanAction(w, r) }}
	rec = doMutation(t, api, tc, tc.method, tc.body)
	if !strings.Contains(rec.Body.String(), "Container action failed") {
		t.Errorf("podman empty error = %s", rec.Body.String())
	}
	waitForBackgroundTasks(t, store)
}

func TestMutationRebootDefaultsAndFailure(t *testing.T) {
	api, store := newMutationHandlerAPI(t, &stubRunner{runFn: func(context.Context, *Object, string, time.Duration) (string, error) {
		return "", errors.New("reboot refused")
	}})
	node := NewObject()
	node.SetString("id", "node-reboot")
	node.SetString("name", "reboot-host")
	seedNodeObject(t, store, node)

	tc := mutationHandlerCase{"reboot", http.MethodPost, "", true, func(a *API, w http.ResponseWriter, r *http.Request) { a.handleReboot(w, r, "node-reboot") }}
	rec := doMutation(t, api, tc, tc.method, tc.body)
	if rec.Code != http.StatusOK {
		t.Fatalf("reboot = %d: %s", rec.Code, rec.Body.String())
	}
	waitForBackgroundTasks(t, store)

	payload := decodeMutationResponse(t, rec)
	taskMap, _ := payload["task"].(map[string]any)
	taskID, _ := taskMap["id"].(string)
	task, err := store.GetTask(taskID)
	if err != nil || task == nil {
		t.Fatalf("GetTask(%q): %v", taskID, err)
	}
	if task.Status != "FAILED" || !strings.Contains(task.ProgressEta, "reboot refused") {
		t.Errorf("reboot task = %+v", task)
	}
}

func TestMutationPrivilegeBranches(t *testing.T) {
	runner := &stubRunner{}
	api, store := newMutationHandlerAPI(t, runner)

	for _, out := range []string{"0", "\n0", "1000", "NONE"} {
		runner.runFn = func(context.Context, *Object, string, time.Duration) (string, error) { return out, nil }
		rec := httptest.NewRecorder()
		api.handlePrivilegeGet(rec, httptest.NewRequest(http.MethodGet, "/", nil), "node-1")
		payload := decodeMutationResponse(t, rec)
		wantActive := out == "0" || out == "\n0"
		if payload["active"] != wantActive {
			t.Errorf("active for %q = %v, want %v", out, payload["active"], wantActive)
		}
	}

	// A node without privilegeMethod or sshUser gets the run0/core defaults.
	bare := NewObject()
	bare.SetString("id", "node-bare")
	bare.SetString("name", "bare-host")
	seedNodeObject(t, store, bare)
	runner.runFn = func(context.Context, *Object, string, time.Duration) (string, error) { return "0", nil }
	rec := httptest.NewRecorder()
	api.handlePrivilegeGet(rec, httptest.NewRequest(http.MethodGet, "/", nil), "node-bare")
	payload := decodeMutationResponse(t, rec)
	if payload["method"] != "run0" || payload["user"] != "core" {
		t.Errorf("bare privilege get = %+v", payload)
	}

	// Privilege test: default method from the node, then explicit sudo/doas.
	for _, target := range []struct{ node, body string }{
		{"node-bare", `{}`},
		{"node-1", `{"method":"sudo"}`},
		{"node-1", `{"method":"doas"}`},
	} {
		rec := httptest.NewRecorder()
		api.handlePrivilegeTest(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(target.body)), target.node)
		if payload := decodeMutationResponse(t, rec); payload["active"] != true {
			t.Errorf("privilege test %+v = %+v", target, payload)
		}
	}
}

func TestMutationIdentitiesDefaults(t *testing.T) {
	api, _ := newMutationHandlerAPI(t, &stubRunner{})
	rec := httptest.NewRecorder()
	api.handleIdentities(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)), "node-1")
	payload := decodeMutationResponse(t, rec)
	identity, _ := payload["identity"].(map[string]any)
	if identity["user"] != "svc-app" || identity["uidGid"] != "2900:2900" {
		t.Errorf("identity defaults = %+v", identity)
	}
}

func TestMutationPackagesCheckManagers(t *testing.T) {
	runner := &stubRunner{}
	api, _ := newMutationHandlerAPI(t, runner)
	rpmOstreeOut := `{"deployments":[{"booted":true,"origin":"fedora:fedora/40/x86_64/silverblue","version":"40.1"},{"staged":true,"origin":"fedora:fedora/40/x86_64/silverblue","version":"40.2"}]}`

	runner.runFn = func(_ context.Context, _ *Object, cmd string, _ time.Duration) (string, error) {
		switch {
		case strings.Contains(cmd, "which "):
			return "/usr/bin/rpm-ostree", nil
		case strings.Contains(cmd, "rpm-ostree status"):
			return rpmOstreeOut, nil
		}
		return "", errors.New("read failed")
	}
	rec := httptest.NewRecorder()
	api.handlePackagesCheck(rec, httptest.NewRequest(http.MethodGet, "/", nil), "node-1")
	payload := decodeMutationResponse(t, rec)
	if payload["updatesCount"] != float64(1) || payload["rebootRequired"] != true {
		t.Errorf("rpm-ostree check = %+v, want one pending update", payload)
	}

	for _, probe := range []string{"apt-get", "apk"} {
		runner.runFn = func(_ context.Context, _ *Object, cmd string, _ time.Duration) (string, error) {
			if strings.Contains(cmd, "which ") {
				return "/usr/bin/" + probe, nil
			}
			return "", errors.New("read failed")
		}
		rec := httptest.NewRecorder()
		api.handlePackagesCheck(rec, httptest.NewRequest(http.MethodGet, "/", nil), "node-1")
		payload := decodeMutationResponse(t, rec)
		errText, _ := payload["error"].(string)
		if payload["success"] != false || !strings.Contains(errText, "read failed") {
			t.Errorf("%s check = %+v, want a read error", probe, payload)
		}
	}
}

func TestMutationPackagesApplyManagers(t *testing.T) {
	runner := &stubRunner{}
	api, store := newMutationHandlerAPI(t, runner)

	cases := []struct {
		name  string
		probe string
		body  string
		fail  bool
	}{
		{"explicit bootc", "", `{"manager":"bootc"}`, false},
		{"explicit rpm-ostree", "", `{"manager":"rpm-ostree"}`, false},
		{"explicit apt", "", `{"manager":"apt"}`, false},
		{"explicit apk", "", `{"manager":"apk"}`, false},
		{"autodetect bootc", "bootc", `{}`, false},
		{"autodetect rpm-ostree", "rpm-ostree", `{}`, false},
		{"autodetect apt", "apt-get", `{}`, false},
		{"autodetect apk", "apk", `{}`, false},
		{"autodetect dnf", "none", `{}`, false},
		{"apply failure", "", `{"manager":"dnf"}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner.runFn = func(_ context.Context, _ *Object, cmd string, _ time.Duration) (string, error) {
				if strings.Contains(cmd, "which ") {
					return tc.probe, nil
				}
				if tc.fail {
					return "", errors.New("upgrade failed")
				}
				return "upgraded", nil
			}
			rec := httptest.NewRecorder()
			api.handlePackagesApply(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)), "node-1")
			if rec.Code != http.StatusOK {
				t.Fatalf("apply = %d: %s", rec.Code, rec.Body.String())
			}
			waitForBackgroundTasks(t, store)
		})
	}
}

func TestFindNodeBranches(t *testing.T) {
	store := openRefreshStore(t)
	api := &API{store: &fixedHostsStore{Store: store}}
	if _, err := api.FindNode("anything"); err == nil {
		t.Error("FindNode on an empty inventory must fail")
	}

	bad := hostcache.NodeRecord{ID: "bad", NodeJSON: []byte("{")}
	api = &API{store: &fixedHostsStore{Store: store, hosts: []hostcache.NodeRecord{bad}}}
	if _, err := api.FindNode("anything"); err == nil {
		t.Error("FindNode with an unparseable fallback must fail")
	}

	valid := NewObject()
	valid.SetString("id", "node-valid")
	valid.SetString("name", "Valid Host")
	validRec, err := nodeRecordFromObject(valid)
	if err != nil {
		t.Fatalf("nodeRecordFromObject: %v", err)
	}
	api = &API{store: &fixedHostsStore{Store: store, hosts: []hostcache.NodeRecord{validRec, bad}}}

	// The unparseable record is skipped in the matching loop.
	if obj, err := api.FindNode("no-match"); err != nil || obj == nil {
		t.Errorf("FindNode(no match) = %+v, %v", obj, err)
	}
	if obj, err := api.FindNode(""); err != nil || obj == nil {
		t.Errorf("FindNode(empty) = %+v, %v", obj, err)
	}
	if obj, err := api.FindNode("node-valid"); err != nil || obj == nil {
		t.Errorf("FindNode(match) = %+v, %v", obj, err)
	}
}

func TestHostFactsFromNode(t *testing.T) {
	node := NewObject()
	node.SetString("id", "n1")
	node.SetString("nodeType", "windows")
	node.SetString("tailscaleHost", "host.ts.net")
	node.SetString("privilegeMethod", "doas")
	facts := hostFactsFromNode(node)
	if facts.OSFamily != "windows" || facts.HostRoute != "host.ts.net" || facts.ActiveElevation != "elevation/doas" {
		t.Errorf("facts = %+v", facts)
	}

	withIP := NewObject()
	withIP.SetString("ip", "10.0.0.1")
	if facts := hostFactsFromNode(withIP); facts.HostRoute != "10.0.0.1" {
		t.Errorf("ip route = %q", facts.HostRoute)
	}
	if facts := hostFactsFromNode(NewObject()); facts.HostRoute != "localhost" {
		t.Errorf("empty route = %q", facts.HostRoute)
	}
}
