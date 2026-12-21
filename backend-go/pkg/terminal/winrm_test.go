package terminal

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
)

// fakeWinRMStream is an in-process WinRMStream: writes land in stdin, reads
// come from the configured stdout/stderr readers, and Close is counted.
type fakeWinRMStream struct {
	stdin  *recordingWriteCloser
	stdout io.Reader
	stderr io.Reader

	mu     sync.Mutex
	closed int
}

func newFakeWinRMStream(stdout, stderr string) *fakeWinRMStream {
	return &fakeWinRMStream{
		stdin:  &recordingWriteCloser{},
		stdout: strings.NewReader(stdout),
		stderr: strings.NewReader(stderr),
	}
}

func (f *fakeWinRMStream) Stdin() io.WriteCloser {
	if f.stdin == nil {
		return nil
	}
	return f.stdin
}
func (f *fakeWinRMStream) Stdout() io.Reader { return f.stdout }
func (f *fakeWinRMStream) Stderr() io.Reader { return f.stderr }

func (f *fakeWinRMStream) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
	return nil
}

func (f *fakeWinRMStream) closeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// ctxBlockingStream returns stdout that only unblocks when the command context
// is cancelled, so Close's cancellation is observable.
type ctxBlockingStream struct {
	*fakeWinRMStream
	ctx context.Context
}

func (s *ctxBlockingStream) Stdout() io.Reader { return ctxReader{ctx: s.ctx} }
func (s *ctxBlockingStream) Stderr() io.Reader { return nil }

type ctxReader struct{ ctx context.Context }

func (r ctxReader) Read([]byte) (int, error) {
	<-r.ctx.Done()
	return 0, io.EOF
}

func TestOpenWinRMPowerShellSessionReadWriteResize(t *testing.T) {
	stream := newFakeWinRMStream("Windows PowerShell\r\nPS C:\\> ", "Get-Service: Access denied\r\n")
	var openedCtx context.Context
	session, err := OpenWinRMPowerShellSession(context.Background(), func(ctx context.Context) (WinRMStream, error) {
		openedCtx = ctx
		return stream, nil
	})
	if err != nil {
		t.Fatalf("OpenWinRMPowerShellSession: %v", err)
	}
	if openedCtx == nil {
		t.Fatal("opener did not receive a command context")
	}

	if _, err := session.Write([]byte("Get-Service\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := stream.stdin.buf.String(); got != "Get-Service\n" {
		t.Fatalf("remote stdin received %q, want %q", got, "Get-Service\n")
	}

	// Resize is an honest no-op: WinRM has no PTY to size.
	if err := session.Resize(120, 40); err != nil {
		t.Fatalf("Resize = %v, want nil (no-op)", err)
	}

	out, err := io.ReadAll(session)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	for _, want := range []string{"Windows PowerShell", "Access denied"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("output %q does not contain %q", out, want)
		}
	}

	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := stream.closeCount(); got != 1 {
		t.Fatalf("stream Close calls = %d, want 1", got)
	}
}

func TestOpenWinRMPowerShellSessionCloseCancelsContextOnce(t *testing.T) {
	stream := &ctxBlockingStream{fakeWinRMStream: newFakeWinRMStream("", "")}
	var openedCtx context.Context
	session, err := OpenWinRMPowerShellSession(context.Background(), func(ctx context.Context) (WinRMStream, error) {
		openedCtx = ctx
		stream.ctx = ctx
		return stream, nil
	})
	if err != nil {
		t.Fatalf("OpenWinRMPowerShellSession: %v", err)
	}

	if err := session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-openedCtx.Done():
	default:
		t.Fatal("Close did not cancel the command context")
	}
	if got := stream.closeCount(); got != 1 {
		t.Fatalf("stream Close calls = %d, want 1", got)
	}

	// Close is idempotent: the context and the stream are not touched again.
	if err := session.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if got := stream.closeCount(); got != 1 {
		t.Fatalf("stream Close calls after second Close = %d, want 1", got)
	}
	if _, err := session.Write([]byte("late\n")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Write after Close = %v, want io.ErrClosedPipe", err)
	}
}

func TestOpenWinRMPowerShellSessionOpenerErrorCancelsContext(t *testing.T) {
	wantErr := errors.New("winrm dial refused")
	var openedCtx context.Context
	_, err := OpenWinRMPowerShellSession(context.Background(), func(ctx context.Context) (WinRMStream, error) {
		openedCtx = ctx
		return nil, wantErr
	})
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "open PowerShell stream") {
		t.Fatalf("OpenWinRMPowerShellSession = %v, want wrapped %v", err, wantErr)
	}
	select {
	case <-openedCtx.Done():
	default:
		t.Fatal("a failed open did not cancel the command context")
	}
}

func TestOpenWinRMPowerShellSessionRejectsIncompleteSeams(t *testing.T) {
	if _, err := OpenWinRMPowerShellSession(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no PowerShell stream opener") {
		t.Fatalf("nil opener = %v, want no PowerShell stream opener", err)
	}

	if _, err := OpenWinRMPowerShellSession(context.Background(), func(context.Context) (WinRMStream, error) {
		return nil, nil
	}); err == nil || !strings.Contains(err.Error(), "no output") {
		t.Fatalf("nil stream = %v, want no output", err)
	}

	stream := &fakeWinRMStream{stdin: &recordingWriteCloser{}}
	if _, err := OpenWinRMPowerShellSession(context.Background(), func(context.Context) (WinRMStream, error) {
		return stream, nil
	}); err == nil || !strings.Contains(err.Error(), "no output") {
		t.Fatalf("stream without stdout = %v, want no output", err)
	}
	if got := stream.closeCount(); got != 1 {
		t.Fatalf("incomplete stream Close calls = %d, want 1", got)
	}
}

func TestWinRMSessionWriteWithoutStdin(t *testing.T) {
	stream := &fakeWinRMStream{stdout: strings.NewReader("")}
	session, err := OpenWinRMPowerShellSession(context.Background(), func(context.Context) (WinRMStream, error) {
		return stream, nil
	})
	if err != nil {
		t.Fatalf("OpenWinRMPowerShellSession: %v", err)
	}
	defer session.Close()

	if _, err := session.Write([]byte("x")); err == nil || !strings.Contains(err.Error(), "stdin is closed") {
		t.Fatalf("Write without stdin = %v, want stdin is closed", err)
	}
}
