package dhcpdns

// Plugin metadata, Probe arms and the ceiling proof for the post-switch return
// in ValidateAction.

import (
	"context"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/plugin/newapi"
)

func TestCollectionMetadata(t *testing.T) {
	p := New()

	schedule := p.CollectionSchedule()
	if want := newapi.DefaultScheduleForKind(plugin.KindNetwork); schedule != want {
		t.Errorf("CollectionSchedule() = %+v, want %+v", schedule, want)
	}
	if schedule.Interval <= 0 || schedule.TTL <= 0 || schedule.Timeout <= 0 {
		t.Errorf("schedule = %+v, want a positive cadence, TTL and timeout", schedule)
	}

	schema := p.CollectionSchema()
	if schema.Version != "v2" || schema.RootKey != "leases" {
		t.Errorf("CollectionSchema() = %+v, want version v2 rooted at leases", schema)
	}
	if schema.Description != p.Meta().Description {
		t.Errorf("schema description = %q, want the plugin description", schema.Description)
	}
}

func TestProbeNilRunner(t *testing.T) {
	det, err := New().Probe(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if det.Detected || det.Status != "OFFLINE" || !strings.Contains(det.Error, "runner is nil") {
		t.Fatalf("Probe = %+v, want OFFLINE with the nil-runner error", det)
	}
}

func TestProbePiHoleConfigured(t *testing.T) {
	withGlobalSettings(t, map[string]any{FieldPiHoleBaseURL: "http://pi.hole"})

	det, err := New().Probe(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !det.Detected || det.Status != "Pi-hole API configured" {
		t.Fatalf("Probe = %+v, want the configured Pi-hole detection", det)
	}
}

// TestEveryManagementActionIsHandledByValidateAction enumerates the registered
// actions: each one matches a switch case in ValidateAction and returns from
// inside it, which is why the post-switch return nil is unreachable.
func TestEveryManagementActionIsHandledByValidateAction(t *testing.T) {
	p := New()
	inputs := map[string]map[string]any{
		actionAddRecord:    {"name": "nas.lan", "ip": "192.168.1.10"},
		actionRemoveRecord: {"name": "nas.lan", "ip": "192.168.1.10"},
		actionSetBlocking:  {"enabled": true},
	}
	for _, spec := range p.ManagementActions() {
		opts, ok := inputs[spec.Name]
		if !ok {
			t.Fatalf("ManagementActions declared %q without a test input", spec.Name)
		}
		if err := p.ValidateAction(plugin.HostFacts{OSFamily: "linux"}, spec.Name, opts); err != nil {
			t.Errorf("ValidateAction(%s) = %v, want nil", spec.Name, err)
		}
	}
}
