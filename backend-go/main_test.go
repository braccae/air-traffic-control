package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	gossh "golang.org/x/crypto/ssh"

	"air-traffic-control/backend/pkg/auditapi"
	"air-traffic-control/backend/pkg/auth"
	"air-traffic-control/backend/pkg/contextmenu"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/pkg/podman"
	"air-traffic-control/backend/pkg/solconsole"
	"air-traffic-control/backend/pkg/ssh"
	"air-traffic-control/backend/pkg/taskapi"
	"air-traffic-control/backend/pkg/types"
	"air-traffic-control/backend/pkg/websocket"
)

// newTestServerMux builds a mux and stops the background services it starts
// when the test finishes.
func newTestServerMux(t *testing.T, hub *websocket.Hub, mgr *podman.Manager, dbPath string, store *hostcache.Store) *http.ServeMux {
	t.Helper()
	mux, _, services := newServerMux(hub, mgr, dbPath, store)
	t.Cleanup(func() { services.Stop(context.Background()) })
	return mux
}

type testSSHRunner struct{}

func (r *testSSHRunner) RunCommand(cfg ssh.Config, cmd string) (string, error) {
	switch {
	case strings.Contains(cmd, "ps -eo"):
		return "1000 deployer /usr/bin/conmon -c 3f0a9918bc22 -n jellyfin-media-server\n1001 podman /usr/bin/conmon -c 7e4b9019a101 -n ollama-vllm-engine\n", nil
	case strings.Contains(cmd, "/etc/passwd"):
		return "root:x:0:0:root:/root:/bin/bash\ndeployer:x:1000:1000::/home/deployer:/bin/bash\npodman:x:1001:1001::/home/podman:/bin/bash\n", nil
	case strings.Contains(cmd, "/etc/subuid"):
		return "deployer:100000:65536\npodman:165536:65536\n", nil
	case strings.Contains(cmd, "/var/lib/systemd/linger"):
		return "deployer\npodman\n", nil
	case strings.Contains(cmd, "-u deployer") && strings.Contains(cmd, "podman ps"):
		return `[{"Id": "3f0a9918bc22", "Names": ["jellyfin-media-server"], "Image": "jellyfin/jellyfin:10.8.13", "State": "running", "Status": "Up 2 days"}]`, nil
	case strings.Contains(cmd, "-u podman") && strings.Contains(cmd, "podman ps"):
		return `[{"Id": "7e4b9019a101", "Names": ["ollama-vllm-engine"], "Image": "ollama/ollama:latest", "State": "running", "Status": "Up 12 hours"}]`, nil
	default:
		return `[]`, nil
	}
}

// recordingDialer records every dial target and refuses the connection. Tests
// pin the connection/tailscale plugin to it so a tailnet route exercises the
// real plugin resolution without starting tsnet or dialing the control plane.
type recordingDialer struct {
	mu        sync.Mutex
	addresses []string
}

func (d *recordingDialer) Dial(_ context.Context, _, address string) (net.Conn, error) {
	d.mu.Lock()
	d.addresses = append(d.addresses, address)
	d.mu.Unlock()
	return nil, errors.New("main test: network access disabled")
}

func (d *recordingDialer) Addresses() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addresses...)
}

// pinTailscaleDialer replaces the process-wide tailscale connection plugin's
// dialer for the duration of the test. Every tailnet route then resolves
// through the returned recording dialer instead of bringing up tsnet.
func pinTailscaleDialer(t *testing.T) *recordingDialer {
	t.Helper()
	p, ok := plugin.Get("connection/tailscale")
	if !ok {
		t.Fatal("connection/tailscale plugin is not registered; cannot make the test hermetic")
	}
	setter, ok := p.(interface{ SetDialer(plugin.Dialer) })
	if !ok {
		t.Fatal("connection/tailscale plugin does not expose SetDialer; cannot make the test hermetic")
	}
	d := &recordingDialer{}
	setter.SetDialer(d)
	t.Cleanup(func() { setter.SetDialer(nil) })
	return d
}

// TestServerMux_SOLConsoleRoutesAreMounted proves the IPMI SOL console API is
// wired into the daemon mux unconditionally, fails closed without an admin
// principal, and shuts down cleanly during stopBackground.
func TestServerMux_SOLConsoleRoutesAreMounted(t *testing.T) {
	mux, _, services := newServerMux(nil, nil, "", nil)
	t.Cleanup(func() { services.Stop(context.Background()) })

	if services.solConsole == nil {
		t.Fatal("services.solConsole is nil")
	}

	// No principal in context must fail closed with 401.
	rec := serveTestMux(mux, http.MethodGet, "/api/bmc/sol/sessions")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/bmc/sol/sessions = %d, want 401: %s", rec.Code, rec.Body.String())
	}

	admin := auth.Principal{Username: "admin", Role: auth.RoleAdmin, Method: auth.MethodLocal}
	serveAdmin := func(method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		req = req.WithContext(auth.WithPrincipal(req.Context(), admin))
		r := httptest.NewRecorder()
		mux.ServeHTTP(r, req)
		return r
	}

	rec = serveAdmin(http.MethodGet, "/api/bmc/sol/sessions")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GET /api/bmc/sol/sessions = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{`"sessions":[]`, `"count":0`, `"limit":4`} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /api/bmc/sol/sessions body = %s, want %s", body, want)
		}
	}

	rec = serveAdmin(http.MethodDelete, "/api/bmc/sol/sessions/missing")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("admin DELETE /api/bmc/sol/sessions/missing = %d, want 404: %s", rec.Code, rec.Body.String())
	}

	services.stopBackground(context.Background())
	_, err := services.solConsole.Open(context.Background(), solconsole.Target{
		Host:     "192.0.2.1",
		Username: "admin",
		Password: "secret",
	}, "admin")
	if !errors.Is(err, solconsole.ErrShutdown) {
		t.Fatalf("Open after stopBackground = %v, want %v", err, solconsole.ErrShutdown)
	}
}

// TestServerMux_FederationRoutesAreMounted proves the federation API is wired
// into the daemon mux behind admin-only auth middleware, serves empty peers and
// overview offline, fails closed with 503 without a host store, and closes cleanly.
func TestServerMux_FederationRoutesAreMounted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	mux, _, services := newServerMux(nil, nil, dbPath, store)
	if services.federation == nil {
		t.Fatal("services.federation is nil")
	}

	mem, now := auth.NewMemoryStore(), time.Unix(1_800_000_000, 0)
	authAPI, err := auth.New(auth.Options{
		Settings:      settingsframework.NewStoreAdapter(settingsframework.NewMemoryStore()),
		Now:           func() time.Time { return now },
		Sessions:      mem,
		Users:         mem,
		HashPassword:  func(pw string) (string, error) { return "hash:" + pw, nil },
		CheckPassword: func(hash, pw string) bool { return hash == "hash:"+pw },
	})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	if err := mem.UpsertUser(context.Background(), auth.LocalUser{
		Username: "admin", PasswordHash: "hash:pw", Role: auth.RoleAdmin,
		DisplayName: "admin", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed admin user: %v", err)
	}
	if err := mem.CreateSession(context.Background(), auth.Session{
		TokenHash: auth.HashToken("admin-token"),
		Principal: auth.Principal{Username: "admin", Role: auth.RoleAdmin, Method: auth.MethodLocal},
		CreatedAt: now, ExpiresAt: now.Add(time.Hour), LastSeenAt: now,
	}); err != nil {
		t.Fatalf("seed admin session: %v", err)
	}

	handler := authAPI.Middleware(mux)
	serve := func(method, target, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		if token != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		}
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, req)
		return r
	}

	if rec := serve(http.MethodGet, "/api/federation/peers", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET /api/federation/peers = %d, want 401: %s", rec.Code, rec.Body.String())
	}
	rec := serve(http.MethodGet, "/api/federation/peers", "admin-token")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"peers":[]`) || !strings.Contains(rec.Body.String(), `"count":0`) {
		t.Fatalf("admin GET /api/federation/peers = %d %s", rec.Code, rec.Body.String())
	}
	rec = serve(http.MethodGet, "/api/federation/overview", "admin-token")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"totalPeers":0`) || !strings.Contains(rec.Body.String(), `"peers":[]`) {
		t.Fatalf("admin GET /api/federation/overview = %d %s", rec.Code, rec.Body.String())
	}
	if rec := serve(http.MethodDelete, "/api/federation/peers/missing", "admin-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("admin DELETE /api/federation/peers/missing = %d, want 404: %s", rec.Code, rec.Body.String())
	}

	services.Stop(context.Background())
	if _, err := services.federation.List(context.Background()); err == nil {
		t.Fatal("federation store still serves reads after Stop; store was not closed")
	}

	nilMux, _, nilServices := newServerMux(nil, nil, "", nil)
	t.Cleanup(func() { nilServices.Stop(context.Background()) })
	if rec := serveTestMux(nilMux, http.MethodGet, "/api/federation/peers"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil-store GET /api/federation/peers = %d, want 503: %s", rec.Code, rec.Body.String())
	}
}

// TestServerMux_OnboardingRoutesAreMounted proves the onboarding API is wired
// into the daemon mux behind admin-only auth middleware and fails closed with
// 503 when no host store is configured.
func TestServerMux_OnboardingRoutesAreMounted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	mux, _, services := newServerMux(nil, nil, dbPath, store)
	t.Cleanup(func() { services.Stop(context.Background()) })

	mem, now := auth.NewMemoryStore(), time.Unix(1_800_000_000, 0)
	authAPI, err := auth.New(auth.Options{
		Settings: settingsframework.NewStoreAdapter(settingsframework.NewMemoryStore()),
		Now:      func() time.Time { return now },
		Sessions: mem, Users: mem,
		HashPassword:  func(pw string) (string, error) { return "hash:" + pw, nil },
		CheckPassword: func(hash, pw string) bool { return hash == "hash:"+pw },
	})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	if err := mem.UpsertUser(context.Background(), auth.LocalUser{
		Username: "admin", PasswordHash: "hash:pw", Role: auth.RoleAdmin,
		DisplayName: "admin", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed admin user: %v", err)
	}
	if err := mem.CreateSession(context.Background(), auth.Session{
		TokenHash: auth.HashToken("admin-token"),
		Principal: auth.Principal{Username: "admin", Role: auth.RoleAdmin, Method: auth.MethodLocal},
		CreatedAt: now, ExpiresAt: now.Add(time.Hour), LastSeenAt: now,
	}); err != nil {
		t.Fatalf("seed admin session: %v", err)
	}

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	sshPub, err := gossh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("NewPublicKey: %v", err)
	}
	validBody, err := json.Marshal(map[string]any{
		"hostname": "new-host", "address": "192.0.2.10", "port": 22, "sshUser": "core",
		"publicKey": strings.TrimSpace(string(gossh.MarshalAuthorizedKey(sshPub))),
	})
	if err != nil {
		t.Fatalf("marshal valid body: %v", err)
	}
	handler := authAPI.Middleware(mux)
	serve := func(h http.Handler, path string, body []byte, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		}
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		return r
	}
	if rec := serve(handler, "/api/onboarding/plan", validBody, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth POST /api/onboarding/plan = %d, want 401: %s", rec.Code, rec.Body.String())
	}
	rec := serve(handler, "/api/onboarding/plan", validBody, "admin-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin POST /api/onboarding/plan = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var planResp struct {
		Success bool
		Steps   []struct{ ID string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &planResp); err != nil {
		t.Fatalf("decode plan response: %v", err)
	}
	wantSteps := []string{"validate", "deploy_ssh_key", "check_prerequisites", "register_host", "verify_visibility"}
	if !planResp.Success || len(planResp.Steps) != len(wantSteps) {
		t.Fatalf("unexpected plan response: %s", rec.Body.String())
	}
	for i, want := range wantSteps {
		if planResp.Steps[i].ID != want {
			t.Fatalf("plan step[%d] = %q, want %q", i, planResp.Steps[i].ID, want)
		}
	}
	for _, path := range []string{"/api/onboarding/ssh-key", "/api/onboarding/prerequisites", "/api/onboarding/register"} {
		if rec := serve(handler, path, []byte(`{}`), "admin-token"); rec.Code != http.StatusBadRequest {
			t.Fatalf("admin POST %s with {} = %d, want 400: %s", path, rec.Code, rec.Body.String())
		}
	}
	nilMux, _, nilServices := newServerMux(nil, nil, "", nil)
	t.Cleanup(func() { nilServices.Stop(context.Background()) })
	if rec := serve(nilMux, "/api/onboarding/register", validBody, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil-store POST /api/onboarding/register = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if rec := serve(nilMux, "/api/onboarding/plan", validBody, ""); rec.Code != http.StatusOK {
		t.Fatalf("nil-store POST /api/onboarding/plan = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// TestServerMux_ApprovalRoutesAreMounted proves the approval workflow API is
// wired into the daemon mux with RBAC, audit event recording, queue gating,
// clean shutdown, typed-nil safety, and fail-closed 503 behavior without a store.
func TestServerMux_ApprovalRoutesAreMounted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	mux, _, services := newServerMux(nil, nil, dbPath, store)
	t.Cleanup(func() { services.Stop(context.Background()) })
	if services.approvalStore == nil || services.auditStore == nil {
		t.Fatalf("expected approvalStore and auditStore to be open (approval=%v audit=%v)", services.approvalStore, services.auditStore)
	}

	mem, now := auth.NewMemoryStore(), time.Unix(1_800_000_000, 0)
	authAPI, err := auth.New(auth.Options{
		Settings: settingsframework.NewStoreAdapter(settingsframework.NewMemoryStore()),
		Now:      func() time.Time { return now },
		Sessions: mem, Users: mem,
		HashPassword:  func(pw string) (string, error) { return "hash:" + pw, nil },
		CheckPassword: func(hash, pw string) bool { return hash == "hash:"+pw },
	})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	if err := mem.UpsertUser(context.Background(), auth.LocalUser{
		Username: "admin", PasswordHash: "hash:pw", Role: auth.RoleAdmin,
		DisplayName: "admin", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed admin user: %v", err)
	}
	for _, s := range []struct {
		token, user string
		role        auth.Role
	}{
		{"viewer-token", "viewer", auth.RoleViewer},
		{"operator-token", "operator", auth.RoleOperator},
		{"admin-token", "admin", auth.RoleAdmin},
	} {
		if err := mem.CreateSession(context.Background(), auth.Session{
			TokenHash: auth.HashToken(s.token),
			Principal: auth.Principal{Username: s.user, Role: s.role, Method: auth.MethodLocal},
			CreatedAt: now, ExpiresAt: now.Add(time.Hour), LastSeenAt: now,
		}); err != nil {
			t.Fatalf("seed %s session: %v", s.user, err)
		}
	}

	handler := authAPI.Middleware(mux)
	serve := func(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := serve(handler, http.MethodGet, "/api/approvals", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET /api/approvals = %d, want 401", rec.Code)
	}
	if rec := serve(handler, http.MethodGet, "/api/approvals", "viewer-token", ""); rec.Code != http.StatusOK {
		t.Fatalf("viewer GET /api/approvals = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec := serve(handler, http.MethodGet, "/api/approvals/policy", "viewer-token", ""); rec.Code != http.StatusOK {
		t.Fatalf("viewer GET /api/approvals/policy = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	polBody := `{"requireApprovalForHighRisk":true,"requireSecondApprover":true,"defaultTTLSeconds":3600,"allowedApproverRoles":["admin"]}`
	for _, tok := range []string{"viewer-token", "operator-token"} {
		if rec := serve(handler, http.MethodPut, "/api/approvals/policy", tok, polBody); rec.Code != http.StatusForbidden {
			t.Fatalf("%s PUT /api/approvals/policy = %d, want 403", tok, rec.Code)
		}
	}
	createBody := `{"kind":"playbook","title":"Reboot node","targetHost":"node-1","action":"reboot","riskLevel":"high"}`
	rec := serve(handler, http.MethodPost, "/api/approvals", "operator-token", createBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("operator POST /api/approvals = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode created approval: id=%q err=%v body=%s", created.ID, err, rec.Body.String())
	}

	entries, err := services.auditStore.List(auditapi.Query{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("auditStore.List: %v", err)
	}
	var foundAudit bool
	for _, e := range entries {
		if e.Path == "/api/approvals" && e.Actor == "operator" && e.Status == http.StatusCreated {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("expected audit row for operator POST /api/approvals (201), got %+v", entries)
	}

	if rec := serve(handler, http.MethodPut, "/api/approvals/policy", "admin-token", polBody); rec.Code != http.StatusOK {
		t.Fatalf("admin PUT /api/approvals/policy = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec := serve(handler, http.MethodPost, "/api/approvals/"+created.ID+"/approve", "operator-token", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("operator self-approve = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if rec := serve(handler, http.MethodPost, "/api/approvals/"+created.ID+"/approve", "admin-token", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("admin approve = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// Verify QueueGate is wired into ansqueue and blocks an unapproved high-risk task with 409.
	stageBody := `{"title":"High-risk change","targetNodeId":"node-1","targetHostRoute":"127.0.0.1","riskLevel":"high","steps":[{"name":"noop","module":"ansible.builtin.debug","parameters":{"msg":"hi"}}]}`
	if rec := serve(handler, http.MethodPost, "/api/queue/task", "operator-token", stageBody); rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("stage high-risk task = %d, want 200/201: %s", rec.Code, rec.Body.String())
	}
	if rec := serve(handler, http.MethodPost, "/api/queue/execute", "operator-token", `{}`); rec.Code != http.StatusConflict {
		t.Fatalf("execute unapproved high-risk task = %d, want 409: %s", rec.Code, rec.Body.String())
	}

	// Clean shutdown closes approvalStore.
	services.Stop(context.Background())
	if _, err := services.approvalStore.GetPolicy(context.Background()); err == nil {
		t.Fatal("approvalStore still serves reads after Stop; store was not closed")
	}

	// Missing host store fails closed with 503 rather than 404.
	nilMux, _, nilServices := newServerMux(nil, nil, "", nil)
	t.Cleanup(func() { nilServices.Stop(context.Background()) })
	if rec := serveTestMux(nilMux, http.MethodGet, "/api/approvals"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil-store GET /api/approvals = %d, want 503: %s", rec.Code, rec.Body.String())
	}

	// Audit store open failure must not leave a typed-nil AuditRecorder that panics.
	origAudit := openAuditStore
	t.Cleanup(func() { openAuditStore = origAudit })
	openAuditStore = func(string) (*auditapi.Store, error) { return nil, errors.New("audit unavailable") }
	noAuditDB := filepath.Join(t.TempDir(), "no-audit.sqlite")
	noAuditCache, err := hostcache.Open(noAuditDB)
	if err != nil {
		t.Fatalf("open no-audit host cache: %v", err)
	}
	noAuditMux, _, noAuditSvc := newServerMux(nil, nil, noAuditDB, noAuditCache)
	t.Cleanup(func() { noAuditSvc.Stop(context.Background()) })
	if rec := serve(authAPI.Middleware(noAuditMux), http.MethodPost, "/api/approvals", "operator-token", createBody); rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/approvals without auditStore = %d, want 201: %s", rec.Code, rec.Body.String())
	}
}

// TestServerMux_VMTemplateRoutesAreMounted proves the VM template API is
// wired into the daemon mux when the host cache is available.
func TestServerMux_VMTemplateRoutesAreMounted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	mux := newTestServerMux(t, nil, nil, dbPath, store)

	rec := serveTestMux(mux, http.MethodGet, "/api/vm-templates")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vm-templates = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Templates []json.RawMessage `json:"templates"`
		Count     int               `json:"count"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&list); err != nil {
		t.Fatalf("decode GET /api/vm-templates: %v", err)
	}
	if list.Templates == nil || len(list.Templates) != 0 || list.Count != 0 {
		t.Fatalf("GET /api/vm-templates = %+v, want templates [] and count 0", list)
	}

	body := `{"name":"ubuntu-base","osFamily":"ubuntu","hypervisor":"libvirt","imageRef":"images/ubuntu-24.04.qcow2","defaultVCPUs":2,"defaultRAMMiB":2048,"defaultDiskGiB":20,"defaultUser":"ubuntu"}`
	req := httptest.NewRequest(http.MethodPost, "/api/vm-templates", strings.NewReader(body))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/vm-templates = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatalf("decode POST /api/vm-templates: %v", err)
	}
	if !strings.HasPrefix(created.ID, "vmt_") {
		t.Fatalf("POST /api/vm-templates id = %q, want vmt_ prefix", created.ID)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/vm-templates", strings.NewReader(`{"name":`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/vm-templates invalid body = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

// TestServerMux_ProfileRoutesAreMounted proves the host profiles API is wired
// into the daemon mux when the host cache is available: empty listing, create,
// compliance summary and invalid-body rejection all answer offline.
func TestServerMux_ProfileRoutesAreMounted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	mux := newTestServerMux(t, nil, nil, dbPath, store)

	rec := serveTestMux(mux, http.MethodGet, "/api/profiles")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/profiles = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Profiles []json.RawMessage `json:"profiles"`
		Count    int               `json:"count"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&list); err != nil {
		t.Fatalf("decode GET /api/profiles: %v", err)
	}
	if list.Profiles == nil || len(list.Profiles) != 0 || list.Count != 0 {
		t.Fatalf("GET /api/profiles = %+v, want profiles [] and count 0", list)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/profiles", strings.NewReader(`{"name":"web-baseline"}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/profiles = %d, want 201: %s", rec.Code, rec.Body.String())
	}

	rec = serveTestMux(mux, http.MethodGet, "/api/profiles/compliance")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/profiles/compliance = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var report struct {
		Summary struct {
			Hosts int `json:"hosts"`
		} `json:"summary"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&report); err != nil {
		t.Fatalf("decode GET /api/profiles/compliance: %v", err)
	}
	if report.Summary.Hosts != 0 {
		t.Fatalf("GET /api/profiles/compliance summary.hosts = %d, want 0", report.Summary.Hosts)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/profiles", strings.NewReader(`{"name":`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/profiles invalid body = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

// TestServerMux_GitOpsRoutesAreMounted proves the GitOps API is wired into the
// daemon mux with its revision/run store and staging-only ansqueue stager.
func TestServerMux_GitOpsRoutesAreMounted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	if err := store.UpsertHost(hostcache.NodeRecord{
		ID:        "node-gitops-1",
		Name:      "alpha",
		ShortName: "alpha",
		Group:     "web",
		Status:    "online",
		NodeJSON:  json.RawMessage(`{"id":"node-gitops-1","name":"alpha","shortName":"alpha","group":"web","status":"online"}`),
	}); err != nil {
		t.Fatalf("seed host: %v", err)
	}
	if err := store.UpsertHostSection("node-gitops-1", "packages", json.RawMessage(`{"installed":[]}`)); err != nil {
		t.Fatalf("seed packages section: %v", err)
	}
	mux := newTestServerMux(t, nil, nil, dbPath, store)
	send := func(method, target, ct, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	rec := serveTestMux(mux, http.MethodGet, "/api/gitops/status")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":false`) {
		t.Fatalf("GET /api/gitops/status = %d: %s", rec.Code, rec.Body.String())
	}

	manifest := "apiVersion: atc.homelab/v1\nkind: HomelabState\nmetadata:\n  name: lab\nhosts:\n  alpha:\n    packages:\n      git: present\n"
	rec = send(http.MethodPut, "/api/gitops/manifest", "application/x-yaml", manifest)
	var putResp struct {
		Success  bool `json:"success"`
		Revision struct {
			ID string `json:"id"`
		} `json:"revision"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&putResp); err != nil || rec.Code != http.StatusOK || !putResp.Success || !strings.HasPrefix(putResp.Revision.ID, "rev_") {
		t.Fatalf("PUT /api/gitops/manifest = %d, err=%v, resp=%+v", rec.Code, err, putResp)
	}

	rec = send(http.MethodPost, "/api/gitops/plan", "", "")
	var planResp struct {
		Success  bool `json:"success"`
		ReadOnly bool `json:"readOnly"`
		Summary  struct {
			Drifted int `json:"drifted"`
			Actions int `json:"actions"`
		} `json:"summary"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&planResp); err != nil || rec.Code != http.StatusOK || !planResp.Success || !planResp.ReadOnly || planResp.Summary.Drifted != 1 || planResp.Summary.Actions != 1 {
		t.Fatalf("POST /api/gitops/plan = %d, err=%v, resp=%+v", rec.Code, err, planResp)
	}

	rec = send(http.MethodPost, "/api/gitops/reconcile", "application/json", `{"apply":false}`)
	var dryResp struct {
		Success     bool   `json:"success"`
		Mode        string `json:"mode"`
		StagedTasks int    `json:"stagedTasks"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&dryResp); err != nil || rec.Code != http.StatusOK || !dryResp.Success || dryResp.Mode != "dry_run" || dryResp.StagedTasks != 0 {
		t.Fatalf("POST /api/gitops/reconcile dry_run = %d, err=%v, resp=%+v", rec.Code, err, dryResp)
	}

	type queuePayload struct {
		IsRunning bool `json:"isRunning"`
		Tasks     []struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			Category   string `json:"category"`
			ExecutedAt int64  `json:"executedAt"`
		} `json:"tasks"`
	}
	readQueue := func() queuePayload {
		qrec := serveTestMux(mux, http.MethodGet, "/api/queue")
		var q queuePayload
		if err := json.NewDecoder(qrec.Body).Decode(&q); err != nil || qrec.Code != http.StatusOK || q.IsRunning {
			t.Fatalf("GET /api/queue = %d, err=%v, q=%+v", qrec.Code, err, q)
		}
		return q
	}
	if q := readQueue(); len(q.Tasks) != 0 {
		t.Fatalf("dry_run wrote to queue: %+v", q.Tasks)
	}

	rec = send(http.MethodPost, "/api/gitops/reconcile", "application/json", `{"apply":true}`)
	var applyResp struct {
		Success     bool   `json:"success"`
		Mode        string `json:"mode"`
		StagedTasks int    `json:"stagedTasks"`
		Plan        struct {
			Hosts []struct {
				StagedTaskID string `json:"stagedTaskId"`
			} `json:"hosts"`
		} `json:"plan"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&applyResp); err != nil || rec.Code != http.StatusOK || !applyResp.Success || applyResp.Mode != "staged" || applyResp.StagedTasks != 1 || len(applyResp.Plan.Hosts) != 1 || applyResp.Plan.Hosts[0].StagedTaskID == "" {
		t.Fatalf("POST /api/gitops/reconcile apply = %d, err=%v, resp=%+v", rec.Code, err, applyResp)
	}

	q := readQueue()
	if len(q.Tasks) != 1 || q.Tasks[0].ID != applyResp.Plan.Hosts[0].StagedTaskID || q.Tasks[0].Status != "staged" || q.Tasks[0].Category != "gitops" || q.Tasks[0].ExecutedAt != 0 {
		t.Fatalf("queue after apply = %+v", q.Tasks)
	}

	hrec := serveTestMux(mux, http.MethodGet, "/api/queue/history")
	var history struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if err := json.NewDecoder(hrec.Body).Decode(&history); err != nil || hrec.Code != http.StatusOK || len(history.Entries) != 0 {
		t.Fatalf("queue history = %+v, code=%d, err=%v; want no executions", history, hrec.Code, err)
	}
}

// TestServerMux_PlaybookLibraryRoutesAreMounted proves the Playbook Library API
// is mounted with the staging-only ansqueue stager: list/render work without
// queue writes, stage enqueues a staged task, invalid params are rejected, and
// nothing executes.
func TestServerMux_PlaybookLibraryRoutesAreMounted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	mux := newTestServerMux(t, nil, nil, dbPath, store)
	post := func(target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	rec := serveTestMux(mux, http.MethodGet, "/api/playbook-library")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/playbook-library = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Jobs  []json.RawMessage `json:"jobs"`
		Count int               `json:"count"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&list); err != nil || list.Count != 6 || len(list.Jobs) != 6 {
		t.Fatalf("playbook list = %+v, err=%v; want 6 jobs", list, err)
	}

	rec = post("/api/playbook-library/security-patching/render",
		`{"targetHost":"node-01","checkMode":true,"params":{"manager":"dnf"}}`)
	var rendered map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&rendered); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("POST render = %d, err=%v: %s", rec.Code, err, rec.Body.String())
	}
	renderedYAML, _ := rendered["yaml"].(string)
	if rendered["id"] != "security-patching" || !strings.Contains(renderedYAML, "ansible.builtin.dnf") ||
		!strings.Contains(renderedYAML, "check_mode: true") {
		t.Fatalf("unexpected render result: %+v", rendered)
	}

	type queueTask struct {
		ID              string `json:"id"`
		Status          string `json:"status"`
		Category        string `json:"category"`
		TargetHostRoute string `json:"targetHostRoute"`
		ExecutedAt      int64  `json:"executedAt"`
		Steps           []struct {
			Module     string         `json:"module"`
			Parameters map[string]any `json:"parameters"`
			CheckMode  *bool          `json:"checkMode"`
		} `json:"steps"`
	}
	readQueue := func() []queueTask {
		rec := serveTestMux(mux, http.MethodGet, "/api/queue")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/queue = %d: %s", rec.Code, rec.Body.String())
		}
		var payload struct {
			IsRunning bool        `json:"isRunning"`
			Tasks     []queueTask `json:"tasks"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil || payload.IsRunning {
			t.Fatalf("decode queue: %+v, err=%v; isRunning must be false", payload, err)
		}
		return payload.Tasks
	}

	if tasks := readQueue(); len(tasks) != 0 {
		t.Fatalf("render wrote to queue: %+v", tasks)
	}

	rec = post("/api/playbook-library/security-patching/stage",
		`{"targetHost":"node-01","checkMode":true,"params":{"manager":"dnf","securityOnly":true}}`)
	var receipt map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&receipt); err != nil ||
		(rec.Code != http.StatusOK && rec.Code != http.StatusCreated) {
		t.Fatalf("POST stage = %d, err=%v: %s", rec.Code, err, rec.Body.String())
	}
	if receipt["success"] != true || receipt["staged"] != true || receipt["taskId"] == "" ||
		receipt["jobId"] != "security-patching" || receipt["targetHost"] != "node-01" || receipt["checkMode"] != true {
		t.Fatalf("unexpected stage receipt: %+v", receipt)
	}
	taskID, _ := receipt["taskId"].(string)

	tasks := readQueue()
	if len(tasks) != 1 {
		t.Fatalf("queue after stage = %+v, want one staged task", tasks)
	}
	task := tasks[0]
	if task.ID != taskID || task.Status != "staged" || task.ExecutedAt != 0 ||
		task.Category != "playbook-library" || task.TargetHostRoute != "node-01" {
		t.Fatalf("staged task = %+v, want staged without execution", task)
	}
	if len(task.Steps) != 1 || task.Steps[0].Module != "ansible.builtin.dnf" ||
		task.Steps[0].CheckMode == nil || !*task.Steps[0].CheckMode ||
		task.Steps[0].Parameters["security"] != true {
		t.Fatalf("staged task steps = %+v", task.Steps)
	}

	hrec := serveTestMux(mux, http.MethodGet, "/api/queue/history")
	var history struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if err := json.NewDecoder(hrec.Body).Decode(&history); err != nil || hrec.Code != http.StatusOK || len(history.Entries) != 0 {
		t.Fatalf("queue history = %+v, code=%d, err=%v; want no executions", history, hrec.Code, err)
	}

	rec = post("/api/playbook-library/security-patching/stage",
		`{"targetHost":"node-01","params":{"manager":"@secret"}}`)
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "@secret") {
		t.Fatalf("invalid stage = %d body=%s, want 400 without echo", rec.Code, rec.Body.String())
	}
	if tasks := readQueue(); len(tasks) != 1 || tasks[0].Status != "staged" {
		t.Fatalf("invalid stage mutated queue: %+v", tasks)
	}
}

// TestServerMux_DriftRoutesAreMounted proves the read-only drift API is wired
// into the daemon mux when the host cache is available: GET /api/drift answers
// with a successful empty report and POST /api/drift/evaluate evaluates a
// supplied baseline (and rejects malformed YAML).
func TestServerMux_DriftRoutesAreMounted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	mux := newTestServerMux(t, nil, nil, dbPath, store)

	rec := serveTestMux(mux, http.MethodGet, "/api/drift")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/drift = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var getBody map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&getBody); err != nil {
		t.Fatalf("decode GET /api/drift: %v", err)
	}
	if getBody["success"] != true {
		t.Fatalf("GET /api/drift success = %v, want true", getBody["success"])
	}

	for _, tc := range []struct {
		name string
		body string
		code int
	}{
		{name: "valid YAML", body: "defaults:\n  packages:\n    git: present\n", code: http.StatusOK},
		{name: "invalid YAML", body: "defaults: [unterminated", code: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/drift/evaluate", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/x-yaml")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.code {
				t.Fatalf("POST /api/drift/evaluate = %d, want %d: %s", rec.Code, tc.code, rec.Body.String())
			}
		})
	}
}

func TestPodmanProbeEndpoint_ReturnsUnprivilegedUsers(t *testing.T) {
	mgr := podman.NewManager(&testSSHRunner{}, ssh.Config{Host: "192.168.1.150", Port: 22, User: "root"})
	mux := newTestServerMux(t, nil, mgr, "", nil)

	req := httptest.NewRequest(http.MethodGet, "/api/podman/probe", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	var users []types.UnprivilegedPodmanUser
	if err := json.NewDecoder(rec.Body).Decode(&users); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(users) != 2 {
		t.Fatalf("expected 2 unprivileged users running podman containers, got %d", len(users))
	}

	for _, u := range users {
		if u.UID == 0 || u.User == "root" {
			t.Errorf("probe endpoint must only return unprivileged users, got root: %+v", u)
		}
		if len(u.Containers) == 0 {
			t.Errorf("expected unprivileged user %s to have running podman containers", u.User)
		}
		for _, c := range u.Containers {
			if !c.Rootless || c.User != u.User || c.UID != u.UID {
				t.Errorf("expected container %s to have Rootless=true, User=%s, UID=%d, got %+v", c.Name, u.User, u.UID, c)
			}
		}
	}
}

type failingSSHWithLocalFallback struct{}

func (r *failingSSHWithLocalFallback) RunCommand(cfg ssh.Config, cmd string) (string, error) {
	// Simulate local host execution when target is 127.0.0.1 and running as unprivileged user (UID 1000) without passwordless sudo
	switch {
	case strings.Contains(cmd, "ps -eo"):
		return "1000 pants /usr/bin/conmon --api-version 1 -c 628e92ae175f -n hungry_swirles\n1000 pants /usr/bin/conmon --api-version 1 -c 97a2a7c3695f -n eloquent_hermann\n", nil
	case strings.Contains(cmd, "/etc/passwd"):
		return "root:x:0:0:root:/root:/bin/bash\npants:x:1000:1000:pants:/home/pants:/bin/bash\n", nil
	case strings.Contains(cmd, "/etc/subuid"):
		return "pants:100000:65536\n", nil
	case strings.Contains(cmd, "sudo ") && strings.Contains(cmd, "pants"):
		return "", http.ErrNotSupported
	case strings.HasPrefix(cmd, "su - pants"):
		return "", http.ErrNotSupported
	case cmd == "XDG_RUNTIME_DIR=/run/user/1000 podman ps --all --format json" || cmd == "XDG_RUNTIME_DIR=/run/user/1000 podman ps --format json":
		return `[
			{"Id": "628e92ae175f", "Names": ["hungry_swirles"], "Image": "localhost/alma:bug5-test", "State": "running", "Status": "Up 44 hours"},
			{"Id": "97a2a7c3695f", "Names": ["eloquent_hermann"], "Image": "localhost/dx:c1-verify", "State": "running", "Status": "Up 44 hours"},
			{"Id": "54a98e3053c1", "Names": ["romantic_wright"], "Image": "localhost/alma:bug5-test", "State": "exited", "Status": "Exited (0) 44 hours ago"}
		]`, nil
	default:
		return `[]`, nil
	}
}

func TestPodmanProbeEndpoint_DirectUserPodmanFallback(t *testing.T) {
	mgr := podman.NewManager(&failingSSHWithLocalFallback{}, ssh.Config{Host: "127.0.0.1", Port: 22, User: "pants"})
	mux := newTestServerMux(t, nil, mgr, "", nil)

	req := httptest.NewRequest(http.MethodGet, "/api/podman/probe", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	var users []types.UnprivilegedPodmanUser
	if err := json.NewDecoder(rec.Body).Decode(&users); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(users) != 1 || users[0].User != "pants" || users[0].UID != 1000 {
		t.Fatalf("expected unprivileged user pants (UID 1000), got %+v", users)
	}
	// Must include full image & status from direct podman ps --all --format json (3 containers: 2 running + 1 exited)
	if len(users[0].Containers) != 3 {
		t.Fatalf("expected 3 containers from direct podman ps --all --format json fallback, got %d: %+v", len(users[0].Containers), users[0].Containers)
	}
	if users[0].Containers[0].Image != "localhost/alma:bug5-test" {
		t.Errorf("expected full container image from podman ps json, got %q", users[0].Containers[0].Image)
	}
}

// processRunning reports whether pid is a live, non-zombie process.
func processRunning(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return false
	}
	// A zombie still answers signal 0; treat it as dead when /proc is available.
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return true
	}
	fields := strings.Fields(string(stat))
	return len(fields) < 3 || fields[2] != "Z"
}

func TestLocalFallbackRunner_FastCommandSucceeds(t *testing.T) {
	runner := &sshWithLocalFallbackRunner{localTimeout: time.Second}
	out, err := runner.RunCommand(ssh.Config{Host: "127.0.0.1"}, "printf local-ok")
	if err != nil {
		t.Fatalf("fast local command should succeed, got %v", err)
	}
	if out != "local-ok" {
		t.Fatalf("expected output local-ok, got %q", out)
	}
}

func TestLocalFallbackRunner_DeadlineKillsProcessTree(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	budget := 250 * time.Millisecond
	runner := &sshWithLocalFallbackRunner{localTimeout: budget}

	start := time.Now()
	out, err := runner.RunCommand(ssh.Config{Host: "localhost"},
		fmt.Sprintf("sleep 10 & echo $! > %q; wait", pidFile))
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("expected deadline error, got success with output %q", out)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected error to wrap context.DeadlineExceeded, got %v", err)
	}
	if !strings.Contains(err.Error(), budget.String()) {
		t.Fatalf("expected error to name the %s budget, got %v", budget, err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("local fallback returned after %s; expected it to be killed near the %s budget", elapsed, budget)
	}

	raw, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatalf("child pid file missing: %v", readErr)
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if convErr != nil {
		t.Fatalf("invalid child pid %q: %v", raw, convErr)
	}

	deadline := time.Now().Add(2 * time.Second)
	for processRunning(pid) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("child process %d survived the deadline; only the sh parent was killed", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAPINotFoundCatchAll_ReturnsJSON(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)

	req := httptest.NewRequest(http.MethodGet, "/api/does/not/exist", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected status 404, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected json content type, got %q", ct)
	}

	var body map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("failed to decode json 404 body: %v", err)
	}
	if body["success"] != false {
		t.Fatalf("expected success=false, got %v", body["success"])
	}
	msg, _ := body["error"].(string)
	if !strings.Contains(msg, "/api/does/not/exist") {
		t.Fatalf("expected error to name the request path, got %q", msg)
	}
}

func TestAPINotFoundCatchAll_DoesNotShadowRealRoutes(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected /api/health to still return 200, got %d", rec.Code)
	}
}

func TestUnknownNonAPIPath_ServesSPAFallback(t *testing.T) {
	mux := newTestServerMux(t, nil, nil, "", nil)

	req := httptest.NewRequest(http.MethodGet, "/some/client/route", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	// 200 when a real frontend build is embedded, 503 when the binary was built
	// without one. Either way it must not be a JSON API 404.
	if rec.Code != http.StatusOK && rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 200 or 503 for SPA fallback, got %d", rec.Code)
	}
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatal("non-API path must not be answered by the API 404 handler")
	}
}

func TestGETNodesEndpoint_ReturnsPopulatedSpecsForAllNodes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	mux := newTestServerMux(t, nil, nil, dbPath, store)

	req := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var nodes []map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&nodes); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(nodes) == 0 {
		t.Fatalf("expected at least 1 node, got 0")
	}

	for _, n := range nodes {
		id, _ := n["id"].(string)
		shortName, _ := n["shortName"].(string)
		badge, _ := n["badge"].(string)

		if shortName == "" || badge == "" {
			t.Errorf("node %s missing shortName/badge: %+v", id, n)
		}

		specs, ok := n["specs"].(map[string]any)
		if !ok || specs == nil {
			t.Fatalf("node %s specs missing", id)
		}

		mb, _ := specs["motherboard"].(string)
		bios, _ := specs["bios"].(string)
		cpu, _ := specs["cpu"].(string)
		vcpus, _ := specs["vcpus"].(float64)
		ram, _ := specs["ramGiB"].(float64)

		if mb == "" || bios == "" || cpu == "" || vcpus <= 0 || ram <= 0 {
			t.Errorf("node %s invalid specs: %+v", id, specs)
		}
	}
}

func TestNewAPIsWiredInServerMux(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	// Production baseline seeding is disabled (SeedBaseline: false), so seed the
	// node exercised by the task-types execution subtest manually.
	nodeJSON := json.RawMessage(`{"id":"node-likes-it-cold","name":"likes-it-cold","shortName":"likes-it-cold","group":"tag:host","ip":"192.168.8.249","port":22,"sshUser":"core","tailscaleIp":"100.105.71.49","tailscaleHost":"likes-it-cold.leo-banjo.ts.net","status":"online","nodeType":"linux"}`)
	if _, err := store.SeedHostsIfEmpty([]hostcache.NodeRecord{
		{
			ID:            "node-likes-it-cold",
			Name:          "likes-it-cold",
			ShortName:     "likes-it-cold",
			Group:         "tag:host",
			IP:            "192.168.8.249",
			Port:          22,
			SSHUser:       "core",
			TailscaleIP:   "100.105.71.49",
			TailscaleHost: "likes-it-cold.leo-banjo.ts.net",
			Status:        "online",
			NodeJSON:      nodeJSON,
		},
	}); err != nil {
		t.Fatalf("seed host: %v", err)
	}
	// The seeded node is a tailnet host, so task execution and terminal exec
	// would otherwise resolve connection/tailscale and bring up a real tsnet
	// node. Pin the plugin to a recording offline dialer: the route is still
	// exercised, but nothing starts tsnet or dials the control plane.
	tsDialer := pinTailscaleDialer(t)
	mux := newTestServerMux(t, nil, nil, dbPath, store)

	// 1. Verify all 29 registered plugins via GET /api/plugins
	t.Run("PluginsEndpoint", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/plugins status=%d body=%s", rec.Code, rec.Body.String())
		}
		var summaries []plugin.PluginSummary
		if err := json.NewDecoder(rec.Body).Decode(&summaries); err != nil {
			t.Fatalf("decode /api/plugins: %v", err)
		}
		if len(summaries) < 29 {
			t.Fatalf("expected at least 29 registered plugins, got %d", len(summaries))
		}
	})

	// 2. Verify global & categorized settings endpoints
	t.Run("SettingsEndpoints", func(t *testing.T) {
		reqPages := httptest.NewRequest(http.MethodGet, "/api/settings/pages", nil)
		recPages := httptest.NewRecorder()
		mux.ServeHTTP(recPages, reqPages)
		if recPages.Code != http.StatusOK {
			t.Fatalf("GET /api/settings/pages status=%d body=%s", recPages.Code, recPages.Body.String())
		}
		var pages []plugin.GlobalSettingsPageView
		if err := json.NewDecoder(recPages.Body).Decode(&pages); err != nil {
			t.Fatalf("decode /api/settings/pages: %v", err)
		}
		if len(pages) == 0 {
			t.Fatal("expected registered settings pages on /api/settings/pages")
		}

		reqCat := httptest.NewRequest(http.MethodGet, "/api/settings/categories?scope=datacenter", nil)
		recCat := httptest.NewRecorder()
		mux.ServeHTTP(recCat, reqCat)
		if recCat.Code != http.StatusOK {
			t.Fatalf("GET /api/settings/categories status=%d body=%s", recCat.Code, recCat.Body.String())
		}
		var groups []settingsframework.CategoryGroup
		if err := json.NewDecoder(recCat.Body).Decode(&groups); err != nil {
			t.Fatalf("decode /api/settings/categories: %v", err)
		}
		if len(groups) == 0 {
			t.Fatal("expected settings category groups")
		}

		reqDC := httptest.NewRequest(http.MethodGet, "/api/settings/datacenter", nil)
		recDC := httptest.NewRecorder()
		mux.ServeHTTP(recDC, reqDC)
		if recDC.Code != http.StatusOK {
			t.Fatalf("GET /api/settings/datacenter status=%d body=%s", recDC.Code, recDC.Body.String())
		}
	})

	// 3. Verify context menu endpoints
	t.Run("ContextMenuEndpoints", func(t *testing.T) {
		reqMenu := httptest.NewRequest(http.MethodGet, "/api/context-menus?target=node&nodeId=node-likes-it-cold", nil)
		recMenu := httptest.NewRecorder()
		mux.ServeHTTP(recMenu, reqMenu)
		if recMenu.Code != http.StatusOK {
			t.Fatalf("GET /api/context-menus status=%d body=%s", recMenu.Code, recMenu.Body.String())
		}
		var menu contextmenu.RenderedMenu
		if err := json.NewDecoder(recMenu.Body).Decode(&menu); err != nil {
			t.Fatalf("decode /api/context-menus: %v", err)
		}
		if menu.Target != contextmenu.TargetNode {
			t.Errorf("expected target=node, got %q", menu.Target)
		}

		reqTargets := httptest.NewRequest(http.MethodGet, "/api/context-menus/targets", nil)
		recTargets := httptest.NewRecorder()
		mux.ServeHTTP(recTargets, reqTargets)
		if recTargets.Code != http.StatusOK {
			t.Fatalf("GET /api/context-menus/targets status=%d body=%s", recTargets.Code, recTargets.Body.String())
		}
	})

	// 4. Verify inventory node types endpoint
	t.Run("NodeTypesEndpoint", func(t *testing.T) {
		reqNT := httptest.NewRequest(http.MethodGet, "/api/node-types", nil)
		recNT := httptest.NewRecorder()
		mux.ServeHTTP(recNT, reqNT)
		if recNT.Code != http.StatusOK {
			t.Fatalf("GET /api/node-types status=%d body=%s", recNT.Code, recNT.Body.String())
		}
		var ntResp nodeapi.NodeTypesResponse
		if err := json.NewDecoder(recNT.Body).Decode(&ntResp); err != nil {
			t.Fatalf("decode /api/node-types: %v", err)
		}
		if ntResp.Count < 7 || len(ntResp.NodeTypes) < 7 {
			t.Fatalf("expected at least 7 built-in node types, got %d", ntResp.Count)
		}
	})

	// 5. Verify task types discovery & execution endpoints
	t.Run("TaskTypesEndpoints", func(t *testing.T) {
		reqTT := httptest.NewRequest(http.MethodGet, "/api/task-types", nil)
		recTT := httptest.NewRecorder()
		mux.ServeHTTP(recTT, reqTT)
		if recTT.Code != http.StatusOK {
			t.Fatalf("GET /api/task-types status=%d body=%s", recTT.Code, recTT.Body.String())
		}
		var specs []taskapi.TaskTypeSpec
		if err := json.NewDecoder(recTT.Body).Decode(&specs); err != nil {
			t.Fatalf("decode /api/task-types: %v", err)
		}
		if len(specs) < 7 {
			t.Fatalf("expected at least 7 built-in task types, got %d", len(specs))
		}

		execBody, _ := json.Marshal(map[string]any{
			"id":     "test-main-task-1",
			"type":   "service_control",
			"nodeId": "node-likes-it-cold",
			"options": map[string]any{
				"service": "sshd.service",
				"state":   "restarted",
			},
		})
		reqExec := httptest.NewRequest(http.MethodPost, "/api/task-types/execute", bytes.NewReader(execBody))
		recExec := httptest.NewRecorder()
		mux.ServeHTTP(recExec, reqExec)
		if recExec.Code != http.StatusOK {
			t.Fatalf("POST /api/task-types/execute status=%d body=%s", recExec.Code, recExec.Body.String())
		}
		var result taskapi.TaskResult
		if err := json.NewDecoder(recExec.Body).Decode(&result); err != nil {
			t.Fatalf("decode TaskResult: %v", err)
		}
		if !result.Success || result.Compiled == nil {
			t.Fatalf("expected compiled TaskResult, got %+v", result)
		}
	})

	// 6. Verify /api/terminal/exec is mounted and that terminal execution still
	// works when the daemon runs without a persistent store.
	t.Run("TerminalExecEndpoint", func(t *testing.T) {
		// The mux above is seeded with a single remote host, so this only asserts
		// the route is wired on both path forms (trailing slash included).
		for _, endpoint := range []string{"/api/terminal/exec", "/api/terminal/exec/"} {
			reqTerm := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader([]byte(`{"command":"true","host":"node-likes-it-cold"}`)))
			recTerm := httptest.NewRecorder()
			mux.ServeHTTP(recTerm, reqTerm)
			if recTerm.Code != http.StatusOK {
				t.Fatalf("POST %s status=%d body=%s", endpoint, recTerm.Code, recTerm.Body.String())
			}
			var termResp map[string]any
			if err := json.NewDecoder(recTerm.Body).Decode(&termResp); err != nil {
				t.Fatalf("decode %s: %v", endpoint, err)
			}
			if _, ok := termResp["nodeId"]; !ok {
				t.Fatalf("%s did not reach the terminal handler: %+v", endpoint, termResp)
			}
		}

		// Storeless mux: no store and no resolver, so the baseline inventory is
		// consulted and the local node executes the command for real.
		execBody, _ := json.Marshal(map[string]any{
			"command": "printf 'mux-terminal-verified'",
			"host":    "node-dev-pc",
			"nodeId":  "node-dev-pc",
		})
		storelessMux := newTestServerMux(t, nil, nil, "", nil)
		reqStoreless := httptest.NewRequest(http.MethodPost, "/api/terminal/exec", bytes.NewReader(execBody))
		recStoreless := httptest.NewRecorder()
		storelessMux.ServeHTTP(recStoreless, reqStoreless)
		if recStoreless.Code != http.StatusOK {
			t.Fatalf("storeless POST /api/terminal/exec status=%d body=%s", recStoreless.Code, recStoreless.Body.String())
		}
		var storelessResp map[string]any
		if err := json.NewDecoder(recStoreless.Body).Decode(&storelessResp); err != nil {
			t.Fatalf("decode storeless /api/terminal/exec: %v", err)
		}
		if storelessResp["success"] != true || storelessResp["output"] != "mux-terminal-verified" {
			t.Fatalf("expected storeless terminal output 'mux-terminal-verified', got %+v", storelessResp)
		}
	})

	// Prove the tailnet route went through the injected dialer rather than a
	// real tsnet node: at least one dial must be recorded, and every recorded
	// target must be the seeded node's tailnet address.
	addrs := tsDialer.Addresses()
	if len(addrs) == 0 {
		t.Fatal("tailnet node was never dialed through the injected dialer; tsnet may still be starting")
	}
	for _, addr := range addrs {
		if addr != "100.105.71.49:22" {
			t.Errorf("unexpected dial target %q, want %q", addr, "100.105.71.49:22")
		}
	}
}

// TestAuditReadRouteRegisteredWhenStoreFails proves the audit read route is
// registered even when its store cannot open: the documented answer is 503,
// not the JSON 404 of an unregistered path. A healthy store serves 200 with an
// empty array.
func TestAuditReadRouteRegisteredWhenStoreFails(t *testing.T) {
	original := openAuditStore
	t.Cleanup(func() { openAuditStore = original })

	t.Run("StoreOpenFailure", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
		store, err := hostcache.Open(dbPath)
		if err != nil {
			t.Fatalf("open host cache: %v", err)
		}
		openAuditStore = func(string) (*auditapi.Store, error) {
			return nil, errors.New("audit store unavailable in test")
		}
		mux := newTestServerMux(t, nil, nil, dbPath, store)

		req := httptest.NewRequest(http.MethodGet, "/api/audit", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET /api/audit status=%d body=%s, want 503", rec.Code, rec.Body.String())
		}
		var body struct {
			Success bool   `json:"success"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode /api/audit: %v", err)
		}
		if body.Success || body.Error != "audit store unavailable" {
			t.Fatalf("GET /api/audit body=%s, want success=false and the unavailable error", rec.Body.String())
		}

		// A non-GET on the same path answers 405: proof the route exists at
		// all, where an unregistered path would hit the JSON 404 catch-all.
		reqPost := httptest.NewRequest(http.MethodPost, "/api/audit", nil)
		recPost := httptest.NewRecorder()
		mux.ServeHTTP(recPost, reqPost)
		if recPost.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST /api/audit status=%d body=%s, want 405", recPost.Code, recPost.Body.String())
		}
	})

	t.Run("HealthyStore", func(t *testing.T) {
		openAuditStore = original
		dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
		store, err := hostcache.Open(dbPath)
		if err != nil {
			t.Fatalf("open host cache: %v", err)
		}
		mux := newTestServerMux(t, nil, nil, dbPath, store)

		req := httptest.NewRequest(http.MethodGet, "/api/audit", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/audit status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		var body struct {
			Entries []json.RawMessage `json:"entries"`
			Count   int               `json:"count"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode /api/audit: %v", err)
		}
		if body.Entries == nil || len(body.Entries) != 0 || body.Count != 0 {
			t.Fatalf("GET /api/audit body=%s, want entries=[] and count=0", rec.Body.String())
		}
	})
}

// TestIncidentAndNotificationRoutesRegistered proves /api/incidents and
// /api/notifications are mounted on the main server mux, answer 200 on GET
// (including when optional stores like audit fail to open without typed-nil
// panics) and reject non-GET methods with 405.
func TestIncidentAndNotificationRoutesRegistered(t *testing.T) {
	original := openAuditStore
	t.Cleanup(func() { openAuditStore = original })

	for _, tc := range []struct {
		name      string
		failAudit bool
	}{
		{name: "HealthyStores", failAudit: false},
		{name: "AuditStoreUnavailable", failAudit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
			store, err := hostcache.Open(dbPath)
			if err != nil {
				t.Fatalf("open host cache: %v", err)
			}
			if tc.failAudit {
				openAuditStore = func(string) (*auditapi.Store, error) {
					return nil, errors.New("audit unavailable")
				}
			} else {
				openAuditStore = original
			}
			mux := newTestServerMux(t, nil, nil, dbPath, store)

			for _, path := range []string{"/api/incidents", "/api/notifications"} {
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				if rec.Code != http.StatusOK {
					t.Fatalf("GET %s status=%d body=%s, want 200", path, rec.Code, rec.Body.String())
				}
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("decode GET %s: %v", path, err)
				}
				if body["success"] != true {
					t.Fatalf("GET %s body=%s, want success=true", path, rec.Body.String())
				}

				recPost := httptest.NewRecorder()
				mux.ServeHTTP(recPost, httptest.NewRequest(http.MethodPost, path, nil))
				if recPost.Code != http.StatusMethodNotAllowed {
					t.Fatalf("POST %s status=%d body=%s, want 405", path, recPost.Code, recPost.Body.String())
				}
			}

			recByID := httptest.NewRecorder()
			mux.ServeHTTP(recByID, httptest.NewRequest(http.MethodGet, "/api/incidents/nonexistent", nil))
			if recByID.Code != http.StatusNotFound {
				t.Fatalf("GET /api/incidents/nonexistent status=%d body=%s, want 404", recByID.Code, recByID.Body.String())
			}
		})
	}
}

// shutdownTestListener is a net.Listener whose Accept blocks until Close, so a
// test can drive serveAndShutdownListener without binding a real port.
type shutdownTestListener struct {
	accepted  chan struct{}
	closed    chan struct{}
	acceptOne sync.Once
	closeOnce sync.Once
}

func newShutdownTestListener() *shutdownTestListener {
	return &shutdownTestListener{accepted: make(chan struct{}), closed: make(chan struct{})}
}

func (l *shutdownTestListener) Accept() (net.Conn, error) {
	l.acceptOne.Do(func() { close(l.accepted) })
	<-l.closed
	return nil, net.ErrClosed
}

func (l *shutdownTestListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *shutdownTestListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}
}

// TestServeAndShutdown_StopsDaemonServices proves the shutdown path actually
// runs the daemonServices cleanup: if stopBackground or closeStore is dropped,
// every fake stays at zero calls.
func TestServeAndShutdown_StopsDaemonServices(t *testing.T) {
	ln := newShutdownTestListener()
	srv := &http.Server{}
	cron := &fakeServiceStopper{}
	cacheMgr := &fakeServiceStopper{}
	updater := &fakeServiceStopper{}
	sshPool := &fakeServiceCloser{}
	hostStore := &fakeServiceCloser{}
	collectionStops := 0
	services := &daemonServices{
		cron:        cron,
		cache:       cacheMgr,
		sshPool:     sshPool,
		updater:     updater,
		hostStore:   hostStore,
		collections: func() { collectionStops++ },
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveAndShutdownListener(ctx, srv, ln, nil, services) }()

	select {
	case <-ln.accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("http server never started accepting")
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveAndShutdownListener returned %v, want nil after cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveAndShutdownListener did not return after cancellation")
	}

	for name, calls := range map[string]int32{
		"cron":    cron.calls.Load(),
		"cache":   cacheMgr.calls.Load(),
		"ssh":     sshPool.calls.Load(),
		"updater": updater.calls.Load(),
		"store":   hostStore.calls.Load(),
	} {
		if calls != 1 {
			t.Errorf("%s stopped %d times during shutdown, want exactly 1", name, calls)
		}
	}
	if collectionStops != 1 {
		t.Errorf("collections cancelled %d times during shutdown, want exactly 1", collectionStops)
	}
}

type mockBackupStore struct {
	calls atomic.Int32
	err   error
}

func (m *mockBackupStore) Backup() error {
	m.calls.Add(1)
	return m.err
}

func TestHostDataUpdater_BackupCallsAndErrorLogging(t *testing.T) {
	// Capture log output to verify backup errors are logged
	var logBuf bytes.Buffer
	origOutput := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOutput)

	store := &mockBackupStore{err: errors.New("simulated backup failure")}
	updater := NewHostDataUpdater(10 * time.Millisecond)
	updater.SetStore(store)
	updater.Start()

	// Wait for ticker or start to invoke Backup()
	deadline := time.Now().Add(2 * time.Second)
	for store.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	updater.Stop()

	if store.calls.Load() == 0 {
		t.Fatal("expected Backup to be called by HostDataUpdater")
	}

	if !strings.Contains(logBuf.String(), "host updater: backup error: simulated backup failure") {
		t.Errorf("expected backup error to be logged, got log output: %q", logBuf.String())
	}
}

// waitFor polls cond on a short tick until it reports true and fails with msg
// once timeout expires. It is the bounded-wait primitive for asynchronous hub
// state in this package, mirroring the helper in pkg/websocket's tests so no
// assertion depends on a fixed sleep to observe a post-condition.
func waitFor(t *testing.T, timeout time.Duration, cond func() bool, msg func() string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if cond() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatal(msg())
		}
		<-ticker.C
	}
}

// assertStableFor checks the state every tick for the whole window and fails on
// the first problem check reports.
func assertStableFor(t *testing.T, window time.Duration, check func() string) {
	t.Helper()
	deadline := time.Now().Add(window)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		if problem := check(); problem != "" {
			t.Fatal(problem)
		}
		<-ticker.C
	}
}

// waitForActiveConnections waits (bounded) for the connection gauge to reach
// want and fails if it ever goes negative. Hub.Close intentionally does not wait
// for per-client goroutines, so the final release of an accepted client can
// land just after Close returns; it then verifies the gauge stays at want while
// any late release settles.
func waitForActiveConnections(t *testing.T, hub *websocket.Hub, want int64) {
	t.Helper()
	active := func() int64 { return hub.GetMetrics()["active_connections"].(int64) }
	waitFor(t, 3*time.Second, func() bool {
		got := active()
		if got < 0 {
			t.Fatalf("active_connections = %d, must never be negative", got)
		}
		return got == want
	}, func() string {
		return fmt.Sprintf("active_connections = %d, want %d", active(), want)
	})
	assertStableFor(t, 100*time.Millisecond, func() string {
		if got := active(); got != want {
			return fmt.Sprintf("active_connections = %d after settling, want %d (must never be negative)", got, want)
		}
		return ""
	})
}

// TestServeAndShutdown_ClosesHubAndWebsocketClients exercises the real
// shutdown path: a loopback HTTP server upgrades a client through hub.ServeWS,
// then the shutdown context is cancelled. hub.Close must tear the websocket
// down (Shutdown alone does not track hijacked connections) and a second close
// must stay a no-op.
func TestServeAndShutdown_ClosesHubAndWebsocketClients(t *testing.T) {
	hub := websocket.NewHub()
	go hub.Run()

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", hub.ServeWS)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	srv := &http.Server{Handler: mux}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	helperErr := make(chan error, 1)
	go func() { helperErr <- serveAndShutdownListener(ctx, srv, ln, hub, nil) }()

	dialer := gws.Dialer{HandshakeTimeout: 3 * time.Second}
	wsURL := "ws://" + ln.Addr().String() + "/ws"
	conn, resp, err := dialer.Dial(wsURL, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer conn.Close()

	// The upgrade happened; make sure the hub accounted for the client before
	// pulling it out from under the server.
	waitForActiveConnections(t, hub, 1)

	cancel()

	select {
	case err := <-helperErr:
		if err != nil {
			t.Fatalf("serveAndShutdown returned %v, want nil on signal-driven stop", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveAndShutdown did not return within 5s of cancellation")
	}

	// The client must be closed by hub.Close, not merely left idle. Drain any
	// queued init frames: a read that ends in a timeout means the connection
	// is still open.
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var readErr error
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			readErr = err
			break
		}
	}
	if ne, ok := readErr.(net.Error); ok && ne.Timeout() {
		t.Fatalf("client connection was not closed by shutdown (read timed out): %v", readErr)
	}

	// The gauge is released by the client teardown, which can land just after
	// Hub.Close returns (it intentionally does not wait for per-client
	// goroutines), so wait for it bounded instead of sampling once.
	waitForActiveConnections(t, hub, 0)

	// Once closed, ServeWS rejects further upgrades.
	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ServeWS after shutdown = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}

	// A second close is idempotent: no panic, no deadlock.
	closed := make(chan struct{})
	go func() {
		hub.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("second hub.Close deadlocked")
	}
}

type fakeServiceStopper struct {
	name  string
	order *[]string
	calls atomic.Int32
}

func (f *fakeServiceStopper) Stop() {
	f.calls.Add(1)
	if f.order != nil {
		*f.order = append(*f.order, f.name)
	}
}

type fakeServiceCloser struct {
	name  string
	order *[]string
	err   error
	calls atomic.Int32
}

func (f *fakeServiceCloser) Close() error {
	f.calls.Add(1)
	if f.order != nil {
		*f.order = append(*f.order, f.name)
	}
	return f.err
}

// TestDaemonServicesStop_StopsEveryServiceInOrder proves the cleanup helper
// stops all six long-lived services exactly once, with the host cache last.
func TestDaemonServicesStop_StopsEveryServiceInOrder(t *testing.T) {
	var order []string
	cron := &fakeServiceStopper{name: "cron", order: &order}
	cacheMgr := &fakeServiceStopper{name: "cache", order: &order}
	updater := &fakeServiceStopper{name: "updater", order: &order}
	sshPool := &fakeServiceCloser{name: "ssh", order: &order}
	hostStore := &fakeServiceCloser{name: "store", order: &order}
	collectionStops := 0
	services := &daemonServices{
		cron:      cron,
		cache:     cacheMgr,
		sshPool:   sshPool,
		updater:   updater,
		hostStore: hostStore,
		collections: func() {
			collectionStops++
			order = append(order, "collections")
		},
	}

	services.Stop(context.Background())

	if got, want := strings.Join(order, ","), "cron,cache,ssh,collections,updater,store"; got != want {
		t.Fatalf("cleanup order = %q, want %q", got, want)
	}
	for name, calls := range map[string]int32{
		"cron":    cron.calls.Load(),
		"cache":   cacheMgr.calls.Load(),
		"ssh":     sshPool.calls.Load(),
		"updater": updater.calls.Load(),
		"store":   hostStore.calls.Load(),
	} {
		if calls != 1 {
			t.Errorf("%s stopped %d times, want exactly 1", name, calls)
		}
	}
	if collectionStops != 1 {
		t.Errorf("collections cancelled %d times, want exactly 1", collectionStops)
	}
}

// TestDaemonServicesStop_StopsShortWhenContextAlreadyDone proves cleanup does
// nothing once its budget is gone instead of starting new stop calls.
func TestDaemonServicesStop_StopsShortWhenContextAlreadyDone(t *testing.T) {
	cron := &fakeServiceStopper{}
	cacheMgr := &fakeServiceStopper{}
	updater := &fakeServiceStopper{}
	sshPool := &fakeServiceCloser{}
	hostStore := &fakeServiceCloser{}
	collectionStops := 0
	services := &daemonServices{
		cron:        cron,
		cache:       cacheMgr,
		sshPool:     sshPool,
		updater:     updater,
		hostStore:   hostStore,
		collections: func() { collectionStops++ },
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	services.Stop(ctx)

	if got := cron.calls.Load() + cacheMgr.calls.Load() + sshPool.calls.Load() + updater.calls.Load() + hostStore.calls.Load(); got != 0 {
		t.Fatalf("cleanup called %d stop/close functions with a done context, want 0", got)
	}
	if collectionStops != 0 {
		t.Fatalf("collections cancelled %d times with a done context, want 0", collectionStops)
	}
}

type blockingStopper struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingStopper) Stop() {
	close(b.started)
	<-b.release
}

// TestDaemonServicesStop_DoesNotBlockOnWedgedService proves one stuck service
// cannot hold shutdown past the context deadline or run later steps.
func TestDaemonServicesStop_DoesNotBlockOnWedgedService(t *testing.T) {
	wedged := &blockingStopper{started: make(chan struct{}), release: make(chan struct{})}
	later := &fakeServiceStopper{}
	services := &daemonServices{cron: wedged, cache: later}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	services.Stop(ctx)
	elapsed := time.Since(start)

	select {
	case <-wedged.started:
	case <-time.After(time.Second):
		close(wedged.release)
		t.Fatal("cron stop never started")
	}
	close(wedged.release)

	if elapsed > 2*time.Second {
		t.Fatalf("Stop took %s with a wedged service, want it bounded by the context", elapsed)
	}
	if got := later.calls.Load(); got != 0 {
		t.Fatalf("cache stop ran %d times after a wedged step, want 0", got)
	}
}

// TestRunCollectionUpdater_ReturnsOnContextCancel proves the 6h collections
// loop exits when the shutdown context is cancelled instead of waiting for the
// next tick forever.
func TestRunCollectionUpdater_ReturnsOnContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var calls atomic.Int32
	firstRun := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		runCollectionUpdater(ctx, time.Hour, func(context.Context) {
			calls.Add(1)
			select {
			case firstRun <- struct{}{}:
			default:
			}
		})
		close(done)
	}()

	select {
	case <-firstRun:
	case <-time.After(2 * time.Second):
		t.Fatal("collection updater never ran")
	}

	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("collection updater did not return after context cancel")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected exactly one update pass before cancel, got %d", got)
	}
}

// TestNewHTTPServer_SetsTimeoutHardening proves the daemon server constructor
// bounds header reads and idle connections while leaving WriteTimeout unset so
// hijacked websocket connections are never cut off by the server.
func TestNewHTTPServer_SetsTimeoutHardening(t *testing.T) {
	handler := http.NewServeMux()
	srv := newHTTPServer(":9191", handler)

	if srv.Addr != ":9191" {
		t.Fatalf("Addr = %q, want :9191", srv.Addr)
	}
	if srv.Handler != handler {
		t.Fatalf("Handler was not the given handler")
	}
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %v, want 120s", srv.IdleTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Errorf("WriteTimeout = %v, want 0 (unset) to preserve hijacked websockets", srv.WriteTimeout)
	}
	if srv.ReadTimeout != 0 {
		t.Errorf("ReadTimeout = %v, want 0 (unset) to avoid breaking legitimate requests", srv.ReadTimeout)
	}
}

// TestWithSecurityHeaders_SetsBaselineHeaders proves every response carries the
// three baseline security headers and that inner handler headers are preserved.
func TestWithSecurityHeaders_SetsBaselineHeaders(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Custom", "kept")
		w.WriteHeader(http.StatusCreated)
	})

	rec := httptest.NewRecorder()
	withSecurityHeaders(inner).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "SAMEORIGIN",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
		"Content-Type":           "application/json",
		"X-Custom":               "kept",
	}
	for header, value := range want {
		if got := rec.Header().Get(header); got != value {
			t.Errorf("%s = %q, want %q", header, got, value)
		}
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != "" {
		t.Errorf("Content-Security-Policy = %q, want unset in this change", got)
	}
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("Strict-Transport-Security = %q, want unset in this change", got)
	}
}

// TestDaemonServicesCloseStore_ClosesAuditStore proves closeStore releases the
// audit SQLite handle: after closeStore, an operation that needs the database
// fails deterministically instead of silently succeeding on a leaked handle.
func TestDaemonServicesCloseStore_ClosesAuditStore(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := auditapi.OpenAuditStore(dbPath)
	if err != nil {
		t.Fatalf("open audit store: %v", err)
	}

	entry := auditapi.Entry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Actor:     "test",
		Role:      "admin",
		Method:    http.MethodPost,
		Path:      "/api/test",
		Status:    http.StatusOK,
	}
	if err := store.Record(entry); err != nil {
		t.Fatalf("record before closeStore: %v", err)
	}

	services := &daemonServices{auditStore: store}
	services.closeStore(context.Background())

	if err := store.Record(entry); err == nil {
		t.Fatal("audit store still accepts writes after closeStore; the store was not closed")
	}
	if _, err := store.List(auditapi.Query{}); err == nil {
		t.Fatal("audit store still serves reads after closeStore; the store was not closed")
	}
}

func TestParseSectionRefreshEnv(t *testing.T) {
	tests := []struct {
		name         string
		intervalRaw  string
		disableRaw   string
		wantInterval time.Duration
		wantDisabled []string
		wantErr      string
	}{
		{name: "empty uses the default", wantInterval: plugin.SectionRefreshInterval},
		{name: "valid interval", intervalRaw: "10m", wantInterval: 10 * time.Minute},
		{name: "zero disables", intervalRaw: "0", wantInterval: 0},
		{name: "invalid duration", intervalRaw: "bogus", wantErr: "ATC_SECTION_REFRESH_INTERVAL"},
		{name: "negative duration", intervalRaw: "-5s", wantErr: "30s"},
		{name: "below the floor", intervalRaw: "5s", wantErr: "30s"},
		{name: "sections", disableRaw: "ups,service", wantInterval: plugin.SectionRefreshInterval, wantDisabled: []string{"ups", "service"}},
		{name: "section whitespace and empties", disableRaw: " ups , ", wantInterval: plugin.SectionRefreshInterval, wantDisabled: []string{"ups"}},
		// Do not pin the full known-section list here: it is derived from
		// pluginSectionWriters and grows with every new section writer. The
		// list itself is guarded in TestKnownSectionNamesTracksSectionWriters.
		{name: "unknown section", disableRaw: "bogus", wantErr: `unknown section "bogus": known sections are `},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			interval, disabled, err := parseSectionRefreshEnv(tt.intervalRaw, tt.disableRaw)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parseSectionRefreshEnv(%q, %q) error = %v, want one containing %q", tt.intervalRaw, tt.disableRaw, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseSectionRefreshEnv(%q, %q): %v", tt.intervalRaw, tt.disableRaw, err)
			}
			if interval != tt.wantInterval {
				t.Fatalf("interval = %v, want %v", interval, tt.wantInterval)
			}
			if len(disabled) != len(tt.wantDisabled) {
				t.Fatalf("disabled = %v, want %v", disabled, tt.wantDisabled)
			}
			for i := range disabled {
				if disabled[i] != tt.wantDisabled[i] {
					t.Fatalf("disabled = %v, want %v", disabled, tt.wantDisabled)
				}
			}
		})
	}
}
