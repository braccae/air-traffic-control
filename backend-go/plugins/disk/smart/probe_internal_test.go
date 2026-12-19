package smart

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestProbe(t *testing.T) {
	facts := plugin.HostFacts{OSFamily: "linux"}

	t.Run("nil runner", func(t *testing.T) {
		det, err := New().Probe(context.Background(), nil, facts)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "OFFLINE" || det.Error != "runner is nil" {
			t.Errorf("unexpected detection: %+v", det)
		}
	})

	t.Run("lsblk command fails", func(t *testing.T) {
		r := stubRunner{run: func(_ context.Context, cmd string) (string, error) {
			if strings.Contains(cmd, "command -v lsblk") {
				return "", errors.New("lsblk: not found")
			}
			return "", nil
		}}
		det, err := New().Probe(context.Background(), r, facts)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "UNAVAILABLE" || det.Error != "lsblk command not found" {
			t.Errorf("unexpected detection: %+v", det)
		}
	})

	t.Run("lsblk output empty", func(t *testing.T) {
		r := stubRunner{run: func(_ context.Context, cmd string) (string, error) {
			if strings.Contains(cmd, "command -v lsblk") {
				return "  \n", nil
			}
			return "", nil
		}}
		det, err := New().Probe(context.Background(), r, facts)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if det.Detected || det.Status != "UNAVAILABLE" {
			t.Errorf("unexpected detection: %+v", det)
		}
	})

	t.Run("smartctl scan fails", func(t *testing.T) {
		r := stubRunner{run: func(_ context.Context, cmd string) (string, error) {
			if strings.Contains(cmd, "command -v lsblk") {
				return "/usr/bin/lsblk", nil
			}
			if strings.Contains(cmd, "smartctl --scan") {
				return "", errors.New("smartctl: not found")
			}
			return "", nil
		}}
		det, err := New().Probe(context.Background(), r, facts)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" {
			t.Errorf("unexpected detection: %+v", det)
		}
		if !strings.Contains(det.Details, "SMART not available") {
			t.Errorf("details = %q, want SMART not available", det.Details)
		}
	})

	t.Run("smartctl scan empty", func(t *testing.T) {
		r := stubRunner{run: func(_ context.Context, cmd string) (string, error) {
			if strings.Contains(cmd, "command -v lsblk") {
				return "/usr/bin/lsblk", nil
			}
			return "   ", nil
		}}
		det, err := New().Probe(context.Background(), r, facts)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(det.Details, "SMART not available") {
			t.Errorf("details = %q, want SMART not available", det.Details)
		}
	})

	t.Run("smartctl scan succeeds", func(t *testing.T) {
		r := stubRunner{run: func(_ context.Context, cmd string) (string, error) {
			if strings.Contains(cmd, "command -v lsblk") {
				return "/usr/bin/lsblk", nil
			}
			return "/dev/sda -d scsi # /dev/sda, SCSI device\n", nil
		}}
		det, err := New().Probe(context.Background(), r, facts)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !det.Detected || det.Status != "ONLINE" {
			t.Errorf("unexpected detection: %+v", det)
		}
		if !strings.Contains(det.Details, "SMART enabled") {
			t.Errorf("details = %q, want SMART enabled", det.Details)
		}
	})
}
