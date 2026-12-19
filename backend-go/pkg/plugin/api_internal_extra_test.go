package plugin

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/collections"
)

// unitPlugin is a minimal Plugin implementation for internal unit tests.
type unitPlugin struct {
	meta       Meta
	compatible func(HostFacts) bool
	reqs       Requirements
	probe      func(context.Context, Runner, HostFacts) (Detection, error)
}

func (p *unitPlugin) Meta() Meta { return p.meta }

func (p *unitPlugin) Compatible(h HostFacts) bool {
	if p.compatible != nil {
		return p.compatible(h)
	}
	return true
}

func (p *unitPlugin) Requirements() Requirements { return p.reqs }

func (p *unitPlugin) Probe(ctx context.Context, r Runner, h HostFacts) (Detection, error) {
	if p.probe != nil {
		return p.probe(ctx, r, h)
	}
	return Detection{Detected: true, Status: "ONLINE"}, nil
}

type unitRunner struct{}

func (unitRunner) RunCommand(ctx context.Context, cmd string) (string, error) { return "", nil }

// swapDefaultRegistry installs a fresh process registry for one test and
// restores the previous one afterwards, so global-registry tests are isolated
// and repeatable under -count=N.
func swapDefaultRegistry(t *testing.T) *Registry {
	t.Helper()
	old := defaultRegistry
	reg := NewRegistry()
	defaultRegistry = reg
	t.Cleanup(func() { defaultRegistry = old })
	return reg
}

func TestBuildHostFacts(t *testing.T) {
	t.Run("all overrides from node json", func(t *testing.T) {
		nodeJSON := []byte(`{
			"nodeType": "windows",
			"privilegeMethod": "sudo",
			"apiPort": 8443,
			"apiUser": "admin",
			"authMethod": "password",
			"pluginOverrides": {"connection": "connection/ssh", "elevation": "elevation/sudo", "package": "package/apt", "extra": "x"},
			"overrides": {"region": "lab"}
		}`)
		facts, err := buildHostFacts("node-1", "10.0.0.9", "2222", "core", "100.64.0.1", "node-1.ts.net", "vault-7", nodeJSON)
		if err != nil {
			t.Fatalf("buildHostFacts: %v", err)
		}
		if facts.NodeID != "node-1" || facts.OSFamily != "windows" {
			t.Fatalf("unexpected identity facts: %+v", facts)
		}
		if facts.HostRoute != "100.64.0.1" {
			t.Errorf("HostRoute = %q, want tailscale IP", facts.HostRoute)
		}
		if facts.ActiveConnection != "connection/ssh" || facts.ActiveElevation != "elevation/sudo" || facts.ActivePackage != "package/apt" {
			t.Errorf("overrides not applied: %+v", facts)
		}
		want := map[string]string{
			"region":        "lab",
			"extra":         "x",
			"user":          "core",
			"ip":            "10.0.0.9",
			"host":          "10.0.0.9",
			"port":          "2222",
			"api_port":      "8443",
			"api_user":      "admin",
			"vaultSecretId": "vault-7",
			"authMethod":    "password",
			"connection":    "connection/ssh",
			"elevation":     "elevation/sudo",
			"package":       "package/apt",
		}
		for k, v := range want {
			if facts.Overrides[k] != v {
				t.Errorf("Overrides[%q] = %q, want %q", k, facts.Overrides[k], v)
			}
		}
	})

	t.Run("localhost defaults to local route", func(t *testing.T) {
		facts, err := buildHostFacts("local", "localhost", "", "", "", "", "", nil)
		if err != nil {
			t.Fatalf("buildHostFacts: %v", err)
		}
		if facts.HostRoute != "127.0.0.1" || facts.ActiveConnection != "connection/local" {
			t.Errorf("unexpected local facts: %+v", facts)
		}
		if facts.ActiveElevation != "elevation/run0" || facts.OSFamily != "linux" {
			t.Errorf("unexpected defaults: %+v", facts)
		}
	})

	t.Run("mesh provider selects the connection plugin", func(t *testing.T) {
		swapDefaultRegistry(t)
		if err := Register(&unitPlugin{meta: Meta{ID: "connection/fake-mesh", Kind: KindConnection, Name: "fake-mesh"}}); err != nil {
			t.Fatalf("Register: %v", err)
		}

		// 100.96.0.0/12 is both a Cloudflare Mesh range and inside Tailscale's
		// CGNAT range; the explicit provider must win over the 100.* heuristic.
		facts, err := buildHostFacts("n1", "100.96.1.5", "", "core", "", "", "", []byte(`{"overrides":{"mesh_provider":"fake-mesh"}}`))
		if err != nil {
			t.Fatalf("buildHostFacts: %v", err)
		}
		if facts.ActiveConnection != "connection/fake-mesh" {
			t.Fatalf("ActiveConnection = %q, want connection/fake-mesh", facts.ActiveConnection)
		}

		// An unregistered provider leaves the address heuristic untouched.
		facts, err = buildHostFacts("n2", "100.96.1.6", "", "core", "", "", "", []byte(`{"overrides":{"mesh_provider":"missing"}}`))
		if err != nil {
			t.Fatalf("buildHostFacts: %v", err)
		}
		if facts.ActiveConnection != "connection/tailscale" {
			t.Fatalf("ActiveConnection = %q, want the tailscale heuristic", facts.ActiveConnection)
		}
	})

	t.Run("router switch os family", func(t *testing.T) {
		facts, err := buildHostFacts("rtr", "10.0.0.2", "", "", "", "", "", []byte(`{"nodeType":"router_switch"}`))
		if err != nil {
			t.Fatalf("buildHostFacts: %v", err)
		}
		if facts.OSFamily != "router_switch" {
			t.Errorf("OSFamily = %q, want router_switch", facts.OSFamily)
		}
	})

	t.Run("explicit route wins and bad port is ignored", func(t *testing.T) {
		facts, err := buildHostFacts("n2", "", "not-a-port", "", "", "", "", []byte(`{
			"hostRoute": "192.168.1.2",
			"osFamily": "freebsd",
			"activeConnection": "connection/ssh",
			"activeElevation": "elevation/none",
			"activePackage": "package/apk"
		}`))
		if err != nil {
			t.Fatalf("buildHostFacts: %v", err)
		}
		if facts.HostRoute != "192.168.1.2" || facts.OSFamily != "freebsd" {
			t.Errorf("explicit fields not honored: %+v", facts)
		}
		if _, ok := facts.Overrides["port"]; ok {
			t.Errorf("unparsable port must not be persisted: %v", facts.Overrides)
		}
		if facts.ActiveConnection != "connection/ssh" || facts.ActiveElevation != "elevation/none" || facts.ActivePackage != "package/apk" {
			t.Errorf("explicit actives not honored: %+v", facts)
		}
	})

	t.Run("invalid node json falls back to columns", func(t *testing.T) {
		facts, err := buildHostFacts("n3", "10.0.0.3", "", "", "", "", "", []byte(`{not json`))
		if err != nil {
			t.Fatalf("buildHostFacts: %v", err)
		}
		if facts.HostRoute != "10.0.0.3" || facts.ActiveConnection != "connection/ssh" {
			t.Errorf("unexpected facts: %+v", facts)
		}
	})

	t.Run("no routable address is an error", func(t *testing.T) {
		if _, err := buildHostFacts("orphan", "", "", "", "", "", "", nil); err == nil {
			t.Fatal("expected an error for a node without any address")
		}
	})
}

type connStub struct {
	unitPlugin
	runner Runner
	err    error
}

func (c *connStub) NewRunner(h HostFacts) (Runner, error) { return c.runner, c.err }

func TestDefaultRunnerResolverBranches(t *testing.T) {
	reg := swapDefaultRegistry(t)
	resolver := &DefaultRunnerResolver{}
	ctx := context.Background()

	if _, err := resolver.ResolveRunner(ctx, HostFacts{HostRoute: "10.0.0.5"}); err == nil {
		t.Fatal("expected an error when no connection plugin is registered")
	}

	_ = reg.Register(&unitPlugin{meta: Meta{ID: "connection/plain", Kind: KindConnection, Name: "plain"}})
	if _, err := resolver.ResolveRunner(ctx, HostFacts{ActiveConnection: "connection/plain"}); err == nil {
		t.Fatal("expected an error for a connection plugin without NewRunner")
	}

	_ = reg.Register(&connStub{
		unitPlugin: unitPlugin{meta: Meta{ID: "connection/stub", Kind: KindConnection, Name: "stub"}},
		runner:     unitRunner{},
	})
	if got, err := resolver.ResolveRunner(ctx, HostFacts{ActiveConnection: "connection/stub"}); err != nil || got == nil {
		t.Fatalf("ResolveRunner(stub) = %v, %v", got, err)
	}

	_ = reg.Register(&connStub{
		unitPlugin: unitPlugin{meta: Meta{ID: "connection/local", Kind: KindConnection, Name: "local"}},
		runner:     unitRunner{},
	})
	if got, err := resolver.ResolveRunner(ctx, HostFacts{HostRoute: "127.0.0.1", ActiveConnection: "connection/missing"}); err != nil || got == nil {
		t.Fatalf("ResolveRunner(local fallback) = %v, %v", got, err)
	}

	_ = reg.Register(&connStub{
		unitPlugin: unitPlugin{meta: Meta{ID: "connection/ssh", Kind: KindConnection, Name: "ssh"}},
		runner:     unitRunner{},
	})
	if got, err := resolver.ResolveRunner(ctx, HostFacts{HostRoute: "10.0.0.5", ActiveConnection: "connection/missing"}); err != nil || got == nil {
		t.Fatalf("ResolveRunner(ssh fallback) = %v, %v", got, err)
	}

	_ = reg.Register(&connStub{
		unitPlugin: unitPlugin{meta: Meta{ID: "connection/fail", Kind: KindConnection, Name: "fail"}},
		err:        errors.New("dial boom"),
	})
	if _, err := resolver.ResolveRunner(ctx, HostFacts{ActiveConnection: "connection/fail"}); err == nil {
		t.Fatal("expected NewRunner error to propagate")
	}
}

func TestProbeCacheExpiryAndInvalidation(t *testing.T) {
	c := NewProbeCache()
	if _, ok := c.Get("n", "p"); ok {
		t.Fatal("empty cache returned a hit")
	}

	c.Set("n", "p", KindContainer, Detection{Detected: true})
	if det, ok := c.Get("n", "p"); !ok || !det.Detected {
		t.Fatalf("Get after Set = %+v, %v", det, ok)
	}

	// Force expiry instead of sleeping through a whole TTL.
	c.mu.Lock()
	entry := c.entries["n:p"]
	entry.expiresAt = time.Now().Add(-time.Minute)
	c.entries["n:p"] = entry
	c.mu.Unlock()
	if _, ok := c.Get("n", "p"); ok {
		t.Fatal("expired entry returned a hit")
	}

	c.Set("n", "a", KindStorage, Detection{})
	c.Set("n", "b", KindStorage, Detection{})
	c.Set("other", "a", KindStorage, Detection{})
	c.Invalidate("n")
	if _, ok := c.Get("n", "a"); ok {
		t.Fatal("Invalidate(node) kept a node entry")
	}
	if _, ok := c.Get("other", "a"); !ok {
		t.Fatal("Invalidate(node) dropped another node's entry")
	}
	c.Invalidate("all")
	if _, ok := c.Get("other", "a"); ok {
		t.Fatal("Invalidate(all) kept an entry")
	}
}

func TestDedupeCollections(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"nil", nil, []string{}},
		{"blanks aliases duplicates", []string{"", "ansible.builtin", " community.general ", "community.general", "ansible.posix"}, []string{"community.general", "ansible.posix"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := dedupeCollections(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("dedupeCollections(%v) = %v, want %v", tc.in, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("dedupeCollections(%v) = %v, want %v", tc.in, got, tc.want)
				}
			}
		})
	}
}

func TestEnsureCollections(t *testing.T) {
	var nilAPI *API
	nilAPI.ensureCollections(&unitPlugin{}, Detection{Detected: true}, HostFacts{})

	// No manager and no detection: both early returns.
	ensureCollectionsWith(nil, &unitPlugin{meta: Meta{ID: "container/podman"}}, Detection{Detected: true}, HostFacts{})
	mgr := collections.New(t.TempDir())
	ensureCollectionsWith(mgr, &unitPlugin{meta: Meta{ID: "container/podman"}}, Detection{Detected: false}, HostFacts{})
	ensureCollectionsWith(mgr, nil, Detection{Detected: true}, HostFacts{})

	installed := make(chan string, 4)
	mgr.SetGalaxyRunner(func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 2 && args[0] == "collection" && args[1] == "install" {
			installed <- args[2]
		}
		return "{}", nil
	})
	p := &unitPlugin{
		meta: Meta{ID: "container/podman", Kind: KindContainer},
		reqs: Requirements{ControllerCollections: []string{"community.general", "ansible.builtin", "community.general"}},
	}
	(&API{collections: mgr}).ensureCollections(p, Detection{Detected: true}, HostFacts{OSFamily: "windows"})

	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		select {
		case name := <-installed:
			seen[name] = true
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for installs, saw %v", seen)
		}
	}
	for _, want := range []string{"containers.podman", "community.general", "ansible.windows"} {
		if !seen[want] {
			t.Errorf("expected %s to be installed, saw %v", want, seen)
		}
	}

	// The process-wide manager is used when the API has no explicit one.
	old := GlobalCollectionsManager()
	t.Cleanup(func() { SetCollectionsManager(old) })
	globalMgr := collections.New(t.TempDir())
	firstInstall := make(chan struct{}, 1)
	globalMgr.SetGalaxyRunner(func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 2 && args[0] == "collection" && args[1] == "install" {
			select {
			case firstInstall <- struct{}{}:
			default:
			}
		}
		return "{}", nil
	})
	SetCollectionsManager(globalMgr)
	(&API{}).ensureCollections(p, Detection{Detected: true}, HostFacts{OSFamily: "linux"})
	select {
	case <-firstInstall:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the global collections manager")
	}
}

func TestPickCollections(t *testing.T) {
	old := GlobalCollectionsManager()
	t.Cleanup(func() { SetCollectionsManager(old) })

	SetCollectionsManager(nil)
	if got := pickCollections(nil); got != nil {
		t.Fatalf("pickCollections(nil) = %v, want nil when no global manager is set", got)
	}

	global := collections.New(t.TempDir())
	SetCollectionsManager(global)
	if got := pickCollections(nil); got != global {
		t.Fatalf("pickCollections(nil) = %v, want the global manager", got)
	}

	explicit := collections.New(t.TempDir())
	if got := pickCollections(explicit); got != explicit {
		t.Fatalf("pickCollections(explicit) = %v, want the explicit manager", got)
	}
}

func TestCoerceSettingField(t *testing.T) {
	intField := SettingsField{Name: "count", Type: SettingsFieldInt}
	boolField := SettingsField{Name: "flag", Type: SettingsFieldBool}
	selectField := SettingsField{Name: "mode", Type: SettingsFieldSelect, Options: []SettingsFieldOption{
		{Value: "fast"}, {Value: "safe"},
	}}
	stringField := SettingsField{Name: "name", Type: SettingsFieldString}

	cases := []struct {
		name    string
		field   SettingsField
		raw     any
		want    any
		wantErr bool
	}{
		{"int from float", intField, float64(3), 3, false},
		{"int from int", intField, 7, 7, false},
		{"int from string", intField, " 8 ", 8, false},
		{"int from bad string", intField, "x", nil, true},
		{"int from bool", intField, true, nil, true},
		{"bool from bool", boolField, true, true, false},
		{"bool from string", boolField, "true", true, false},
		{"bool from bad string", boolField, "nope", nil, true},
		{"bool from int", boolField, 1, nil, true},
		{"select allowed", selectField, "fast", "fast", false},
		{"select rejected", selectField, "slow", nil, true},
		{"string ok", stringField, "hi", "hi", false},
		{"string wrong type", stringField, 5, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := coerceSettingField(tc.field, tc.raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if !tc.wantErr && got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCoerceSettingsValuesEdges(t *testing.T) {
	page := SettingsPage{ID: "demo/alpha", Fields: []SettingsField{
		{Name: "name", Type: SettingsFieldString, Required: true},
		{Name: "token", Type: SettingsFieldSecret},
	}}

	if _, err := coerceSettingsValues(page, map[string]any{}); err == nil {
		t.Fatal("expected a missing required field error")
	}
	if _, err := coerceSettingsValues(page, map[string]any{"name": nil}); err == nil {
		t.Fatal("expected a nil required field error")
	}

	// Secret values that are absent, non-string, blank or masks are dropped.
	for _, raw := range []any{nil, 123, "", "   ", MaskedSecretValue("token")} {
		out, err := coerceSettingsValues(page, map[string]any{"name": "n", "token": raw})
		if err != nil {
			t.Fatalf("coerceSettingsValues(token=%v): %v", raw, err)
		}
		if _, ok := out["token"]; ok {
			t.Errorf("token %v should not have been persisted", raw)
		}
	}
	out, err := coerceSettingsValues(page, map[string]any{"name": "n", "token": "  real-secret  "})
	if err != nil {
		t.Fatalf("coerceSettingsValues: %v", err)
	}
	if out["token"] != "real-secret" {
		t.Fatalf("token = %v, want trimmed real-secret", out["token"])
	}
}

func TestZeroSettingValue(t *testing.T) {
	if got := zeroSettingValue(SettingsFieldInt); got != 0 {
		t.Errorf("int zero = %v, want 0", got)
	}
	if got := zeroSettingValue(SettingsFieldBool); got != false {
		t.Errorf("bool zero = %v, want false", got)
	}
	if got := zeroSettingValue(SettingsFieldString); got != "" {
		t.Errorf("string zero = %v, want empty", got)
	}
}

func TestSettingsViewEdgeBranches(t *testing.T) {
	page := SettingsPage{ID: "demo/edge", Fields: []SettingsField{
		{Name: "secret", Type: SettingsFieldSecret},
		{Name: "text", Type: SettingsFieldText},
		{Name: "count", Type: SettingsFieldInt},
		{Name: "flag", Type: SettingsFieldBool},
	}}

	view, err := (&API{}).settingsView(page)
	if err != nil {
		t.Fatalf("settingsView without a store: %v", err)
	}
	if view.Values["secret"] != "" || view.Values["text"] != "" || view.Values["count"] != 0 || view.Values["flag"] != false {
		t.Fatalf("unexpected zero values: %+v", view.Values)
	}

	store, err := NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	defer store.Close()
	if err := store.Save("demo/edge", map[string]any{"secret": 123, "text": "hello"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	view, err = (&API{settingsStore: store}).settingsView(page)
	if err != nil {
		t.Fatalf("settingsView: %v", err)
	}
	if view.Values["secret"] != "" {
		t.Errorf("non-string secret = %v, want empty", view.Values["secret"])
	}
	if view.Values["text"] != "hello" {
		t.Errorf("text = %v, want hello", view.Values["text"])
	}

	if err := store.Save("demo/edge", map[string]any{"secret": ""}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	view, err = (&API{settingsStore: store}).settingsView(page)
	if err != nil {
		t.Fatalf("settingsView: %v", err)
	}
	if view.Values["secret"] != "" {
		t.Errorf("empty stored secret = %v, want empty", view.Values["secret"])
	}
}

type errorNodeResolver struct{ err error }

func (e errorNodeResolver) ResolveNode(id string) (HostFacts, bool, error) {
	return HostFacts{}, false, e.err
}

type staticNodeResolver struct{ facts HostFacts }

func (s staticNodeResolver) ResolveNode(id string) (HostFacts, bool, error) {
	return s.facts, true, nil
}

func TestResolveFactsAndRunnerErrors(t *testing.T) {
	swapDefaultRegistry(t)
	if _, _, err := (&API{}).resolveFactsAndRunner(context.Background(), "n"); err == nil {
		t.Fatal("expected an error without a node resolver")
	}

	api := &API{nodeResolver: errorNodeResolver{err: errors.New("db boom")}, runnerResolver: &DefaultRunnerResolver{}}
	if _, _, err := api.resolveFactsAndRunner(context.Background(), "n"); err == nil {
		t.Fatal("expected the resolver error to propagate")
	}

	api = &API{nodeResolver: staticNodeResolver{facts: HostFacts{NodeID: "n", HostRoute: "10.0.0.5"}}, runnerResolver: &DefaultRunnerResolver{}}
	if _, _, err := api.resolveFactsAndRunner(context.Background(), "n"); err == nil {
		t.Fatal("expected the runner error to propagate")
	}
}

func TestAPIAccessors(t *testing.T) {
	var nilAPI *API
	if nilAPI.NodeResolver() != nil || nilAPI.RunnerResolver() != nil || nilAPI.Registry() != nil ||
		nilAPI.SettingsStore() != nil || nilAPI.Cache() != nil {
		t.Fatal("nil API accessors must return nil")
	}

	reg := NewRegistry()
	cache := NewProbeCache()
	resolver := &staticNodeResolver{}
	runnerResolver := &DefaultRunnerResolver{}
	store, err := NewSettingsStore(filepath.Join(t.TempDir(), "settings.sqlite"))
	if err != nil {
		t.Fatalf("NewSettingsStore: %v", err)
	}
	defer store.Close()
	api := &API{
		registry:       reg,
		nodeResolver:   resolver,
		runnerResolver: runnerResolver,
		cache:          cache,
		settingsStore:  store,
	}
	if api.Registry() != reg || api.Cache() != cache || api.SettingsStore() != store ||
		api.RunnerResolver() != runnerResolver || api.NodeResolver() != resolver {
		t.Fatal("accessors did not return the wired dependencies")
	}
}
