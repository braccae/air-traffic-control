package terminal

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// WinRMStream is the interactive pipe triple of a persistent WinRM command:
// stdin accepts keystrokes while stdout and stderr deliver the remote
// PowerShell output. It is the seam between the terminal session and the WinRM
// transport, so the session is testable without a Windows host.
type WinRMStream interface {
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Stderr() io.Reader
	Close() error
}

// WinRMStreamOpener starts a persistent PowerShell command over WinRM under
// ctx and returns its streaming pipes. The session cancels ctx on Close, which
// terminates the remote command.
type WinRMStreamOpener func(ctx context.Context) (WinRMStream, error)

// winrmSession adapts a streaming WinRM command to PTYSession. WinRM has no
// PTY, so Resize is an honest no-op.
type winrmSession struct {
	stream WinRMStream
	cancel context.CancelFunc
	output *io.PipeReader

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// OpenWinRMPowerShellSession starts a persistent PowerShell command via open
// and wraps it as an interactive PTYSession. Read returns the merged
// stdout/stderr a terminal screen can show and Write sends keystrokes to the
// remote stdin.
func OpenWinRMPowerShellSession(ctx context.Context, open WinRMStreamOpener) (PTYSession, error) {
	if open == nil {
		return nil, fmt.Errorf("winrm: no PowerShell stream opener configured")
	}
	cmdCtx, cancel := context.WithCancel(ctx)
	stream, err := open(cmdCtx)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("winrm: open PowerShell stream: %w", err)
	}
	if stream == nil || stream.Stdout() == nil {
		cancel()
		if stream != nil {
			_ = stream.Close()
		}
		return nil, fmt.Errorf("winrm: PowerShell stream has no output")
	}
	s := &winrmSession{stream: stream, cancel: cancel}
	s.output = s.mergeOutput()
	return s, nil
}

// mergeOutput interleaves stdout and stderr into the single stream a terminal
// renders. Closing the returned reader unblocks a pending Read during Close.
func (s *winrmSession) mergeOutput() *io.PipeReader {
	pr, pw := io.Pipe()
	var readers []io.Reader
	if stdout := s.stream.Stdout(); stdout != nil {
		readers = append(readers, stdout)
	}
	if stderr := s.stream.Stderr(); stderr != nil {
		readers = append(readers, stderr)
	}
	var wg sync.WaitGroup
	wg.Add(len(readers))
	for _, r := range readers {
		go func(r io.Reader) {
			defer wg.Done()
			_, _ = io.Copy(pw, r)
		}(r)
	}
	go func() {
		wg.Wait()
		_ = pw.Close()
	}()
	return pr
}

func (s *winrmSession) Read(p []byte) (int, error) {
	return s.output.Read(p)
}

func (s *winrmSession) Write(p []byte) (int, error) {
	if s.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	stdin := s.stream.Stdin()
	if stdin == nil {
		return 0, fmt.Errorf("winrm: stdin is closed")
	}
	return stdin.Write(p)
}

// Resize is a no-op: the WinRM protocol exposes no PTY, so there is no window
// size to set. It reports success because the terminal is valid at any size.
func (s *winrmSession) Resize(cols, rows int) error {
	return nil
}

// Close cancels the command context exactly once, closes the WinRM stream and
// unblocks a pending Read.
func (s *winrmSession) Close() error {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		s.cancel()
		s.closeErr = s.stream.Close()
		_ = s.output.CloseWithError(io.EOF)
	})
	return s.closeErr
}
