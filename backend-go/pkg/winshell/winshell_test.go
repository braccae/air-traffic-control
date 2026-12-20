package winshell

import (
	"context"
	"errors"
	"strings"
	"testing"

	"air-traffic-control/backend/pkg/plugin"
)

func TestEncodedCommandRoundTrip(t *testing.T) {
	scripts := []string{
		`Get-Service | Select-Object Name, Status | ConvertTo-Json -Compress`,
		`$name = "vm 'quoted' ` + "`" + `$tick"; Write-Output $name`,
		"if ($true) {\n  Write-Output \"line one\"\n  Write-Output 'line two'\n}",
		`$x = "percent % and ampersand & and pipe |"; Write-Output $x`,
	}
	for _, script := range scripts {
		t.Run(script[:min(len(script), 24)], func(t *testing.T) {
			command, err := EncodedCommand(script)
			if err != nil {
				t.Fatalf("EncodedCommand: %v", err)
			}
			if !strings.HasPrefix(command, powershellInvocation) {
				t.Fatalf("command %q does not use the encoded invocation", command)
			}
			got, err := DecodeCommand(command)
			if err != nil {
				t.Fatalf("DecodeCommand: %v", err)
			}
			if got != script {
				t.Fatalf("round trip = %q, want %q", got, script)
			}
			// The script must never appear verbatim: the payload is base64.
			if strings.Contains(command, "quoted") {
				t.Fatalf("command %q leaks the raw script", command)
			}
		})
	}
}

func TestEncodedCommandRejectsEmpty(t *testing.T) {
	if _, err := EncodedCommand("   \n "); err == nil {
		t.Fatal("expected an error for an empty script")
	}
}

func TestDecodeCommandRejectsPlainCommand(t *testing.T) {
	if _, err := DecodeCommand("whoami"); err == nil {
		t.Fatal("expected an error for a non-encoded command")
	}
	if _, err := DecodeCommand(powershellInvocation + "!!not-base64!!"); err == nil {
		t.Fatal("expected an error for an invalid payload")
	}
}

type fakeRunner struct {
	command string
	out     string
	err     error
}

func (f *fakeRunner) RunCommand(_ context.Context, cmd string) (string, error) {
	f.command = cmd
	return f.out, f.err
}

type fakePowerShellRunner struct {
	fakeRunner
	script string
	result Result
}

func (f *fakePowerShellRunner) RunPowerShell(_ context.Context, script string) (Result, error) {
	f.script = script
	return f.result, f.err
}

func TestRunUsesNativePowerShellRunner(t *testing.T) {
	r := &fakePowerShellRunner{result: Result{Stdout: `{"name":"spooler"}`, Stderr: ""}}
	out, err := Run(context.Background(), r, plugin.HostFacts{}, `Get-Service spooler | ConvertTo-Json`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != `{"name":"spooler"}` {
		t.Fatalf("out = %q", out)
	}
	if r.script != `Get-Service spooler | ConvertTo-Json` {
		t.Fatalf("script was rewritten: %q", r.script)
	}
	if r.command != "" {
		t.Fatalf("native runner should not receive a wrapped command, got %q", r.command)
	}
}

func TestRunNativeRunnerJoinsStreamsOnFailure(t *testing.T) {
	r := &fakePowerShellRunner{
		fakeRunner: fakeRunner{err: errors.New("boom")},
		result:     Result{Stdout: "partial", Stderr: "error detail", ExitCode: 1},
	}
	out, err := Run(context.Background(), r, plugin.HostFacts{}, "Get-Service")
	if err == nil {
		t.Fatal("expected the runner error")
	}
	if out != "partial\nerror detail" {
		t.Fatalf("out = %q", out)
	}
}

func TestRunNativeRunnerNonZeroExit(t *testing.T) {
	r := &fakePowerShellRunner{result: Result{Stdout: "out", Stderr: "bad", ExitCode: 2}}
	_, err := Run(context.Background(), r, plugin.HostFacts{}, "Get-Service")
	if err == nil || !strings.Contains(err.Error(), "code 2") {
		t.Fatalf("expected an exit code error, got %v", err)
	}
}

func TestRunFallsBackToEncodedCommand(t *testing.T) {
	r := &fakeRunner{out: "ok"}
	out, err := Run(context.Background(), r, plugin.HostFacts{}, `Write-Output "hello $env:USERNAME"`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "ok" {
		t.Fatalf("out = %q", out)
	}
	script, err := DecodeCommand(r.command)
	if err != nil {
		t.Fatalf("fallback command is not encoded: %v (%q)", err, r.command)
	}
	if script != `Write-Output "hello $env:USERNAME"` {
		t.Fatalf("decoded script = %q", script)
	}
}

func TestRunRejectsNilRunner(t *testing.T) {
	if _, err := Run(context.Background(), nil, plugin.HostFacts{}, "Get-Date"); err == nil {
		t.Fatal("expected an error for a nil runner")
	}
}

func TestRunFallbackRejectsEmptyScript(t *testing.T) {
	r := &fakeRunner{}
	if _, err := Run(context.Background(), r, plugin.HostFacts{}, "   "); err == nil {
		t.Fatal("expected an error for an empty script on a non-PowerShell runner")
	}
	if r.command != "" {
		t.Fatalf("runner should not be invoked, got %q", r.command)
	}
}

func TestRunNativeRunnerEmptyStderr(t *testing.T) {
	// combine has nothing to append when stderr is empty, so the output is
	// exactly stdout - on both the runner-error and the non-zero-exit paths.
	t.Run("runner error", func(t *testing.T) {
		r := &fakePowerShellRunner{
			fakeRunner: fakeRunner{err: errors.New("boom")},
			result:     Result{Stdout: "partial"},
		}
		out, err := Run(context.Background(), r, plugin.HostFacts{}, "Get-Service")
		if err == nil {
			t.Fatal("expected the runner error")
		}
		if out != "partial" {
			t.Fatalf("out = %q", out)
		}
	})

	t.Run("non-zero exit", func(t *testing.T) {
		r := &fakePowerShellRunner{result: Result{Stdout: "out", ExitCode: 3}}
		out, err := Run(context.Background(), r, plugin.HostFacts{}, "Get-Service")
		if err == nil || !strings.Contains(err.Error(), "code 3") {
			t.Fatalf("expected an exit code error, got %v", err)
		}
		if out != "out" {
			t.Fatalf("out = %q", out)
		}
	})
}

func TestDecodeJSONList(t *testing.T) {
	type item struct {
		Name string `json:"Name"`
	}

	t.Run("array", func(t *testing.T) {
		got, err := DecodeJSONList[item](`[{"Name":"a"},{"Name":"b"}]`)
		if err != nil {
			t.Fatalf("DecodeJSONList: %v", err)
		}
		if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("single object", func(t *testing.T) {
		got, err := DecodeJSONList[item](`{"Name":"only"}`)
		if err != nil {
			t.Fatalf("DecodeJSONList: %v", err)
		}
		if len(got) != 1 || got[0].Name != "only" {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("empty and null", func(t *testing.T) {
		for _, raw := range []string{"", "  \n", "null", "\ufeff[]"} {
			got, err := DecodeJSONList[item](raw)
			if err != nil {
				t.Fatalf("DecodeJSONList(%q): %v", raw, err)
			}
			if len(got) != 0 {
				t.Fatalf("DecodeJSONList(%q) = %+v, want empty", raw, got)
			}
		}
	})

	t.Run("malformed", func(t *testing.T) {
		if _, err := DecodeJSONList[item](`{"Name":`); err == nil {
			t.Fatal("expected a decode error")
		}
	})

	t.Run("malformed array", func(t *testing.T) {
		if _, err := DecodeJSONList[item](`[{"Name":"a"},`); err == nil {
			t.Fatal("expected a decode error")
		}
	})
}
