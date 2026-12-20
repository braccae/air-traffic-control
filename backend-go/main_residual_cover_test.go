package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/assistant"
	"air-traffic-control/backend/pkg/auth"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/pkg/tailscale"
	tsconn "air-traffic-control/backend/plugins/connection/tailscale"
)

// Ceilings: the zero blocks of the fresh 2026-12-20 profile of main.go that no
// hermetic input reaches. Each one was walked in the code it guards.
//
// Constructor log arms (main.go:419,434,471,482,502,522,532,547,572,581,590,
// 599,608,621,630,640,660,669): every constructor below rejects only a nil
// dependency, and newServerMux always passes a non-nil store (and a non-nil
// config store and data source for the assistant pair), so its err is always
// nil: readonlyapi.New (pkg/readonlyapi/api.go:39 guards only a nil store),
// updateplan.NewHandler (pkg/updateplan/handler.go:59 nil store),
// ansibleapi.NewAPI, vaultapi.NewAPI, rcloneapi.NewAPI, cronapi.NewAPI and
// clusterapi.NewAPI (no error path at all), assistant.NewCacheDataSource
// (pkg/assistant/datasource.go:75 nil store), assistant.NewAPI
// (pkg/assistant/api.go:48-53 nil deps; NewReadOnlyRegistry only fails for a
// nil data source or a duplicate of its fixed, unique tool list),
// ipamapi.NewAPI, topologyapi.NewAPI, kubernetesapi.NewAPI,
// hardwareapi.NewAPI, upsapi.NewAPI, bmcapi.NewAPI, proxmoxapi.NewAPI,
// alertsapi.NewAPI (pkg/alertsapi/api.go:84 nil store) and digest.NewAPI
// (pkg/digest/api.go:43 nil store).
//
// main.go:122 - cmd.Cancel's ESRCH arm: the direct child stays an unreaped
// zombie (still a process-group member) until Wait returns, and Cancel runs
// before Wait completes, so kill(-pid) reports ESRCH only in the race where
// Wait reaps the child in between; observed with setsid variants it always
// killed a live group, so no command drives it deterministically.
//
// main.go:181 - the remote podman probe success branch: it needs an SSH host
// that answers and runs podman; the runner is built inside newServerMux from
// the real SSH manager with no test seam, so only its failure path runs offline.
//
// main.go:692 - digest sender construction: in this branch the store is
// non-nil and MailConfigFromEnv already returned a non-nil mailer, and
// digest.NewSender rejects exactly those two nils (pkg/digest/deliver.go:49-54).
//
// main.go:759 - nodeapi.New only rejects a nil store (pkg/nodeapi/api.go:79).
//
// main.go:772-782 - the TsnetPing closure is stored on a second
// clusterapi.API built at main.go:769 whose routes are never registered (the
// /api/tailscale/ping handler comes from the first instance at main.go:528,
// whose tsnetPing field is nil), so nothing ever invokes the closure.
//
// main.go:830 - agentconn.NewAPI only rejects a nil server
// (plugins/connection/agent/api.go:24) and agentSrv is the successfully
// started server.
//
// main.go:848 - the fallback runs only when pluginAPI.Registry() is nil, but
// plugin.NewAPI substitutes the default registry and newServerMux always
// builds a non-nil pluginAPI.
//
// main.go:883 - readProcLoadAvg reads the fixed path /proc/loadavg with no
// injectable filesystem; the error needs that file to be unreadable.
//
// main.go:925 - ConfigureSectionRefresh re-validates exactly the interval and
// sections that parseSectionRefreshEnv already validated
// (pkg/plugin/section_refresh.go:129), so after a successful parse it cannot
// return an error; an invalid input is handled at main.go:920 instead.
//
// main.go:1030 - alertsapi.NewAPI only rejects a nil store, which is non-nil.
//
// main.go:1172,1182 - metrics.NewAPI and forecast.NewAPI only reject a nil
// store, and both run inside `metricsStore != nil` guards.
//
// main.go:1256 - pluginAPI.NodeResolver() is non-nil because newServerMux
// always builds the plugin API with the non-nil host store (store-backed
// resolver), and RunnerResolver is never nil for a non-nil API.
//
// main.go:1494 - closeHub only fails when hub.Close outlives the 10s shutdown
// budget; Hub.Close is bounded by its Run loop and client shutdown, and no
// wedged connection can be constructed offline (TestCloseHub_ReportsExpiredContext
// already covers closeHub's own ctx arm by racing a cancelled context).
//
// main.go:1515-1516 - once ctx is done, http.Server.Serve converts every
// listener error to ErrServerClosed while shutting down, so a different
// serveErr must already be queued before Shutdown starts - and then the first
// select usually takes it at main.go:1473. Only the select race reaches this
// return, so it has no deterministic input.
//
// main.go:1517 is not a ceiling but the other side of the same race: after the
// shutdown budget expires, the final select chooses between the drained serve
// error and shutCtx.Done. TestServeAndShutdown_BoundedWhenHandlerWedged
// exercises both arms, so which one a profile records varies run to run (the
// block has zero statements and does not affect the coverage number).

// TestRunCollectionUpdater_TickerPass covers the ticker arm of the collection
// update loop (main.go:1294): the update pass runs once immediately, then the
// loop waits for the ticker, runs a second pass which cancels the context, and
// exits through ctx.Done. The 1ms interval is a real timer, not a sleep used
// for synchronization: the second pass is the observable event.
func TestRunCollectionUpdater_TickerPass(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	passes := 0
	runCollectionUpdater(ctx, time.Millisecond, func(context.Context) {
		passes++
		if passes == 2 {
			cancel()
		}
	})
	if passes != 2 {
		t.Fatalf("update passes = %d, want 2 (immediate pass plus one ticker pass)", passes)
	}
}

// TestCloseStore_MetricsSamplerContextExpiry covers main.go:1419: when the
// metrics sampler has not exited yet and the shutdown budget is already spent,
// closeStore must stop waiting instead of hanging on metricsDone.
func TestCloseStore_MetricsSamplerContextExpiry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	services := &daemonServices{metricsDone: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		services.closeStore(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("closeStore did not stop waiting when the context expired")
	}
}

// TestServerMux_AssistantContextProviderError covers main.go:563: the
// assistant context provider returns store.GetAllHosts' error. The hosts table
// is renamed after the mux is built, so the chat configuration still loads from
// assistant_settings while the inventory summary fails; the chat must continue
// with the static summary instead of failing.
func TestServerMux_AssistantContextProviderError(t *testing.T) {
	store, dbPath := openCoverStore(t)
	if _, err := store.SeedHostsIfEmpty([]hostcache.NodeRecord{{ID: "residual-host", Name: "residual-inventory-host"}}); err != nil {
		t.Fatalf("seed host: %v", err)
	}
	cfgStore := assistant.NewSQLConfigStore(store.SQLDB())
	cfg := assistant.DefaultProviderConfig()
	cfg.APIKeyVaultSecretID = ""
	if err := cfgStore.Save(context.Background(), cfg); err != nil {
		t.Fatalf("save assistant config: %v", err)
	}

	captured := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
			select {
			case captured <- payload:
			default:
			}
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"ok"},"done":true}` + "\n"))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ATC_ASSISTANT_BASE_URL", srv.URL)

	mux := newTestServerMux(t, nil, nil, dbPath, store)
	if _, err := store.SQLDB().Exec(`ALTER TABLE hosts RENAME TO hosts_unavailable`); err != nil {
		t.Fatalf("rename hosts table: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/assistant/chat", strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/assistant/chat = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	select {
	case payload := <-captured:
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal captured payload: %v", err)
		}
		// The success path would count the seeded host; the error path keeps
		// the zero-value summary, so the prompt reports an empty inventory and
		// never names the host.
		if !strings.Contains(string(raw), "Hosts in inventory: 0") {
			t.Fatalf("prompt does not carry the empty inventory summary: %s", raw)
		}
		if strings.Contains(string(raw), "residual-inventory-host") {
			t.Fatalf("prompt names a host even though GetAllHosts failed: %s", raw)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the fake provider endpoint never received the chat request")
	}
}

// TestServerMux_NodesRefreshBuildsTsnetStatus covers main.go:726-746: the
// node API's TailscaleStatus resolver builds a tailscale.Status from ATC's own
// tsnet netmap, including the DNS-name key fallback for peers without an ID and
// the self entry copied from SelfStatus. The tailscale plugin is swapped for an
// in-process stub, so no tsnet server is started.
func TestServerMux_NodesRefreshBuildsTsnetStatus(t *testing.T) {
	store, dbPath := openCoverStore(t)
	swapTailscalePlugin(t, tsPeersSelfStub{
		tsPeersStub: tsPeersStub{peers: []tailscale.PeerStatus{
			{DNSName: "peer-without-id.example.ts.net."},
			{ID: "peer-2", HostName: "peer-two"},
		}},
		self: tsconn.SelfStatus{
			Hostname:     "atc-self",
			DNSName:      "atc-self.example.ts.net.",
			TailscaleIPs: []string{"100.64.0.1"},
			Online:       true,
		},
	})

	mux := newTestServerMux(t, nil, nil, dbPath, store)
	rec := serveTestMux(mux, http.MethodGet, "/api/nodes?refresh=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes?refresh=true = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var nodes []map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&nodes); err != nil {
		t.Fatalf("decode refreshed nodes: %v", err)
	}
	if len(nodes) == 0 {
		t.Fatal("expected nodes after a tsnet-backed refresh")
	}
}

// seedAuthSettings persists the auth/oidc settings page in the daemon database
// before a re-executed daemon opens it, so OIDC can be enabled without any
// network identity provider.
func seedAuthSettings(t *testing.T, dbPath string, values map[string]any) {
	t.Helper()
	store, err := plugin.NewSettingsStore(dbPath)
	if err != nil {
		t.Fatalf("open settings store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := settingsframework.NewStoreAdapter(store).Save(auth.SettingsPageID, values); err != nil {
		t.Fatalf("seed auth settings: %v", err)
	}
}

// getDaemon performs one GET against the re-executed daemon and returns the
// status and body.
func getDaemon(t *testing.T, baseURL, path string) (int, string) {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(baseURL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s response: %v", path, err)
	}
	return resp.StatusCode, string(body)
}

// stopMainHelper sends SIGTERM and requires the clean zero exit the daemon's
// graceful shutdown promises.
func stopMainHelper(t *testing.T, h *mainHelper) {
	t.Helper()
	if err := h.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	if err := h.wait(t, 60*time.Second); err != nil {
		t.Fatalf("daemon exited with %v after SIGTERM, want 0\nstderr:\n%s", err, h.stderr.String())
	}
}

// TestMain_AuthInitFatalOnBrokenSchema covers main.go:1205: auth.New fails when
// EnsureSchema cannot create its index. A pre-existing auth_sessions table
// without expires_at is a database the host cache opens fine but auth rejects,
// so main() must log the fatal line and exit 1 instead of serving without auth.
func TestMain_AuthInitFatalOnBrokenSchema(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	if _, err := store.SQLDB().Exec(`CREATE TABLE auth_sessions (placeholder INTEGER)`); err != nil {
		t.Fatalf("create conflicting auth table: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close host cache: %v", err)
	}

	h := startMainHelper(t, mainHelperEnv(t), dir,
		"-port", strconv.Itoa(reserveLoopbackPort(t)),
		"-db", dbPath,
	)
	err = h.wait(t, 60*time.Second)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("daemon exit = %v, want an ExitError", err)
	}
	if code := exitErr.ExitCode(); code != 1 {
		t.Fatalf("daemon exit code = %d, want 1\nstderr:\n%s", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "Failed to initialize authentication") {
		t.Fatalf("stderr does not report the auth init failure:\n%s", h.stderr.String())
	}
}

// TestMain_AuthBootstrapFailureIsLogged covers main.go:1208: a rejected
// ATC_ADMIN_PASSWORD makes BootstrapFromEnv fail, which main() must log and
// survive (the daemon keeps serving and shuts down cleanly).
func TestMain_AuthBootstrapFailureIsLogged(t *testing.T) {
	port := reserveLoopbackPort(t)
	env := mainHelperEnv(t)
	env["ATC_ADMIN_PASSWORD"] = "too-short"
	h := startMainHelper(t, env, t.TempDir(),
		"-port", strconv.Itoa(port),
		"-db", filepath.Join(t.TempDir(), "hosts-cache.sqlite"),
	)
	waitForLog(t, &h.stderr, "auth bootstrap failed: ATC_ADMIN_PASSWORD rejected", 60*time.Second)
	stopMainHelper(t, h)
}

// TestMain_OIDCClientSecretResolution covers the ResolveSecret closure that
// main() hands to auth.New (main.go:1197-1201). OIDC is enabled through the
// settings store and the issuer/client id come from the environment, so the
// login handler reaches the closure without any identity provider:
//   - a configured vault variable that does not exist makes it return the
//     resolution error (main.go:1197-1199);
//   - an existing variable decrypted by the ansible-vault stub returns the
//     secret (main.go:1201) and only then does provider discovery fail.
func TestMain_OIDCClientSecretResolution(t *testing.T) {
	t.Run("vault resolution error is reported", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "hosts-cache.sqlite")
		// Create the host-cache schema first: a database that only holds the
		// settings table is treated as foreign and reset, which would drop the
		// seeded OIDC settings.
		store, err := hostcache.Open(dbPath)
		if err != nil {
			t.Fatalf("open host cache: %v", err)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("close host cache: %v", err)
		}
		env := mainHelperEnv(t)
		installFakeAnsibleVenv(t, env)
		seedAuthSettings(t, dbPath, map[string]any{
			"oidcEnabled":          true,
			"clientSecretVaultVar": "missing-oidc-secret",
		})
		env["ATC_OIDC_ISSUER"] = "http://127.0.0.1:1"
		env["ATC_OIDC_CLIENT_ID"] = "atc-client"
		port := reserveLoopbackPort(t)
		h := startMainHelper(t, env, dir, "-port", strconv.Itoa(port), "-db", dbPath)
		baseURL := "http://127.0.0.1:" + strconv.Itoa(port)
		waitForHealth(t, baseURL, 60*time.Second)

		code, body := getDaemon(t, baseURL, "/api/auth/oidc/login")
		if code != http.StatusServiceUnavailable {
			t.Fatalf("GET /api/auth/oidc/login = %d, want 503: %s", code, body)
		}
		if !strings.Contains(body, "missing-oidc-secret") {
			t.Fatalf("response does not name the unresolvable vault variable: %s", body)
		}
		stopMainHelper(t, h)
	})

	t.Run("resolved secret reaches the oidc client", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "hosts-cache.sqlite")
		store, err := hostcache.Open(dbPath)
		if err != nil {
			t.Fatalf("open host cache: %v", err)
		}
		if err := store.UpsertVaultVariable("oidc-client-secret", "$ANSIBLE_VAULT;1.1;AES256\n61626364"); err != nil {
			t.Fatalf("seed vault variable: %v", err)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("close host cache: %v", err)
		}
		seedAuthSettings(t, dbPath, map[string]any{
			"oidcEnabled":          true,
			"clientSecretVaultVar": "oidc-client-secret",
		})

		stubDir := t.TempDir()
		script := "#!/bin/sh\nfor last; do :; done\nprintf 'stub-secret-value' > \"$last\"\n"
		if err := os.WriteFile(filepath.Join(stubDir, "ansible-vault"), []byte(script), 0o755); err != nil {
			t.Fatalf("write ansible-vault stub: %v", err)
		}
		env := mainHelperEnv(t)
		installFakeAnsibleVenv(t, env)
		env["PATH"] = stubDir
		env["ANSIBLE_VAULT_PASSWORD"] = "test-password"
		env["ATC_OIDC_ISSUER"] = "http://127.0.0.1:1"
		env["ATC_OIDC_CLIENT_ID"] = "atc-client"
		port := reserveLoopbackPort(t)
		h := startMainHelper(t, env, dir, "-port", strconv.Itoa(port), "-db", dbPath)
		baseURL := "http://127.0.0.1:" + strconv.Itoa(port)
		waitForHealth(t, baseURL, 60*time.Second)

		// 502 (not 503) is written only after clientSecret succeeded and the
		// provider discovery for the unreachable issuer failed.
		code, body := getDaemon(t, baseURL, "/api/auth/oidc/login")
		if code != http.StatusBadGateway {
			t.Fatalf("GET /api/auth/oidc/login = %d, want 502: %s", code, body)
		}
		if !strings.Contains(body, "identity provider discovery failed") {
			t.Fatalf("response does not report the discovery failure: %s", body)
		}
		stopMainHelper(t, h)
	})
}
