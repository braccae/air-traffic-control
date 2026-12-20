package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/alertnotify"
	"air-traffic-control/backend/pkg/alertsapi"
	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/assistant"
	"air-traffic-control/backend/pkg/digest"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/metrics"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/websocket"
	agentconn "air-traffic-control/backend/plugins/connection/agent"
)

// openCoverStore opens a temp host cache and closes it when the test ends.
func openCoverStore(t *testing.T) (*hostcache.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "hosts-cache.sqlite")
	store, err := hostcache.Open(dbPath)
	if err != nil {
		t.Fatalf("open host cache: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, dbPath
}

// captureCoverLog redirects the logger into a goroutine-safe buffer.
func captureCoverLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return buf
}

// coverRunner counts the commands a plugin Read issues.
type coverRunner struct{ calls atomic.Int32 }

func (r *coverRunner) RunCommand(context.Context, string) (string, error) {
	r.calls.Add(1)
	return "", nil
}

// TestConfigureSectionRefresh_EffectiveConfiguration proves the applied
// interval/section set through plugin.API.CacheSectionRead, not just logs.
func TestConfigureSectionRefresh_EffectiveConfiguration(t *testing.T) {
	read := func(t *testing.T, api *plugin.API) (bool, int32) {
		t.Helper()
		runner := &coverRunner{}
		ok, err := api.CacheSectionRead(context.Background(), plugin.HostFacts{NodeID: "node-1"}, runner, "system/ups")
		if err != nil {
			t.Fatalf("CacheSectionRead: %v", err)
		}
		return ok, runner.calls.Load()
	}

	for _, tc := range []struct {
		name, interval, disable string
		wantRead                bool
		wantLog                 string
	}{
		{"invalid interval keeps the default", "bogus", "", true, "section refresh: invalid configuration"},
		{"unknown section keeps the default", "5m", "not-a-section", true, "unknown section"},
		{"zero disables the refresh", "0", "", false, "background refresh disabled"},
		{"disabled section is skipped", "5m", "ups", false, "disabled sections: ups"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, dbPath := openCoverStore(t)
			logs := captureCoverLog(t)
			api := plugin.NewAPI(plugin.APIOptions{Store: store, DBPath: dbPath})

			configureSectionRefresh(api, tc.interval, tc.disable)
			if !strings.Contains(logs.String(), tc.wantLog) {
				t.Fatalf("log does not contain %q: %q", tc.wantLog, logs.String())
			}
			ok, calls := read(t, api)
			if ok != tc.wantRead || (tc.wantRead && calls == 0) || (!tc.wantRead && calls != 0) {
				t.Fatalf("CacheSectionRead read=%v calls=%d, want read=%v", ok, calls, tc.wantRead)
			}
		})
	}

	t.Run("configured interval is the effective one", func(t *testing.T) {
		store, dbPath := openCoverStore(t)
		api := plugin.NewAPI(plugin.APIOptions{Store: store, DBPath: dbPath})
		if err := store.UpsertHostSection("node-1", "ups", json.RawMessage(`{"devices":[]}`)); err != nil {
			t.Fatalf("seed section: %v", err)
		}
		aged := time.Now().Add(-7 * time.Minute).UnixMilli()
		if _, err := store.SQLDB().Exec(`UPDATE host_section_cache SET updated_at = ? WHERE host_id = ? AND section = ?`, aged, "node-1", "ups"); err != nil {
			t.Fatalf("age section: %v", err)
		}
		configureSectionRefresh(api, "10m", "")
		if ok, calls := read(t, api); ok || calls != 0 {
			t.Fatalf("7m-old section under a 10m interval must not read (ok=%v calls=%d)", ok, calls)
		}
		configureSectionRefresh(api, "5m", "")
		if ok, calls := read(t, api); !ok || calls == 0 {
			t.Fatalf("7m-old section under a 5m interval must read (ok=%v calls=%d)", ok, calls)
		}
	})
}

// TestStartMetrics_DisabledInvalidAndSampling covers startMetrics.
func TestStartMetrics_DisabledInvalidAndSampling(t *testing.T) {
	t.Run("nil host store", func(t *testing.T) {
		if store, done := startMetrics(context.Background(), nil); store != nil || done != nil {
			t.Fatalf("startMetrics(nil) = (%v, %v), want (nil, nil)", store, done)
		}
	})

	t.Run("unopenable metrics database", func(t *testing.T) {
		store, _ := openCoverStore(t)
		if err := os.Mkdir(filepath.Join(filepath.Dir(store.Path()), "metrics.sqlite"), 0o755); err != nil {
			t.Fatalf("block metrics.sqlite: %v", err)
		}
		logs := captureCoverLog(t)
		if got, done := startMetrics(context.Background(), store); got != nil || done != nil {
			t.Fatalf("startMetrics with a blocked path = (%v, %v), want (nil, nil)", got, done)
		}
		if !strings.Contains(logs.String(), "metrics history disabled") {
			t.Fatalf("expected the open-error log, got %q", logs.String())
		}
	})

	t.Run("invalid env falls back to defaults", func(t *testing.T) {
		t.Setenv("ATC_METRICS_INTERVAL", "bogus")
		t.Setenv("ATC_METRICS_RETENTION", "bogus")
		store, _ := openCoverStore(t)
		logs := captureCoverLog(t)

		ctx, cancel := context.WithCancel(context.Background())
		metricsStore, done := startMetrics(ctx, store)
		if metricsStore == nil || done == nil {
			cancel()
			t.Fatalf("startMetrics = (%v, %v), want a running sampler", metricsStore, done)
		}
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("sampler did not exit after cancellation")
		}
		_ = metricsStore.Close()

		for _, want := range []string{"invalid ATC_METRICS_INTERVAL", "invalid ATC_METRICS_RETENTION"} {
			if !strings.Contains(logs.String(), want) {
				t.Fatalf("log missing %q: %q", want, logs.String())
			}
		}
	})
	t.Run("sampler records cached telemetry", func(t *testing.T) {
		t.Setenv("ATC_METRICS_INTERVAL", "10s")
		t.Setenv("ATC_METRICS_RETENTION", "1h")
		store, _ := openCoverStore(t)
		if _, err := store.SeedHostsIfEmpty([]hostcache.NodeRecord{{ID: "host-metrics", Name: "metrics-host"}}); err != nil {
			t.Fatalf("seed host: %v", err)
		}
		if err := store.UpsertHostTelemetry("host-metrics", json.RawMessage(`{"cpuUsage":12.5,"loadAvg1m":0.5}`)); err != nil {
			t.Fatalf("seed telemetry: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		metricsStore, done := startMetrics(ctx, store)
		if metricsStore == nil || done == nil {
			cancel()
			t.Fatalf("startMetrics = (%v, %v), want a running sampler", metricsStore, done)
		}
		var summary []metrics.SummaryEntry
		waitFor(t, 5*time.Second, func() bool {
			got, err := metricsStore.Summary(context.Background(), "host-metrics")
			summary = got
			return err == nil && len(got) > 0
		}, func() string { return "sampler never recorded the cached telemetry" })
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("sampler did not exit after cancellation")
		}
		_ = metricsStore.Close()
		seen := map[string]float64{}
		for _, entry := range summary {
			seen[entry.Metric] = entry.Last
		}
		if seen["cpu.usage"] != 12.5 {
			t.Fatalf("cpu.usage = %v, want 12.5 (summary %+v)", seen["cpu.usage"], summary)
		}
	})
}

// setAlertMailEnv configures a valid SMTP mailbox on a closed port.
func setAlertMailEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ATC_ALERT_SMTP_HOST", "127.0.0.1")
	t.Setenv("ATC_ALERT_SMTP_PORT", "1")
	t.Setenv("ATC_ALERT_SMTP_FROM", "atc@example.com")
	t.Setenv("ATC_ALERT_SMTP_TO", "ops@example.com")
	t.Setenv("ATC_ALERT_SMTP_TLS", "none")
}

// stopNotifier cancels ctx and lets the notifier loop observe it.
func stopNotifier(cancel context.CancelFunc) {
	cancel()
	time.Sleep(20 * time.Millisecond)
}

// TestStartAlertNotifier_ConfigAndDelivery covers the notifier arms.
func TestStartAlertNotifier_ConfigAndDelivery(t *testing.T) {
	t.Run("nil store", func(t *testing.T) {
		startAlertNotifier(context.Background(), nil, nil, nil)
	})

	t.Run("disabled without webhook mail or history", func(t *testing.T) {
		store, _ := openCoverStore(t)
		logs := captureCoverLog(t)
		startAlertNotifier(context.Background(), store, nil, nil)
		if !strings.Contains(logs.String(), "alert delivery disabled: ATC_ALERT_WEBHOOK_URL is not set") {
			t.Fatalf("expected the disabled log, got %q", logs.String())
		}
	})

	t.Run("invalid mail config disables email", func(t *testing.T) {
		t.Setenv("ATC_ALERT_SMTP_HOST", "smtp.example")
		t.Setenv("ATC_ALERT_SMTP_PORT", "not-a-port")
		store, _ := openCoverStore(t)
		logs := captureCoverLog(t)
		startAlertNotifier(context.Background(), store, nil, nil)
		if !strings.Contains(logs.String(), "alert email disabled") {
			t.Fatalf("expected the mail-config error log, got %q", logs.String())
		}
	})

	t.Run("invalid webhook is rejected", func(t *testing.T) {
		t.Setenv("ATC_ALERT_WEBHOOK_URL", "ftp://example.com/hook")
		store, _ := openCoverStore(t)
		logs := captureCoverLog(t)
		startAlertNotifier(context.Background(), store, nil, nil)
		if !strings.Contains(logs.String(), "alert delivery disabled: webhook URL must use http or https") {
			t.Fatalf("expected the validation log, got %q", logs.String())
		}
	})

	t.Run("webhook delivery", func(t *testing.T) {
		delivered := make(chan alertnotify.Payload, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload alertnotify.Payload
			if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
				select {
				case delivered <- payload:
				default:
				}
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		t.Setenv("ATC_ALERT_WEBHOOK_URL", srv.URL)
		t.Setenv("ATC_ALERT_WEBHOOK_INTERVAL", "10s")
		t.Setenv("ATC_ALERT_WEBHOOK_COOLDOWN", "bogus")
		t.Setenv("ATC_ALERT_WEBHOOK_TIMEOUT", "-1s")
		store, _ := openCoverStore(t)
		if _, err := store.SeedHostsIfEmpty([]hostcache.NodeRecord{{ID: "host-alert", Name: "alert-host"}}); err != nil {
			t.Fatalf("seed host: %v", err)
		}
		if err := store.UpsertHostSection("host-alert", "ups", json.RawMessage(`{"devices":[{"name":"ups1","onBattery":true}]}`)); err != nil {
			t.Fatalf("seed ups section: %v", err)
		}
		logs := captureCoverLog(t)
		ctx, cancel := context.WithCancel(context.Background())
		startAlertNotifier(ctx, store, nil, nil)
		var payload alertnotify.Payload
		select {
		case payload = <-delivered:
		case <-time.After(5 * time.Second):
			stopNotifier(cancel)
			t.Fatalf("webhook never received a delivery; logs: %q", logs.String())
		}
		stopNotifier(cancel)
		if len(payload.Active) != 1 || payload.Active[0].Kind != alertsapi.KindUPSOnBattery {
			t.Fatalf("delivered active alerts = %+v, want one ups_on_battery", payload.Active)
		}
		if payload.Totals.Warning != 1 {
			t.Errorf("payload totals = %+v, want one warning", payload.Totals)
		}
		for _, want := range []string{
			"alert delivery: webhook delivery every",
			`ATC_ALERT_WEBHOOK_COOLDOWN="bogus" is not a duration`,
			"ATC_ALERT_WEBHOOK_TIMEOUT=-1s is below the minimum",
		} {
			if !strings.Contains(logs.String(), want) {
				t.Fatalf("log missing %q: %q", want, logs.String())
			}
		}
	})
	t.Run("webhook and email", func(t *testing.T) {
		t.Setenv("ATC_ALERT_WEBHOOK_URL", "http://127.0.0.1:1/hook")
		setAlertMailEnv(t)
		store, _ := openCoverStore(t)
		logs := captureCoverLog(t)
		ctx, cancel := context.WithCancel(context.Background())
		startAlertNotifier(ctx, store, nil, nil)
		stopNotifier(cancel)
		if !strings.Contains(logs.String(), "webhook and email delivery every") {
			t.Fatalf("expected the dual-channel log, got %q", logs.String())
		}
	})
	for _, tc := range []struct {
		name         string
		history      bool
		wantLogs     []string
		unwantedLogs []string
	}{
		{"email only with history", true, []string{"email delivery every", "alert history still records"}, nil},
		{"email only without history", false, []string{"alert delivery: email delivery every"}, []string{"alert history still records"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setAlertMailEnv(t)
			store, dbPath := openCoverStore(t)
			var history *alertsapi.HistoryStore
			if tc.history {
				var err error
				if history, err = alertsapi.OpenHistoryStore(dbPath); err != nil {
					t.Fatalf("open history: %v", err)
				}
				t.Cleanup(func() { _ = history.Close() })
			}
			logs := captureCoverLog(t)
			ctx, cancel := context.WithCancel(context.Background())
			startAlertNotifier(ctx, store, nil, history)
			stopNotifier(cancel)
			for _, want := range tc.wantLogs {
				if !strings.Contains(logs.String(), want) {
					t.Fatalf("log missing %q: %q", want, logs.String())
				}
			}
			for _, unwanted := range tc.unwantedLogs {
				if strings.Contains(logs.String(), unwanted) {
					t.Fatalf("log unexpectedly contains %q: %q", unwanted, logs.String())
				}
			}
		})
	}
}

// TestServerMux_DigestCronBranches covers the opt-in digest delivery arms.
func TestServerMux_DigestCronBranches(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mail       bool
		cron       string
		wantLog    string
		wantDigest bool
	}{
		{"invalid mail configuration", false, "0 0 * * 0", "digest delivery disabled", false},
		{"email switched off", false, "0 0 * * 0", "ATC_ALERT_SMTP_HOST is not set", false},
		{"invalid cron expression", true, "not a cron expression", "digest delivery disabled", false},
		{"scheduler starts", true, "0 0 1 1 *", "digest delivery:", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ATC_DIGEST_CRON", tc.cron)
			if tc.mail {
				setAlertMailEnv(t)
			} else if tc.name == "email switched off" {
				t.Setenv("ATC_ALERT_SMTP_HOST", "")
			} else {
				t.Setenv("ATC_ALERT_SMTP_HOST", "smtp.example")
				t.Setenv("ATC_ALERT_SMTP_PORT", "not-a-port")
			}
			store, dbPath := openCoverStore(t)
			logs := captureCoverLog(t)
			_, _, services := newServerMux(nil, nil, dbPath, store)
			t.Cleanup(func() { services.Stop(context.Background()) })
			if (services.digest != nil) != tc.wantDigest {
				t.Fatalf("digest service = %T, want started=%v", services.digest, tc.wantDigest)
			}
			if !strings.Contains(logs.String(), tc.wantLog) {
				t.Fatalf("log does not contain %q: %q", tc.wantLog, logs.String())
			}
			if sched, ok := services.digest.(*digest.Scheduler); ok {
				if next := sched.NextRun(); next.IsZero() || next.Before(time.Now()) {
					t.Fatalf("next digest run = %v, want a future time", next)
				}
			}
		})
	}
}

// writeAnsibleVaultStub puts a fake ansible-vault first on PATH.
func writeAnsibleVaultStub(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nfor last; do :; done\nprintf 'stub-secret-value' > \"$last\"\n"
	if err := os.WriteFile(filepath.Join(dir, "ansible-vault"), []byte(script), 0o755); err != nil {
		t.Fatalf("write ansible-vault stub: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ANSIBLE_VENV_PATH", t.TempDir())
	t.Setenv("ANSIBLE_VAULT_PASSWORD", "test-password")
}

// TestServerMux_AssistantVaultAndInventoryContext drives the assistant closures.
func TestServerMux_AssistantVaultAndInventoryContext(t *testing.T) {
	store, dbPath := openCoverStore(t)
	mux := newTestServerMux(t, nil, nil, dbPath, store)
	ctx := context.Background()
	cfgStore := assistant.NewSQLConfigStore(store.SQLDB())
	t.Setenv("ATC_ASSISTANT_API_KEY", "")
	t.Setenv("OLLAMA_API_KEY", "")
	t.Run("vault reference resolves and reports errors", func(t *testing.T) {
		cfg := assistant.DefaultProviderConfig()
		cfg.APIKeyVaultSecretID = "missing-key"
		if err := cfgStore.Save(ctx, cfg); err != nil {
			t.Fatalf("save config: %v", err)
		}
		rec := serveTestMux(mux, http.MethodGet, "/api/assistant/config")
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "missing-key") {
			t.Fatalf("GET /api/assistant/config = %d %s, want a 500 naming missing-key", rec.Code, rec.Body.String())
		}
		writeAnsibleVaultStub(t)
		if err := store.UpsertVaultVariable("assistant-key", "$ANSIBLE_VAULT;1.1;AES256\n61626364"); err != nil {
			t.Fatalf("seed vault variable: %v", err)
		}
		cfg.APIKeyVaultSecretID = "assistant-key"
		if err := cfgStore.Save(ctx, cfg); err != nil {
			t.Fatalf("save config: %v", err)
		}
		rec = serveTestMux(mux, http.MethodGet, "/api/assistant/config")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/assistant/config = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		var view assistant.ProviderView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode config view: %v", err)
		}
		if view.APIKeySource != "vault" || view.APIKeyHint != "assistant-key" || !strings.Contains(view.APIKeyMasked, "vault: assistant-key") {
			t.Fatalf("unexpected vault key view: source=%q hint=%q masked=%q", view.APIKeySource, view.APIKeyHint, view.APIKeyMasked)
		}
	})

	t.Run("inventory context reaches the prompt", func(t *testing.T) {
		hosts, err := store.GetAllHosts()
		if err != nil || len(hosts) == 0 {
			t.Fatalf("read inventory: %v (%d hosts)", err, len(hosts))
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
		cfg := assistant.DefaultProviderConfig()
		cfg.APIKeyVaultSecretID = ""
		if err := cfgStore.Save(ctx, cfg); err != nil {
			t.Fatalf("save config: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/assistant/chat", strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/assistant/chat = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		var payload map[string]any
		select {
		case payload = <-captured:
		case <-time.After(5 * time.Second):
			t.Fatal("the fake Ollama endpoint never received the chat request")
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal captured payload: %v", err)
		}
		if !strings.Contains(string(raw), "Hosts in inventory") {
			t.Fatalf("system prompt is missing the live inventory context: %s", raw)
		}
		for _, h := range hosts {
			if !strings.Contains(string(raw), h.Name) {
				t.Errorf("system prompt does not name inventory host %q", h.Name)
			}
		}
	})
}

// TestServerMux_AgentTransportErrorArms covers the agent startup failures.
func TestServerMux_AgentTransportErrorArms(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy loopback port: %v", err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	for _, tc := range []struct{ name, addr, caDir string }{
		{"invalid CA directory", "127.0.0.1:0", filepath.Join(blocker, "ca")},
		{"unbindable listen address", occupied.Addr().String(), filepath.Join(t.TempDir(), "ca")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(agentconn.EnvEnabled, "1")
			t.Setenv(agentconn.EnvListen, tc.addr)
			t.Setenv(agentconn.EnvCADir, tc.caDir)
			t.Setenv(agentconn.EnvAuditLog, filepath.Join(t.TempDir(), "audit.jsonl"))
			logs := captureCoverLog(t)
			mux, _, services := newServerMux(nil, nil, "", nil)
			services.Stop(context.Background())
			if !strings.Contains(logs.String(), "agent transport disabled") {
				t.Fatalf("expected the agent error log, got %q", logs.String())
			}
			if rec := serveTestMux(mux, http.MethodGet, "/api/agent/status"); rec.Code != http.StatusNotFound {
				t.Fatalf("GET /api/agent/status after a failed start = %d, want 404", rec.Code)
			}
		})
	}
}

// TestServerMux_AlertHistoryDisabled covers the alert-history open failure.
func TestServerMux_AlertHistoryDisabled(t *testing.T) {
	store, _ := openCoverStore(t)
	logs := captureCoverLog(t)

	mux := newTestServerMux(t, nil, nil, t.TempDir(), store)
	if !strings.Contains(logs.String(), "alert history disabled") {
		t.Fatalf("expected the alert-history error log, got %q", logs.String())
	}
	if rec := serveTestMux(mux, http.MethodGet, "/api/health"); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/health = %d, want 200", rec.Code)
	}
}

// TestServerMux_CorruptQueueRowDisablesQueueAPI covers the ansqueue failure.
func TestServerMux_CorruptQueueRowDisablesQueueAPI(t *testing.T) {
	store, dbPath := openCoverStore(t)
	if err := ansqueue.New(store.SQLDB()).Err(); err != nil {
		t.Fatalf("initialize queue store: %v", err)
	}
	if _, err := store.SQLDB().Exec(`
		INSERT INTO ansible_queue_tasks
			(id, title, target_node_id, target_node_name, target_host_route,
			 target_ssh_user, target_ssh_port, category, primary_module,
			 created_at, task_json, updated_at)
		VALUES ('corrupt-task', 'corrupt', 'n1', 'node', 'ssh://n1', 'core', 22,
			'system', 'ansible.builtin.ping', 0, '{not valid json', 0)`); err != nil {
		t.Fatalf("insert corrupt queue row: %v", err)
	}

	logs := captureCoverLog(t)
	mux := newTestServerMux(t, nil, nil, dbPath, store)
	if !strings.Contains(logs.String(), "ansible queue API disabled") {
		t.Fatalf("expected the queue-init error log, got %q", logs.String())
	}
	if rec := serveTestMux(mux, http.MethodGet, "/api/queue"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/queue after a failed queue init = %d, want 404", rec.Code)
	}
	if rec := serveTestMux(mux, http.MethodGet, "/api/health"); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/health = %d, want 200", rec.Code)
	}
}

// TestCloseHub_ReportsExpiredContext covers closeHub's ctx.Done arm.
func TestCloseHub_ReportsExpiredContext(t *testing.T) {
	hub := websocket.NewHub()
	t.Cleanup(hub.Close)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var err error
	for i := 0; i < 128 && err == nil; i++ {
		err = closeHub(ctx, hub)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("closeHub with a cancelled context returned %v, want context.Canceled", err)
	}
	if err := closeHub(context.Background(), nil); err != nil {
		t.Fatalf("closeHub(nil hub) = %v, want nil", err)
	}
}
