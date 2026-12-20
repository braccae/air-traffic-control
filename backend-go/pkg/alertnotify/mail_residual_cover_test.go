package alertnotify

// This file pins the residual arms of mail.go.Send: the post-STARTTLS and
// post-DATA context checks, and the message-write error. The envelope parse
// fallback is a ceiling because Validate runs the same mail.ParseAddress on the
// same values first; it is documented in the PR body.

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// latchContext reports no error until the test latches one. Done stays nil, so
// context.AfterFunc inside Send never arms a connection deadline: that makes
// the ctx.Err checks after STARTTLS and after DATA deterministic instead of a
// timing race with a real cancellation.
type latchContext struct {
	context.Context
	mu  sync.Mutex
	err error
}

func newLatchContext() *latchContext {
	return &latchContext{Context: context.Background()}
}

func (c *latchContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *latchContext) latch(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = err
}

// startSMTP runs one scripted SMTP session per accepted connection on
// loopback. The scripts never call t, so a session that outlives the test can
// not log after it; the Send result carries the assertion instead.
func startSMTP(t *testing.T, serve func(conn net.Conn, r *bufio.Reader, w *bufio.Writer, stop <-chan struct{})) (host string, port int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	stop := make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		_ = listener.Close()
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				serve(conn, bufio.NewReader(conn), bufio.NewWriter(conn), stop)
			}()
		}
	}()
	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("split address: %v", err)
	}
	port, err = strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}
	return host, port
}

func smtpReply(w *bufio.Writer, format string, args ...any) {
	fmt.Fprintf(w, format+"\r\n", args...)
	_ = w.Flush()
}

// smtpExpect reads one command line and checks its prefix.
func smtpExpect(r *bufio.Reader, prefix string) error {
	line, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(strings.ToUpper(line), prefix) {
		return fmt.Errorf("command %q does not start with %q", line, prefix)
	}
	return nil
}

// mailConfigTo builds a config for a scripted server instead of the shared
// fakeSMTP, which has no hook for these scripted dialogues.
func mailConfigTo(host string, port int, mutate func(*MailConfig)) MailConfig {
	cfg := MailConfig{
		Host:      host,
		Port:      port,
		From:      "atc@example.com",
		To:        []string{"ops@example.com"},
		TLS:       mailTLSNone,
		Timeout:   5 * time.Second,
		TLSConfig: &tls.Config{InsecureSkipVerify: true},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return cfg
}

func TestMailSendContextErrorAfterStartTLS(t *testing.T) {
	// mail.go:230-231: the context check after the STARTTLS handshake.
	ctx := newLatchContext()
	cert := testCertificate(t)
	host, port := startSMTP(t, func(conn net.Conn, r *bufio.Reader, w *bufio.Writer, _ <-chan struct{}) {
		smtpReply(w, "220 fake ESMTP ready")
		if err := smtpExpect(r, "EHLO"); err != nil {
			return
		}
		smtpReply(w, "250-fake greets you")
		smtpReply(w, "250-STARTTLS")
		smtpReply(w, "250 OK")
		if err := smtpExpect(r, "STARTTLS"); err != nil {
			return
		}
		smtpReply(w, "220 go ahead")
		tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
		if err := tlsConn.Handshake(); err != nil {
			return
		}
		tr := bufio.NewReader(tlsConn)
		tw := bufio.NewWriter(tlsConn)
		if err := smtpExpect(tr, "EHLO"); err != nil {
			return
		}
		// StartTLS ends with this EHLO exchange; latch before answering it so
		// the check that follows the call is guaranteed to see the error.
		ctx.latch(context.Canceled)
		smtpReply(tw, "250 OK")
	})

	cfg := mailConfigTo(host, port, func(c *MailConfig) { c.TLS = mailTLSStartTLS })
	if err := cfg.Send(ctx, "subject", "body"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Send error = %v, want context.Canceled", err)
	}
}

func TestMailSendWriteError(t *testing.T) {
	// mail.go:263-265: a write that fails mid-message. The server accepts
	// DATA, shrinks its receive window and stops reading, so a large message
	// fills the socket buffers and blocks until the send deadline.
	host, port := startSMTP(t, func(conn net.Conn, r *bufio.Reader, w *bufio.Writer, stop <-chan struct{}) {
		smtpReply(w, "220 fake ESMTP ready")
		if err := smtpExpect(r, "EHLO"); err != nil {
			return
		}
		smtpReply(w, "250 OK")
		if err := smtpExpect(r, "MAIL FROM"); err != nil {
			return
		}
		smtpReply(w, "250 sender ok")
		if err := smtpExpect(r, "RCPT TO"); err != nil {
			return
		}
		smtpReply(w, "250 recipient ok")
		if err := smtpExpect(r, "DATA"); err != nil {
			return
		}
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetReadBuffer(1024)
		}
		smtpReply(w, "354 end with <CRLF>.<CRLF>")
		<-stop
	})

	cfg := mailConfigTo(host, port, func(c *MailConfig) { c.Timeout = 500 * time.Millisecond })
	err := cfg.Send(context.Background(), "subject", strings.Repeat("x", 16<<20))
	if err == nil || !strings.Contains(err.Error(), "smtp message") {
		t.Fatalf("Send error = %v, want the smtp message write error", err)
	}
}

func TestMailSendContextErrorAfterData(t *testing.T) {
	// mail.go:270-271: the context check after the DATA phase, before QUIT.
	ctx := newLatchContext()
	host, port := startSMTP(t, func(conn net.Conn, r *bufio.Reader, w *bufio.Writer, _ <-chan struct{}) {
		smtpReply(w, "220 fake ESMTP ready")
		if err := smtpExpect(r, "EHLO"); err != nil {
			return
		}
		smtpReply(w, "250 OK")
		if err := smtpExpect(r, "MAIL FROM"); err != nil {
			return
		}
		smtpReply(w, "250 sender ok")
		if err := smtpExpect(r, "RCPT TO"); err != nil {
			return
		}
		smtpReply(w, "250 recipient ok")
		if err := smtpExpect(r, "DATA"); err != nil {
			return
		}
		smtpReply(w, "354 end with <CRLF>.<CRLF>")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if line == ".\r\n" {
				break
			}
		}
		// writer.Close is waiting for this reply; latching first makes the
		// check that follows it see the error, before QUIT could be sent.
		ctx.latch(context.Canceled)
		smtpReply(w, "250 queued")
	})

	cfg := mailConfigTo(host, port, nil)
	if err := cfg.Send(ctx, "subject", "body"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Send error = %v, want context.Canceled", err)
	}
}
