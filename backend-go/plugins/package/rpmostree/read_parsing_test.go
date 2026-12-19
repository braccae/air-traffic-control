package rpmostree_test

import (
	"context"
	"errors"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/package/rpmostree"
)

// edgeCaseStatusJSON exercises deployment normalization paths that the happy
// path sample does not reach: container-image origins, osname fallbacks, an
// empty origin, packages-only layering, and missing requested-package lists.
const edgeCaseStatusJSON = `{
  "deployments": [
    {
      "id": "  booted-1  ",
      "checksum": "  checksum-booted  ",
      "version": "  41.20261201.0  ",
      "origin": "",
      "container-image-reference": "ostree-unverified-registry:quay.io/fedora/fedora-silverblue:41",
      "booted": true,
      "staged": false,
      "packages": ["vim-enhanced", "htop"]
    },
    {
      "id": "staged-1",
      "osname": "fedora-coreos",
      "booted": false,
      "staged": true
    },
    {
      "id": "rollback-1",
      "booted": false,
      "staged": false
    },
    {
      "id": "pinned-1",
      "osname": "fedora-iot",
      "booted": false,
      "staged": false,
      "requested-packages": ["tmux"],
      "packages": ["bash"]
    }
  ]
}`

func TestRead_StripsLeadingNonJSONNoise(t *testing.T) {
	p := rpmostree.New()
	// A shell banner or warning printed before the JSON document must not
	// break parsing.
	out := "warning: rpm-ostree status emitted a banner\n" + `{"deployments":[]}`
	got, err := p.Read(context.Background(), &fakeRunner{output: out}, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", got)
	}
	if m["currentOrigin"] != "none" {
		t.Errorf("currentOrigin = %v, want none", m["currentOrigin"])
	}
}

func TestRead_NormalizesDeploymentFields(t *testing.T) {
	p := rpmostree.New()
	got, err := p.Read(context.Background(), &fakeRunner{output: edgeCaseStatusJSON}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", got)
	}

	// The booted deployment has no origin, so the container image reference is used.
	if want := "ostree-unverified-registry:quay.io/fedora/fedora-silverblue:41"; m["currentOrigin"] != want {
		t.Errorf("currentOrigin = %v, want %q", m["currentOrigin"], want)
	}
	if m["currentVersion"] != "41.20261201.0" {
		t.Errorf("currentVersion = %v, want trimmed 41.20261201.0", m["currentVersion"])
	}
	if m["currentChecksum"] != "checksum-booted" {
		t.Errorf("currentChecksum = %v, want trimmed checksum-booted", m["currentChecksum"])
	}
	// The staged deployment falls back to its osname for the origin.
	if m["stagedOrigin"] != "fedora-coreos" {
		t.Errorf("stagedOrigin = %v, want fedora-coreos", m["stagedOrigin"])
	}
	// The rollback deployment has no origin, container ref, or osname.
	if m["rollbackOrigin"] != "none" {
		t.Errorf("rollbackOrigin = %v, want none", m["rollbackOrigin"])
	}

	layered, ok := m["layeredPackages"].([]string)
	if !ok || len(layered) != 2 || layered[0] != "vim-enhanced" || layered[1] != "htop" {
		t.Errorf("layeredPackages = %#v, want packages fallback [vim-enhanced htop]", m["layeredPackages"])
	}

	deployments, ok := m["deployments"].([]map[string]any)
	if !ok || len(deployments) != 4 {
		t.Fatalf("expected 4 deployments, got %#v", m["deployments"])
	}
	if deployments[0]["id"] != "booted-1" {
		t.Errorf("deployment id = %v, want trimmed booted-1", deployments[0]["id"])
	}
	if deployments[0]["origin"] != "ostree-unverified-registry:quay.io/fedora/fedora-silverblue:41" {
		t.Errorf("deployment origin = %v, want container image reference", deployments[0]["origin"])
	}

	// A deployment without requested packages or packages still reports a
	// non-nil empty list rather than JSON null.
	req, ok := deployments[1]["requestedPackages"].([]string)
	if !ok || req == nil || len(req) != 0 {
		t.Errorf("requestedPackages = %#v, want non-nil empty []string", deployments[1]["requestedPackages"])
	}

	// Explicit requested packages win over the full package list.
	req, ok = deployments[3]["requestedPackages"].([]string)
	if !ok || len(req) != 1 || req[0] != "tmux" {
		t.Errorf("requestedPackages = %#v, want [tmux]", deployments[3]["requestedPackages"])
	}
}

func TestRead_NoDeployments(t *testing.T) {
	p := rpmostree.New()
	got, err := p.Read(context.Background(), &fakeRunner{output: `{"deployments":[]}`}, plugin.HostFacts{})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", got)
	}

	// With no booted, staged, or rollback deployment every origin is "none"
	// and every version/checksum is empty.
	for _, key := range []string{"currentOrigin", "stagedOrigin", "rollbackOrigin"} {
		if m[key] != "none" {
			t.Errorf("%s = %v, want none", key, m[key])
		}
	}
	for _, key := range []string{
		"currentVersion", "currentChecksum",
		"stagedVersion", "stagedChecksum",
		"rollbackVersion", "rollbackChecksum",
	} {
		if m[key] != "" {
			t.Errorf("%s = %v, want empty", key, m[key])
		}
	}
	if m["pendingDeployment"] != false {
		t.Errorf("pendingDeployment = %v, want false", m["pendingDeployment"])
	}
	if layered, ok := m["layeredPackages"].([]string); !ok || len(layered) != 0 {
		t.Errorf("layeredPackages = %#v, want empty []string", m["layeredPackages"])
	}
	if deployments, ok := m["deployments"].([]map[string]any); !ok || len(deployments) != 0 {
		t.Errorf("deployments = %#v, want empty", m["deployments"])
	}
}

// contextErrRunner reports the context error, like a real SSH runner interrupted
// by cancellation would.
type contextErrRunner struct {
	calls int
}

func (r *contextErrRunner) RunCommand(ctx context.Context, _ string) (string, error) {
	r.calls++
	return "", ctx.Err()
}

func TestRead_ContextCancellationIsWrapped(t *testing.T) {
	p := rpmostree.New()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	r := &contextErrRunner{}
	_, err := p.Read(ctx, r, plugin.HostFacts{})
	if err == nil {
		t.Fatal("expected error for canceled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected wrapped context.Canceled, got %v", err)
	}
	if r.calls != 1 {
		t.Errorf("RunCommand calls = %d, want 1", r.calls)
	}
}
