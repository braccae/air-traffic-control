package winrm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	winrmlib "github.com/masterzen/winrm"

	"air-traffic-control/backend/pkg/plugin"
	"air-traffic-control/backend/pkg/winshell"
)

// fakeInteractiveStdin records what the terminal writes to the remote stdin.
type fakeInteractiveStdin struct {
	buf    bytes.Buffer
	closed int
}

func (s *fakeInteractiveStdin) Write(p []byte) (int, error) { return s.buf.Write(p) }

func (s *fakeInteractiveStdin) Close() error {
	s.closed++
	return nil
}

// fakeInteractiveCommand is an in-process interactiveCommand.
type fakeInteractiveCommand struct {
	stdin  *fakeInteractiveStdin
	stdout io.Reader
	stderr io.Reader
	closed int
}

func (c *fakeInteractiveCommand) Stdin() io.WriteCloser { return c.stdin }
func (c *fakeInteractiveCommand) Stdout() io.Reader     { return c.stdout }
func (c *fakeInteractiveCommand) Stderr() io.Reader     { return c.stderr }
func (c *fakeInteractiveCommand) Close() error          { c.closed++; return nil }

// fakeInteractiveShell records the command it is asked to run.
type fakeInteractiveShell struct {
	cmd     interactiveCommand
	err     error
	command string
	closed  int
}

func (s *fakeInteractiveShell) ExecuteWithContext(_ context.Context, command string) (interactiveCommand, error) {
	s.command = command
	if s.err != nil {
		return nil, s.err
	}
	return s.cmd, nil
}

func (s *fakeInteractiveShell) Close() error { s.closed++; return nil }

func TestOpenPowerShellStreamStreamsInputOutputAndClosesOnce(t *testing.T) {
	stdin := &fakeInteractiveStdin{}
	cmd := &fakeInteractiveCommand{
		stdin:  stdin,
		stdout: strings.NewReader("Windows PowerShell\n"),
		stderr: strings.NewReader("warning\n"),
	}
	shell := &fakeInteractiveShell{cmd: cmd}
	p := New()
	p.openShell = func(_ context.Context, h plugin.HostFacts) (shellSession, error) {
		if h.NodeID != "win1" {
			t.Errorf("opener received node %q, want win1", h.NodeID)
		}
		return shellSession{cmd: cmd, shell: shell}, nil
	}

	stream, err := p.OpenPowerShellStream(context.Background(), plugin.HostFacts{NodeID: "win1"})
	if err != nil {
		t.Fatalf("OpenPowerShellStream: %v", err)
	}

	if _, err := stream.Stdin().Write([]byte("Get-Service\n")); err != nil {
		t.Fatalf("stdin Write: %v", err)
	}
	if got := stdin.buf.String(); got != "Get-Service\n" {
		t.Fatalf("remote stdin received %q, want %q", got, "Get-Service\n")
	}

	out, err := io.ReadAll(stream.Stdout())
	if err != nil || string(out) != "Windows PowerShell\n" {
		t.Fatalf("stdout = %q, %v", out, err)
	}
	errOut, _ := io.ReadAll(stream.Stderr())
	if string(errOut) != "warning\n" {
		t.Fatalf("stderr = %q, want warning", errOut)
	}

	if err := stream.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if stdin.closed != 1 || cmd.closed != 1 || shell.closed != 1 {
		t.Fatalf("close counts: stdin=%d command=%d shell=%d, want 1 each", stdin.closed, cmd.closed, shell.closed)
	}
}

func TestOpenPowerShellStreamPropagatesOpenError(t *testing.T) {
	wantErr := errors.New("no WinRM credential")
	p := New()
	p.openShell = func(context.Context, plugin.HostFacts) (shellSession, error) {
		return shellSession{}, wantErr
	}
	if _, err := p.OpenPowerShellStream(context.Background(), plugin.HostFacts{}); !errors.Is(err, wantErr) {
		t.Fatalf("OpenPowerShellStream = %v, want %v", err, wantErr)
	}
}

func TestOpenPowerShellStreamRejectsMissingCommand(t *testing.T) {
	shell := &fakeInteractiveShell{}
	p := New()
	p.openShell = func(context.Context, plugin.HostFacts) (shellSession, error) {
		return shellSession{shell: shell}, nil
	}
	if _, err := p.OpenPowerShellStream(context.Background(), plugin.HostFacts{}); err == nil || !strings.Contains(err.Error(), "no command") {
		t.Fatalf("OpenPowerShellStream = %v, want no command", err)
	}
	if shell.closed != 1 {
		t.Fatalf("orphaned shell Close calls = %d, want 1", shell.closed)
	}
}

func TestOpenWinRMShellRejectsNonLibraryExecutor(t *testing.T) {
	p := New()
	p.newExecutor = func(plugin.HostFacts) (executor, error) {
		return &fakeExecutor{}, nil
	}
	if _, err := p.openWinRMShell(context.Background(), plugin.HostFacts{}); err == nil || !strings.Contains(err.Error(), "cannot open an interactive shell") {
		t.Fatalf("openWinRMShell = %v, want cannot open an interactive shell", err)
	}
}

func TestInteractiveClientUsesShortOperationTimeout(t *testing.T) {
	endpoint := winrmlib.NewEndpoint("127.0.0.1", 5985, false, true, nil, nil, nil, time.Second)
	client, err := winrmlib.NewClientWithParameters(endpoint, "user", "password", winrmlib.DefaultParameters)
	if err != nil {
		t.Fatalf("NewClientWithParameters: %v", err)
	}
	if client.Parameters.Timeout == InteractiveOperationTimeout {
		t.Fatalf("library default operation timeout is already %q; the test cannot tell the two apart", InteractiveOperationTimeout)
	}

	got, err := interactiveClient(client)
	if err != nil {
		t.Fatalf("interactiveClient: %v", err)
	}
	if got.Parameters.Timeout != InteractiveOperationTimeout {
		t.Fatalf("operation timeout = %q, want %q (the output poll must release the shell quickly)", got.Parameters.Timeout, InteractiveOperationTimeout)
	}
}

func TestInteractiveClientRejectsNonLibraryExecutor(t *testing.T) {
	if _, err := interactiveClient(&fakeExecutor{}); err == nil || !strings.Contains(err.Error(), "cannot open an interactive shell") {
		t.Fatalf("interactiveClient = %v, want cannot open an interactive shell", err)
	}
}

func TestOpenWinRMShellPropagatesExecutorError(t *testing.T) {
	wantErr := errors.New("hostRoute is required")
	p := New()
	p.newExecutor = func(plugin.HostFacts) (executor, error) {
		return nil, wantErr
	}
	if _, err := p.openWinRMShell(context.Background(), plugin.HostFacts{}); !errors.Is(err, wantErr) {
		t.Fatalf("openWinRMShell = %v, want %v", err, wantErr)
	}
}

func TestOpenPowerShellStreamFallsBackToRealShellOpener(t *testing.T) {
	wantErr := errors.New("hostRoute is required")
	p := New()
	p.openShell = nil
	p.newExecutor = func(plugin.HostFacts) (executor, error) {
		return nil, wantErr
	}
	if _, err := p.OpenPowerShellStream(context.Background(), plugin.HostFacts{}); !errors.Is(err, wantErr) {
		t.Fatalf("OpenPowerShellStream = %v, want %v", err, wantErr)
	}
}

func TestInteractivePowerShellCommandStreamsLines(t *testing.T) {
	command, err := interactivePowerShellCommand()
	if err != nil {
		t.Fatalf("interactivePowerShellCommand: %v", err)
	}
	script, err := winshell.DecodeCommand(command)
	if err != nil {
		t.Fatalf("interactive command is not an encoded PowerShell invocation: %v", err)
	}
	for _, want := range []string{
		"OpenStandardInput",       // reads the WinRM stdin pipe directly
		"$reader.Read()",          // one character at a time: a bare CR must not block on lookahead
		"[char]13",                // Enter from a browser terminal is CR
		"[char]10",                // LF from a pasted line
		"Invoke-Expression $line", // runs a line as soon as it is terminated
		"$ProgressPreference = 'SilentlyContinue'", // no CLIXML progress noise on stderr
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("interactive PowerShell script does not contain %q:\n%s", want, script)
		}
	}
	for _, reject := range []string{"-Command -", "-NoExit"} {
		if strings.Contains(command, reject) {
			t.Fatalf("interactive command %q uses %q, which stops streaming after the first chunk", command, reject)
		}
	}
}
