package agent

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	agentv1 "air-traffic-control/backend/pkg/agent/proto/agentv1"
)

// coverSessionStream is the narrowest agent stream a Session needs: only Send
// is ever called, so the embedded grpc.ServerStream stays nil and Recv is
// unused. sendFn lets a test fail a write, close the session mid-request or
// correlate a reply to the pending request ID.
type coverSessionStream struct {
	grpc.ServerStream
	sendFn func(*agentv1.ServerMessage) error
	sent   []*agentv1.ServerMessage
}

var _ agentv1.AgentService_ConnectServer = (*coverSessionStream)(nil)

func (s *coverSessionStream) Send(msg *agentv1.ServerMessage) error {
	s.sent = append(s.sent, msg)
	if s.sendFn != nil {
		return s.sendFn(msg)
	}
	return nil
}

func (s *coverSessionStream) Recv() (*agentv1.AgentMessage, error) { return nil, io.EOF }

// coverAudit records audit events in memory.
type coverAudit struct{ events []AuditEvent }

func (a *coverAudit) Log(ev AuditEvent) error { a.events = append(a.events, ev); return nil }
func (a *coverAudit) Close() error            { return nil }

// newCoverSession builds a real Session around a fake stream, with a hello and
// limits that let several requests run in one test.
func newCoverSession(t *testing.T, stream agentv1.AgentService_ConnectServer, audit AuditLogger) *Session {
	t.Helper()
	cfg := Config{MaxInflight: 4, RequestsPerMinute: 120, ExecTimeout: time.Minute}.WithDefaults()
	return newSession(
		"cover-session",
		stream,
		&agentv1.ClientHello{
			HostId:           "node-cover",
			AgentVersion:     "1.2.3",
			Platform:         "linux/amd64",
			WireguardAddress: "10.99.0.9",
			Capabilities:     []string{"exec"},
		},
		Identity{HostID: "node-cover", Serial: "01", NotAfter: time.Now().Add(time.Hour)},
		"100.64.0.1:5555",
		cfg,
		audit,
	)
}

// coverRequestID extracts the correlation ID from any request the session sends.
func coverRequestID(msg *agentv1.ServerMessage) string {
	switch payload := msg.GetPayload().(type) {
	case *agentv1.ServerMessage_ExecRequest:
		return payload.ExecRequest.GetRequestId()
	case *agentv1.ServerMessage_FileReadRequest:
		return payload.FileReadRequest.GetRequestId()
	case *agentv1.ServerMessage_FileWriteRequest:
		return payload.FileWriteRequest.GetRequestId()
	case *agentv1.ServerMessage_Cancel:
		return payload.Cancel.GetRequestId()
	default:
		return ""
	}
}

func TestCoverSessionAccessorsAndClose(t *testing.T) {
	s := newCoverSession(t, &coverSessionStream{}, nil)
	if got := s.ID(); got != "cover-session" {
		t.Errorf("ID() = %q, want cover-session", got)
	}
	if got := s.WireGuardAddress(); got != "10.99.0.9" {
		t.Errorf("WireGuardAddress() = %q, want 10.99.0.9", got)
	}
	if s.Closed() {
		t.Fatal("a fresh session must not report closed")
	}
	// Before close there is no recorded reason, only the sentinel.
	if err := s.closeError(); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("closeError() before close = %v, want ErrSessionClosed", err)
	}

	s.close("")
	if !s.Closed() {
		t.Fatal("Closed() = false after close")
	}
	err := s.closeError()
	if !errors.Is(err, ErrSessionClosed) || !strings.Contains(err.Error(), "session closed") {
		t.Fatalf("closeError() after an empty reason = %v, want ErrSessionClosed: session closed", err)
	}

	// close is once-only: a later reason never replaces the first.
	s.close("later reason")
	if err := s.closeError(); strings.Contains(err.Error(), "later reason") {
		t.Fatalf("closeError() = %v, want the first reason to win", err)
	}

	explicit := newCoverSession(t, &coverSessionStream{}, nil)
	explicit.close("certificate revoked")
	if err := explicit.closeError(); !errors.Is(err, ErrSessionClosed) || !strings.Contains(err.Error(), "certificate revoked") {
		t.Fatalf("closeError() = %v, want the explicit reason", err)
	}
}

func TestCoverSessionClosedSessionRejectsWork(t *testing.T) {
	s := newCoverSession(t, &coverSessionStream{}, nil)
	s.close("drained")
	ctx := context.Background()

	release, err := s.acquire(ctx)
	if release != nil || !errors.Is(err, ErrSessionClosed) || !strings.Contains(err.Error(), "drained") {
		t.Fatalf("acquire() on a closed session = (release set: %v, err: %v), want ErrSessionClosed with the reason", release != nil, err)
	}
	if _, err := s.RunCommand(ctx, "uptime"); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("RunCommand() on a closed session = %v, want ErrSessionClosed", err)
	}
	if _, err := s.ReadFile(ctx, "/etc/hostname", 0); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("ReadFile() on a closed session = %v, want ErrSessionClosed", err)
	}
	if _, err := s.WriteFile(ctx, "/tmp/out", []byte("x"), 0o600, false); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("WriteFile() on a closed session = %v, want ErrSessionClosed", err)
	}
}

func TestCoverSessionSendFailures(t *testing.T) {
	stream := &coverSessionStream{sendFn: func(*agentv1.ServerMessage) error {
		return errors.New("stream broken")
	}}
	// A nil audit logger exercises the auditAction guard on the error path:
	// a failed audit must never replace the operation's own error.
	s := newCoverSession(t, stream, nil)
	ctx := context.Background()

	if _, err := s.RunCommand(ctx, "uptime"); err == nil ||
		!strings.Contains(err.Error(), "agent: send to node-cover") || !strings.Contains(err.Error(), "stream broken") {
		t.Fatalf("RunCommand() send failure = %v, want the wrapped stream error", err)
	}
	if _, err := s.ReadFile(ctx, "/etc/hostname", 0); err == nil || !strings.Contains(err.Error(), "stream broken") {
		t.Fatalf("ReadFile() send failure = %v, want the stream error", err)
	}
	if _, err := s.WriteFile(ctx, "/tmp/out", []byte("x"), 0o600, false); err == nil || !strings.Contains(err.Error(), "stream broken") {
		t.Fatalf("WriteFile() send failure = %v, want the stream error", err)
	}
}

func TestCoverSessionContextCancellationSendsCancel(t *testing.T) {
	stream := &coverSessionStream{}
	s := newCoverSession(t, stream, &coverAudit{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.ReadFile(ctx, "/etc/hostname", 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReadFile() with a cancelled context = %v, want context.Canceled", err)
	}
	if _, err := s.WriteFile(ctx, "/tmp/out", []byte("x"), 0o600, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("WriteFile() with a cancelled context = %v, want context.Canceled", err)
	}

	// Each call sends its request and then a CancelRequest for the same ID.
	if len(stream.sent) != 4 {
		t.Fatalf("sent %d messages, want 4 (request+cancel per call)", len(stream.sent))
	}
	for _, i := range []int{0, 2} {
		requestID := coverRequestID(stream.sent[i])
		if requestID == "" || coverRequestID(stream.sent[i+1]) != requestID {
			t.Errorf("cancel %q does not match request %q", coverRequestID(stream.sent[i+1]), requestID)
		}
	}
}

// newClosingCoverSession returns a session whose stream closes it while the
// first request is being written, so the caller waits on <-s.closed.
func newClosingCoverSession(t *testing.T, reason string) *Session {
	t.Helper()
	var s *Session
	stream := &coverSessionStream{sendFn: func(*agentv1.ServerMessage) error {
		s.close(reason)
		return nil
	}}
	s = newCoverSession(t, stream, &coverAudit{})
	return s
}

func TestCoverSessionClosedWhileWaiting(t *testing.T) {
	ctx := context.Background()

	t.Run("run command", func(t *testing.T) {
		s := newClosingCoverSession(t, "peer disconnected")
		_, err := s.RunCommand(ctx, "uptime")
		if !errors.Is(err, ErrSessionClosed) || !strings.Contains(err.Error(), "peer disconnected") {
			t.Fatalf("RunCommand() = %v, want ErrSessionClosed with the close reason", err)
		}
	})
	t.Run("read file", func(t *testing.T) {
		s := newClosingCoverSession(t, "peer disconnected")
		_, err := s.ReadFile(ctx, "/etc/hostname", 0)
		if !errors.Is(err, ErrSessionClosed) || !strings.Contains(err.Error(), "peer disconnected") {
			t.Fatalf("ReadFile() = %v, want ErrSessionClosed with the close reason", err)
		}
	})
	t.Run("write file", func(t *testing.T) {
		s := newClosingCoverSession(t, "peer disconnected")
		_, err := s.WriteFile(ctx, "/tmp/out", []byte("x"), 0o600, false)
		if !errors.Is(err, ErrSessionClosed) || !strings.Contains(err.Error(), "peer disconnected") {
			t.Fatalf("WriteFile() = %v, want ErrSessionClosed with the close reason", err)
		}
	})
}

func TestCoverSessionWrongReplyType(t *testing.T) {
	var s *Session
	stream := &coverSessionStream{sendFn: func(msg *agentv1.ServerMessage) error {
		// A heartbeat ack correlated to the pending request is delivered to the
		// waiter but is not the reply type any of the three requests expects.
		s.handleResponse(coverRequestID(msg), &agentv1.AgentMessage{
			Payload: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{SentUnix: 1}},
		})
		return nil
	}}
	s = newCoverSession(t, stream, &coverAudit{})
	ctx := context.Background()

	if _, err := s.RunCommand(ctx, "uptime"); err == nil || !strings.Contains(err.Error(), "unexpected reply type for exec request") {
		t.Fatalf("RunCommand() wrong reply = %v, want the exec reply-type error", err)
	}
	if _, err := s.ReadFile(ctx, "/etc/hostname", 0); err == nil || !strings.Contains(err.Error(), "unexpected reply type for file read request") {
		t.Fatalf("ReadFile() wrong reply = %v, want the file read reply-type error", err)
	}
	if _, err := s.WriteFile(ctx, "/tmp/out", []byte("x"), 0o600, false); err == nil || !strings.Contains(err.Error(), "unexpected reply type for file write request") {
		t.Fatalf("WriteFile() wrong reply = %v, want the file write reply-type error", err)
	}
}

func TestCoverSessionWriteFileErrorReply(t *testing.T) {
	audit := &coverAudit{}
	var s *Session
	stream := &coverSessionStream{sendFn: func(msg *agentv1.ServerMessage) error {
		id := coverRequestID(msg)
		s.handleResponse(id, &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_FileWriteResponse{
			FileWriteResponse: &agentv1.FileWriteResponse{RequestId: id, BytesWritten: 7, Error: "disk full"},
		}})
		return nil
	}}
	s = newCoverSession(t, stream, audit)

	written, err := s.WriteFile(context.Background(), "/tmp/out", []byte("payload"), 0o600, false)
	if written != 7 || err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("WriteFile() = (%d, %v), want 7 bytes and the agent error", written, err)
	}
	if len(audit.events) != 1 {
		t.Fatalf("audit recorded %d events, want 1: %+v", len(audit.events), audit.events)
	}
	ev := audit.events[0]
	if ev.Event != AuditFileWrite || ev.Outcome != "error" || ev.Error != "disk full" || ev.ExitCode != -1 || ev.HostID != "node-cover" {
		t.Fatalf("unexpected audit event: %+v", ev)
	}
}

func TestCoverSessionHandleResponseEdges(t *testing.T) {
	s := newCoverSession(t, &coverSessionStream{}, nil)
	reply := &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{SentUnix: 1}}}

	if s.handleResponse("", reply) {
		t.Fatal("handleResponse() with an empty request ID = true, want false")
	}
	if s.handleResponse("unknown", reply) {
		t.Fatal("handleResponse() for an unknown request = true, want false")
	}

	ch := s.registerPending("req-1")
	if !s.handleResponse("req-1", reply) {
		t.Fatal("handleResponse() for a pending request = false, want true")
	}
	// The waiter's buffer already holds a reply: a second one is dropped
	// instead of blocking the stream reader.
	if !s.handleResponse("req-1", reply) {
		t.Fatal("handleResponse() with a full waiter buffer = false, want true")
	}
	if got := <-ch; got != reply {
		t.Fatalf("waiter received %v, want the first reply", got)
	}
	s.finishPending("req-1")
	if pending := s.Info().Pending; pending != 0 {
		t.Fatalf("Pending = %d after finishPending, want 0", pending)
	}
}

func TestCoverTruncate(t *testing.T) {
	if got := truncate("short", 10); got != "short" {
		t.Errorf("truncate(short) = %q, want it unchanged", got)
	}
	if got := truncate("exact", 5); got != "exact" {
		t.Errorf("truncate(exact) = %q, want it unchanged at the boundary", got)
	}
	if got, want := truncate(strings.Repeat("x", 20), 5), "xxxxx…(truncated)"; got != want {
		t.Errorf("truncate(long) = %q, want %q", got, want)
	}
}
