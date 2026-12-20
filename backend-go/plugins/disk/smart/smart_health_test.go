package smart_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"

	"air-traffic-control/backend/plugins/disk/smart"
)

// readSingleDisk drives Read with one top-level disk and a scripted smartctl -H
// answer, returning the payload, the disk rows and the runner call log.
func readSingleDisk(t *testing.T, name, smartOut string, smartErr error) (map[string]any, []map[string]any, *mockRunner) {
	t.Helper()
	lsblk := fmt.Sprintf(`{"blockdevices":[{"name":%q,"size":1024,"type":"disk"}]}`, name)
	runner := &mockRunner{
		responses: map[string]string{
			"===SMART===":              lsblk + "\n===SMART===\n/dev/" + name + " -d scsi",
			"smartctl -H /dev/" + name: smartOut,
		},
		errs: map[string]error{},
	}
	if smartErr != nil {
		runner.errs["smartctl -H /dev/"+name] = smartErr
	}

	data, err := smart.New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	m := data.(map[string]any)
	disks, ok := m["disks"].([]map[string]any)
	if !ok {
		t.Fatalf("disks = %T", m["disks"])
	}
	return m, disks, runner
}

func summaryOf(t *testing.T, m map[string]any) map[string]int {
	t.Helper()
	s, ok := m["smartHealth"].(map[string]int)
	if !ok {
		t.Fatalf("smartHealth = %T, want map[string]int", m["smartHealth"])
	}
	return s
}

func TestRead_SMARTHealthPerDevice(t *testing.T) {
	cases := []struct {
		name   string
		output string
		err    error
		want   string
	}{
		{"ATA passed", "SMART overall-health self-assessment test result: PASSED", nil, "PASSED"},
		{"ATA failed", "SMART overall-health self-assessment test result: FAILED", nil, "FAILED"},
		{"ATA other wording", "SMART overall-health self-assessment test result: UNKNOWN", nil, "UNKNOWN"},
		{"NVMe ok", "SMART Health Status: OK", nil, "PASSED"},
		{"NVMe failed", "SMART Health Status: FAILED!", nil, "FAILED"},
		{"NVMe other wording", "SMART Health Status: WARNING", nil, "UNKNOWN"},
		{"case-insensitive", "smart health status: ok", nil, "PASSED"},
		{"no health text", "smartctl 7.4 2023-08-01 r5530", nil, "UNKNOWN"},
		{"query error", "Unknown USB bridge", errors.New("exit status 2"), "UNKNOWN"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, disks, _ := readSingleDisk(t, "sda", tc.output, tc.err)
			if len(disks) != 1 {
				t.Fatalf("a smartctl problem must not drop the disk row: %d disks", len(disks))
			}
			if got := disks[0]["smartStatus"]; got != tc.want {
				t.Errorf("smartStatus = %v, want %s for %q", got, tc.want, tc.output)
			}
			if s := summaryOf(t, m); s["passed"]+s["failed"]+s["unknown"] != 1 || s[strings.ToLower(tc.want)] != 1 {
				t.Errorf("smartHealth = %v, want one %s", s, tc.want)
			}
		})
	}
}

func TestRead_SMARTHealthTimeoutDoesNotStopOtherDevices(t *testing.T) {
	lsblk := `{"blockdevices":[{"name":"sda","size":1024,"type":"disk"},{"name":"sdb","size":2048,"type":"disk"}]}`
	runner := &mockRunner{
		responses: map[string]string{
			"===SMART===":          lsblk + "\n===SMART===\n/dev/sda -d scsi\n/dev/sdb -d scsi",
			"smartctl -H /dev/sdb": "SMART overall-health self-assessment test result: PASSED",
		},
		errs: map[string]error{"smartctl -H /dev/sda": context.DeadlineExceeded},
	}

	data, err := smart.New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	disks := data.(map[string]any)["disks"].([]map[string]any)
	if disks[0]["smartStatus"] != "UNKNOWN" {
		t.Errorf("timed-out device = %v, want UNKNOWN", disks[0]["smartStatus"])
	}
	if disks[1]["smartStatus"] != "PASSED" {
		t.Errorf("healthy device = %v, want PASSED", disks[1]["smartStatus"])
	}
	if runner.countCalls("smartctl -H /dev/sdb") != 1 {
		t.Errorf("second device was not queried exactly once")
	}
}

func TestRead_SMARTHealthWithoutSmartctl(t *testing.T) {
	lsblk := `{"blockdevices":[{"name":"sda","size":1024,"type":"disk"}]}`
	runner := &mockRunner{responses: map[string]string{"===SMART===": lsblk + "\n===SMART===\nNO_SMART"}}

	data, err := smart.New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	m := data.(map[string]any)
	disks := m["disks"].([]map[string]any)
	if disks[0]["smartStatus"] != "Kernel sysfs: Live" {
		t.Errorf("smartStatus = %v, want kernel sysfs fallback", disks[0]["smartStatus"])
	}
	if warning, _ := m["smartWarning"].(string); warning == "" {
		t.Error("expected a smartWarning when smartctl is missing")
	}
	if got := runner.countCalls("smartctl -H"); got != 0 {
		t.Errorf("ran %d -H queries without smartctl, want 0", got)
	}
	if got := summaryOf(t, m)["unknown"]; got != 1 {
		t.Errorf("unknown = %d, want 1", got)
	}
}

func TestRead_SMARTHealthRejectsUnsafeDeviceName(t *testing.T) {
	m, disks, runner := readSingleDisk(t, "sda;rm", "SMART overall-health self-assessment test result: PASSED", nil)
	if got := runner.countCalls("smartctl -H"); got != 0 {
		t.Fatalf("ran %d -H queries for a non-allowlisted device name, want 0", got)
	}
	if disks[0]["smartStatus"] != "UNKNOWN" {
		t.Errorf("smartStatus = %v, want UNKNOWN for a rejected name", disks[0]["smartStatus"])
	}
	if got := summaryOf(t, m)["unknown"]; got != 1 {
		t.Errorf("unknown = %d, want 1", got)
	}
}

func TestRead_SMARTHealthQueryCap(t *testing.T) {
	const total, cap = 40, 32
	var b strings.Builder
	b.WriteString(`{"blockdevices":[`)
	for i := 0; i < total; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"name":"d%d","size":1024,"type":"disk"}`, i)
	}
	b.WriteString(`]}`)

	runner := &mockRunner{responses: map[string]string{
		"===SMART===": b.String() + "\n===SMART===\nscan",
		"smartctl -H": "SMART overall-health self-assessment test result: PASSED",
	}}

	data, err := smart.New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	m := data.(map[string]any)
	disks := m["disks"].([]map[string]any)
	if got := runner.countCalls("smartctl -H"); got != cap {
		t.Fatalf("-H calls = %d, want %d", got, cap)
	}
	if disks[cap-1]["smartStatus"] != "PASSED" {
		t.Errorf("last queried disk = %v, want PASSED", disks[cap-1]["smartStatus"])
	}
	for i := cap; i < total; i++ {
		if disks[i]["smartStatus"] != "UNKNOWN" {
			t.Errorf("disk %d = %v, want UNKNOWN past the cap", i, disks[i]["smartStatus"])
		}
	}
	if s := summaryOf(t, m); s["passed"] != cap || s["unknown"] != total-cap || s["failed"] != 0 {
		t.Errorf("smartHealth = %v, want passed=%d unknown=%d", s, cap, total-cap)
	}
	if warning, _ := m["smartWarning"].(string); !strings.Contains(warning, "capped at 32") {
		t.Errorf("smartWarning = %q, want the cap warning", warning)
	}
}
