package proxmox_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"air-traffic-control/backend/plugins/vm/proxmox"
)

// newTokenClient serves h over httptest with token credentials configured so
// every request is authenticated without a login round-trip.
func newTokenClient(t *testing.T, h http.Handler) *proxmox.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return proxmox.NewClient(proxmox.Config{
		Host:        srv.URL,
		User:        "root@pam",
		TokenID:     "atc",
		TokenSecret: "test-secret",
	})
}

func writeEnvelopeData(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func TestClient_TypedReadEndpoints(t *testing.T) {
	seen := map[string]string{}
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.URL.Path] = r.Method
		switch r.URL.Path {
		case "/api2/json/nodes/pve/status":
			writeEnvelopeData(w, map[string]any{"uptime": 1234, "pveversion": "pve-manager/8.2.4"})
		case "/api2/json/nodes/pve/qemu/100/config":
			writeEnvelopeData(w, map[string]any{"memory": 2048, "cores": 2})
		case "/api2/json/nodes/pve/lxc/200/status/current":
			writeEnvelopeData(w, map[string]any{"status": "running"})
		case "/api2/json/nodes/pve/storage":
			writeEnvelopeData(w, []map[string]any{{"storage": "local"}, {"storage": "local-lvm"}})
		default:
			http.NotFound(w, r)
		}
	}))

	ctx := context.Background()

	status, err := c.NodeStatus(ctx, "pve")
	if err != nil {
		t.Fatalf("NodeStatus: %v", err)
	}
	if status["uptime"] != float64(1234) {
		t.Errorf("NodeStatus payload = %+v", status)
	}

	cfg, err := c.GuestConfig(ctx, "qemu", "pve", 100)
	if err != nil {
		t.Fatalf("GuestConfig: %v", err)
	}
	if cfg["memory"] != float64(2048) {
		t.Errorf("GuestConfig payload = %+v", cfg)
	}

	guestStatus, err := c.GuestStatus(ctx, "lxc", "pve", 200)
	if err != nil {
		t.Fatalf("GuestStatus: %v", err)
	}
	if guestStatus["status"] != "running" {
		t.Errorf("GuestStatus payload = %+v", guestStatus)
	}

	storage, err := c.StorageInfo(ctx, "pve")
	if err != nil {
		t.Fatalf("StorageInfo: %v", err)
	}
	if len(storage) != 2 || storage[1]["storage"] != "local-lvm" {
		t.Errorf("StorageInfo payload = %+v", storage)
	}

	for path, method := range seen {
		if method != http.MethodGet {
			t.Errorf("%s used %s, want GET", path, method)
		}
	}
}

func TestClient_LifecycleActionPostsForm(t *testing.T) {
	var bodies []string
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		writeEnvelopeData(w, "UPID:pve:0001:start:100:root@pam:")
	}))

	ctx := context.Background()
	if _, err := c.LifecycleAction(ctx, "qemu", "pve", 100, "start", nil); err != nil {
		t.Fatalf("LifecycleAction(nil params): %v", err)
	}
	params := map[string][]string{"skiplock": {"1"}}
	if _, err := c.LifecycleAction(ctx, "qemu", "pve", 100, "start", params); err != nil {
		t.Fatalf("LifecycleAction(params): %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(bodies))
	}
	if bodies[0] != "" {
		t.Errorf("nil params should send an empty body, got %q", bodies[0])
	}
	if bodies[1] != "skiplock=1" {
		t.Errorf("params should be form encoded, got %q", bodies[1])
	}
}

func TestClient_CreateUpdateDeleteGuest(t *testing.T) {
	var createBody, updateBody string
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api2/json/nodes/pve/qemu":
			raw, _ := io.ReadAll(r.Body)
			createBody = string(raw)
			writeEnvelopeData(w, "UPID:pve:create")
		case r.Method == http.MethodPut && r.URL.Path == "/api2/json/nodes/pve/lxc/200/config":
			raw, _ := io.ReadAll(r.Body)
			updateBody = string(raw)
			writeEnvelopeData(w, "apply pending")
		case r.Method == http.MethodDelete && r.URL.Path == "/api2/json/nodes/pve/lxc/200":
			writeEnvelopeData(w, "UPID:pve:delete")
		default:
			http.NotFound(w, r)
		}
	}))

	ctx := context.Background()
	upid, err := c.CreateGuest(ctx, "qemu", "pve", map[string][]string{"memory": {"2048"}})
	if err != nil {
		t.Fatalf("CreateGuest: %v", err)
	}
	if upid != "UPID:pve:create" {
		t.Errorf("CreateGuest upid = %q", upid)
	}
	if createBody != "memory=2048" {
		t.Errorf("CreateGuest body = %q", createBody)
	}

	raw, err := c.UpdateGuestConfig(ctx, "lxc", "pve", 200, map[string][]string{"memory": {"4096"}})
	if err != nil {
		t.Fatalf("UpdateGuestConfig: %v", err)
	}
	if string(raw) != `"apply pending"` {
		t.Errorf("UpdateGuestConfig data = %s", raw)
	}
	if updateBody != "memory=4096" {
		t.Errorf("UpdateGuestConfig body = %q", updateBody)
	}

	delUpid, err := c.DeleteGuest(ctx, "lxc", "pve", 200)
	if err != nil {
		t.Fatalf("DeleteGuest: %v", err)
	}
	if delUpid != "UPID:pve:delete" {
		t.Errorf("DeleteGuest upid = %q", delUpid)
	}
}

func TestClient_EndpointErrorBranches(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/storage") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("storage exploded"))
			return
		}
		http.Error(w, "nope", http.StatusBadGateway)
	}))

	ctx := context.Background()
	if _, err := c.NodeStatus(ctx, "pve"); err == nil || !strings.Contains(err.Error(), "502") {
		t.Errorf("NodeStatus should surface the API error, got %v", err)
	}
	if _, err := c.GuestConfig(ctx, "qemu", "pve", 100); err == nil {
		t.Error("GuestConfig should fail on API error")
	}
	if _, err := c.GuestStatus(ctx, "qemu", "pve", 100); err == nil {
		t.Error("GuestStatus should fail on API error")
	}
	if _, err := c.StorageInfo(ctx, "pve"); err == nil || !strings.Contains(err.Error(), "storage exploded") {
		t.Errorf("StorageInfo should surface the body, got %v", err)
	}
	if _, err := c.CreateGuest(ctx, "qemu", "pve", nil); err == nil {
		t.Error("CreateGuest should fail on API error")
	}
	if _, err := c.UpdateGuestConfig(ctx, "qemu", "pve", 100, nil); err == nil {
		t.Error("UpdateGuestConfig should fail on API error")
	}
	if _, err := c.DeleteGuest(ctx, "qemu", "pve", 100); err == nil {
		t.Error("DeleteGuest should fail on API error")
	}
	if _, err := c.LifecycleAction(ctx, "qemu", "pve", 100, "start", nil); err == nil {
		t.Error("LifecycleAction should fail on API error")
	}
}

func TestClient_ResourcesEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("null data yields no resources", func(t *testing.T) {
		c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("type") != "vm" {
				t.Errorf("expected type=vm filter, got %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"data":null}`))
		}))
		got, err := c.Resources(ctx, "vm")
		if err != nil {
			t.Fatalf("Resources: %v", err)
		}
		if got != nil {
			t.Errorf("expected nil resources for null data, got %+v", got)
		}
	})

	t.Run("no type filter sends no query", func(t *testing.T) {
		c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "" {
				t.Errorf("expected no query for an all-type listing, got %q", r.URL.RawQuery)
			}
			writeEnvelopeData(w, []map[string]any{{"id": "node/pve", "type": "node"}})
		}))
		got, err := c.Resources(ctx, "")
		if err != nil {
			t.Fatalf("Resources: %v", err)
		}
		if len(got) != 1 || got[0].Type != "node" {
			t.Errorf("unexpected resources: %+v", got)
		}
	})

	t.Run("malformed rows surface a decode error", func(t *testing.T) {
		c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"data":[{"vmid":"not-a-number"}]}`))
		}))
		if _, err := c.Resources(ctx, "vm"); err == nil || !strings.Contains(err.Error(), "/cluster/resources") {
			t.Errorf("expected a /cluster/resources decode error, got %v", err)
		}
	})
}

func TestClient_ConsoleProxyErrors(t *testing.T) {
	mode := "error"
	var spiceQuery string
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "spiceproxy") {
			spiceQuery = r.URL.RawQuery
		}
		switch mode {
		case "error":
			http.Error(w, "console unavailable", http.StatusConflict)
		case "badjson":
			_, _ = w.Write([]byte(`{"data":"not-a-map"}`))
		}
	}))

	ctx := context.Background()
	if _, err := c.VNCProxy(ctx, "pve", 100); err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("VNCProxy should surface the API error, got %v", err)
	}
	if _, err := c.SPICEProxy(ctx, "pve", 100, "proxy.example"); err == nil {
		t.Error("SPICEProxy should surface the API error")
	}
	if !strings.Contains(spiceQuery, "proxy=proxy.example") {
		t.Errorf("SPICEProxy should forward proxyHost, query = %q", spiceQuery)
	}

	mode = "badjson"
	if _, err := c.VNCProxy(ctx, "pve", 100); err == nil {
		t.Error("VNCProxy should fail on a non-object payload")
	}
	if _, err := c.SPICEProxy(ctx, "pve", 100, ""); err == nil {
		t.Error("SPICEProxy should fail on a non-object payload")
	}
}

func TestClient_TransportAndDecodeErrors(t *testing.T) {
	ctx := context.Background()

	// A request URL that net/http refuses to parse exercises the early error
	// returns in do() and login().
	bad := proxmox.NewClient(proxmox.Config{
		Host: "http://bad host\x7f", Port: 8006, Password: "pw", TokenID: "atc", TokenSecret: "s",
	})
	if _, err := bad.Version(ctx); err == nil {
		t.Error("expected a request construction error for an invalid host")
	}

	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	unreachable := proxmox.NewClient(proxmox.Config{Host: closedURL, TokenID: "atc", TokenSecret: "s"})
	if _, err := unreachable.Version(ctx); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Errorf("expected an unreachable transport error, got %v", err)
	}

	malformed := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{not json"))
	}))
	if _, err := malformed.Version(ctx); err == nil || !strings.Contains(err.Error(), "invalid JSON response") {
		t.Errorf("expected an invalid JSON error, got %v", err)
	}

	emptyBody := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	if _, err := emptyBody.Nodes(ctx); err == nil {
		t.Error("expected an error for an empty response body")
	}
}

func TestClient_LoginEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("api error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("bad credentials"))
		}))
		defer srv.Close()
		c := proxmox.NewClient(proxmox.Config{Host: srv.URL, Password: "wrong"})
		_, err := c.Version(ctx)
		if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "bad credentials") {
			t.Errorf("expected the login API error, got %v", err)
		}
	})

	t.Run("invalid envelope", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("not json"))
		}))
		defer srv.Close()
		c := proxmox.NewClient(proxmox.Config{Host: srv.URL, Password: "pw"})
		if _, err := c.Version(ctx); err == nil || !strings.Contains(err.Error(), "invalid response") {
			t.Errorf("expected an invalid response error, got %v", err)
		}
	})

	t.Run("invalid ticket payload", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeEnvelopeData(w, "not-an-object")
		}))
		defer srv.Close()
		c := proxmox.NewClient(proxmox.Config{Host: srv.URL, Password: "pw"})
		if _, err := c.Version(ctx); err == nil || !strings.Contains(err.Error(), "invalid ticket payload") {
			t.Errorf("expected an invalid ticket payload error, got %v", err)
		}
	})

	t.Run("empty ticket", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeEnvelopeData(w, map[string]any{"ticket": "", "CSRFPreventionToken": "x"})
		}))
		defer srv.Close()
		c := proxmox.NewClient(proxmox.Config{Host: srv.URL, Password: "pw"})
		if _, err := c.Version(ctx); err == nil || !strings.Contains(err.Error(), "empty ticket") {
			t.Errorf("expected an empty ticket error, got %v", err)
		}
	})

	t.Run("defaults user and reuses ticket", func(t *testing.T) {
		var logins int
		var gotUser string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api2/json/access/ticket" {
				logins++
				_ = r.ParseForm()
				gotUser = r.Form.Get("username")
				writeEnvelopeData(w, map[string]any{"ticket": "T", "CSRFPreventionToken": "C"})
				return
			}
			if r.Header.Get("Cookie") != "PVEAuthCookie=T" {
				t.Errorf("expected ticket cookie, got %q", r.Header.Get("Cookie"))
			}
			writeEnvelopeData(w, map[string]any{"version": "8.2"})
		}))
		defer srv.Close()
		c := proxmox.NewClient(proxmox.Config{Host: srv.URL, Password: "pw"})
		if _, err := c.Version(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Version(ctx); err != nil {
			t.Fatal(err)
		}
		if gotUser != "root@pam" {
			t.Errorf("expected default user root@pam, got %q", gotUser)
		}
		if logins != 1 {
			t.Errorf("ticket should be reused, got %d logins", logins)
		}
	})
}
