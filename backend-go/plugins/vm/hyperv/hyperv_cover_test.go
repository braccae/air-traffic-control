package hyperv

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
	"air-traffic-control/backend/pkg/winshell"
)

func TestRequirements(t *testing.T) {
	req := New().Requirements()
	for _, want := range []string{"ansible.windows", CollectionHyperV} {
		found := false
		for _, got := range req.ControllerCollections {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("Requirements().ControllerCollections = %v, missing %q", req.ControllerCollections, want)
		}
	}
}

func TestCollectionSchedule(t *testing.T) {
	got := New().CollectionSchedule()
	want := newapi.DefaultScheduleForKind(plugin.KindVM)
	if got != want {
		t.Fatalf("CollectionSchedule() = %+v, want %+v", got, want)
	}
	// KindVM uses the 60s storage/VM cache tier (AGENTS.md §4).
	if got.Interval != 60*time.Second || got.TTL != 60*time.Second {
		t.Fatalf("CollectionSchedule() = %+v, want a 60s interval and TTL", got)
	}
}

func TestCollectionSchema(t *testing.T) {
	p := New()
	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "vms" {
		t.Fatalf("CollectionSchema() = %+v, want version v2 and rootKey vms", schema)
	}
	if schema.Description != p.Meta().Description {
		t.Fatalf("CollectionSchema().Description = %q, want %q", schema.Description, p.Meta().Description)
	}
}

func TestProbeNilRunner(t *testing.T) {
	det, err := New().Probe(context.Background(), nil, windowsFacts())
	if err != nil {
		t.Fatalf("Probe(nil runner): %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || det.Error != "runner is nil" {
		t.Fatalf("Probe(nil runner) = %+v, want an OFFLINE detection", det)
	}
}

func TestActionsMatchesManagementActions(t *testing.T) {
	p := New()
	mgmt := p.ManagementActions()
	actions := p.Actions()
	if len(actions) != len(mgmt) {
		t.Fatalf("Actions() returned %d specs, ManagementActions() returned %d", len(actions), len(mgmt))
	}
	for i, m := range mgmt {
		if !reflect.DeepEqual(actions[i], m.ActionSpec) {
			t.Fatalf("Actions()[%d] = %+v, want %+v", i, actions[i], m.ActionSpec)
		}
		if actions[i].Name != m.ActionSpec.Name {
			t.Fatalf("Actions()[%d].Name = %q, want %q", i, actions[i].Name, m.ActionSpec.Name)
		}
	}
}

func TestCompileTask(t *testing.T) {
	p := New()
	h := windowsFacts()

	t.Run("action from params", func(t *testing.T) {
		spec, err := p.CompileTask(context.Background(), h, newapi.TaskRequest{
			Params: map[string]any{"action": "start", "name": "DC01"},
		})
		if err != nil {
			t.Fatalf("CompileTask: %v", err)
		}
		if len(spec.Steps) != 1 || spec.Steps[0].Module != CollectionHyperV+".hv_vm_state" {
			t.Fatalf("steps = %+v", spec.Steps)
		}
		if got := spec.Steps[0].Params["state"]; got != "running" {
			t.Fatalf("state = %v, want running", got)
		}
	})

	t.Run("action is trimmed", func(t *testing.T) {
		spec, err := p.CompileTask(context.Background(), h, newapi.TaskRequest{
			Action: " start ",
			Params: map[string]any{"name": "DC01"},
		})
		if err != nil {
			t.Fatalf("CompileTask: %v", err)
		}
		if got := spec.Steps[0].Params["state"]; got != "running" {
			t.Fatalf("state = %v, want running", got)
		}
	})

	t.Run("non-string params action", func(t *testing.T) {
		if _, err := p.CompileTask(context.Background(), h, newapi.TaskRequest{Params: map[string]any{"action": 7}}); err == nil || !strings.Contains(err.Error(), "action is required") {
			t.Fatalf("expected action is required, got %v", err)
		}
	})

	t.Run("empty request", func(t *testing.T) {
		if _, err := p.CompileTask(context.Background(), h, newapi.TaskRequest{}); err == nil || !strings.Contains(err.Error(), "action is required") {
			t.Fatalf("expected action is required, got %v", err)
		}
	})
}

func TestCompileNonStringName(t *testing.T) {
	// ValidateAction only checks that "name" is present, required and enum
	// valid; it never checks the Go type. A non-string name therefore passes
	// validation and fails Compile's string assertion, with no vmid fallback.
	_, err := New().Compile(windowsFacts(), "start", map[string]any{"name": 123})
	if err == nil || !strings.Contains(err.Error(), "virtual machine name is required") {
		t.Fatalf("expected virtual machine name is required, got %v", err)
	}

	// hyperv.go:399-400 is unreachable from the public API: every name in
	// ManagementActions() is a key of actionStates, and ValidateAction only
	// returns nil for one of those names or for an actionStates alias, so the
	// actionStates lookup after a successful validation always succeeds.
}

func TestDecodeEnvelope(t *testing.T) {
	t.Run("whitespace only", func(t *testing.T) {
		r := &fakeRunner{result: winshell.Result{Stdout: "  "}}
		if _, err := New().Read(context.Background(), r, windowsFacts()); err == nil || !strings.Contains(err.Error(), "empty output") {
			t.Fatalf("expected the wrapped empty output error, got %v", err)
		}
	})

	t.Run("bom tolerated", func(t *testing.T) {
		r := &fakeRunner{result: winshell.Result{Stdout: "\ufeff" + `{"vmmsStatus":"Running","vms":[]}`}}
		data, err := New().Read(context.Background(), r, windowsFacts())
		if err != nil {
			t.Fatalf("Read with BOM: %v", err)
		}
		if payload := data.(map[string]any); payload["vmmsStatus"] != "Running" {
			t.Fatalf("unexpected payload: %+v", payload)
		}
	})
}
