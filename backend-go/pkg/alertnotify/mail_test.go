package alertnotify

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// fake SMTP server
// ---------------------------------------------------------------------------

// fakeSMTP is a scripted SMTP server: it records the dialogue and the delivered
// messages, can refuse individual steps, and upgrades to TLS with a generated
// self-signed certificate. It listens on loopback only.
type fakeSMTP struct {
	cert tls.Certificate

	// Script, fixed before the listener starts.
	startTLS      bool
	auth          bool
	authFail      bool
	mailFail      bool
	rcptFail      bool
	dataFail      bool
	dataReject    bool
	quitDrop      bool
	implicit      bool
	stallGreeting bool

	addr     string
	accepted chan struct{}

	mu         sync.Mutex
	dialogue   []string
	messages   []string
	recipients []string
	sender     string
}

// newFakeSMTP starts a server. The options run before the listener accepts, so
// the handler never races on the script fields.
func newFakeSMTP(t *testing.T, options ...func(*fakeSMTP)) *fakeSMTP {
	t.Helper()
	server := &fakeSMTP{
		cert:     testCertificate(t),
		startTLS: true,
		auth:     true,
		accepted: make(chan struct{}, 8),
	}
	for _, option := range options {
		option(server)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go server.handle(conn)
		}
	}()
	server.addr = listener.Addr().String()
	return server
}

func (s *fakeSMTP) hostPort(t *testing.T) (string, int) {
	t.Helper()
	host, portText, err := net.SplitHostPort(s.addr)
	if err != nil {
		t.Fatalf("split address %q: %v", s.addr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("parse port %q: %v", portText, err)
	}
	return host, port
}

func (s *fakeSMTP) record(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dialogue = append(s.dialogue, line)
}

func (s *fakeSMTP) dialogueText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.dialogue, "\n")
}

func (s *fakeSMTP) message(t *testing.T) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.messages) == 0 {
		t.Fatal("no message delivered")
	}
	return s.messages[len(s.messages)-1]
}

func (s *fakeSMTP) messageCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.messages)
}

func (s *fakeSMTP) senderLine() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sender
}

func (s *fakeSMTP) recipientLines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.recipients...)
}

func (s *fakeSMTP) handle(conn net.Conn) {
	defer conn.Close()
	select {
	case s.accepted <- struct{}{}:
	default:
	}
	if s.stallGreeting {
		// Stay silent until the client gives up and closes the connection.
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	if s.implicit {
		tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{s.cert}})
		if err := tlsConn.Handshake(); err != nil {
			return
		}
		conn = tlsConn
	}

	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	reply := func(format string, args ...any) {
		fmt.Fprintf(writer, format+"\r\n", args...)
		_ = writer.Flush()
	}
	record := func(line string) { s.record(line) }

	record("S: 220")
	reply("220 fake ESMTP ready")
	tlsActive := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		record("C: " + line)
		command := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(command, "EHLO"), strings.HasPrefix(command, "HELO"):
			reply("250-fake greets you")
			if s.startTLS && !tlsActive {
				reply("250-STARTTLS")
			}
			if s.auth {
				reply("250-AUTH PLAIN")
			}
			reply("250 OK")
		case command == "STARTTLS":
			if !s.startTLS || tlsActive {
				reply("454 TLS not available")
				continue
			}
			reply("220 go ahead")
			tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{s.cert}})
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn = tlsConn
			tlsActive = true
			reader = bufio.NewReader(conn)
			writer = bufio.NewWriter(conn)
		case strings.HasPrefix(command, "AUTH"):
			if !s.auth {
				reply("502 AUTH not supported")
				continue
			}
			if s.authFail {
				reply("535 5.7.8 authentication failed")
				continue
			}
			reply("235 2.7.0 accepted")
		case strings.HasPrefix(command, "MAIL FROM"):
			if s.mailFail {
				reply("550 sender rejected")
				continue
			}
			s.mu.Lock()
			s.sender = line
			s.mu.Unlock()
			reply("250 sender ok")
		case strings.HasPrefix(command, "RCPT TO"):
			if s.rcptFail {
				reply("550 no such user")
				continue
			}
			s.mu.Lock()
			s.recipients = append(s.recipients, line)
			s.mu.Unlock()
			reply("250 recipient ok")
		case command == "DATA":
			if s.dataFail {
				reply("554 no data today")
				continue
			}
			reply("354 end with <CRLF>.<CRLF>")
			var data strings.Builder
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if line == ".\r\n" {
					break
				}
				if strings.HasPrefix(line, "..") {
					line = line[1:] // undo the SMTP dot-stuffing
				}
				data.WriteString(line)
			}
			s.mu.Lock()
			s.messages = append(s.messages, data.String())
			s.mu.Unlock()
			if s.dataReject {
				reply("552 message rejected")
				continue
			}
			reply("250 queued")
		case command == "RSET":
			reply("250 reset")
		case command == "NOOP":
			reply("250 ok")
		case command == "QUIT":
			if s.quitDrop {
				return
			}
			reply("221 bye")
			return
		default:
			reply("500 command not recognized")
		}
	}
}

// testCertificate generates an in-memory self-signed certificate for
// 127.0.0.1, so the TLS tests need no files and no network.
func testCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// mailConfigFor builds a config pointing at the fake server. The default is a
// plaintext, unauthenticated session; mutate changes one field per test.
func mailConfigFor(t *testing.T, server *fakeSMTP, mutate func(*MailConfig)) MailConfig {
	t.Helper()
	host, port := server.hostPort(t)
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

// ---------------------------------------------------------------------------
// configuration
// ---------------------------------------------------------------------------

func TestMailConfigFromEnvDisabled(t *testing.T) {
	for name, lookup := range map[string]func(string) string{
		"nil lookup": nil,
		"empty":      func(string) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			cfg, on, err := MailConfigFromEnv(lookup)
			if err != nil || on {
				t.Fatalf("MailConfigFromEnv = (%+v, %v, %v), want disabled without error", cfg, on, err)
			}
			if cfg.Host != "" || cfg.Port != 0 || cfg.To != nil {
				t.Fatalf("disabled config = %+v, want the zero value", cfg)
			}
		})
	}
}

func TestMailConfigFromEnv(t *testing.T) {
	base := map[string]string{
		"ATC_ALERT_SMTP_HOST": "smtp.example.com",
		"ATC_ALERT_SMTP_FROM": "atc@example.com",
		"ATC_ALERT_SMTP_TO":   "ops@example.com",
	}
	lookup := func(extra map[string]string) func(string) string {
		env := map[string]string{}
		for key, value := range base {
			env[key] = value
		}
		for key, value := range extra {
			env[key] = value
		}
		return func(key string) string { return env[key] }
	}

	t.Run("defaults", func(t *testing.T) {
		cfg, on, err := MailConfigFromEnv(lookup(nil))
		if err != nil || !on {
			t.Fatalf("MailConfigFromEnv = (%+v, %v, %v), want enabled", cfg, on, err)
		}
		if cfg.Port != 587 || cfg.TLS != mailTLSStartTLS || cfg.Timeout != 10*time.Second {
			t.Fatalf("defaults = %+v, want port 587, starttls and 10s", cfg)
		}
		if len(cfg.To) != 1 || cfg.To[0] != "ops@example.com" {
			t.Fatalf("To = %v", cfg.To)
		}
	})

	t.Run("explicit", func(t *testing.T) {
		cfg, on, err := MailConfigFromEnv(lookup(map[string]string{
			"ATC_ALERT_SMTP_PORT":     "2525",
			"ATC_ALERT_SMTP_TO":       " first@example.com, ,second@example.com ,",
			"ATC_ALERT_SMTP_USERNAME": "mailer",
			"ATC_ALERT_SMTP_PASSWORD": "hunter2",
			"ATC_ALERT_SMTP_TLS":      "implicit",
			"ATC_ALERT_SMTP_TIMEOUT":  "3s",
		}))
		if err != nil || !on {
			t.Fatalf("MailConfigFromEnv = (%+v, %v, %v), want enabled", cfg, on, err)
		}
		if cfg.Port != 2525 || cfg.TLS != mailTLSImplicit || cfg.Timeout != 3*time.Second {
			t.Fatalf("cfg = %+v", cfg)
		}
		if cfg.Username != "mailer" || cfg.Password != "hunter2" {
			t.Fatalf("credentials = %q/%q", cfg.Username, cfg.Password)
		}
		if len(cfg.To) != 2 || cfg.To[0] != "first@example.com" || cfg.To[1] != "second@example.com" {
			t.Fatalf("To = %v, want the trimmed addresses", cfg.To)
		}
	})

	cases := []struct {
		name  string
		extra map[string]string
		want  string
	}{
		{"invalid port", map[string]string{"ATC_ALERT_SMTP_PORT": "0"}, "ATC_ALERT_SMTP_PORT"},
		{"non-numeric port", map[string]string{"ATC_ALERT_SMTP_PORT": "abc"}, "ATC_ALERT_SMTP_PORT"},
		{"invalid tls", map[string]string{"ATC_ALERT_SMTP_TLS": "bogus"}, "ATC_ALERT_SMTP_TLS"},
		{"invalid timeout", map[string]string{"ATC_ALERT_SMTP_TIMEOUT": "-1s"}, "ATC_ALERT_SMTP_TIMEOUT"},
		{"unparseable timeout", map[string]string{"ATC_ALERT_SMTP_TIMEOUT": "soon"}, "ATC_ALERT_SMTP_TIMEOUT"},
		{"invalid from", map[string]string{"ATC_ALERT_SMTP_FROM": "not-an-address"}, "from"},
		{"missing to", map[string]string{"ATC_ALERT_SMTP_TO": ""}, "recipients"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, on, err := MailConfigFromEnv(lookup(tc.extra))
			if err == nil || on {
				t.Fatalf("MailConfigFromEnv = (%+v, %v, %v), want an error", cfg, on, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to mention %q", err, tc.want)
			}
		})
	}

	t.Run("password never in the error", func(t *testing.T) {
		const password = "hunter2-secret"
		_, _, err := MailConfigFromEnv(lookup(map[string]string{
			"ATC_ALERT_SMTP_PASSWORD": password,
			"ATC_ALERT_SMTP_PORT":     "nope",
		}))
		if err == nil {
			t.Fatal("expected an error")
		}
		if strings.Contains(err.Error(), password) {
			t.Fatalf("error leaked the password: %v", err)
		}
	})
}

func TestMailConfigValidate(t *testing.T) {
	valid := MailConfig{
		Host:    "smtp.example.com",
		Port:    587,
		From:    "ATC <atc@example.com>",
		To:      []string{"ops@example.com"},
		TLS:     mailTLSStartTLS,
		Timeout: 10 * time.Second,
	}
	cases := []struct {
		name    string
		mutate  func(*MailConfig)
		wantErr bool
	}{
		{name: "valid"},
		{name: "empty TLS is the starttls default", mutate: func(c *MailConfig) { c.TLS = "" }},
		{name: "empty host", mutate: func(c *MailConfig) { c.Host = " " }, wantErr: true},
		{name: "port zero", mutate: func(c *MailConfig) { c.Port = 0 }, wantErr: true},
		{name: "port too high", mutate: func(c *MailConfig) { c.Port = 70000 }, wantErr: true},
		{name: "from not an address", mutate: func(c *MailConfig) { c.From = "not-an-address" }, wantErr: true},
		{name: "from with a line break", mutate: func(c *MailConfig) { c.From = "atc@example.com\r\nBcc: victim@example.com" }, wantErr: true},
		{name: "to with a line break", mutate: func(c *MailConfig) { c.To = []string{"ops@example.com\nBcc: victim@example.com"} }, wantErr: true},
		{name: "no recipients", mutate: func(c *MailConfig) { c.To = nil }, wantErr: true},
		{name: "empty recipient", mutate: func(c *MailConfig) { c.To = []string{""} }, wantErr: true},
		{name: "unknown TLS mode", mutate: func(c *MailConfig) { c.TLS = "bogus" }, wantErr: true},
		{name: "zero timeout", mutate: func(c *MailConfig) { c.Timeout = 0 }, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			if tc.mutate != nil {
				tc.mutate(&cfg)
			}
			err := cfg.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("Validate = nil, want an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate = %v, want nil", err)
			}
		})
	}
}

func TestMailSendRejectsInvalidConfig(t *testing.T) {
	cfg := MailConfig{Host: "127.0.0.1", Port: 25, To: []string{"ops@example.com"}, Timeout: time.Second}
	if err := cfg.Send(context.Background(), "subject", "body"); err == nil {
		t.Fatal("Send with an empty From succeeded, want an error")
	}
}

// ---------------------------------------------------------------------------
// sending
// ---------------------------------------------------------------------------

func TestMailSendPlain(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.startTLS = false; s.auth = false })
	cfg := mailConfigFor(t, server, nil)

	body := "line one\r\nline two\nline three\rline four"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cfg.Send(ctx, "disk full", body); err != nil {
		t.Fatalf("Send: %v", err)
	}

	message := server.message(t)
	for _, want := range []string{
		"From: atc@example.com\r\n",
		"To: ops@example.com\r\n",
		"Subject: disk full\r\n",
		"MIME-Version: 1.0\r\n",
		"Content-Type: text/plain; charset=utf-8\r\n",
		"\r\n\r\nline one\r\nline two\r\nline three\r\nline four",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("message misses %q:\n%s", want, message)
		}
	}
	// Every line ending is CRLF, never a bare LF.
	if strings.Contains(strings.ReplaceAll(message, "\r\n", ""), "\n") {
		t.Fatalf("message contains a bare LF:\n%q", message)
	}
	// The Date header is a real RFC 5322 date.
	for _, line := range strings.Split(message, "\r\n") {
		if value, ok := strings.CutPrefix(line, "Date: "); ok {
			if _, err := mail.ParseDate(value); err != nil {
				t.Fatalf("Date %q does not parse: %v", value, err)
			}
		}
	}
	if !strings.Contains(server.dialogueText(), "C: QUIT") {
		t.Fatalf("dialogue has no QUIT:\n%s", server.dialogueText())
	}
}

func TestMailSendStartTLS(t *testing.T) {
	server := newFakeSMTP(t)
	cfg := mailConfigFor(t, server, func(c *MailConfig) { c.TLS = mailTLSStartTLS })

	if err := cfg.Send(context.Background(), "subject", "body"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !strings.Contains(server.dialogueText(), "C: STARTTLS") {
		t.Fatalf("dialogue has no STARTTLS:\n%s", server.dialogueText())
	}
	if server.messageCount() != 1 {
		t.Fatalf("delivered %d messages, want 1", server.messageCount())
	}
}

func TestMailSendImplicitTLS(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.implicit = true })
	cfg := mailConfigFor(t, server, func(c *MailConfig) { c.TLS = mailTLSImplicit })

	if err := cfg.Send(context.Background(), "subject", "body"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if strings.Contains(server.dialogueText(), "C: STARTTLS") {
		t.Fatalf("implicit TLS still negotiated STARTTLS:\n%s", server.dialogueText())
	}
	if server.messageCount() != 1 {
		t.Fatalf("delivered %d messages, want 1", server.messageCount())
	}
}

func TestMailSendStartTLSNotAdvertised(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.startTLS = false })
	cfg := mailConfigFor(t, server, func(c *MailConfig) { c.TLS = mailTLSStartTLS })

	err := cfg.Send(context.Background(), "subject", "body")
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("Send = %v, want the missing STARTTLS error", err)
	}
	if server.messageCount() != 0 {
		t.Fatalf("delivered %d messages, want 0", server.messageCount())
	}
}

func TestMailSendStartTLSVerifiesCertificate(t *testing.T) {
	server := newFakeSMTP(t)
	cfg := mailConfigFor(t, server, func(c *MailConfig) {
		c.TLS = mailTLSStartTLS
		c.TLSConfig = nil // the default config verifies the self-signed cert
	})

	err := cfg.Send(context.Background(), "subject", "body")
	if err == nil || !strings.Contains(err.Error(), "smtp STARTTLS") {
		t.Fatalf("Send = %v, want a certificate verification error", err)
	}
	if server.messageCount() != 0 {
		t.Fatalf("delivered %d messages, want 0", server.messageCount())
	}
}

func TestMailSendAuthNotAdvertised(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.startTLS = false; s.auth = false })
	cfg := mailConfigFor(t, server, func(c *MailConfig) {
		c.Username = "mailer"
		c.Password = "hunter2-secret"
	})

	err := cfg.Send(context.Background(), "subject", "body")
	if err == nil || !strings.Contains(err.Error(), "AUTH") {
		t.Fatalf("Send = %v, want the missing AUTH error", err)
	}
	if server.messageCount() != 0 {
		t.Fatalf("delivered %d messages, want 0", server.messageCount())
	}
}

func TestMailSendAuthRejected(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.startTLS = false; s.authFail = true })
	const password = "hunter2-secret"
	cfg := mailConfigFor(t, server, func(c *MailConfig) {
		c.Username = "mailer"
		c.Password = password
	})

	err := cfg.Send(context.Background(), "subject", "body")
	if err == nil || !strings.Contains(err.Error(), "smtp auth") {
		t.Fatalf("Send = %v, want an auth error", err)
	}
	if strings.Contains(err.Error(), password) {
		t.Fatalf("error leaked the password: %v", err)
	}
	if server.messageCount() != 0 {
		t.Fatalf("delivered %d messages, want 0", server.messageCount())
	}
}

func TestMailSendRejections(t *testing.T) {
	cases := []struct {
		name    string
		option  func(*fakeSMTP)
		wantErr string
	}{
		{name: "mail from", option: func(s *fakeSMTP) { s.mailFail = true }, wantErr: "MAIL FROM"},
		{name: "rcpt to", option: func(s *fakeSMTP) { s.rcptFail = true }, wantErr: "RCPT TO"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newFakeSMTP(t, func(s *fakeSMTP) { s.startTLS = false; s.auth = false }, tc.option)
			cfg := mailConfigFor(t, server, nil)
			err := cfg.Send(context.Background(), "subject", "body")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Send = %v, want an error mentioning %s", err, tc.wantErr)
			}
			if server.messageCount() != 0 {
				t.Fatalf("delivered %d messages, want 0", server.messageCount())
			}
		})
	}
}

func TestMailSendDataRejected(t *testing.T) {
	cases := []struct {
		name    string
		option  func(*fakeSMTP)
		wantErr string
	}{
		{name: "data refused", option: func(s *fakeSMTP) { s.dataFail = true }, wantErr: "smtp DATA"},
		{name: "message rejected after data", option: func(s *fakeSMTP) { s.dataReject = true }, wantErr: "smtp message"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newFakeSMTP(t, func(s *fakeSMTP) { s.startTLS = false; s.auth = false }, tc.option)
			cfg := mailConfigFor(t, server, nil)
			err := cfg.Send(context.Background(), "subject", "body")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Send = %v, want a %q error", err, tc.wantErr)
			}
		})
	}
}

func TestMailSendQuitError(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.startTLS = false; s.auth = false; s.quitDrop = true })
	cfg := mailConfigFor(t, server, nil)
	err := cfg.Send(context.Background(), "subject", "body")
	if err == nil || !strings.Contains(err.Error(), "smtp QUIT") {
		t.Fatalf("Send = %v, want a QUIT error", err)
	}
}

func TestMailSendImplicitTLSHandshakeError(t *testing.T) {
	// The server speaks plain SMTP, so the implicit TLS handshake fails.
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.startTLS = false; s.auth = false })
	cfg := mailConfigFor(t, server, func(c *MailConfig) {
		c.TLS = mailTLSImplicit
		c.Timeout = time.Second
	})
	if err := cfg.Send(context.Background(), "subject", "body"); err == nil {
		t.Fatal("Send with implicit TLS against a plaintext server succeeded, want a handshake error")
	}
}

func TestMailSendEnvelopeUsesBareAddresses(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.startTLS = false; s.auth = false })
	cfg := mailConfigFor(t, server, func(c *MailConfig) {
		c.From = "ATC Alerts <atc@example.com>"
		c.To = []string{"Ops Team <ops@example.com>"}
	})

	if err := cfg.Send(context.Background(), "subject", "body"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := server.senderLine(); got != "MAIL FROM:<atc@example.com>" {
		t.Fatalf("MAIL FROM = %q, want the bare address", got)
	}
	recipients := server.recipientLines()
	if len(recipients) != 1 || recipients[0] != "RCPT TO:<ops@example.com>" {
		t.Fatalf("RCPT TO = %v, want the bare address", recipients)
	}
	// The header keeps the display name.
	if message := server.message(t); !strings.Contains(message, "From: ATC Alerts <atc@example.com>\r\n") {
		t.Fatalf("message misses the From header with its display name:\n%s", message)
	}
}

func TestMailSendDialError(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	address := listener.Addr().String()
	_ = listener.Close() // nothing listens on that port anymore

	host, portText, _ := net.SplitHostPort(address)
	port, _ := strconv.Atoi(portText)
	cfg := MailConfig{
		Host:    host,
		Port:    port,
		From:    "atc@example.com",
		To:      []string{"ops@example.com"},
		TLS:     mailTLSNone,
		Timeout: time.Second,
	}
	if err := cfg.Send(context.Background(), "subject", "body"); err == nil {
		t.Fatal("Send to a closed port succeeded, want a dial error")
	}
}

func TestMailSendContextCancelled(t *testing.T) {
	t.Run("before", func(t *testing.T) {
		server := newFakeSMTP(t)
		cfg := mailConfigFor(t, server, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		if err := cfg.Send(ctx, "subject", "body"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Send = %v, want context.Canceled", err)
		}
	})

	t.Run("during", func(t *testing.T) {
		server := newFakeSMTP(t, func(s *fakeSMTP) { s.stallGreeting = true })
		cfg := mailConfigFor(t, server, func(c *MailConfig) { c.Timeout = 30 * time.Second })
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan error, 1)
		go func() { done <- cfg.Send(ctx, "subject", "body") }()
		select {
		case <-server.accepted:
		case <-time.After(2 * time.Second):
			t.Fatal("the server never accepted the connection")
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Send = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Send did not return after cancellation")
		}
	})
}

func TestMailSendTimesOut(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.stallGreeting = true })
	cfg := mailConfigFor(t, server, func(c *MailConfig) { c.Timeout = 100 * time.Millisecond })

	start := time.Now()
	err := cfg.Send(context.Background(), "subject", "body")
	if err == nil {
		t.Fatal("Send against a silent server succeeded, want a timeout")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Send took %s, want it bounded by the 100ms timeout", elapsed)
	}
}

// ---------------------------------------------------------------------------
// header safety
// ---------------------------------------------------------------------------

func TestMailSendSanitizesSubject(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.startTLS = false; s.auth = false })
	cfg := mailConfigFor(t, server, nil)

	if err := cfg.Send(context.Background(), "hello\r\nBcc: victim@example.com", "body"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	message := server.message(t)
	if strings.Contains(message, "\r\nBcc:") {
		t.Fatalf("subject injected a Bcc header:\n%s", message)
	}
	if got := strings.Count(message, "Subject:"); got != 1 {
		t.Fatalf("message has %d Subject headers, want 1:\n%s", got, message)
	}
}

func TestSanitizeHeader(t *testing.T) {
	got := sanitizeHeader("a\r\nb\x00c\u2028d\te")
	want := "a  b c d e"
	if got != want {
		t.Fatalf("sanitizeHeader = %q, want %q", got, want)
	}
}
