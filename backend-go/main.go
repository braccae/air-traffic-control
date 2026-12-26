package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"air-traffic-control/backend/cmd/proxy"
	agenttransport "air-traffic-control/backend/pkg/agent"
	"air-traffic-control/backend/pkg/alertnotify"
	"air-traffic-control/backend/pkg/alertsapi"
	"air-traffic-control/backend/pkg/ansibleapi"
	"air-traffic-control/backend/pkg/ansqueue"
	"air-traffic-control/backend/pkg/approval"
	"air-traffic-control/backend/pkg/assistant"
	"air-traffic-control/backend/pkg/auditapi"
	"air-traffic-control/backend/pkg/auth"
	"air-traffic-control/backend/pkg/bmcapi"
	"air-traffic-control/backend/pkg/cache"
	"air-traffic-control/backend/pkg/clusterapi"
	"air-traffic-control/backend/pkg/collections"
	"air-traffic-control/backend/pkg/contextmenu"
	"air-traffic-control/backend/pkg/cronapi"
	"air-traffic-control/backend/pkg/digest"
	"air-traffic-control/backend/pkg/drift"
	"air-traffic-control/backend/pkg/federation"
	"air-traffic-control/backend/pkg/forecast"
	"air-traffic-control/backend/pkg/gitops"
	"air-traffic-control/backend/pkg/glances"
	"air-traffic-control/backend/pkg/hardwareapi"
	"air-traffic-control/backend/pkg/hostcache"
	"air-traffic-control/backend/pkg/httplimit"
	"air-traffic-control/backend/pkg/incidentapi"
	"air-traffic-control/backend/pkg/ingressapi"
	"air-traffic-control/backend/pkg/ipamapi"
	"air-traffic-control/backend/pkg/kubernetesapi"
	"air-traffic-control/backend/pkg/listenersapi"
	"air-traffic-control/backend/pkg/logapi"
	"air-traffic-control/backend/pkg/maintenance"
	"air-traffic-control/backend/pkg/mdraidapi"
	"air-traffic-control/backend/pkg/metrics"
	"air-traffic-control/backend/pkg/nodeapi"
	"air-traffic-control/backend/pkg/onboarding"
	"air-traffic-control/backend/pkg/playbooklib"
	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/plugin/settingsframework"
	"air-traffic-control/backend/pkg/podman"
	"air-traffic-control/backend/pkg/profiles"
	"air-traffic-control/backend/pkg/proxmoxapi"
	"air-traffic-control/backend/pkg/rcloneapi"
	"air-traffic-control/backend/pkg/readonlyapi"
	"air-traffic-control/backend/pkg/restic"
	"air-traffic-control/backend/pkg/searchapi"
	"air-traffic-control/backend/pkg/secrets"
	"air-traffic-control/backend/pkg/securityapi"
	"air-traffic-control/backend/pkg/sensorsapi"
	"air-traffic-control/backend/pkg/solconsole"
	"air-traffic-control/backend/pkg/ssh"
	"air-traffic-control/backend/pkg/sshca"
	"air-traffic-control/backend/pkg/tailscale"
	"air-traffic-control/backend/pkg/taskapi"
	"air-traffic-control/backend/pkg/terminal"
	"air-traffic-control/backend/pkg/tlsca"
	"air-traffic-control/backend/pkg/topologyapi"
	"air-traffic-control/backend/pkg/types"
	"air-traffic-control/backend/pkg/updateplan"
	"air-traffic-control/backend/pkg/upsapi"
	"air-traffic-control/backend/pkg/vaultapi"
	"air-traffic-control/backend/pkg/vmtemplates"
	"air-traffic-control/backend/pkg/webhooks"
	"air-traffic-control/backend/pkg/websocket"
	_ "air-traffic-control/backend/plugins/all"
	agentconn "air-traffic-control/backend/plugins/connection/agent"
	tsconn "air-traffic-control/backend/plugins/connection/tailscale"
	winrmconn "air-traffic-control/backend/plugins/connection/winrm"
	"air-traffic-control/backend/webui"
)

// httpReadHeaderTimeout bounds how long a client may take to send request
// headers, closing the slowloris / idle-connection exhaustion gap.
const httpReadHeaderTimeout = 10 * time.Second

// httpIdleTimeout bounds how long an idle keep-alive connection is retained.
const httpIdleTimeout = 120 * time.Second

// newHTTPServer builds the daemon's HTTP server with timeouts that bound slow
// or idle connections. WriteTimeout and ReadTimeout are deliberately unset:
// WriteTimeout would break hijacked websocket connections and a short
// ReadTimeout would cut off legitimate long-running request bodies.
func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       httpIdleTimeout,
	}
}

// withSecurityHeaders adds baseline security response headers to every
// response. CSP and HSTS are intentionally omitted: they need a product
// decision and TLS context respectively.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

// defaultLocalExecTimeout bounds the localhost fallback command execution.
// Without it a wedged podman/restic/docker child hangs the HTTP handler and its
// goroutine forever.
const defaultLocalExecTimeout = 60 * time.Second

// localExecWaitDelay bounds how long the fallback waits for output pipes to
// close after the process group has been killed, so a grandchild that escaped
// the group cannot hold the handler open.
const localExecWaitDelay = 2 * time.Second

type sshWithLocalFallbackRunner struct {
	sshMgr *ssh.ClientManager
	// localTimeout overrides defaultLocalExecTimeout for the localhost
	// fallback. Zero means the default; tests inject a short budget.
	localTimeout time.Duration
}

// localExecBudget returns the configured local fallback budget or the default.
func (r *sshWithLocalFallbackRunner) localExecBudget() time.Duration {
	if r != nil && r.localTimeout > 0 {
		return r.localTimeout
	}
	return defaultLocalExecTimeout
}

func (r *sshWithLocalFallbackRunner) RunCommand(cfg ssh.Config, command string) (string, error) {
	if r.sshMgr != nil {
		if out, err := r.sshMgr.RunCommand(cfg, command); err == nil {
			return out, nil
		}
	}
	if cfg.Host == "127.0.0.1" || cfg.Host == "localhost" || cfg.Host == "" {
		return r.runLocal(command)
	}
	return "", fmt.Errorf("ssh and local fallback failed for host %s", cfg.Host)
}

// runLocal executes command on the controller host under a deadline. The shell
// runs in its own process group so a wedged child is killed with it instead of
// surviving as an orphan that keeps the output pipes open.
func (r *sshWithLocalFallbackRunner) runLocal(command string) (string, error) {
	budget := r.localExecBudget()
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()

	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	cmd.WaitDelay = localExecWaitDelay

	out, err := cmd.CombinedOutput()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return string(out), fmt.Errorf("local exec timed out after %s: %w", budget, context.DeadlineExceeded)
		}
		return string(out), fmt.Errorf("local exec failed (%w): %s", err, string(out))
	}
	return string(out), nil
}

// openAuditStore is a test seam around auditapi.OpenAuditStore.
var openAuditStore = auditapi.OpenAuditStore

// validUnixUserToken reports whether user is a safe unix username token:
// 1-32 characters of [A-Za-z0-9._-].
func validUnixUserToken(user string) bool {
	if len(user) < 1 || len(user) > 32 {
		return false
	}
	for _, r := range user {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// glancesTelemetryHandler serves GET /api/glances/telemetry. The host query
// parameter is validated as a plain host token before any outbound request is
// built; defaultPort is the Glances API port.
func glancesTelemetryHandler(defaultPort int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		host := r.URL.Query().Get("host")
		if host == "" {
			host = "127.0.0.1"
		}
		if err := glances.ValidateHost(host); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid host"})
			return
		}
		client := glances.NewClient(host, defaultPort)
		telem, err := client.FetchTelemetry(host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(telem)
	}
}

func newServerMux(hub *websocket.Hub, podmanMgr *podman.Manager, dbPath string, store *hostcache.Store) (*http.ServeMux, *plugin.API, *daemonServices) {
	mux := http.NewServeMux()
	var pluginAPI *plugin.API
	services := &daemonServices{}

	if hub != nil {
		mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
			// The auth middleware (when mounted) attaches the principal to
			// the request; forward it so individual websocket actions such
			// as opening a terminal are role-checked.
			var access websocket.AccessControl
			if principal, ok := auth.PrincipalFromContext(r.Context()); ok {
				access = principal
			}
			hub.ServeWSWithAccess(w, r, access)
		})
	}

	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":    "healthy",
			"version":   "v8.2-ansible",
			"engine":    runtime.Version(),
			"connected": true,
		})
	})

	sshManager := ssh.NewClientManager()
	services.sshPool = sshManager.Pool()
	runner := &sshWithLocalFallbackRunner{sshMgr: sshManager}
	var nodeAPI *nodeapi.API

	mux.HandleFunc("/api/podman/probe", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		host := r.URL.Query().Get("host")
		user := r.URL.Query().Get("user")
		if user == "" {
			user = "core"
		}
		if host != "" && host != "127.0.0.1" && host != "localhost" {
			if err := glances.ValidateHost(host); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid host"})
				return
			}
		}
		if !validUnixUserToken(user) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid user"})
			return
		}
		if host != "" && host != "127.0.0.1" && host != "localhost" {
			remoteMgr := podman.NewManager(runner, ssh.Config{Host: host, Port: 22, User: user})
			if probed, err := remoteMgr.ProbeUnprivilegedUsers(); err == nil {
				json.NewEncoder(w).Encode(probed)
				return
			}
		}
		if podmanMgr != nil {
			if probed, err := podmanMgr.ProbeUnprivilegedUsers(); err == nil && len(probed) > 0 {
				json.NewEncoder(w).Encode(probed)
				return
			}
		}
		json.NewEncoder(w).Encode([]types.UnprivilegedPodmanUser{})
	})

	mux.HandleFunc("/api/nodes", func(w http.ResponseWriter, r *http.Request) {
		if nodeAPI != nil {
			nodeAPI.HandleNodes(w, r)
			return
		}
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(nodeapi.BaselineNodeObjects())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "node API not initialized"})
	})

	mux.HandleFunc("/api/tailscale/peers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		// Prefer ATC's own tsnet netmap when it is the active transport: that
		// is the set of peers ATC can actually reach and authenticate as. The
		// host tailscaled view (below) is only used in the local-dev host-socket
		// fallback mode.
		if provider, ok := plugin.Get(tsconn.SettingsPageID); ok {
			if tp, ok := provider.(interface {
				TsnetPeers(context.Context) ([]tailscale.PeerStatus, error)
			}); ok {
				ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
				defer cancel()
				if peers, err := tp.TsnetPeers(ctx); err == nil && peers != nil {
					// Build a self entry from the plugin's self status so the
					// envelope keeps the same shape as the host path.
					self := tailscale.PeerStatus{}
					if sp, ok := provider.(interface {
						SelfStatus(context.Context) tsconn.SelfStatus
					}); ok {
						ss := sp.SelfStatus(ctx)
						self.HostName = ss.Hostname
						self.DNSName = ss.DNSName
						self.TailscaleIPs = ss.TailscaleIPs
						self.Online = ss.Online
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"success": true,
						"source":  "tsnet",
						"self":    self,
						"peers":   peers,
					})
					return
				}
			}
		}

		status, err := tailscale.GetLocalStatus()
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": false,
				"error":   fmt.Sprintf("tailscale status unavailable: %v", err),
			})
			return
		}
		peers := make([]tailscale.PeerStatus, 0, len(status.Peer))
		for _, p := range status.Peer {
			peers = append(peers, p)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"source":  "host-socket",
			"self":    status.Self,
			"peers":   peers,
		})
	})

	// ATC's own tsnet identity (distinct from the host tailscaled view above).
	// The handler always returns the real status payload — including the exact
	// failure reason when no key is configured — so the UI never shows a
	// fabricated "connected" state.
	handleTailscaleSelf := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "method not allowed"})
			return
		}
		provider, ok := plugin.Get(tsconn.SettingsPageID)
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": false,
				"error":   "connection/tailscale plugin is not registered",
			})
			return
		}
		selfProvider, ok := provider.(interface {
			SelfStatus(context.Context) tsconn.SelfStatus
		})
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": false,
				"error":   "connection/tailscale plugin does not expose tsnet status",
			})
			return
		}
		// First registration can take a while; bound it so the request never hangs.
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"self":    selfProvider.SelfStatus(ctx),
		})
	}
	mux.HandleFunc("/api/tailscale/self", handleTailscaleSelf)
	// Compatibility alias: older clients link to /api/tailscale/status.
	mux.HandleFunc("/api/tailscale/status", handleTailscaleSelf)

	handleTailscaleRepair := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "method not allowed"})
			return
		}
		provider, ok := plugin.Get(tsconn.SettingsPageID)
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "connection/tailscale plugin is not registered"})
			return
		}
		repairProvider, ok := provider.(interface {
			Repair(context.Context) (tsconn.SelfStatus, []string, error)
		})
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "connection/tailscale plugin does not expose repair"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		status, steps, err := repairProvider.Repair(ctx)
		payload := map[string]any{"success": err == nil, "self": status, "steps": steps}
		if err != nil {
			payload["error"] = err.Error()
		}
		_ = json.NewEncoder(w).Encode(payload)
	}
	mux.HandleFunc("/api/tailscale/repair", handleTailscaleRepair)

	handleTailscaleCleanup := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "method not allowed"})
			return
		}
		provider, ok := plugin.Get(tsconn.SettingsPageID)
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "connection/tailscale plugin is not registered"})
			return
		}
		cleaner, ok := provider.(interface {
			CleanupDevices(context.Context) (tsconn.DeviceCleanupResult, error)
		})
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": "connection/tailscale plugin does not expose device cleanup"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		result, err := cleaner.CleanupDevices(ctx)
		payload := map[string]any{"success": err == nil, "result": result}
		if err != nil {
			payload["error"] = err.Error()
		}
		_ = json.NewEncoder(w).Encode(payload)
	}
	mux.HandleFunc("/api/tailscale/devices/cleanup", handleTailscaleCleanup)

	mux.HandleFunc("/api/restic/snapshots", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		repo := r.URL.Query().Get("repo")
		if repo == "" {
			repo = "s3://restic-homelab-vault/cluster"
		}
		resticMgr := restic.NewManager(runner, ssh.Config{Host: "127.0.0.1", Port: 22, User: "core"}, repo)
		password := r.URL.Query().Get("password")
		if password == "" {
			password = os.Getenv("RESTIC_PASSWORD")
		}
		snaps, err := resticMgr.ListSnapshots(password)
		if err != nil {
			json.NewEncoder(w).Encode([]types.ResticSnapshot{})
			return
		}
		json.NewEncoder(w).Encode(snaps)
	})

	mux.HandleFunc("/api/glances/telemetry", glancesTelemetryHandler(61208))

	// Mount the ported read-only routes. They share the same hosts-cache.sqlite
	// store as the plugin API. Startup fails loudly if the resolver cannot be
	// built, so we never serve a half-broken API.
	resolvedDB := plugin.ResolveDBPath(dbPath)
	if store == nil {
		log.Printf("readonly API disabled: host cache unavailable")
		pluginAPI = plugin.NewAPI(plugin.APIOptions{DBPath: dbPath})
		mux.HandleFunc("/api/plugins", pluginAPI.HandleListPlugins)
		mux.Handle("/api/nodes/", pluginAPI.NodeRoutesHandler())
	} else {
		if roAPI, err := readonlyapi.New(readonlyapi.Options{Store: store, DBPath: resolvedDB}); err != nil {
			log.Printf("readonly API disabled: %v", err)
		} else {
			roAPI.Register(mux)
		}

		// The Ansible mutation queue shares the cache file's pooled handle; the
		// queue store never closes it. It is created before the update plan API
		// so an approved plan can stage tasks into the same queue.
		qStore := ansqueue.New(store.SQLDB())

		// Mount the Playbook Library API. It renders curated Ansible jobs and
		// only stages them into the mutation queue through the concrete
		// ansqueue stager (StatusStaged); it never executes a task itself.
		playbooklib.NewAPI(playbooklib.NewAnsQueueStager(qStore)).Register(mux)

		// Mount the GitOps desired-state API. Its revision/run store shares
		// the cache database file with its own tables, and apply only stages
		// declarative tasks into the mutation queue (StatusStaged).
		if gitopsStore, err := gitops.OpenStore(resolvedDB, gitops.StoreOptions{}); err != nil {
			log.Printf("gitops API disabled: %v", err)
		} else {
			services.gitops = gitopsStore
			gitops.NewAPI(gitops.APIOptions{
				Store:  gitopsStore,
				Cache:  store,
				Stager: gitops.NewAnsQueueStager(qStore),
			}).Register(mux)
		}

		// Mount the read-only OS update plan API. It aggregates the cached
		// per-host package and container data into a drain/update/reboot/verify
		// plan and never executes anything. Its approval endpoint only stages
		// reviewed tasks into the queue; it never runs them.
		if upAPI, err := updateplan.NewHandler(updateplan.HandlerOptions{Store: store, Queue: qStore}); err != nil {
			log.Printf("update plan API disabled: %v", err)
		} else {
			upAPI.Register(mux)
		}

		// Mount plugin framework REST API routes - with working node resolver from store
		pluginAPI = plugin.NewAPI(plugin.APIOptions{Store: store, DBPath: dbPath})
		mux.HandleFunc("/api/plugins", pluginAPI.HandleListPlugins)

		// Open the API mutation audit log before the approval store so approval
		// events can be recorded into the same audit_log table.
		if audit, err := openAuditStore(resolvedDB); err != nil {
			log.Printf("API audit log disabled: %v", err)
		} else {
			services.auditStore = audit
		}
		auditapi.NewAPI(services.auditStore).Register(mux)

		// Guard interface conversion so a nil *auditapi.Store never becomes a typed-nil recorder.
		var approvalRecorder approval.AuditRecorder
		if services.auditStore != nil {
			approvalRecorder = services.auditStore
		}
		if apStore, err := approval.OpenStore(resolvedDB, approval.StoreOptions{
			OnEvent: approval.NewAuditEventHandler(approvalRecorder, func(err error) {
				log.Printf("approval audit event failed: %v", err)
			}),
		}); err != nil {
			log.Printf("approval workflow API disabled: %v", err)
		} else {
			services.approvalStore = apStore
		}

		// Mount the Ansible mutation queue (staging, execution, halting).
		var queueBroadcast func(event map[string]any)
		if hub != nil {
			queueBroadcast = func(event map[string]any) { hub.BroadcastJSON(event) }
		}
		if qAPI, err := ansqueue.NewAPI(ansqueue.APIOptions{
			Store: qStore,
			RunOptions: ansqueue.Options{
				WorkDir:         ansqueue.ResolveWorkDir(),
				Invalidator:     ansqueue.NewCacheInvalidator(store),
				TaskStore:       store,
				Broadcast:       queueBroadcast,
				Maintenance:     pluginAPI.SettingsStore(),
				ApprovalChecker: approval.NewQueueGate(services.approvalStore),
			},
			Broadcast: queueBroadcast,
		}); err != nil {
			log.Printf("ansible queue API disabled: %v", err)
		} else {
			qAPI.Register(mux)
		}

		// Mount ported Ansible API routes (config, environment, inventory, modules, playbooks, group-vars)
		var ansAPI *ansibleapi.API
		if aAPI, err := ansibleapi.NewAPI(ansibleapi.APIOptions{
			Store:      store,
			QueueStore: qStore,
			RepoRoot:   ansqueue.ResolveWorkDir(),
			Broadcast:  queueBroadcast,
		}); err != nil {
			log.Printf("ansible API disabled: %v", err)
		} else {
			ansAPI = aAPI
			ansAPI.Register(mux)
		}

		// Mount ported Ansible Vault API routes
		if vAPI, err := vaultapi.NewAPI(vaultapi.Options{
			Store:    store,
			RepoRoot: ansqueue.ResolveWorkDir(),
		}); err != nil {
			log.Printf("vault API disabled: %v", err)
		} else {
			vAPI.Register(mux)
		}

		// Install the process-wide Ansible Vault credential resolver. Every SSH
		// path (command runner, PTY, connection plugin, probe) resolves a node's
		// vaultSecretId through this single decryptor.
		secrets.SetDefault(secrets.NewResolver(secrets.Options{
			Store:    store,
			RepoRoot: ansqueue.ResolveWorkDir(),
		}))

		// Mount ported Rclone Remotes and Mounts API routes
		if rcAPI, err := rcloneapi.NewAPI(rcloneapi.Options{
			Store:      store,
			QueueStore: qStore,
			RepoRoot:   ansqueue.ResolveWorkDir(),
			Broadcast:  queueBroadcast,
		}); err != nil {
			log.Printf("rclone API disabled: %v", err)
		} else {
			rcAPI.Register(mux)
		}

		// Mount ported Cron Schedules and Scheduler API routes
		cronScheduler := cronapi.NewScheduler(cronapi.SchedulerOptions{
			Store:      store,
			QueueStore: qStore,
			Runner:     ansAPI,
			RepoRoot:   ansqueue.ResolveWorkDir(),
			Broadcast:  queueBroadcast,
		})
		cronScheduler.Start()
		services.cron = cronScheduler
		if cAPI, err := cronapi.NewAPI(cronapi.APIOptions{
			Store:     store,
			Scheduler: cronScheduler,
			Broadcast: queueBroadcast,
		}); err != nil {
			log.Printf("cron API disabled: %v", err)
		} else {
			cAPI.Register(mux)
		}

		// Mount ported Cluster API routes (cluster-log, connections, tasks, inventory chunks/folders, tailscale ping, restic snapshot)
		if clAPI, err := clusterapi.NewAPI(clusterapi.Options{
			Store:     store,
			Broadcast: queueBroadcast,
		}); err != nil {
			log.Printf("cluster API disabled: %v", err)
		} else {
			clAPI.Register(mux)
		}

		// Mount the read-only AI assistant: model-provider proxy, the closed
		// read-only tool registry and streaming chat. Its tools can only read
		// through the host cache and plugin Reader implementations, so it can
		// never mutate host state even when the model asks to.
		if ds, err := assistant.NewCacheDataSource(assistant.CacheDataSourceOptions{
			Store:          store,
			Registry:       pluginAPI.Registry(),
			NodeResolver:   pluginAPI.NodeResolver(),
			RunnerResolver: pluginAPI.RunnerResolver(),
		}); err != nil {
			log.Printf("assistant API disabled: %v", err)
		} else if aAPI, err := assistant.NewAPI(assistant.APIOptions{
			ConfigStore: assistant.NewSQLConfigStore(store.SQLDB()),
			DataSource:  ds,
			Env:         os.Getenv,
			Vault: assistant.SecretResolverFunc(func(ctx context.Context, name string) (string, error) {
				secret, err := secrets.Resolve(ctx, name)
				if err != nil {
					return "", err
				}
				return secret.Value, nil
			}),
			ValidateRef: secrets.ValidateRef,
			ContextProvider: func(ctx context.Context) (assistant.ContextSummary, error) {
				hosts, err := store.GetAllHosts()
				if err != nil {
					return assistant.ContextSummary{}, err
				}
				names := make([]string, 0, len(hosts))
				for _, h := range hosts {
					names = append(names, h.Name)
				}
				return assistant.ContextSummary{HostCount: len(hosts), HostNames: names}, nil
			},
		}); err != nil {
			log.Printf("assistant API disabled: %v", err)
		} else {
			aAPI.Register(mux)
		}

		// Mount the read-only IPAM address map. It aggregates only state that
		// is already cached (hosts, interfaces/vms sections, container lists)
		// and never probes a host or runs a command.
		if iAPI, err := ipamapi.NewAPI(ipamapi.Options{Store: store}); err != nil {
			log.Printf("ipam API disabled: %v", err)
		} else {
			iAPI.Register(mux)
		}

		// Mount the read-only topology map. Like IPAM it aggregates only state
		// that is already cached (hosts, interfaces/vms sections, container
		// lists and cached mesh peer sections) and never probes a host.
		if tAPI, err := topologyapi.NewAPI(topologyapi.Options{Store: store}); err != nil {
			log.Printf("topology API disabled: %v", err)
		} else {
			tAPI.Register(mux)
		}

		// Mount the read-only Kubernetes/K3s overview. It aggregates only the
		// cached `kubernetes` host sections written by the system/kubernetes
		// plugin and never probes a host, runs kubectl or mutates a cluster.
		if kAPI, err := kubernetesapi.NewAPI(kubernetesapi.Options{Store: store}); err != nil {
			log.Printf("kubernetes API disabled: %v", err)
		} else {
			kAPI.Register(mux)
		}

		// Mount the read-only hardware inventory overview. It aggregates only
		// the cached `hardware` host sections written by the system/hardware
		// plugin and never probes a host or runs a command.
		if hwAPI, err := hardwareapi.NewAPI(hardwareapi.Options{Store: store}); err != nil {
			log.Printf("hardware API disabled: %v", err)
		} else {
			hwAPI.Register(mux)
		}

		// Mount the read-only certificate & ingress overview. Like IPAM it
		// aggregates cached host-cache sections and never probes a host.
		ingressapi.NewAPI(ingressapi.Options{Cache: store}).Register(mux)
		securityapi.NewAPI(securityapi.Options{Cache: store}).Register(mux)
		sensorsapi.NewAPI(sensorsapi.Options{Cache: store}).Register(mux)
		listenersapi.NewAPI(listenersapi.Options{Cache: store}).Register(mux)
		// Global search reads only cached hosts, containers, VMs and
		// interfaces: no host is probed and nothing is mutated.
		searchapi.NewAPI(searchapi.Options{Store: store}).Register(mux)

		// Mount the read-only configuration drift API. It compares only cached
		// host sections against a desired-state YAML baseline and never probes a
		// host or runs a command.
		drift.NewAPI(drift.Options{Store: store}).Register(mux)

		// Mount the read-only UPS & power overview. It reads only the cached
		// "ups" sections written by the system/ups plugin: no host is probed,
		// no command runs and nothing is mutated.
		if uAPI, err := upsapi.NewAPI(upsapi.Options{Store: store}); err != nil {
			log.Printf("ups API disabled: %v", err)
		} else {
			uAPI.Register(mux)
		}

		// Mount the read-only software RAID overview. It reads only the cached
		// "mdraid" sections written by the storage/mdraid plugin: no host is
		// probed, no mdadm runs and nothing is mutated.
		if mAPI, err := mdraidapi.NewAPI(mdraidapi.Options{Store: store}); err != nil {
			log.Printf("mdraid API disabled: %v", err)
		} else {
			mAPI.Register(mux)
		}

		// Mount the cross-host log search. It is cached-only by default: it
		// reads the "logs" sections written by the logs/journald plugin, and
		// when a resolver is wired a stale section is refreshed live through
		// the sweep's own bounded path. logapi itself contains no shell or
		// probing code; the same disable list and interval apply, so
		// ATC_SECTION_REFRESH_DISABLE=logs or a zero interval turns the live
		// reads off too.
		logOpts := logapi.Options{Store: store}
		if nr, rr := pluginAPI.NodeResolver(), pluginAPI.RunnerResolver(); nr != nil && rr != nil {
			logOpts.Refresh = func(ctx context.Context, nodeID string) (bool, error) {
				facts, ok, err := nr.ResolveNode(nodeID)
				if err != nil {
					return false, err
				}
				if !ok {
					return false, fmt.Errorf("node %s not found", nodeID)
				}
				runner, err := rr.ResolveRunner(ctx, facts)
				if err != nil {
					return false, err
				}
				return pluginAPI.CacheSectionRead(ctx, facts, runner, "logs/journald")
			}
		}
		if lAPI, err := logapi.NewAPI(logOpts); err != nil {
			log.Printf("logs API disabled: %v", err)
		} else {
			lAPI.Register(mux)
		}

		// Mount the read-only BMC / out-of-band overview. It aggregates only
		// the cached "bmc" sections written by the system/bmc plugin: no host
		// is probed, no ipmitool runs and nothing is mutated.
		if bAPI, err := bmcapi.NewAPI(bmcapi.Options{Store: store}); err != nil {
			log.Printf("bmc API disabled: %v", err)
		} else {
			bAPI.Register(mux)
		}

		// Mount the read-only cross-host Proxmox VE cluster overview. It
		// aggregates only the cached "proxmox" sections written by the
		// vm/proxmox plugin: no PVE endpoint is contacted, no command runs and
		// nothing is mutated.
		if pxAPI, err := proxmoxapi.NewAPI(proxmoxapi.Options{Store: store}); err != nil {
			log.Printf("proxmox API disabled: %v", err)
		} else {
			pxAPI.Register(mux)
		}

		// Alert history shares the cache database file but owns its own table.
		// It is optional like metrics: a failure only disables the route and
		// the notifier's history recording.
		var historyQuery alertsapi.HistoryQuery
		if history, err := alertsapi.OpenHistoryStore(resolvedDB); err != nil {
			log.Printf("alert history disabled: %v", err)
		} else {
			historyQuery = history
			services.alertHistory = history
		}

		// VM templates share the cache database file but own their own table.
		// They are optional like alert history: a failure only disables the
		// API and leaves the rest of the daemon running.
		if vmTemplatesStore, err := vmtemplates.OpenStore(resolvedDB, vmtemplates.StoreOptions{}); err != nil {
			log.Printf("vm templates API disabled: %v", err)
		} else {
			services.vmTemplates = vmTemplatesStore
			vmtemplates.NewAPI(vmTemplatesStore).Register(mux)
		}

		// Host profiles share the cache database file but own their own tables.
		// They are optional like alert history: a failure only disables the API
		// and leaves the rest of the daemon running. The host cache is passed as
		// the read-only CacheReader so compliance evaluation reads cached sections.
		if profileStore, err := profiles.OpenStore(resolvedDB, nil); err != nil {
			log.Printf("host profiles API disabled: %v", err)
		} else {
			services.profiles = profileStore
			profiles.NewAPI(profileStore, store).Register(mux)
		}

		// Mount the read-only alert evaluation engine. It evaluates only the
		// cached storage/ups sections of every host: no host is probed, no
		// command runs and nothing is mutated or delivered.
		if alAPI, err := alertsapi.NewAPI(alertsapi.Options{Store: store, Settings: pluginAPI.SettingsStore(), History: historyQuery, Maintenance: pluginAPI.SettingsStore()}); err != nil {
			log.Printf("alerts API disabled: %v", err)
		} else {
			alAPI.Register(mux)
		}

		// Mount the maintenance windows. They are persisted on the shared
		// settings store and never probe a host; later increments consume
		// maintenance.Active to skip drained hosts.
		maintenance.NewAPI(maintenance.Options{Settings: pluginAPI.SettingsStore()}).Register(mux)

		// Mount the Internal TLS CA. Its root key and state live next to the
		// host cache. A failure is logged, never fatal: the API is mounted
		// with a nil CA, which answers 503 so issuance fails closed while the
		// rest of the daemon keeps running.
		tlsCA, err := tlsca.Open(filepath.Join(filepath.Dir(resolvedDB), "tlsca"), tlsca.Options{})
		if err != nil {
			log.Printf("internal TLS CA disabled: %v", err)
		}
		tlsca.NewAPI(tlsca.APIOptions{CA: tlsCA}).Register(mux)

		// Mount the SSH CA that issues short-lived host certificates. Its key and
		// state live next to the host cache. A failure is logged, never fatal: the
		// API is mounted with a nil CA, which answers 503 so issuance fails closed
		// while the rest of the daemon keeps running.
		sshCA, err := sshca.Open(filepath.Join(filepath.Dir(resolvedDB), "sshca"), sshca.Options{})
		if err != nil {
			log.Printf("SSH CA disabled: %v", err)
		}
		sshca.NewAPI(sshca.APIOptions{CA: sshCA}).Register(mux)

		// Mount the read-only weekly digest preview. It only reads the cached
		// hosts, the persisted alert history and the queue tasks: nothing is
		// scheduled, delivered or mutated.
		if digestAPI, err := digest.NewAPI(store, historyQuery); err != nil {
			log.Printf("digest API disabled: %v", err)
		} else {
			digestAPI.Register(mux)
		}

		// Mount the read-only incident timeline and notification feed API. It
		// correlates only already-persisted local stores (hosts, alert history,
		// queue executions, API audit log, maintenance windows): no host is
		// probed, no command runs and nothing is mutated.
		incOpts := incidentapi.APIOptions{Hosts: store}
		if historyQuery != nil {
			incOpts.Alerts = historyQuery
		}
		if qStore != nil {
			incOpts.Executions = qStore
		}
		if services.auditStore != nil {
			incOpts.Audits = services.auditStore
		}
		if pluginAPI != nil {
			if settings := pluginAPI.SettingsStore(); settings != nil {
				incOpts.Maintenance = settings
			}
		}
		incidentapi.NewAPI(incOpts).Register(mux)

		// Optional scheduled email delivery of the weekly digest. It is
		// opt-in: ATC_DIGEST_CRON unset means nothing is scheduled or sent.
		// The digest reuses the alert SMTP mailbox and never fails startup:
		// a bad configuration only disables delivery with one log line.
		if digestCron := strings.TrimSpace(os.Getenv("ATC_DIGEST_CRON")); digestCron != "" {
			mail, mailOn, err := alertnotify.MailConfigFromEnv(os.Getenv)
			switch {
			case err != nil:
				log.Printf("digest delivery disabled: %v", err)
			case !mailOn:
				log.Printf("digest delivery disabled: ATC_ALERT_SMTP_HOST is not set")
			default:
				sender, err := digest.NewSender(digest.SenderOptions{
					Store:   store,
					History: historyQuery,
					Mailer:  mail,
				})
				if err != nil {
					log.Printf("digest delivery disabled: %v", err)
					break
				}
				sched, err := digest.NewScheduler(digest.SchedulerOptions{Expression: digestCron, Sender: sender})
				if err != nil {
					log.Printf("digest delivery disabled: %v", err)
					break
				}
				sched.Start()
				services.digest = sched
				log.Printf("digest delivery: %q, next run %s", digestCron, sched.NextRun().Format(time.RFC3339))
			}
		}

		// Mount the node lifecycle and hardware probe API (CRUD, testSsh, probes).
		if nAPI, err := nodeapi.New(nodeapi.Options{
			Store:        store,
			QueueStore:   qStore,
			Runner:       nodeapi.NewCompositeRunner(nodeapi.NewLocalRunner("sh", ""), nodeapi.NewSSHRunner(sshManager.Pool())),
			Broadcast:    queueBroadcast,
			Fallback:     pluginAPI.NodeRoutesHandler(),
			SeedBaseline: false,
			TailscaleStatus: func() (*tailscale.Status, error) {
				// Prefer ATC's own tsnet netmap: it sees peers (e.g. tag:pve hosts)
				// that the host tailscaled cannot see due to ACLs.
				provider, ok := plugin.Get(tsconn.SettingsPageID)
				if ok {
					if tp, ok := provider.(interface {
						TsnetPeers(context.Context) ([]tailscale.PeerStatus, error)
					}); ok {
						ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
						defer cancel()
						peers, err := tp.TsnetPeers(ctx)
						if err == nil && peers != nil {
							st := &tailscale.Status{}
							st.Peer = make(map[string]tailscale.PeerStatus)
							for _, p := range peers {
								key := p.ID
								if key == "" {
									key = p.DNSName
								}
								st.Peer[key] = p
							}
							// Self entry from the plugin's self status.
							if sp, ok := provider.(interface {
								SelfStatus(context.Context) tsconn.SelfStatus
							}); ok {
								ss := sp.SelfStatus(ctx)
								st.Self.HostName = ss.Hostname
								st.Self.DNSName = ss.DNSName
								st.Self.TailscaleIPs = ss.TailscaleIPs
								st.Self.Online = ss.Online
								st.Self.OS = "linux"
							}
							return st, nil
						}
					}
				}
				return tailscale.GetLocalStatus()
			},
			EnsureLocalhost: nodeapi.EnsureLocalhostNode,
			WinRMRunner:     winrmconn.New().NewRunner,
			OnNodeUpdated: func(nodeID string) {
				if pluginAPI != nil && pluginAPI.Cache() != nil {
					pluginAPI.Cache().Invalidate(nodeID)
				}
			},
		}); err != nil {
			log.Printf("node API disabled: %v", err)
		} else {
			nodeAPI = nAPI
			nodeAPI.Register(mux)
		}

		// Provide dependencies to WebSocket Hub
		if hub != nil {
			var connReg *clusterapi.ConnectionRegistry
			var logStore *clusterapi.LogStore
			if clAPI, err := clusterapi.NewAPI(clusterapi.Options{
				Store: store,
				TsnetPing: func(ctx context.Context, target string) (string, bool, *string, error) {
					provider, ok := plugin.Get(tsconn.SettingsPageID)
					if !ok {
						return "", false, nil, fmt.Errorf("connection/tailscale plugin is not registered")
					}
					tp, ok := provider.(interface {
						TsnetPing(context.Context, string) (string, bool, *string, error)
					})
					if !ok {
						return "", false, nil, fmt.Errorf("connection/tailscale plugin does not expose tsnet ping")
					}
					return tp.TsnetPing(ctx, target)
				},
			}); err == nil {
				connReg = clAPI.ConnReg()
				logStore = clAPI.LogStore()
			}
			hub.SetOptions(websocket.HubOptions{
				Store:         store,
				QueueStore:    qStore,
				ConnReg:       connReg,
				LogStore:      logStore,
				SSHManager:    sshManager,
				Resolver:      nodeAPI,
				FactsResolver: pluginAPI.NodeResolver(),
				WindowsShell:  openWindowsShell,
			})
		}
	}

	// Mount Terminal exec API (/api/terminal/exec) unconditionally so terminal
	// execution routes work whether backed by persistent store or baseline inventory.
	termRunner := nodeapi.NewCompositeRunner(nodeapi.NewLocalRunner("sh", ""), nodeapi.NewSSHRunner(sshManager.Pool()))
	termAPI := terminal.NewAPI(nodeAPI, termRunner, store)
	termAPI.Register(mux)

	// Mount IPMI Serial-over-LAN (SOL) console API unconditionally. It has no
	// store dependency and only spawns ipmitool when an admin opens /ws/bmc/sol.
	solMgr := solconsole.NewManager(solconsole.ExecStarter{})
	services.solConsole = solMgr
	solconsole.NewAPI(solMgr).Register(mux)

	// Mount the multi-instance federation API. It shares the cache database
	// file with its own federation_peers table and defaults to HTTPS-only
	// (AllowInsecureHTTP: false). Always register the routes so a missing or
	// failing store fails closed with 503 instead of 404.
	if store != nil {
		if fedStore, err := federation.OpenStore(resolvedDB, federation.StoreOptions{}); err != nil {
			log.Printf("federation API disabled: %v", err)
		} else {
			services.federation = fedStore
		}
	}
	federation.NewAPI(federation.APIOptions{Store: services.federation}).Register(mux)

	// Mount the zero-touch onboarding API unconditionally so missing runner or
	// registrar dependencies fail closed with 503 instead of 404. Guard
	// interface assignments so typed-nil pointers are never passed through.
	var onboardingRunner onboarding.CommandRunner
	if sshManager != nil && sshManager.Pool() != nil {
		onboardingRunner = onboarding.NewSSHCommandRunner(sshManager.Pool(), onboarding.SSHRunnerOptions{})
	}
	var onboardingRegistrar onboarding.NodeRegistrar
	if store != nil {
		onboardingRegistrar = onboarding.NewHostCacheRegistrar(store, onboarding.HostCacheRegistrarOptions{})
	}
	onboarding.NewAPI(onboarding.NewWorkflow(onboarding.WorkflowOptions{
		Runner:    onboardingRunner,
		Registrar: onboardingRegistrar,
	})).Register(mux)

	// Mount the approval workflow API unconditionally so a missing or failing
	// store fails closed with 503 instead of 404.
	approval.NewAPI(services.approvalStore).Register(mux)

	// Credential connectivity test: resolves a vaultSecretId reference and runs
	// an identity command on the real host (no fabricated success).
	mux.HandleFunc("/api/ssh/test", nodeapi.NewSSHTestHandler(sshManager.Pool()))
	// WinRM credential test for Windows Add Node: verifies the host and account
	// before the UI saves a `windows` node.
	mux.HandleFunc("/api/winrm/test", nodeapi.NewWinRMTestHandler(winrmconn.New().NewRunner))

	// Wire global & categorized settings pages
	pluginAPI.RegisterSettingsRoutes(mux)

	settingsHandler := settingsframework.NewHandler(pluginAPI.Registry(), pluginAPI.SettingsStore())
	settingsHandler.RegisterRoutes(mux)

	// Opt-in agent transport: a reverse mTLS gRPC listener that hosts where
	// SSH is unwanted dial into. SSH stays the default; nothing listens unless
	// the connection/agent settings page (or ATC_AGENT_ENABLED) enables it.
	if agentconn.AgentEnabled() {
		agentCfg := agentconn.EffectiveServerConfig()
		agentSrv, err := agenttransport.NewServer(agentCfg)
		if err != nil {
			log.Printf("agent transport disabled: %v", err)
		} else if err := agentSrv.Start(); err != nil {
			log.Printf("agent transport disabled: %v", err)
			agentSrv.Stop()
		} else {
			agenttransport.SetDefaultServer(agentSrv)
			if agentAPI, apiErr := agentconn.NewAPI(agentSrv); apiErr != nil {
				log.Printf("agent control API disabled: %v", apiErr)
			} else {
				agentAPI.Register(mux)
			}
			services.agent = agentSrv
		}
	}

	cmRenderer := contextmenu.NewRenderer(contextmenu.RendererOptions{
		Registry:     pluginAPI.Registry(),
		NodeResolver: pluginAPI.NodeResolver(),
	})
	contextmenu.NewAPI(cmRenderer).Register(mux)

	nodeTypesHandler := nodeapi.NewHandler(func() []newapi.NodeTypeSpec {
		if pluginAPI != nil && pluginAPI.Registry() != nil {
			return pluginAPI.Registry().ListNodeTypes()
		}
		return plugin.ListNodeTypes()
	})
	mux.HandleFunc("/api/node-types", nodeTypesHandler)
	mux.HandleFunc("/api/node-types/", nodeTypesHandler)

	taskAPI := taskapi.NewAPI(taskapi.APIOptions{
		PluginRegistry: pluginAPI.Registry(),
		NodeResolver:   pluginAPI.NodeResolver(),
	})
	taskAPI.Register(mux)

	// API 404 catch-all. Mirrors server.ts: an unhandled /api/* request must
	// return JSON, never fall through to the SPA index.html. Every /api/*
	// handler registered above is more specific and keeps precedence.
	apiNotFound := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"success": false,
			"error":   fmt.Sprintf("API route not found: %s %s", r.Method, r.URL.Path),
		})
	}
	mux.HandleFunc("/api", apiNotFound)
	mux.HandleFunc("/api/", apiNotFound)

	// Serve the embedded React build last, so it catches everything that is not
	// an API route or a WebSocket upgrade.
	mux.Handle("/", webui.SPAHandler())

	return mux, pluginAPI, services
}

func readProcLoadAvg() (float64, error) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0.2, err
	}
	var l1 float64
	_, err = fmt.Sscanf(string(data), "%f", &l1)
	return l1, err
}

// parseSectionRefreshEnv parses ATC_SECTION_REFRESH_INTERVAL and
// ATC_SECTION_REFRESH_DISABLE. An empty interval keeps the 5m default, "0"
// disables the background refresh, and any other value must be a Go duration of
// at least plugin.MinSectionRefreshInterval. Disabled sections are
// comma-separated section names normalized by the plugin package. The interval
// is parsed first so a bad duration is reported even when the section list is
// also invalid.
func parseSectionRefreshEnv(intervalRaw, disableRaw string) (time.Duration, []string, error) {
	interval := plugin.SectionRefreshInterval
	if raw := strings.TrimSpace(intervalRaw); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return 0, nil, fmt.Errorf("ATC_SECTION_REFRESH_INTERVAL: parse %q: %w", raw, err)
		}
		interval = parsed
	}
	var disabled []string
	if strings.TrimSpace(disableRaw) != "" {
		// ValidateSectionRefresh splits comma-separated entries itself.
		disabled = []string{disableRaw}
	}
	return plugin.ValidateSectionRefresh(interval, disabled)
}

// configureSectionRefresh applies the ATC_SECTION_REFRESH_* settings to the
// plugin API and logs the effective configuration once. It mirrors the
// ATC_METRICS_INTERVAL handling: a parse or validation error is logged and the
// safe default is kept, never a startup failure.
func configureSectionRefresh(api *plugin.API, intervalRaw, disableRaw string) {
	interval, disabled, err := parseSectionRefreshEnv(intervalRaw, disableRaw)
	if err != nil {
		log.Printf("section refresh: invalid configuration: %v (using %s)", err, plugin.SectionRefreshInterval)
		interval, disabled = plugin.SectionRefreshInterval, nil
	}
	if err := api.ConfigureSectionRefresh(interval, disabled); err != nil {
		log.Printf("section refresh: %v (keeping the previous settings)", err)
		return
	}
	if interval == 0 {
		log.Printf("section refresh: background refresh disabled")
		return
	}
	if len(disabled) > 0 {
		log.Printf("section refresh: every %s; disabled sections: %s", interval, strings.Join(disabled, ", "))
		return
	}
	log.Printf("section refresh: every %s", interval)
}

// startMetrics opens the metrics history store next to the host cache and
// starts sampling the cached telemetry. It returns the store and a channel
// closed when the sampler exits. On failure it logs and returns (nil, nil) so
// the daemon keeps running without metrics history.
func startMetrics(ctx context.Context, hosts *hostcache.Store) (*metrics.Store, <-chan struct{}) {
	if hosts == nil {
		return nil, nil
	}
	path := ":memory:"
	if hostPath := hosts.Path(); hostPath != ":memory:" {
		path = filepath.Join(filepath.Dir(hostPath), "metrics.sqlite")
	}

	store, err := metrics.Open(path)
	if err != nil {
		log.Printf("metrics history disabled: %v", err)
		return nil, nil
	}

	interval, err := metrics.ParseInterval(os.Getenv("ATC_METRICS_INTERVAL"))
	if err != nil {
		log.Printf("metrics history: invalid ATC_METRICS_INTERVAL: %v (using %s)", err, metrics.DefaultInterval)
		interval = metrics.DefaultInterval
	}
	retention, err := metrics.ParseRetention(os.Getenv("ATC_METRICS_RETENTION"))
	if err != nil {
		log.Printf("metrics history: invalid ATC_METRICS_RETENTION: %v (using %s)", err, metrics.DefaultRetention)
		retention = metrics.DefaultRetention
	}

	sampler := &metrics.Sampler{
		Store:     store,
		Source:    metrics.TelemetrySource{Store: hosts},
		Interval:  interval,
		Retention: retention,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sampler.Run(ctx)
	}()
	log.Printf("metrics history: sampling every %s into %s (retention %s)",
		interval, path, retention)
	return store, done
}

// startAlertNotifier starts webhook/email delivery and history recording for
// evaluated alerts beside the alerts API. It mirrors startMetrics: a missing or
// invalid configuration disables that channel with one log line, and the loop
// exits when ctx is cancelled. It only reads the host cache, delivers alert
// transitions and appends them to the history store when one is configured.
// An optional payload sink (at most one) receives every tick's transitions for
// webhook fan-out; without it behavior is unchanged.
func startAlertNotifier(ctx context.Context, store *hostcache.Store, settings alertsapi.Settings, history *alertsapi.HistoryStore, sinks ...func(alertnotify.Payload)) {
	if store == nil {
		return
	}
	webhookURL := strings.TrimSpace(os.Getenv("ATC_ALERT_WEBHOOK_URL"))
	mail, mailOn, err := alertnotify.MailConfigFromEnv(os.Getenv)
	if err != nil {
		log.Printf("alert email disabled: %v", err)
		mailOn = false
	}
	if webhookURL == "" && !mailOn {
		if history == nil {
			log.Printf("alert delivery disabled: ATC_ALERT_WEBHOOK_URL is not set")
			return
		}
		log.Printf("alert delivery disabled: ATC_ALERT_WEBHOOK_URL is not set; alert history still records")
	}

	duration := func(name string, def, min time.Duration) time.Duration {
		raw := strings.TrimSpace(os.Getenv(name))
		if raw == "" {
			return def
		}
		value, err := time.ParseDuration(raw)
		if err != nil {
			log.Printf("alert delivery: %s=%q is not a duration, using %s", name, raw, def)
			return def
		}
		if value < min {
			log.Printf("alert delivery: %s=%s is below the minimum %s, using %s", name, value, min, def)
			return def
		}
		return value
	}

	// The notifier reads the same persisted threshold settings as the HTTP
	// alerts API, so a threshold saved in the Alerts view changes what is
	// delivered. A nil store keeps the defaults.
	alertAPI, err := alertsapi.NewAPI(alertsapi.Options{Store: store, Settings: settings, Maintenance: settings})
	if err != nil {
		log.Printf("alert delivery disabled: %v", err)
		return
	}
	notifier := &alertnotify.Notifier{
		Source:     alertAPI,
		WebhookURL: webhookURL,
		Interval:   duration("ATC_ALERT_WEBHOOK_INTERVAL", time.Minute, 10*time.Second),
		Cooldown:   duration("ATC_ALERT_WEBHOOK_COOLDOWN", 6*time.Hour, 0),
		Timeout:    duration("ATC_ALERT_WEBHOOK_TIMEOUT", 10*time.Second, 0),
	}
	if mailOn {
		notifier.Mail = mail
	}
	if history != nil {
		notifier.History = history
	}
	if len(sinks) > 0 {
		notifier.OnPayload = sinks[0]
	}
	if err := notifier.Validate(); err != nil {
		log.Printf("alert delivery disabled: %v", err)
		return
	}
	go notifier.Run(ctx)
	switch {
	case webhookURL == "" && mailOn:
		if history != nil {
			log.Printf("alert delivery: email delivery every %s; alert history still records", notifier.Interval)
			return
		}
		log.Printf("alert delivery: email delivery every %s", notifier.Interval)
	case webhookURL == "":
		log.Printf("alert history: recording transitions every %s", notifier.Interval)
	case mailOn:
		log.Printf("alert delivery: webhook and email delivery every %s", notifier.Interval)
	default:
		log.Printf("alert delivery: webhook delivery every %s", notifier.Interval)
	}
}

// maxRequestBodyBytes caps every inbound HTTP request body at the server
// boundary. All ATC request bodies are small JSON; there are no uploads, so a
// single server-wide limit is safe.
const maxRequestBodyBytes int64 = httplimit.DefaultMaxBodyBytes

// openWindowsShell adapts the WinRM connection plugin's interactive PowerShell
// stream to the terminal session the websocket hub streams to the browser.
// WinRM has no PTY, so the session's resize is an honest no-op.
func openWindowsShell(ctx context.Context, facts plugin.HostFacts) (terminal.PTYSession, error) {
	return terminal.OpenWinRMPowerShellSession(ctx, func(ctx context.Context) (terminal.WinRMStream, error) {
		stream, err := winrmconn.New().OpenPowerShellStream(ctx, facts)
		if err != nil {
			return nil, err
		}
		return stream, nil
	})
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "proxy" {
		if err := proxy.Run(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "proxy error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	port := flag.Int("port", 8080, "HTTP and WebSocket server port")
	dbFlag := flag.String("db", "", "Path to hosts-cache.sqlite (use :memory: for in-memory mode). Empty = ATC_DB_PATH or auto-detected from the repo root.")
	flag.Parse()

	log.Printf("Starting Air Traffic Control Go Core Daemon on port %d...", *port)

	// Trap SIGINT/SIGTERM once. Background loops that must stop with the
	// daemon select on this context, and it drives the shutdown sequence at
	// the end of main.
	shutdownCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	sshManager := ssh.NewClientManager()
	runner := &sshWithLocalFallbackRunner{sshMgr: sshManager}
	podmanMgr := podman.NewManager(runner, ssh.Config{Host: "127.0.0.1", Port: 22, User: "root"})
	hub := websocket.NewHub()
	go hub.Run()

	// Ticker for live telemetry broadcasts based on authentic kernel load.
	// It stops with the shutdown context instead of spinning after exit.
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-shutdownCtx.Done():
				return
			case <-ticker.C:
				l1, _ := readProcLoadAvg()
				telem := map[string]interface{}{
					"type": "telemetry_tick",
					"data": map[string]interface{}{
						"cpuUsage":  fmt.Sprintf("%.1f%%", l1*10.0),
						"timestamp": time.Now().Format(time.RFC3339),
					},
				}
				hub.BroadcastJSON(telem)
			}
		}
	}()

	// ResolveDBPath special-cases ":memory:" and otherwise finds the real
	// hosts-cache.sqlite, so both the in-memory and file modes open correctly
	// (hostcache.Open("") would fail with an empty-path error).
	hostStore, err := hostcache.Open(plugin.ResolveDBPath(*dbFlag))
	if err != nil {
		log.Fatalf("Failed to open host cache: %v", err)
	}

	// Time-series metrics history. Samples live in their own SQLite file next
	// to the host cache (or in memory when the host cache is) and are written
	// by a sampler that only reads already-cached telemetry. A failure here is
	// logged, never fatal: history is an add-on, not a startup requirement.
	metricsStore, metricsDone := startMetrics(shutdownCtx, hostStore)

	// Verify (and if necessary rebuild) the managed Ansible virtualenv before
	// serving requests. Vault decryption and playbook runs exec ansible-vault /
	// ansible-playbook out of data/ansible-venv, so a venv that was created on
	// another host (stale shebangs and a dangling bin/python) would make every
	// SSH secret resolution fail with ENOENT. A failure here is logged loudly
	// rather than fatal: the coordinator still serves non-Ansible views, and
	// Settings → Ansible Engine reports the environment as uninstalled.
	repoRoot := ansqueue.ResolveWorkDir()
	if venvDir, err := ansibleapi.EnsureAnsibleVenv(repoRoot); err != nil {
		log.Printf("ansible environment bootstrap failed: %v", err)
	} else {
		log.Printf("ansible environment ready at %s", venvDir)
	}

	// Periodically snapshot the in-memory cache to disk (300s ticker). In file
	// mode Backup is a no-op, so this is safe to run unconditionally.
	updater := NewHostDataUpdater(300 * time.Second)
	updater.SetStore(hostStore)
	updater.Start()

	mux, pluginAPI, services := newServerMux(hub, podmanMgr, *dbFlag, hostStore)
	services.updater = updater
	services.hostStore = hostStore
	services.metrics = metricsStore
	services.metricsDone = metricsDone

	// Webhook subscriptions for external integrations share the auth SQLite
	// database and are delivered by one background dispatcher. Without a
	// database handle the notifier keeps its single-webhook behavior.
	var onAlertPayload func(alertnotify.Payload)
	if db := hostStore.SQLDB(); db != nil {
		webhookStore := &webhooks.SQLStore{DB: db}
		if err := webhookStore.EnsureSchema(); err != nil {
			log.Printf("webhooks disabled: %v", err)
		} else {
			dispatcher := &webhooks.Dispatcher{Store: webhookStore}
			dispatcher.Run(shutdownCtx)
			webhooks.NewAPI(webhooks.APIOptions{Store: webhookStore}).Register(mux)
			if subs, err := webhookStore.List(shutdownCtx); err != nil {
				log.Printf("webhooks: could not count subscriptions: %v", err)
			} else {
				log.Printf("webhooks: %d subscription(s)", len(subs))
			}
			onAlertPayload = func(payload alertnotify.Payload) {
				if len(payload.Active) > 0 {
					dispatcher.Enqueue(webhooks.EventAlertFired, payload.Active)
				}
				if len(payload.Resolved) > 0 {
					dispatcher.Enqueue(webhooks.EventAlertResolved, payload.Resolved)
				}
			}
		}
	}

	// Alert webhook delivery and history recording run next to the alerts
	// API: they snapshot the same read-only evaluation, only POST transitions
	// and append them to the shared history store. No host is touched.
	startAlertNotifier(shutdownCtx, hostStore, pluginAPI.SettingsStore(), services.alertHistory, onAlertPayload)

	// Mount the read-only metrics history API outside newServerMux so the
	// metrics store stays an optional companion of the host cache.
	if metricsStore != nil {
		if metricsAPI, err := metrics.NewAPI(metrics.Options{Store: metricsStore}); err != nil {
			log.Printf("metrics API disabled: %v", err)
		} else {
			metricsAPI.Register(mux)
		}
	}

	// Capacity forecasts read the same metrics history; they are an optional
	// add-on, so a construction error only disables the route.
	if metricsStore != nil {
		if forecastAPI, err := forecast.NewAPI(forecast.Options{Store: metricsStore}); err != nil {
			log.Printf("forecast API disabled: %v", err)
		} else {
			forecastAPI.Register(mux)
		}
	}

	// Authentication & RBAC. Sessions and local accounts live next to the
	// host cache; OIDC/RBAC configuration comes from the auth/oidc settings
	// page and the client secret from the vault (or environment). The
	// middleware wraps every /api and /ws request but leaves the SPA assets
	// reachable so the login screen always loads.
	authAPI, err := auth.New(auth.Options{
		DB:       hostStore.SQLDB(),
		Settings: settingsframework.NewStoreAdapter(pluginAPI.SettingsStore()),
		ResolveSecret: func(ctx context.Context, name string) (string, error) {
			secret, err := secrets.Resolve(ctx, name)
			if err != nil {
				return "", err
			}
			return secret.Value, nil
		},
	})
	if err != nil {
		log.Fatalf("Failed to initialize authentication: %v", err)
	}
	if err := authAPI.BootstrapFromEnv(shutdownCtx); err != nil {
		log.Printf("auth bootstrap failed: %v", err)
	}
	authAPI.Register(mux)
	authAPI.Start(shutdownCtx)

	// Collections work is derived from the shutdown context (through its own
	// cancellable child) so SIGINT/SIGTERM aborts ansible-galaxy subprocesses
	// instead of letting them outlive the daemon.
	collectionsCtx, cancelCollections := context.WithCancel(shutdownCtx)
	services.collections = cancelCollections

	// Keep the controller's Galaxy collections in sync with what the
	// coordinator can do: baseline catalog first, then anything a detected host
	// capability needs (wired into the plugin probe path). Operator opt-outs and
	// the version cache live in global_settings, so a deliberate removal sticks.
	collectionMgr := collections.New(ansqueue.ResolveWorkDir())
	collectionMgr.SetStateStore(plugin.GlobalSettingsStore())
	collections.SetDefault(collectionMgr)
	plugin.SetCollectionsManager(collectionMgr)
	go func() {
		ctx, cancel := context.WithTimeout(collectionsCtx, 30*time.Minute)
		defer cancel()
		if installed := collectionMgr.EnsureCatalog(ctx); len(installed) > 0 {
			log.Printf("ansible collections: installed baseline catalog entries: %v", installed)
		}
	}()

	// Opt-in weekly upgrade pass. It no-ops unless the operator enabled it, and
	// it skips pinned and disabled collections.
	go runCollectionUpdater(collectionsCtx, collectionUpdateInterval, func(ctx context.Context) {
		collectionMgr.MaybeAutoUpdate(ctx)
	})

	log.Printf("Air Traffic Control backend listening on :%d", *port)

	// Initialize and start the background cache manager (3s interval). It must
	// use the resolvers and probe cache that the plugin API actually wired up
	// (a fresh APIOptions literal leaves them nil and the manager nil-panics on
	// its first tick). Skip it entirely when no node resolver is available.
	nodeResolver := pluginAPI.NodeResolver()
	runnerResolver := pluginAPI.RunnerResolver()
	if nodeResolver != nil && runnerResolver != nil {
		configureSectionRefresh(pluginAPI, os.Getenv("ATC_SECTION_REFRESH_INTERVAL"), os.Getenv("ATC_SECTION_REFRESH_DISABLE"))
		cacheMgr := cache.NewCacheManager(hostStore, nodeResolver, runnerResolver, pluginAPI.Cache())
		cacheMgr.SetSectionReader(pluginAPI.CacheSectionRead)
		cacheMgr.Start()
		services.cache = cacheMgr
	} else {
		log.Printf("background cache manager disabled: no node resolver available")
	}

	srv := newHTTPServer(
		fmt.Sprintf(":%d", *port),
		withSecurityHeaders(authAPI.Middleware(auditapi.Middleware(services.auditStore, httplimit.BodyLimit(mux, maxRequestBodyBytes)))),
	)
	if err := serveAndShutdown(shutdownCtx, srv, hub, services); err != nil {
		log.Fatalf("Server stopped: %v", err)
	}
}

// shutdownTimeout bounds the graceful shutdown sequence. http.Server.Shutdown
// does not track hijacked websocket connections, so hub.Close must run as part
// of it, but neither step may hang the daemon when a handler is stuck.
const shutdownTimeout = 10 * time.Second

// collectionUpdateInterval is how often the opt-in collection upgrade pass
// runs. MaybeAutoUpdate itself skips the pass unless the operator enabled it
// and a week has elapsed since the last one.
const collectionUpdateInterval = 6 * time.Hour

// runCollectionUpdater runs update immediately and then once per tick until
// ctx is done. It is extracted from main so the loop's cancellation is
// testable: a plain `<-ticker.C` loop would survive SIGINT/SIGTERM.
func runCollectionUpdater(ctx context.Context, interval time.Duration, update func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		// A hung ansible-galaxy run must not outlive the daemon either, so the
		// per-pass deadline derives from ctx instead of context.Background().
		passCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		update(passCtx)
		cancel()

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// stopper is a long-lived background service with an idempotent Stop.
type stopper interface{ Stop() }

// closer releases a resource. Close must be idempotent.
type closer interface{ Close() error }

// daemonServices collects the services started outside the HTTP server's own
// lifecycle so shutdown can stop every one of them exactly once, in order.
// Fields are nil when a service was not started (for example cron when no host
// store is configured).
type daemonServices struct {
	cron        stopper
	digest      stopper
	cache       stopper
	agent       stopper
	solConsole  *solconsole.Manager
	sshPool     closer
	collections context.CancelFunc
	updater     stopper
	metrics     closer
	// metricsDone is closed when the metrics sampler goroutine exits. It is
	// nil when metrics history is disabled.
	metricsDone <-chan struct{}
	hostStore   closer
	// alertHistory persists alert transitions. Nil when history is disabled.
	alertHistory *alertsapi.HistoryStore
	// approvalStore persists high-risk change approvals and policy. Nil when disabled.
	approvalStore *approval.Store
	// auditStore records mutating API requests. Nil when the audit log is
	// disabled; the middleware then passes through and /api/audit answers 503.
	auditStore *auditapi.Store
	// vmTemplates stores golden VM templates. Nil when the API is disabled.
	vmTemplates *vmtemplates.Store
	// profiles stores host profiles and assignments. Nil when the API is disabled.
	profiles *profiles.Store
	// gitops stores desired-state manifest revisions and reconciliation runs. Nil when disabled.
	gitops *gitops.Store
	// federation stores peer registrations and outbound tokens. Nil when disabled.
	federation *federation.Store
}

// cleanupStep is one bounded shutdown action.
type cleanupStep struct {
	name string
	stop func() error
}

// runCleanupSteps runs steps in order under ctx. A step whose stop outlives ctx
// is abandoned (logged, not fatal) and later steps are skipped, so a wedged
// service can never hold shutdown open past its budget.
func runCleanupSteps(ctx context.Context, steps []cleanupStep) {
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			log.Printf("graceful shutdown: skipping %s: %v", step.name, err)
			return
		}
		done := make(chan error, 1)
		go func(stop func() error) { done <- stop() }(step.stop)
		select {
		case err := <-done:
			if err != nil {
				log.Printf("graceful shutdown: %s: %v", step.name, err)
			}
		case <-ctx.Done():
			log.Printf("graceful shutdown: %s did not stop before the shutdown timeout: %v", step.name, ctx.Err())
			return
		}
	}
}

// stopBackground stops the services that back HTTP handlers. It runs before
// the HTTP server finishes draining so cron runs are cancelled and probes stop
// while handlers can still use them.
func (d *daemonServices) stopBackground(ctx context.Context) {
	if d == nil {
		return
	}
	runCleanupSteps(ctx, []cleanupStep{
		{"cron scheduler", func() error {
			if d.cron != nil {
				d.cron.Stop()
			}
			return nil
		}},
		{"digest scheduler", func() error {
			if d.digest != nil {
				d.digest.Stop()
			}
			return nil
		}},
		{"cache manager", func() error {
			if d.cache != nil {
				d.cache.Stop()
			}
			return nil
		}},
		{"agent transport", func() error {
			if d.agent != nil {
				d.agent.Stop()
			}
			return nil
		}},
		{"sol console manager", func() error {
			if d.solConsole != nil {
				return d.solConsole.Shutdown()
			}
			return nil
		}},
		{"ssh client pool", func() error {
			if d.sshPool != nil {
				return d.sshPool.Close()
			}
			return nil
		}},
		{"collections updater", func() error {
			if d.collections != nil {
				d.collections()
			}
			return nil
		}},
		{"host data updater", func() error {
			if d.updater != nil {
				d.updater.Stop()
			}
			return nil
		}},
	})
}

// closeStore closes the daemon's SQLite stores. It runs only after HTTP
// handlers have drained, so no in-flight request can observe a closed store.
func (d *daemonServices) closeStore(ctx context.Context) {
	if d == nil {
		return
	}
	// The sampler writes into the metrics store, so let it exit first (it
	// stops on the cancelled shutdown context) before closing that store.
	if d.metricsDone != nil {
		select {
		case <-d.metricsDone:
		case <-ctx.Done():
		}
	}
	runCleanupSteps(ctx, []cleanupStep{
		{"metrics store", func() error {
			if d.metrics != nil {
				return d.metrics.Close()
			}
			return nil
		}},
		{"alert history", func() error {
			if d.alertHistory != nil {
				return d.alertHistory.Close()
			}
			return nil
		}},
		{"host cache", func() error {
			if d.hostStore != nil {
				return d.hostStore.Close()
			}
			return nil
		}},
		{"approval store", func() error {
			if d.approvalStore != nil {
				return d.approvalStore.Close()
			}
			return nil
		}},
		{"audit store", func() error {
			if d.auditStore != nil {
				return d.auditStore.Close()
			}
			return nil
		}},
		{"vm templates store", func() error {
			if d.vmTemplates != nil {
				return d.vmTemplates.Close()
			}
			return nil
		}},
		{"host profiles store", func() error {
			if d.profiles != nil {
				return d.profiles.Close()
			}
			return nil
		}},
		{"gitops store", func() error {
			if d.gitops != nil {
				return d.gitops.Close()
			}
			return nil
		}},
		{"federation store", func() error {
			if d.federation != nil {
				return d.federation.Close()
			}
			return nil
		}},
	})
}

// Stop runs the whole cleanup sequence: background services first, host cache
// last.
func (d *daemonServices) Stop(ctx context.Context) {
	d.stopBackground(ctx)
	d.closeStore(ctx)
}

// serveAndShutdown serves srv until ctx is done or the listener fails, then
// runs a bounded shutdown. A signal-driven stop returns nil; only an
// unexpected serve error (for example the port already being in use) is
// reported.
func serveAndShutdown(ctx context.Context, srv *http.Server, hub *websocket.Hub, services *daemonServices) error {
	return serveAndShutdownListener(ctx, srv, nil, hub, services)
}

// serveAndShutdownListener is serveAndShutdown with an explicit listener so
// tests can bind an ephemeral loopback port. A nil listener makes srv bind its
// own Addr.
func serveAndShutdownListener(ctx context.Context, srv *http.Server, ln net.Listener, hub *websocket.Hub, services *daemonServices) error {
	serveErr := make(chan error, 1)
	go func() {
		if ln != nil {
			serveErr <- srv.Serve(ln)
			return
		}
		serveErr <- srv.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	// Best-effort bounded shutdown: failures are logged rather than turned
	// into a non-zero exit, because the process is going away anyway.
	shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	// Start the HTTP drain first: Shutdown closes the listener (no new
	// connections or requests) and then waits for in-flight handlers. Running
	// it in the background lets the hub and background services be stopped
	// within the same budget instead of queueing behind a stuck handler.
	httpDone := make(chan error, 1)
	go func() { httpDone <- srv.Shutdown(shutCtx) }()

	if err := closeHub(shutCtx, hub); err != nil {
		log.Printf("graceful shutdown: websocket hub: %v", err)
	}

	services.stopBackground(shutCtx)

	select {
	case err := <-httpDone:
		if err != nil {
			log.Printf("graceful shutdown: http server: %v", err)
		}
	case <-shutCtx.Done():
		log.Printf("graceful shutdown: http server did not stop before the shutdown timeout: %v", shutCtx.Err())
	}

	// Close the store last, only once handlers have drained.
	services.closeStore(shutCtx)

	// Drain the serve goroutine so a clean stop is observed before returning.
	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-shutCtx.Done():
	}
	return nil
}

// closeHub closes the hub without letting a wedged Run block shutdown past
// ctx. Hub.Close is idempotent, so an already-closed hub returns immediately.
func closeHub(ctx context.Context, hub *websocket.Hub) error {
	if hub == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		hub.Close()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// HostDataUpdater periodically refreshes host data in the background
type HostDataUpdater struct {
	store    interface{} // hostcache.Store pointer (stored as interface{} to avoid import cycles)
	interval time.Duration
	stop     chan struct{}
	wg       sync.WaitGroup
}

// NewHostDataUpdater creates a new background updater
func NewHostDataUpdater(interval time.Duration) *HostDataUpdater {
	return &HostDataUpdater{
		interval: interval,
		stop:     make(chan struct{}),
	}
}

// SetStore sets the cache store for periodic backups
func (u *HostDataUpdater) SetStore(store interface{}) {
	u.store = store
}

// Start begins background updates
func (u *HostDataUpdater) Start() {
	u.wg.Add(1)
	go func() {
		defer u.wg.Done()
		ticker := time.NewTicker(u.interval)
		defer ticker.Stop()

		// Run an initial backup immediately so the snapshot exists
		// without having to wait for the first ticker interval.
		if u.store != nil {
			if s, ok := u.store.(interface{ Backup() error }); ok {
				if err := s.Backup(); err != nil {
					log.Printf("host updater: backup error: %v", err)
				}
			}
		}

		for {
			select {
			case <-u.stop:
				if u.store != nil {
					if s, ok := u.store.(interface{ Backup() error }); ok {
						if err := s.Backup(); err != nil {
							log.Printf("host updater: backup error: %v", err)
						}
					}
				}
				return
			case <-ticker.C:
				// Backup in-memory store if available
				if u.store != nil {
					if s, ok := u.store.(interface{ Backup() error }); ok {
						if err := s.Backup(); err != nil {
							log.Printf("host updater: backup error: %v", err)
						}
					}
				}
				// TODO: Implement actual host data refresh
				// This would call probe functions and update the cache
			}
		}
	}()
}

// Stop stops background updates gracefully
func (u *HostDataUpdater) Stop() {
	close(u.stop)
	u.wg.Wait()
}

// Ensure import is available
var _ = sync.WaitGroup{}
