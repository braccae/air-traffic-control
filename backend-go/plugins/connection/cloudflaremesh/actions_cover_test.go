package cloudflaremesh

// Coverage tests for actions.go: the format-validation guards, the per-action
// option arms inside validateActionOptions, the CompileTask params fallback,
// requireAPI's error return for every API-backed action, the optional body
// fields and the unsupported-action tail of Compile. Everything runs offline:
// no Cloudflare API is ever contacted because these paths only compile tasks.

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

// setAPIEnv configures the account id and API token environment for a test.
func setAPIEnv(t *testing.T) {
	t.Helper()
	t.Setenv(EnvAccountID, "acct-123")
	t.Setenv(EnvAPIToken, "queue-secret-token")
	t.Setenv(EnvAPITokenAlias, "")
}

func TestValidationHelperGuards(t *testing.T) {
	cases := []struct {
		name string
		run  func() error
		want string
	}{
		{"identifier empty", func() error { return validateIdentifier("field", "   ") }, "is required"},
		{"identifier bad charset", func() error { return validateIdentifier("field", "bad value!") }, "unsupported characters"},
		{"identifier too long", func() error { return validateIdentifier("field", strings.Repeat("a", 129)) }, "unsupported characters"},
		{"cidr empty", func() error { return validateCIDR("network", "  ") }, "is required"},
		{"cidr parse error", func() error { return validateCIDR("network", "nope") }, "not a valid CIDR"},
		{"hostname empty", func() error { return validateHostname("hostname", "  ") }, "is required"},
		{"hostname invalid", func() error { return validateHostname("hostname", "bad host!") }, "not a valid hostname"},
		{"node name empty", func() error { return validateNodeName("name", "  ") }, "is required"},
		{"node name control char", func() error { return validateNodeName("name", "a\nb") }, "control characters"},
		{"node name too long", func() error { return validateNodeName("name", strings.Repeat("a", 101)) }, "control characters"},
		{"service empty", func() error { return validateServiceName("   ") }, "service is required"},
		{"service leading dash", func() error { return validateServiceName("-bad") }, "not a valid unit name"},
		{"service shell chars", func() error { return validateServiceName("a b") }, "not a valid unit name"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}

	if err := validateIdentifier("field", "node-1.web:eu_2"); err != nil {
		t.Fatalf("valid identifier rejected: %v", err)
	}
	if err := validateCIDR("network", "10.0.0.0/24"); err != nil {
		t.Fatalf("valid CIDR rejected: %v", err)
	}
	if err := validateHostname("hostname", "*.wiki.internal.local"); err != nil {
		t.Fatalf("valid hostname rejected: %v", err)
	}
	if err := validateNodeName("name", "web-server"); err != nil {
		t.Fatalf("valid node name rejected: %v", err)
	}
	if err := validateServiceName("warp-svc.service"); err != nil {
		t.Fatalf("valid service rejected: %v", err)
	}
}

func TestValidateActionOptionArms(t *testing.T) {
	cases := []struct {
		name   string
		action string
		opts   map[string]any
		want   string
	}{
		{"node_rename nodeId", "node_rename", map[string]any{"nodeId": "bad id!", "name": "ok"}, "unsupported characters"},
		{"node_failover nodeId", "node_failover", map[string]any{"nodeId": "bad id!", "clientId": "client-1"}, "unsupported characters"},
		{"route_create nodeId", "route_create", map[string]any{"nodeId": "bad id!", "network": "10.0.0.0/24"}, "unsupported characters"},
		{"route_update routeId", "route_update", map[string]any{"routeId": "bad id!", "network": "10.0.0.0/24"}, "unsupported characters"},
		{"route_update network", "route_update", map[string]any{"routeId": "route-1", "network": "nope"}, "not a valid CIDR"},
		{"route_create virtualNetworkId", "route_create", map[string]any{"nodeId": "node-1", "network": "10.0.0.0/24", "virtualNetworkId": "bad id!"}, "unsupported characters"},
		{"route_update virtualNetworkId", "route_update", map[string]any{"routeId": "route-1", "virtualNetworkId": "bad id!"}, "unsupported characters"},
		{"hostname_route_create nodeId", "hostname_route_create", map[string]any{"nodeId": "bad id!", "hostname": "ok.internal"}, "unsupported characters"},
	}

	p := New()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := p.Compile(meshFacts(), tc.action, tc.opts)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Compile err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCompileTaskReadsActionFromParams(t *testing.T) {
	setAPIEnv(t)

	spec, err := New().CompileTask(context.Background(), meshFacts(), plugin.TaskRequest{
		Params: map[string]any{"action": " node_create ", "name": "web"},
	})
	if err != nil {
		t.Fatalf("CompileTask: %v", err)
	}
	if spec.Name != "Create Cloudflare Mesh node web" {
		t.Fatalf("task name = %q", spec.Name)
	}
}

func TestCompileAPIRequiresAccountForEveryAPIAction(t *testing.T) {
	cases := []struct {
		action string
		opts   map[string]any
	}{
		{"node_create", map[string]any{"name": "web"}},
		{"node_rename", map[string]any{"nodeId": "node-1", "name": "web2"}},
		{"node_failover", map[string]any{"nodeId": "node-1", "clientId": "client-1"}},
		{"route_create", map[string]any{"nodeId": "node-1", "network": "10.0.0.0/24"}},
		{"route_update", map[string]any{"routeId": "route-1", "comment": "updated"}},
		{"route_delete", map[string]any{"routeId": "route-1"}},
		{"hostname_route_create", map[string]any{"nodeId": "node-1", "hostname": "wiki.internal.local"}},
		{"hostname_route_delete", map[string]any{"routeId": "hr-1"}},
	}

	p := New()
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			t.Setenv(EnvAccountID, "")
			t.Setenv(EnvAPIToken, "queue-secret-token")
			_, err := p.Compile(meshFacts(), tc.action, tc.opts)
			if err == nil || !strings.Contains(err.Error(), "account id") {
				t.Fatalf("Compile err = %v, want the account id error", err)
			}
		})
	}
}

func TestCompileAPIActionRequiresTokenThroughAction(t *testing.T) {
	t.Setenv(EnvAccountID, "acct-123")
	t.Setenv(EnvAPIToken, "")
	t.Setenv(EnvAPITokenAlias, "")

	_, err := New().Compile(meshFacts(), "node_create", map[string]any{"name": "web"})
	if err == nil || !strings.Contains(err.Error(), EnvAPIToken) {
		t.Fatalf("Compile err = %v, want the token error", err)
	}
}

func TestCompileAPIOptionalBodyFields(t *testing.T) {
	setAPIEnv(t)

	cases := []struct {
		name   string
		action string
		opts   map[string]any
		want   map[string]any
	}{
		{
			"route_update network",
			"route_update",
			map[string]any{"routeId": "route-1", "network": "10.0.0.0/24"},
			map[string]any{"network": "10.0.0.0/24"},
		},
		{
			"route_update virtual network",
			"route_update",
			map[string]any{"routeId": "route-1", "virtualNetworkId": "vnet-1"},
			map[string]any{"virtual_network_id": "vnet-1"},
		},
		{
			"hostname_route_create comment",
			"hostname_route_create",
			map[string]any{"nodeId": "node-1", "hostname": "wiki.internal.local", "comment": "wiki"},
			map[string]any{"hostname": "wiki.internal.local", "tunnel_id": "node-1", "match_type": "suffix", "comment": "wiki"},
		},
	}

	p := New()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := p.Compile(meshFacts(), tc.action, tc.opts)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			step := lastStep(t, spec)
			body, ok := step.Params["body"].(map[string]any)
			if !ok {
				t.Fatalf("body = %T", step.Params["body"])
			}
			if !reflect.DeepEqual(body, tc.want) {
				t.Fatalf("body = %#v, want %#v", body, tc.want)
			}
		})
	}
}

// TestCompileUnsupportedActionAfterValidation reaches the final unsupported
// return in Compile. Every real action name has a case, so the only way past
// ValidateAction without a case is a string that strings.EqualFold matches but
// strings.ToLower does not: U+017F LATIN SMALL LETTER LONG S folds to "s".
func TestCompileUnsupportedActionAfterValidation(t *testing.T) {
	p := New()
	action := "re\u017Ftart_client"

	if err := p.ValidateAction(meshFacts(), action, nil); err != nil {
		t.Fatalf("ValidateAction(%q) = %v, want nil", action, err)
	}
	_, err := p.Compile(meshFacts(), action, nil)
	if err == nil || !strings.Contains(err.Error(), "unsupported cloudflare mesh action") {
		t.Fatalf("Compile(%q) err = %v, want the unsupported-action error", action, err)
	}
}

func TestOptionReaderFallbacks(t *testing.T) {
	if got := optString(nil, "name", "fallback"); got != "fallback" {
		t.Fatalf("optString(nil) = %q", got)
	}
	if got := optString(map[string]any{"name": "   "}, "name", "fallback"); got != "fallback" {
		t.Fatalf("optString(blank) = %q", got)
	}
	if got := optString(map[string]any{"name": 42}, "name", "fallback"); got != "fallback" {
		t.Fatalf("optString(non-string) = %q", got)
	}
	if got := optBool(nil, "flag", true); !got {
		t.Fatalf("optBool(nil) = %v, want the default", got)
	}
	if got := optBool(map[string]any{"flag": "true"}, "flag", true); !got {
		t.Fatalf("optBool(wrong type) = %v, want the default", got)
	}
	if got := optBool(map[string]any{"flag": false}, "flag", true); got {
		t.Fatalf("optBool(false) = %v, want false", got)
	}
}
