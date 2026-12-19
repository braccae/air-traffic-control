// Package winshell builds and runs PowerShell commands on Windows hosts.
//
// Command text is never spliced into a shell string: it is UTF-16LE encoded and
// handed to powershell.exe as a base64 -EncodedCommand, so quotes, $variables,
// backticks and newlines in operator-supplied text cannot break out of the
// command. Over WinRM the transport's runner is already PowerShell-native and
// exposes RunPowerShell, so the script is passed through untouched; over any
// other transport (OpenSSH on Windows, where the login shell may be cmd.exe)
// the encoded wrapper is sent instead.
package winshell

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"golang.org/x/text/encoding/unicode"

	"air-traffic-control/backend/pkg/plugin"
)

// powershellInvocation is the fixed interpreter prefix used for encoded
// commands. -NoProfile and -NonInteractive keep machine state and prompts out
// of automation; -ExecutionPolicy Bypass is required because the encoded
// command still runs under the machine policy.
const powershellInvocation = "powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand "

// Result is the outcome of one PowerShell command: streams are kept separate so
// structured output (JSON) on stdout is never corrupted by warnings on stderr.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// PowerShellRunner is implemented by runners that execute a PowerShell script
// natively and can report stdout, stderr and the exit code separately.
type PowerShellRunner interface {
	RunPowerShell(ctx context.Context, script string) (Result, error)
}

// EncodedCommand renders script as a single powershell.exe invocation using
// -EncodedCommand (UTF-16LE, base64). The script is not modified, quoted or
// escaped, so arbitrary text survives intact.
func EncodedCommand(script string) (string, error) {
	if strings.TrimSpace(script) == "" {
		return "", fmt.Errorf("powershell script is empty")
	}
	encoder := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewEncoder()
	encoded, err := encoder.String(script)
	if err != nil {
		return "", fmt.Errorf("encode powershell script as utf-16le: %w", err)
	}
	return powershellInvocation + base64.StdEncoding.EncodeToString([]byte(encoded)), nil
}

// DecodeCommand reverses EncodedCommand. It exists for tests and diagnostics;
// it rejects anything that is not a powershell -EncodedCommand invocation.
func DecodeCommand(command string) (string, error) {
	trimmed := strings.TrimSpace(command)
	if !strings.HasPrefix(trimmed, powershellInvocation) {
		return "", fmt.Errorf("not an encoded powershell command")
	}
	payload := strings.TrimPrefix(trimmed, powershellInvocation)
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Errorf("decode base64 payload: %w", err)
	}
	decoder := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewDecoder()
	script, err := decoder.String(string(raw))
	if err != nil {
		return "", fmt.Errorf("decode utf-16le script: %w", err)
	}
	return script, nil
}

// Run executes a PowerShell script on a Windows host through the given runner.
//
// When the runner speaks PowerShell natively (the WinRM connection plugin) the
// script is executed as-is and only stdout is returned on success; stderr is
// appended to the returned output when the command fails. Otherwise the script
// is wrapped in an encoded command so an unsafe login shell cannot alter it.
func Run(ctx context.Context, r plugin.Runner, h plugin.HostFacts, script string) (string, error) {
	if r == nil {
		return "", fmt.Errorf("runner is nil")
	}
	if ps, ok := r.(PowerShellRunner); ok {
		res, err := ps.RunPowerShell(ctx, script)
		out := res.Stdout
		if err != nil {
			out = combine(res)
			return out, err
		}
		if res.ExitCode != 0 {
			return combine(res), fmt.Errorf("powershell exited with code %d: %s", res.ExitCode, strings.TrimSpace(combine(res)))
		}
		return out, nil
	}

	command, err := EncodedCommand(script)
	if err != nil {
		return "", err
	}
	return r.RunCommand(ctx, command)
}

// combine joins stdout and stderr exactly once, keeping stdout first.
func combine(res Result) string {
	out := res.Stdout
	if res.Stderr == "" {
		return out
	}
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out + res.Stderr
}

// DecodeJSONList decodes PowerShell ConvertTo-Json output into a slice.
// ConvertTo-Json emits a bare object for a single pipeline item and an array
// for several, so both shapes are accepted; empty/null output yields no items.
func DecodeJSONList[T any](raw string) ([]T, error) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
	if trimmed == "" || trimmed == "null" {
		return []T{}, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var items []T
		if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
			return nil, fmt.Errorf("decode json list: %w", err)
		}
		return items, nil
	}
	var item T
	if err := json.Unmarshal([]byte(trimmed), &item); err != nil {
		return nil, fmt.Errorf("decode json object: %w", err)
	}
	return []T{item}, nil
}
