package main

import (
	"os"
	"testing"
)

// TestReadProcLoadAvg_ReturnsLoadOrDefault reads the real kernel load when
// /proc/loadavg exists. On a host without procfs it must instead report the
// documented 0.2 default together with the read error.
func TestReadProcLoadAvg_ReturnsLoadOrDefault(t *testing.T) {
	l1, err := readProcLoadAvg()
	if err != nil {
		if l1 != 0.2 {
			t.Fatalf("failed read returned %v, want the 0.2 default", l1)
		}
		if _, statErr := os.Stat("/proc/loadavg"); statErr == nil {
			t.Fatalf("readProcLoadAvg failed although /proc/loadavg exists: %v", err)
		}
		return
	}
	if l1 < 0 {
		t.Fatalf("load average = %v, want a non-negative value", l1)
	}
}
