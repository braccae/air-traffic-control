package cloudflaremesh

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func meshFacts() plugin.HostFacts {
	return plugin.HostFacts{
		NodeID:           "node-1",
		OSFamily:         "linux",
		HostRoute:        "100.96.1.5",
		ActiveConnection: SettingsPageID,
		ActiveElevation:  "elevation/run0",
		ActivePackage:    "package/apt",
		Overrides:        map[string]string{},
	}
}

func lastStep(t *testing.T, spec plugin.TaskSpec) plugin.TaskStep {
	t.Helper()
	if len(spec.Steps) == 0 {
		t.Fatalf("task %q has no steps", spec.Name)
	}
	return spec.Steps[len(spec.Steps)-1]
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

func TestCompileAPIActions(t *testing.T) {
	t.Setenv(EnvAPIToken, "queue-secret-token")
	t.Setenv(EnvAccountID, "acct-123")

	cases := []struct {
		action string
		opts   map[string]any
		method string
		path   string
		body   map[string]any
	}{
		{"node_create", map[string]any{"name": "web", "ha": true}, "POST", "/warp_connector", map[string]any{"name": "web", "ha": true}},
		{"node_rename", map[string]any{"nodeId": "node-1", "name": "web2"}, "PATCH", "/warp_connector/node-1", map[string]any{"name": "web2"}},
		{"node_delete", map[string]any{"nodeId": "node-1"}, "DELETE", "/warp_connector/node-1", nil},
		{"node_failover", map[string]any{"nodeId": "node-1", "clientId": "client-1"}, "PUT", "/warp_connector/node-1/failover", map[string]any{"client_id": "client-1"}},
		{"route_create", map[string]any{"nodeId": "node-1", "network": "10.0.0.0/24", "comment": "staging", "virtualNetworkId": "vnet-1"}, "POST", "/teamnet/routes", map[string]any{"tunnel_id": "node-1", "network": "10.0.0.0/24", "comment": "staging", "virtual_network_id": "vnet-1"}},
		{"route_update", map[string]any{"routeId": "route-1", "comment": "updated"}, "PATCH", "/teamnet/routes/route-1", map[string]any{"comment": "updated"}},
		{"route_delete", map[string]any{"routeId": "route-1"}, "DELETE", "/teamnet/routes/route-1", nil},
		{"hostname_route_create", map[string]any{"nodeId": "node-1", "hostname": "wiki.internal.local"}, "POST", "/zerotrust/routes/hostname", map[string]any{"hostname": "wiki.internal.local", "tunnel_id": "node-1", "match_type": "suffix"}},
		{"hostname_route_delete", map[string]any{"routeId": "hr-1"}, "DELETE", "/zerotrust/routes/hostname/hr-1", nil},
	}

	p := New()
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			spec, err := p.Compile(meshFacts(), tc.action, tc.opts)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}

			guard := spec.Steps[0]
			if guard.Module != "ansible.builtin.assert" || guard.DelegateTo != "localhost" {
				t.Fatalf("first step is not a controller-side assert: %+v", guard)
			}

			step := lastStep(t, spec)
			if step.Module != "ansible.builtin.uri" {
				t.Fatalf("last step module = %q", step.Module)
			}
			if step.DelegateTo != "localhost" {
				t.Fatalf("delegateTo = %q, want localhost", step.DelegateTo)
			}
			if !step.NoLog {
				t.Fatalf("API step must be no_log")
			}
			wantURL := "https://api.cloudflare.com/client/v4/accounts/acct-123" + tc.path
			if step.Params["url"] != wantURL {
				t.Fatalf("url = %v, want %s", step.Params["url"], wantURL)
			}
			if step.Params["method"] != tc.method {
				t.Fatalf("method = %v", step.Params["method"])
			}
			headers, ok := step.Params["headers"].(map[string]any)
			if !ok {
				t.Fatalf("headers = %T", step.Params["headers"])
			}
			auth, _ := headers["Authorization"].(string)
			if !strings.Contains(auth, "lookup('env', '"+EnvAPIToken+"')") {
				t.Fatalf("authorization header = %q", auth)
			}
			if tc.body != nil {
				if !reflect.DeepEqual(step.Params["body"], tc.body) {
					t.Fatalf("body = %#v, want %#v", step.Params["body"], tc.body)
				}
				if step.Params["body_format"] != "json" {
					t.Fatalf("body_format = %v", step.Params["body_format"])
				}
			}
			// The token value itself is never embedded in a compiled task.
			if raw := mustJSON(t, spec); strings.Contains(raw, "queue-secret-token") {
				t.Fatalf("compiled task leaked the token: %s", raw)
			}
		})
	}
}

func TestCompileHostActions(t *testing.T) {
	t.Setenv(EnvConnectorToken, "connector-secret")

	cases := []struct {
		action     string
		opts       map[string]any
		module     string
		argv       []string
		noLog      bool
		checkParam func(t *testing.T, params map[string]any)
	}{
		{"verify_connection", nil, "ansible.builtin.command", []string{"warp-cli", "--accept-tos", "status"}, false, nil},
		{"connect", nil, "ansible.builtin.command", []string{"warp-cli", "--accept-tos", "connect"}, false, nil},
		{"disconnect", nil, "ansible.builtin.command", []string{"warp-cli", "--accept-tos", "disconnect"}, false, nil},
		{"restart_client", map[string]any{"service": "warp-svc.service"}, "ansible.builtin.systemd_service", nil, false, func(t *testing.T, params map[string]any) {
			if params["name"] != "warp-svc.service" || params["state"] != "restarted" {
				t.Fatalf("params = %#v", params)
			}
		}},
		{"enable_ip_forwarding", nil, "ansible.builtin.copy", nil, false, func(t *testing.T, params map[string]any) {
			if params["dest"] != "/etc/sysctl.d/99-zzz-cloudflare-warp-connector.conf" {
				t.Fatalf("dest = %v", params["dest"])
			}
			if !strings.Contains(params["content"].(string), "net.ipv4.ip_forward = 1") {
				t.Fatalf("content = %v", params["content"])
			}
		}},
	}

	p := New()
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			spec, err := p.Compile(meshFacts(), tc.action, tc.opts)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			step := spec.Steps[0]
			if step.Module != tc.module {
				t.Fatalf("module = %q, want %q", step.Module, tc.module)
			}
			if step.DelegateTo != "" {
				t.Fatalf("host step delegated to %q", step.DelegateTo)
			}
			if step.NoLog != tc.noLog {
				t.Fatalf("noLog = %v", step.NoLog)
			}
			if tc.argv != nil {
				got, _ := step.Params["argv"].([]string)
				if !reflect.DeepEqual(got, tc.argv) {
					t.Fatalf("argv = %#v, want %#v", got, tc.argv)
				}
			}
			if tc.checkParam != nil {
				tc.checkParam(t, step.Params)
			}
		})
	}
}

func TestCompileEnroll(t *testing.T) {
	t.Setenv(EnvConnectorToken, "connector-secret")
	spec, err := New().Compile(meshFacts(), "enroll", map[string]any{"install": true, "connect": true})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	if spec.Steps[0].Module != "ansible.builtin.assert" {
		t.Fatalf("first step = %+v", spec.Steps[0])
	}
	var modules []string
	for _, step := range spec.Steps {
		modules = append(modules, step.Module)
	}
	want := []string{"ansible.builtin.assert", "ansible.builtin.package", "ansible.builtin.systemd_service", "ansible.builtin.command", "ansible.builtin.command", "ansible.builtin.command"}
	if !reflect.DeepEqual(modules, want) {
		t.Fatalf("modules = %v, want %v", modules, want)
	}

	register := spec.Steps[3]
	if !register.NoLog {
		t.Fatalf("connector registration must be no_log")
	}
	argv, _ := register.Params["argv"].([]string)
	if len(argv) == 0 || !strings.Contains(argv[len(argv)-1], "lookup('env', '"+EnvConnectorToken+"')") {
		t.Fatalf("register argv = %#v", argv)
	}

	mask, ok := spec.SecretsMasked["connectorToken"]
	if !ok || !strings.Contains(mask, EnvConnectorToken) {
		t.Fatalf("secretsMasked = %#v", spec.SecretsMasked)
	}
	if raw := mustJSON(t, spec); strings.Contains(raw, "connector-secret") {
		t.Fatalf("compiled enroll task leaked the connector token: %s", raw)
	}
}

func TestCompileEnrollSkipsInstallAndConnect(t *testing.T) {
	spec, err := New().Compile(meshFacts(), "enroll", map[string]any{"install": false, "connect": false})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	// assert + register + status
	if len(spec.Steps) != 3 {
		t.Fatalf("steps = %d, want 3: %+v", len(spec.Steps), spec.Steps)
	}
}

func TestCompileLeave(t *testing.T) {
	spec, err := New().Compile(meshFacts(), "leave", nil)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if len(spec.Steps) != 2 {
		t.Fatalf("steps = %+v", spec.Steps)
	}

	withRemoval, err := New().Compile(meshFacts(), "leave", map[string]any{"removeClient": true})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if len(withRemoval.Steps) != 4 {
		t.Fatalf("steps = %+v", withRemoval.Steps)
	}
	if withRemoval.Steps[2].Module != "ansible.builtin.systemd_service" || withRemoval.Steps[3].Module != "ansible.builtin.package" {
		t.Fatalf("removal steps = %+v", withRemoval.Steps[2:])
	}
}

func TestCompileRejectsInvalidOptions(t *testing.T) {
	t.Setenv(EnvAPIToken, "token")
	t.Setenv(EnvAccountID, "acct-123")

	cases := []struct {
		action string
		opts   map[string]any
		want   string
	}{
		{"nope", nil, "unsupported cloudflare mesh action"},
		{"node_create", map[string]any{}, `missing required option "name"`},
		{"node_delete", map[string]any{"nodeId": "bad id;rm"}, "unsupported characters"},
		{"route_create", map[string]any{"nodeId": "node-1", "network": "not-a-cidr"}, "not a valid CIDR"},
		{"route_update", map[string]any{"routeId": "route-1"}, "at least one"},
		{"hostname_route_create", map[string]any{"nodeId": "node-1", "hostname": "bad host!"}, "not a valid hostname"},
		{"restart_client", map[string]any{"service": "warp-svc; rm -rf /"}, "not a valid unit name"},
		{"hostname_route_create", map[string]any{"nodeId": "node-1", "hostname": "ok.internal", "matchType": "nope"}, `is not in allowed enum`},
	}

	p := New()
	for _, tc := range cases {
		_, err := p.Compile(meshFacts(), tc.action, tc.opts)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want %q", tc.action, err, tc.want)
		}
	}
}

func TestCompileAPIActionRequiresEnvironmentToken(t *testing.T) {
	t.Setenv(EnvAPIToken, "")
	t.Setenv(EnvAPITokenAlias, "")
	t.Setenv(EnvAccountID, "acct-123")

	_, err := New().Compile(meshFacts(), "node_delete", map[string]any{"nodeId": "node-1"})
	if err == nil || !strings.Contains(err.Error(), EnvAPIToken) {
		t.Fatalf("err = %v", err)
	}
}

func TestCompileAPIActionRequiresAccount(t *testing.T) {
	t.Setenv(EnvAPIToken, "token")
	t.Setenv(EnvAccountID, "")

	_, err := New().Compile(meshFacts(), "node_delete", map[string]any{"nodeId": "node-1"})
	if err == nil || !strings.Contains(err.Error(), "account id") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompileTaskExtractsActionFromParams(t *testing.T) {
	t.Setenv(EnvAPIToken, "token")
	t.Setenv(EnvAccountID, "acct-123")

	spec, err := New().CompileTask(context.Background(), meshFacts(), plugin.TaskRequest{
		Type:     plugin.TaskTypePluginAction,
		NodeID:   "node-1",
		PluginID: SettingsPageID,
		Action:   "node_delete",
		Params:   map[string]any{"action": "node_delete", "nodeId": "node-1"},
	})
	if err != nil {
		t.Fatalf("CompileTask: %v", err)
	}
	if spec.Name == "" {
		t.Fatalf("empty task name")
	}

	if _, err := New().CompileTask(context.Background(), meshFacts(), plugin.TaskRequest{NodeID: "node-1"}); err == nil || !strings.Contains(err.Error(), "action is required") {
		t.Fatalf("err = %v", err)
	}
}

func TestActionsMatchManagementActions(t *testing.T) {
	p := New()
	legacy := p.Actions()
	rich := p.ManagementActions()
	if len(legacy) != len(rich) {
		t.Fatalf("legacy %d actions, rich %d", len(legacy), len(rich))
	}
	for i := range rich {
		if legacy[i].Name != rich[i].Name {
			t.Fatalf("action %d = %q, want %q", i, legacy[i].Name, rich[i].Name)
		}
	}
}

func TestContextMenuEntriesRequireCompatibleHost(t *testing.T) {
	p := New()
	if got := p.ContextMenuEntries(context.Background(), plugin.HostFacts{}); got != nil {
		t.Fatalf("entries for incompatible host = %+v", got)
	}
	entries := p.ContextMenuEntries(context.Background(), meshFacts())
	if len(entries) == 0 {
		t.Fatal("no context menu entries for a compatible host")
	}
}
