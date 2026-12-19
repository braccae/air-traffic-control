package glances_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/plugins/telemetry/glances"
)

type runnerResponse struct {
	output string
	err    error
}

// scriptedRunner is an in-process plugin.Runner: it returns a canned response
// for the longest command substring it matches and records every command it
// receives. Nothing is executed on a host.
type scriptedRunner struct {
	responses map[string]runnerResponse
	commands  []string
}

func (r *scriptedRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	r.commands = append(r.commands, cmd)
	best, bestLen := runnerResponse{}, -1
	for pattern, resp := range r.responses {
		if strings.Contains(cmd, pattern) && len(pattern) > bestLen {
			best, bestLen = resp, len(pattern)
		}
	}
	return best.output, best.err
}

func TestRead_NilRunner(t *testing.T) {
	_, err := glances.New().Read(context.Background(), nil, plugin.HostFacts{OSFamily: "linux"})
	if err == nil || !strings.Contains(err.Error(), "runner is nil") {
		t.Fatalf("Read(nil runner) error = %v, want runner is nil", err)
	}
}

func TestRead_CLIJSONWhenRESTMalformed(t *testing.T) {
	runner := &scriptedRunner{responses: map[string]runnerResponse{
		"61208/api/4/all":       {output: `{"cpu":`},
		"glances --stdout-json": {output: `{"cpu":{"total":42.5},"load":{"min1":0.4}}`},
	}}

	data, err := glances.New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	m, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("Read() = %T, want map[string]any", data)
	}
	cpu, ok := m["cpu"].(map[string]any)
	if !ok {
		t.Fatalf("payload cpu = %T, want map[string]any", m["cpu"])
	}
	if cpu["total"] != 42.5 {
		t.Errorf("cpu.total = %v, want 42.5", cpu["total"])
	}
	if _, isFallback := m["fallback"]; isFallback {
		t.Errorf("Read() returned the proc fallback, want the glances CLI payload: %+v", m)
	}
}

func TestRead_ProcFallbackWhenJSONInvalid(t *testing.T) {
	runner := &scriptedRunner{responses: map[string]runnerResponse{
		"61208/api/4/all":       {output: `{"cpu":`},
		"glances --stdout-json": {output: "not json at all"},
		"cat /proc/loadavg":     {output: "1.50 1.00 0.50 1/100 99\nMemTotal:       2000000 kB\nMemAvailable:    500000 kB\n"},
	}}

	data, err := glances.New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	m := data.(map[string]any)
	if m["fallback"] != true {
		t.Errorf("fallback = %v, want true", m["fallback"])
	}
	wantCommands := []string{"61208/api/4/all", "glances --stdout-json", "/proc/loadavg"}
	if len(runner.commands) != len(wantCommands) {
		t.Fatalf("commands = %v, want %d tier commands", runner.commands, len(wantCommands))
	}
	for i, want := range wantCommands {
		if !strings.Contains(runner.commands[i], want) {
			t.Errorf("command[%d] = %q, want it to contain %q", i, runner.commands[i], want)
		}
	}
	load := m["load"].(map[string]any)
	if load["min1"] != 1.5 || load["min5"] != 1.0 || load["min15"] != 0.5 {
		t.Errorf("load = %+v", load)
	}
	mem := m["mem"].(map[string]any)
	if mem["total"] != float64(2000000*1024) {
		t.Errorf("mem.total = %v, want %v", mem["total"], float64(2000000*1024))
	}
	if mem["percent"] != 75.0 {
		t.Errorf("mem.percent = %v, want 75", mem["percent"])
	}
}

func TestRead_ProcCommandError(t *testing.T) {
	wantErr := errors.New("cat: /proc/meminfo: permission denied")
	runner := &scriptedRunner{responses: map[string]runnerResponse{
		"cat /proc/loadavg": {err: wantErr},
	}}

	_, err := glances.New().Read(context.Background(), runner, plugin.HostFacts{OSFamily: "linux"})
	if !errors.Is(err, wantErr) {
		t.Fatalf("Read() error = %v, want %v", err, wantErr)
	}
}

func TestRead_EmptyProcOutputReturnsZeroMetrics(t *testing.T) {
	data, err := glances.New().Read(context.Background(), &scriptedRunner{}, plugin.HostFacts{OSFamily: "linux"})
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	m := data.(map[string]any)
	if m["fallback"] != true {
		t.Errorf("fallback = %v, want true", m["fallback"])
	}
	mem := m["mem"].(map[string]any)
	if mem["percent"] != 0.0 || mem["total"] != 0.0 {
		t.Errorf("mem = %+v, want zero metrics", mem)
	}
}
