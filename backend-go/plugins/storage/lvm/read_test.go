package lvm

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestRead_NilRunnerFails(t *testing.T) {
	if _, err := New().Read(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"}); err == nil {
		t.Fatal("expected an error for a nil runner")
	}
}

func TestRead_RunnerErrorPropagates(t *testing.T) {
	want := errors.New("ssh: handshake failed")
	runner := &scriptedRunner{responses: []scriptedResponse{
		{match: "===LVS===", err: want},
	}}

	_, err := New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, want) {
		t.Fatalf("expected runner error %v, got %v", want, err)
	}
}

// A malformed vgs blob must be reported in the result's errors list while the
// successfully parsed lvs/pvs blobs still populate their collections.
func TestRead_MalformedBlobReportsErrors(t *testing.T) {
	readOutput := "warning: something odd\nnot a json report" +
		"===LVS===\n" + `{"report":[{"lv":[{"lv_name":"lv_app","vg_name":"vg_data"}]}]}` +
		"===PVS===\n" + `{"report":[{"pv":[{"pv_name":"/dev/sda2","vg_name":"vg_data"}]}]}`

	data, err := New().Read(context.Background(), &scriptedRunner{responses: []scriptedResponse{
		{match: "===LVS===", out: readOutput},
	}}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}

	m, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("expected map result, got %T", data)
	}
	errs, ok := m["errors"].([]string)
	if !ok || len(errs) != 1 || !strings.Contains(errs[0], "unparseable LVM report") {
		t.Fatalf("expected one unparseable-report error, got %#v", m["errors"])
	}
	if present, _ := m["present"].(bool); !present {
		t.Errorf("expected present=true because lvs/pvs parsed, got %+v", m["present"])
	}
	if lvs := m["logicalVolumes"].([]LogicalVolume); len(lvs) != 1 || lvs[0].Name != "lv_app" {
		t.Errorf("unexpected logical volumes: %+v", lvs)
	}
	if pvs := m["physicalVolumes"].([]PhysicalVolume); len(pvs) != 1 || pvs[0].Name != "/dev/sda2" {
		t.Errorf("unexpected physical volumes: %+v", pvs)
	}
}

// A sentinel-only output is a clean empty host: present=false, message set,
// no errors.
func TestRead_SentinelOnlyOutput(t *testing.T) {
	data, err := New().Read(context.Background(), &scriptedRunner{responses: []scriptedResponse{
		{match: "===LVS===", out: "NO_VGS===LVS===\nNO_LVS===PVS===\nNO_PVS"},
	}}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	m := data.(map[string]any)
	if present, _ := m["present"].(bool); present {
		t.Errorf("expected present=false, got %+v", m)
	}
	if msg, _ := m["message"].(string); msg == "" {
		t.Errorf("expected a not-present message, got %+v", m)
	}
	if _, hasErr := m["errors"]; hasErr {
		t.Errorf("did not expect errors for sentinel-only output: %+v", m["errors"])
	}
}
